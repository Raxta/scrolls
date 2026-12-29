package app

import (
	"context"
	"errors"
	"strings"

	"scrolls/internal/audit"
	"scrolls/internal/domain"
	"scrolls/internal/markdown"
	"scrolls/internal/storage/artifacts"
	"scrolls/internal/storage/fsrepo"
)

type CollectArtifactsBatchRequest struct {
	Caller                  Caller                  `json:"caller"`
	ProjectID               string                  `json:"project"`
	Mode                    artifacts.CollectMode   `json:"mode,omitempty"`
	VersionPolicy           artifacts.VersionPolicy `json:"version_policy,omitempty"`
	DryRun                  bool                    `json:"dry_run,omitempty"`
	Maintenance             bool                    `json:"maintenance,omitempty"`
	MaintenanceReason       string                  `json:"maintenance_reason,omitempty"`
	ExpectedProjectRevision string                  `json:"expected_project_revision,omitempty"`
	Groups                  []ArtifactBatchGroup    `json:"groups"`
}

type ArtifactBatchGroup struct {
	EntityUID        string                `json:"entity_uid"`
	ExpectedRevision string                `json:"expected_revision"`
	Items            []artifacts.BatchItem `json:"items"`
}

type CollectArtifactsBatchResult struct {
	RunID             string                     `json:"run_id"`
	Mode              artifacts.CollectMode      `json:"mode"`
	Complete          bool                       `json:"complete"`
	PlannedCount      int                        `json:"planned_count"`
	CopiedCount       int                        `json:"copied_count"`
	MovedCount        int                        `json:"moved_count"`
	DeduplicatedCount int                        `json:"deduplicated_count"`
	SkippedCount      int                        `json:"skipped_count"`
	Groups            []ArtifactBatchGroupResult `json:"groups"`
}

type ArtifactBatchGroupResult struct {
	EntityUID string                    `json:"entity_uid"`
	Revision  string                    `json:"revision,omitempty"`
	Items     []ArtifactBatchItemResult `json:"items"`
	Error     *domain.DomainError       `json:"error,omitempty"`
}

type ArtifactBatchItemResult struct {
	EntityUID  string              `json:"entity_uid"`
	Path       string              `json:"path"`
	RelSource  string              `json:"rel_source,omitempty"`
	Result     string              `json:"result"`
	Reason     string              `json:"reason,omitempty"`
	ArtifactID string              `json:"artifact_id,omitempty"`
	SizeBytes  *int64              `json:"size_bytes,omitempty"`
	SHA256     string              `json:"sha256,omitempty"`
	Error      *domain.DomainError `json:"error,omitempty"`
}

// CollectArtifactsBatch returns group and file failures in the report. Only
// failures that prevent the entire request from running are top-level errors.
func (s *AppService) CollectArtifactsBatch(ctx context.Context, req CollectArtifactsBatchRequest) (*CollectArtifactsBatchResult, error) {
	if err := req.Caller.Validate(); err != nil {
		return nil, err
	}
	if err := domain.CheckRolePermission(req.Caller.Role, domain.ActionCollectArtifactsBatch); err != nil {
		return nil, err
	}
	if err := domain.ValidateProjectSlug(req.ProjectID); err != nil {
		return nil, err
	}
	if len(req.Groups) == 0 {
		return nil, domain.NewValidationError("groups", "empty", "provide at least one group")
	}
	if req.Mode == "" {
		req.Mode = artifacts.ModeCopy
	}
	if !req.Mode.IsValid() {
		return nil, domain.NewValidationError("mode", "invalid_mode", "expected copy or move")
	}
	if !req.VersionPolicy.IsValid() {
		return nil, domain.NewValidationError("version_policy", "invalid_version_policy", "expected keep_both, skip or fail")
	}

	unlock := s.locks.LockProject(req.ProjectID)
	defer unlock()
	project, _, err := s.repo.ReadProject(req.ProjectID)
	if err != nil {
		return nil, err
	}
	if project.ID != req.ProjectID {
		return nil, domain.NewValidationError("project", "id_path_mismatch", "project does not match its path")
	}
	opts := domain.ProjectMaintenanceOptions{
		Maintenance: req.Maintenance, Reason: req.MaintenanceReason, ExpectedProjectRevision: req.ExpectedProjectRevision,
	}
	if err := domain.CheckProjectMaintenanceAllowed(*project, req.Caller.Role, domain.ActionCollectArtifactsBatch, opts); err != nil {
		return nil, err
	}
	if strings.TrimSpace(project.WorkspaceRoot) == "" {
		return nil, domain.NewPreconditionFailedError("workspace_root_not_configured", nil, "project has no workspace_root")
	}

	out := &CollectArtifactsBatchResult{RunID: req.Caller.RunID, Mode: req.Mode, Complete: !req.DryRun}
	for _, group := range req.Groups {
		g := ArtifactBatchGroupResult{EntityUID: strings.TrimSpace(group.EntityUID), Items: make([]ArtifactBatchItemResult, len(group.Items))}
		for i, item := range group.Items {
			g.Items[i] = ArtifactBatchItemResult{EntityUID: g.EntityUID, Path: item.Path}
		}
		if err := s.collectArtifactGroup(ctx, project, req, group, &g); err != nil {
			g.Error = batchError(err)
			out.Complete = false
			for i := range g.Items {
				if g.Items[i].Result == "" {
					g.Items[i].Result = batchReason(g.Error)
				}
			}
		}
		for i, item := range g.Items {
			switch item.Result {
			case "planned":
				out.PlannedCount++
			case "copied":
				out.CopiedCount++
			case "moved":
				out.MovedCount++
			case "deduplicated":
				out.DeduplicatedCount++
			case "skipped_excluded", "skipped_version":
				out.SkippedCount++
				if group.Items[i].Required {
					out.Complete = false
				}
			}
			if item.Error != nil {
				out.Complete = false
			}
		}
		out.Groups = append(out.Groups, g)
	}
	return out, nil
}

func (s *AppService) collectArtifactGroup(ctx context.Context, project *domain.Project, req CollectArtifactsBatchRequest, group ArtifactBatchGroup, g *ArtifactBatchGroupResult) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	uid, err := domain.ParseEntityUID(g.EntityUID)
	if err != nil {
		return err
	}
	if uid.Project != project.ID {
		return domain.NewValidationError("entity_uid", "wrong_project", "owner must belong to the selected project")
	}
	if len(group.Items) == 0 {
		return domain.NewValidationError("items", "empty", "provide at least one file")
	}

	unlock := s.locks.LockEntity(uid.String())
	defer unlock()
	ticket, revision, err := s.artifactOwner(project, uid)
	if err != nil {
		return err
	}
	g.Revision = revision
	conflict := checkRevision(g.EntityUID, strings.TrimSpace(group.ExpectedRevision), revision)
	if conflict != nil && (ticket == nil || strings.TrimSpace(group.ExpectedRevision) == "") {
		return conflict
	}

	logged := make(map[string]string)
	if ticket != nil {
		for _, entry := range ticket.Worklog {
			for _, id := range entry.ArtifactIDs {
				logged[id] = entry.RunID
			}
		}
	}

	// Writing a ticket changes its revision. With an old revision only a
	// verified replay of the same run is allowed. Never write a new version.
	files, err := s.vault.CollectBatch(ctx, artifacts.BatchRequest{
		EntityUID: uid, WorkspaceRoot: project.WorkspaceRoot, Actor: req.Caller.Actor, RunID: req.Caller.RunID,
		Mode: req.Mode, VersionPolicy: req.VersionPolicy, Items: group.Items, DryRun: req.DryRun || conflict != nil,
	})
	if err != nil {
		return err
	}
	var saved, added []domain.ArtifactMeta
	seen := make(map[string]bool)
	blocked := false
	for i, f := range files {
		a := f.Meta
		if conflict != nil && f.Result != "skipped_excluded" {
			if f.Err != nil || f.Result != "deduplicated" || logged[a.ArtifactID] != req.Caller.RunID {
				blocked = true
				continue
			}
		}
		r := &g.Items[i]
		r.Result, r.Reason = f.Result, f.Reason
		r.RelSource, r.ArtifactID, r.SHA256 = a.RelSource, a.ArtifactID, a.SHA256
		if a.SHA256 != "" {
			r.SizeBytes = &a.SizeBytes
		}
		if f.Err != nil {
			r.Error = batchError(f.Err)
			r.Result = batchReason(r.Error)
			if r.Error.Code == domain.ErrCodeNotFound {
				r.Result = "missing_file"
			}
			if size, ok := r.Error.Details["size_bytes"].(int64); ok {
				r.SizeBytes = &size
			}
		}
		if req.DryRun || a.ArtifactID == "" || seen[a.ArtifactID] || (f.Err != nil && !f.Added()) {
			continue
		}
		seen[a.ArtifactID] = true
		saved = append(saved, a)
		// A previous attempt may have stopped after appending the manifest
		// but before writing the ticket.
		if f.Added() || (ticket != nil && a.RunID == req.Caller.RunID && logged[a.ArtifactID] == "") {
			added = append(added, a)
		}
	}
	if blocked {
		return conflict
	}
	if len(saved) == 0 || (len(added) == 0 && s.batchIndexed(ctx, g.EntityUID, saved)) {
		return nil
	}
	return s.finishArtifactGroup(ctx, project, req, uid, g, ticket, saved, added)
}

// Indexing also resolves the full link graph. Avoid repeating it on a clean
// retry, but repair a transaction that failed after the manifest was saved.
func (s *AppService) batchIndexed(ctx context.Context, owner string, saved []domain.ArtifactMeta) bool {
	indexed, err := s.db.ListTicketArtifacts(ctx, owner)
	if err != nil {
		return false
	}
	byID := make(map[string]domain.ArtifactMeta, len(indexed))
	for _, a := range indexed {
		byID[a.ArtifactID] = a
	}
	for _, a := range saved {
		row, ok := byID[a.ArtifactID]
		if !ok || row.SHA256 != a.SHA256 || row.RelSource != a.RelSource || row.BlobPath != a.BlobPath {
			return false
		}
	}
	return true
}

func (s *AppService) artifactOwner(project *domain.Project, uid domain.EntityUID) (*domain.Ticket, string, error) {
	switch uid.Type {
	case domain.EntityTypeProject:
		return nil, project.Revision, nil
	case domain.EntityTypeTicket:
		t, _, err := s.repo.ReadTicket(uid.Project, uid.LocalID)
		if err != nil {
			return nil, "", err
		}
		return t, t.Revision, nil
	case domain.EntityTypeADR:
		a, _, err := s.repo.ReadADR(uid.Project, uid.LocalID)
		if err != nil {
			return nil, "", err
		}
		if a.UID() == uid {
			return nil, a.Revision, nil
		}
	case domain.EntityTypeDoc:
		d, _, err := s.readDocForWrite(uid)
		if err != nil {
			return nil, "", err
		}
		return nil, d.Revision, nil
	default:
		return nil, "", domain.NewValidationError("entity_uid", "unsupported_artifact_target", "expected ticket, adr, doc or project")
	}
	return nil, "", domain.NewValidationError("entity_uid", "id_path_mismatch", "owner does not match its path")
}

func (s *AppService) finishArtifactGroup(ctx context.Context, project *domain.Project, req CollectArtifactsBatchRequest, uid domain.EntityUID, g *ArtifactBatchGroupResult, ticket *domain.Ticket, saved, added []domain.ArtifactMeta) error {
	manifest, err := artifacts.EntityManifestRelPath(uid)
	if err != nil {
		return err
	}
	prev := g.Revision
	now := s.now()
	caller := req.Caller
	if len(added) > 0 {
		ids := make([]string, len(added))
		for i, a := range added {
			ids[i] = a.ArtifactID
		}
		details := map[string]any{"artifact_ids": ids, "count": len(ids), "mode": req.Mode}
		if req.Maintenance {
			details["maintenance"] = true
			details["maintenance_reason"] = req.MaintenanceReason
			details["project_revision"] = project.Revision
		}
		defer func() {
			s.recordAudit(ctx, domain.AuditEvent{
				Timestamp: now, Actor: caller.Actor, Role: caller.Role, RunID: caller.RunID,
				Action: string(domain.ActionCollectArtifactsBatch), EntityUID: g.EntityUID, PrevRev: prev, NewRev: g.Revision, Details: details,
			})
			ev := audit.Event{Type: audit.EventArtifactAdded, Timestamp: now, Project: uid.Project, EntityUID: g.EntityUID,
				Actor: caller.Actor, RunID: caller.RunID, Payload: map[string]any{"artifact_ids": ids, "count": len(ids), "entity_type": uid.Type, "local_id": uid.LocalID}}
			s.publishEvent(ev)
			if g.Revision != prev {
				ev.Type = audit.EventEntityUpdated
				ev.Payload = map[string]any{"entity_type": uid.Type, "revision": g.Revision, "action": domain.ActionCollectArtifactsBatch}
				s.publishEvent(ev)
			}
		}()
	}
	if ticket == nil {
		return s.indexArtifactsOnlyOrMarkDirty(ctx, saved, manifest, g.Revision)
	}
	rel, err := fsrepo.EntityRelPath(uid)
	if err != nil {
		return err
	}
	if len(added) > 0 {
		ticket.Worklog = append(ticket.Worklog, markdown.NewArtifactWorklogEntry(now, caller.Actor, caller.RunID, added))
		ticket.UpdatedAt = now
		if _, _, err := s.repo.WriteTicket(ticket); err != nil {
			s.indexer.MarkDirty(manifest)
			return domain.NewPreconditionFailedError("worklog_write_failed", map[string]any{"disk_saved": true}, "manifest saved but ticket update failed")
		}
		g.Revision = ticket.Revision
	}
	rec, err := s.buildEntityRecordFromDisk(rel, project.Prefix)
	if err != nil {
		s.indexer.MarkDirty(rel)
		s.indexer.MarkDirty(manifest)
		return domain.NewIndexDirtyError(g.Revision, "manifest saved but ticket indexing failed")
	}
	return s.indexEntityWithArtifactsOrMarkDirty(ctx, rec, saved, []string{rel, manifest}, g.Revision)
}

func batchError(err error) *domain.DomainError {
	if de, ok := domain.AsDomainError(err); ok {
		switch de.Code {
		case domain.ErrCodeIndexDirty:
			de.Message = "artifacts saved to disk but indexing failed"
			de.Details["reason"] = "index_dirty"
		case domain.ErrCodeConflict:
			if de.Details["reason"] == nil {
				de.Details["reason"] = "revision_conflict"
			}
		case domain.ErrCodeNotFound:
			de.Details["reason"] = "not_found"
		}
		return de
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return domain.NewPreconditionFailedError("interrupted", nil, "collection interrupted")
	}
	return domain.NewError("INTERNAL_ERROR", "artifact collection failed", map[string]any{"reason": "storage_error"})
}

func batchReason(err *domain.DomainError) string {
	reason, _ := err.Details["reason"].(string)
	switch reason {
	case "file_too_large":
		return "size_exceeded"
	case "":
		return strings.ToLower(string(err.Code))
	}
	return reason
}
