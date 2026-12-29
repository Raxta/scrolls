package app

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"slices"

	"scrolls/internal/audit"
	"scrolls/internal/domain"
	"scrolls/internal/markdown"
	"scrolls/internal/storage/artifacts"
	"scrolls/internal/storage/fsrepo"
	"scrolls/internal/storage/sqlite"
)

type RebindArtifactsRequest struct {
	domain.ProjectMaintenanceOptions
	Caller                Caller   `json:"-"`
	ProjectID             string   `json:"project"`
	OwnerUID              string   `json:"owner_uid"`
	ExpectedRevision      string   `json:"expected_revision"`
	NewOwnerUID           string   `json:"new_owner_uid"`
	ExpectedOwnerRevision string   `json:"expected_owner_revision"`
	ArtifactIDs           []string `json:"artifact_ids"`
	DryRun                bool     `json:"dry_run,omitempty"`
}

type RollbackRetiredDocsRequest struct {
	domain.ProjectMaintenanceOptions
	Caller      Caller `json:"-"`
	ProjectID   string `json:"project,omitempty"`
	OperationID string `json:"operation_id"`
	DryRun      bool   `json:"dry_run,omitempty"`
}

type RollbackRetiredDocsResult struct {
	OperationResult
	Documents               map[string]string `json:"doc_revisions"`
	AliasesRevision         string            `json:"aliases_revision"`
	RestoredAliasesRevision string            `json:"restored_aliases_revision"`
}

func (s *AppService) RebindArtifacts(ctx context.Context, req RebindArtifactsRequest) (*OperationResult, error) {
	if err := domain.CheckRolePermission(req.Caller.Role, domain.ActionRebindArtifacts); err != nil {
		return nil, err
	}
	unlock := s.locks.LockAll()
	defer unlock()
	project, err := s.projectForWrite(req.Caller, req.ProjectID, domain.ActionRebindArtifacts, req.ProjectMaintenanceOptions)
	if err != nil {
		return nil, err
	}
	if len(req.ArtifactIDs) == 0 || req.OwnerUID == req.NewOwnerUID {
		return nil, domain.NewValidationError("artifact_ids", "invalid_binding", "supply artifact IDs and two distinct owners")
	}
	db, err := s.retirementSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	in, err := db.RetirementInputs(ctx, project.ID)
	if err != nil {
		return nil, err
	}
	op := &fsrepo.Retirement{Project: project.ID, Action: domain.ActionRebindArtifacts, Guards: map[string]string{req.OwnerUID: req.ExpectedRevision, req.NewOwnerUID: req.ExpectedOwnerRevision}}
	for key, expected := range op.Guards {
		uid, err := domain.ParseEntityUID(key)
		if err != nil || uid.Project != project.ID || uid.Type == domain.EntityTypeArtifact {
			return nil, domain.NewValidationError("owner_uid", "invalid_owner", "expected a project or an entity in the same project")
		}
		if in.Revisions[key] == "" {
			return nil, domain.NewNotFoundError(key, "owner does not exist")
		}
		if err = checkRevision(key, expected, in.Revisions[key]); err != nil {
			return nil, err
		}
	}
	from, _ := domain.ParseEntityUID(req.OwnerUID)
	files, err := s.vault.ReadEntityManifest(from)
	if err != nil {
		return nil, err
	}
	selected := make(map[string]bool, len(req.ArtifactIDs))
	for _, id := range req.ArtifactIDs {
		if err := domain.ValidateArtifactID(id); err != nil {
			return nil, err
		}
		if selected[id] {
			return nil, domain.NewValidationError("artifact_ids", "duplicate_id", "duplicate artifact ID")
		}
		selected[id] = true
	}
	evidence := false
	for _, a := range files {
		if !selected[a.ArtifactID] {
			if from.Type == domain.EntityTypeTicket && !evidence && in.Revisions[a.UID().String()] == a.SHA256 && a.SHA256 != "" && s.vault.VerifyStored(a) == nil {
				evidence = true
			}
			continue
		}
		if err = s.vault.VerifyStored(a); err != nil {
			return nil, err
		}
		if in.Revisions[a.UID().String()] != a.SHA256 {
			return nil, domain.NewConflictError(a.ArtifactID, "", "artifact is missing or ambiguous")
		}
		op.Bindings = append(op.Bindings, artifacts.Binding{ArtifactID: a.ArtifactID, PreviousOwner: req.OwnerUID, NewOwner: req.NewOwnerUID, SHA256: a.SHA256})
	}
	if len(op.Bindings) != len(selected) {
		return nil, domain.NewConflictError(req.OwnerUID, req.ExpectedRevision, "artifact does not belong to this owner")
	}
	if from.Type == domain.EntityTypeTicket && !evidence {
		t, _, err := s.repo.ReadTicket(from.Project, from.LocalID)
		if err != nil {
			return nil, err
		}
		if t.RequiresEvidence {
			return nil, domain.NewPreconditionFailedError("evidence_required", nil, "the ticket must retain at least one verified artifact")
		}
	}
	op.Manifests, err = s.vault.PrepareRebind(project.ID, op.Bindings, s.repo.ReadFile)
	if err != nil {
		return nil, err
	}
	if err = s.identifyOperation(op, nil, req.ProjectMaintenanceOptions); err != nil {
		return nil, err
	}
	out := &OperationResult{OperationID: op.ID, PlanChecksum: op.PlanChecksum, Bindings: op.Bindings, State: "planned", ResumeFrom: "apply"}
	if req.DryRun {
		return out, nil
	}
	if err = s.commitRetirement(ctx, req.Caller, op, false, req.ProjectMaintenanceOptions); err != nil {
		return nil, err
	}
	out.State, out.ResumeFrom = op.State, "complete"
	return out, nil
}

// The same preview and apply identify one batch. After rollback or an aborted
// attempt, allocate a fresh journal instead of overwriting its history.
func (s *AppService) identifyOperation(op *fsrepo.Retirement, docs []RetireDocPlan, opts domain.ProjectMaintenanceOptions) error {
	plan := []any{op, docs}
	if opts.Maintenance {
		plan = append(plan, opts)
	}
	data, err := json.Marshal(plan)
	if err != nil {
		return err
	}
	op.PlanChecksum = markdown.ComputeRevision(data)
	for n := 0; ; n++ {
		op.ID = markdown.ComputeRevision([]byte(fmt.Sprintf("%s/%d", op.PlanChecksum, n)))[:32]
		exists, err := s.repo.Exists(op.Dir())
		if err != nil || !exists {
			return err
		}
	}
}

func (s *AppService) commitRetirement(ctx context.Context, c Caller, op *fsrepo.Retirement, rollback bool, opts domain.ProjectMaintenanceOptions) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	action := op.Action
	if rollback {
		action = domain.ActionRollbackRetiredDocs
	}
	uid := op.Project + ":project:" + op.Project
	bindings := op.Bindings
	if rollback {
		bindings = reverseBindings(bindings)
	}
	details := map[string]any{"operation_id": op.ID, "plan_checksum": op.PlanChecksum, "doc_revisions": op.Docs, "bindings": bindings}
	if opts.Maintenance {
		uids := slices.Collect(maps.Keys(op.Docs))
		uids = slices.AppendSeq(uids, maps.Keys(op.Guards))
		for _, b := range bindings {
			uids = append(uids, op.Project+":artifact:"+b.ArtifactID)
		}
		addMaintenanceDetails(details, opts, uids)
	}
	if len(op.ReviewReasons) != 0 {
		details["review_reasons"] = op.ReviewReasons
	}
	ev := domain.AuditEvent{Timestamp: s.now(), Actor: c.Actor, Role: c.Role, RunID: c.RunID, Action: string(action), EntityUID: uid, Details: details}
	if op.AliasesBefore != nil {
		ev.PrevRev = markdown.ComputeRevision(op.AliasesBefore)
	}
	if op.AliasesAfter != nil {
		ev.NewRev = markdown.ComputeRevision(op.AliasesAfter)
	}
	if rollback {
		ev.PrevRev, ev.NewRev = ev.NewRev, ev.PrevRev
	}
	saved := false
	ctx = context.WithoutCancel(ctx)
	err := s.indexer.ApplyRetirement(ctx, func() error {
		return s.repo.ApplyRetirement(op, rollback, func() error {
			written, err := s.auditLog.Log(ctx, ev)
			if err != nil && written.ID == 0 {
				return err
			}
			// A failed SQLite mirror is repaired by the index rebuild below.
			saved = true
			return nil
		})
	})
	if err != nil {
		if saved {
			s.indexer.MarkDirty(op.Path())
			de := domain.NewIndexDirtyError(ev.NewRev, fmt.Sprintf("operation saved. Recovery pending: %v", err))
			de.Details["operation_id"], de.Details["state"], de.Details["resume_from"] = op.ID, op.State, "reindex"
			return de
		}
		if de, ok := domain.AsDomainError(err); ok {
			return de
		}
		return domain.NewPreconditionFailedError("operation_failed", map[string]any{"operation_id": op.ID, "state": op.State, "disk_saved": false, "resume_from": "dry_run"}, err.Error())
	}
	s.publishEvent(audit.Event{Type: audit.EventEntityUpdated, Project: op.Project, EntityUID: uid, Actor: c.Actor, RunID: c.RunID, Payload: details})
	return nil
}

func reverseBindings(bindings []artifacts.Binding) []artifacts.Binding {
	result := make([]artifacts.Binding, len(bindings))
	for i, b := range bindings {
		b.PreviousOwner, b.NewOwner = b.NewOwner, b.PreviousOwner
		result[i] = b
	}
	return result
}

// GetRetiredDoc reads the immutable snapshot even if rollback has restored a
// live document with the same UID. Never resolve a redirect for this lookup.
func (s *AppService) GetRetiredDoc(ctx context.Context, role domain.Role, project, operationID, docUID string) (*domain.Doc, error) {
	if err := domain.CheckRolePermission(role, domain.ActionGetRetiredDoc); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	op, err := s.repo.ReadRetirement(project, operationID)
	if err != nil {
		return nil, err
	}
	if op.Action != domain.ActionRetireDocs {
		return nil, domain.NewValidationError("operation_id", "wrong_action", "expected a document retirement")
	}
	if op.State != fsrepo.Applied && op.State != fsrepo.RolledBack {
		return nil, domain.NewConflictError(op.ID, op.State, "operation is not committed")
	}
	if docUID == "" {
		if len(op.Docs) != 1 {
			return nil, domain.NewValidationError("doc_uid", "required", "select one document from this operation")
		}
		for key := range op.Docs {
			docUID = key
		}
	}
	uid, err := domain.ParseEntityUID(docUID)
	if err != nil || uid.Project != op.Project || uid.Type != domain.EntityTypeDoc || op.Docs[docUID] == "" {
		return nil, domain.NewNotFoundError(docUID, "document is not part of this operation")
	}
	raw, err := s.repo.ReadFile(path.Join(op.Dir(), uid.LocalID+".md"))
	if err != nil {
		return nil, err
	}
	if rev := markdown.ComputeRevision(raw); rev != op.Docs[docUID] {
		return nil, domain.NewConflictError(docUID, rev, "snapshot changed")
	}
	doc, err := markdown.ParseDoc(raw)
	if err != nil {
		return nil, err
	}
	if doc.UID() != uid {
		return nil, domain.NewConflictError(docUID, doc.Revision, "snapshot UID does not match operation")
	}
	return doc, nil
}

func (s *AppService) RollbackRetiredDocs(ctx context.Context, req RollbackRetiredDocsRequest) (*RollbackRetiredDocsResult, error) {
	if err := domain.CheckRolePermission(req.Caller.Role, domain.ActionRollbackRetiredDocs); err != nil {
		return nil, err
	}
	unlock := s.locks.LockAll()
	defer unlock()
	op, err := s.repo.ReadRetirement("", req.OperationID)
	if err != nil {
		return nil, err
	}
	if req.ProjectID != "" && req.ProjectID != op.Project {
		return nil, domain.NewValidationError("project", "wrong_project", "project does not match the recorded operation")
	}
	if _, err := s.projectForWrite(req.Caller, op.Project, domain.ActionRollbackRetiredDocs, req.ProjectMaintenanceOptions); err != nil {
		return nil, err
	}
	if op.Action != domain.ActionRetireDocs {
		return nil, domain.NewValidationError("operation_id", "wrong_action", "expected a document retirement")
	}
	out := &RollbackRetiredDocsResult{OperationResult: OperationResult{OperationID: op.ID, State: op.State, PlanChecksum: op.PlanChecksum, ResumeFrom: "complete"}, Documents: op.Docs, AliasesRevision: markdown.ComputeRevision(op.AliasesAfter)}
	if op.AliasesBefore != nil {
		out.RestoredAliasesRevision = markdown.ComputeRevision(op.AliasesBefore)
	}
	if op.State == fsrepo.RolledBack {
		return out, nil
	}
	if op.State != fsrepo.Applied {
		return nil, domain.NewConflictError(op.ID, op.State, "operation is not committed")
	}
	if err = s.repo.CheckRollback(op); err != nil {
		return nil, err
	}
	db, err := s.retirementSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	in, err := db.RetirementInputs(ctx, op.Project)
	if err != nil {
		return nil, err
	}
	for key, rev := range op.Guards {
		if in.Revisions[key] != rev {
			return nil, domain.NewConflictError(key, in.Revisions[key], "owner, project or redirect target changed")
		}
	}
	for _, b := range op.Bindings {
		if in.Revisions[op.Project+":artifact:"+b.ArtifactID] != b.SHA256 {
			return nil, domain.NewConflictError(b.ArtifactID, "", "artifact changed or is unavailable")
		}
	}
	out.Bindings = reverseBindings(op.Bindings)
	if err = checkRollbackGraph(ctx, s.repo, db, op); err != nil {
		return nil, err
	}
	if req.DryRun {
		out.State, out.ResumeFrom = "planned", "rollback"
		return out, nil
	}
	if err = s.commitRetirement(ctx, req.Caller, op, true, req.ProjectMaintenanceOptions); err != nil {
		return nil, err
	}
	out.State = op.State
	return out, nil
}

func checkRollbackGraph(ctx context.Context, repo *fsrepo.Repository, db *sqlite.DB, op *fsrepo.Retirement) error {
	reg, err := fsrepo.ParseAliases(op.AliasesBefore)
	if err != nil {
		return err
	}
	var records []sqlite.EntityRecord
	for key, rev := range op.Docs {
		uid, err := domain.ParseEntityUID(key)
		if err != nil {
			return err
		}
		data, err := repo.ReadFile(path.Join(op.Dir(), uid.LocalID+".md"))
		if err != nil {
			return err
		}
		rel, err := fsrepo.EntityRelPath(uid)
		if err != nil {
			return err
		}
		rec, _, err := sqlite.BuildEntityRecord(rel, data, 0, "")
		if err != nil {
			return err
		}
		if rec.Revision != rev {
			return domain.NewConflictError(key, rec.Revision, "snapshot changed")
		}
		records = append(records, rec)
	}
	if err = db.RestorePreview(ctx, op.Project, reg, records); err != nil {
		return err
	}
	inputs, err := db.RetirementInputs(ctx, op.Project)
	if err != nil {
		return err
	}
	digest, err := graphChecksum(op.Docs, inputs)
	if err != nil {
		return err
	}
	if digest != op.GraphChecksum {
		return domain.NewConflictError(op.ID, digest, "incoming links or their source revisions changed")
	}
	return nil
}
