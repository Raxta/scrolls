package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path"
	"slices"
	"strings"

	"scrolls/internal/audit"
	"scrolls/internal/domain"
	"scrolls/internal/markdown"
	"scrolls/internal/storage/fsrepo"
	"scrolls/internal/storage/sqlite"
)

func (p *importPlan) prepare(originalRegistry []byte) error {
	if err := p.allocate(); err != nil {
		return err
	}
	bound := make(map[string]bool)
	for _, b := range p.req.Bindings {
		if bound[b.UID] {
			return domain.NewValidationError("bindings", "duplicate_uid", "duplicate UID in bindings")
		}
		bound[b.UID] = true
		n, err := p.existing(b.UID, b.ExpectedRevision)
		if err != nil {
			return err
		}
		if b.Ref != "" {
			if err := p.register(n, b.Ref); err != nil {
				return err
			}
		}
	}
	p.registerExternalIDs()
	if err := p.resolveItems(); err != nil {
		return err
	}
	for _, n := range p.items {
		if n.incoming == nil || n.original == nil {
			continue
		}
		fields, err := importDifferences(n)
		if err != nil {
			return err
		}
		if len(fields) > 0 {
			p.result.Conflicts = append(p.result.Conflicts, ImportConflict{UID: n.uid.String(), Reason: "external_mismatch", Fields: fields})
		}
	}
	if err := p.assign(); err != nil {
		return err
	}
	if err := p.validateHistory(); err != nil {
		return err
	}
	if err := p.bindAddresses(originalRegistry); err != nil {
		return err
	}
	for _, n := range p.items {
		if err := p.stage(n); err != nil {
			return err
		}
	}
	return nil
}

func formatImport(e importEntity, original []byte) ([]byte, error) {
	var data []byte
	var err error
	switch v := e.(type) {
	case *domain.Ticket:
		if original != nil {
			data, err = markdown.FormatTicketFields(v, original)
		} else {
			data, err = markdown.FormatTicket(v)
		}
	case *domain.Epic:
		data, err = markdown.FormatEpic(v)
	case *domain.Doc:
		data, err = markdown.FormatDoc(v)
	case *domain.ADR:
		data, err = markdown.FormatADR(v)
	}
	if err != nil || original == nil {
		return data, err
	}
	// The formatter normalizes blank lines. Keep even unstructured historical
	// text byte for byte when only frontmatter is changing.
	_, body, ok := bytes.Cut(original, []byte("\n---\n"))
	if !ok {
		_, body, ok = bytes.Cut(original, []byte("\n---\r\n"))
	}
	if ok {
		header, _, _ := bytes.Cut(data, []byte("\n---\n"))
		data = append(append(header, []byte("\n---\n")...), body...)
	}
	return data, nil
}

// Compare canonical values, reporting field names without leaking body text.
func importDifferences(n *importNode) ([]string, error) {
	format := func(e importEntity) (map[string]json.RawMessage, error) {
		raw, err := formatImport(e, nil)
		if err != nil {
			return nil, err
		}
		_, parsed, err := markdown.ParseAny(raw)
		if err != nil {
			return nil, err
		}
		data, err := json.Marshal(parsed)
		if err != nil {
			return nil, err
		}
		var fields map[string]json.RawMessage
		err = json.Unmarshal(data, &fields)
		return fields, err
	}
	old, err := format(n.entity)
	if err != nil {
		return nil, err
	}
	want, err := format(n.incoming)
	if err != nil {
		return nil, err
	}
	var diff []string
	for k, v := range want {
		if k != "revision" && !bytes.Equal(old[k], v) {
			diff = append(diff, k)
		}
	}
	slices.Sort(diff)
	return diff, nil
}

func (p *importPlan) bindAddresses(original []byte) error {
	var ops []AliasChange
	promoted := false
	for _, b := range p.req.Bindings {
		uid, err := domain.ParseEntityUID(b.UID)
		if err != nil {
			return err
		}
		n := p.all[uid]
		n.aliases = slices.Concat(n.aliases, b.Aliases)
		if b.SourcePath == nil {
			continue
		}
		sp, err := markdown.NormalizeSourcePath(b.SourcePath)
		if err != nil {
			return err
		}
		_, _, old, _, _ := importMetadata(n.entity)
		if old != nil {
			if *old != *sp {
				return domain.NewConflictError(b.UID, b.ExpectedRevision, "source_path already set")
			}
			continue
		}
		switch e := n.entity.(type) {
		case *domain.ADR:
			if e.Status.IsImmutable() {
				for i := range p.registry.Aliases {
					a := &p.registry.Aliases[i]
					if a.Kind == "source_path" && a.Target == b.UID && a.NormalizedPath != *sp {
						return domain.NewConflictError(b.UID, b.ExpectedRevision, "decision already has a registered source_path")
					}
					// A previously registered address can become the confirmed base
					// for relative links without changing its target.
					if a.Target == b.UID && a.NormalizedPath == *sp && a.Kind != "source_path" && (a.ScopeSource == n.source || n.source == "" && a.ScopeSource == "*") {
						a.Kind = "source_path"
						promoted = true
					}
				}
				raw := sourcePathEscaper.Replace(*sp)
				ops = append(ops, AliasChange{Raw: raw, Kind: "source_path", ScopeSource: n.source, TargetUID: b.UID})
				continue
			}
			e.SourcePath = sp
		case *domain.Ticket:
			e.SourcePath = sp
		case *domain.Doc:
			if err := domain.ValidateDocEdit(p.req.Caller.Role, e.Status, domain.ActionImportBatch, b.UID); err != nil {
				return err
			}
			e.SourcePath = sp
		case *domain.Epic:
			e.SourcePath = sp
		}
		n.changed = true
	}
	for _, n := range p.items {
		for _, raw := range n.aliases {
			ops = append(ops, AliasChange{Raw: raw, ScopeSource: n.source, TargetUID: n.uid.String()})
		}
	}
	if len(ops) == 0 {
		return nil
	}
	reg := p.registry
	// A source path and an explicit alias can name the same address.
	seen := make(map[[3]string]bool)
	unique := ops[:0]
	for _, op := range ops {
		key, err := fsrepo.NormalizeAliasAddress(op.Raw)
		if err != nil {
			return err
		}
		k := [3]string{op.ScopeSource, key, op.TargetUID}
		if !seen[k] {
			unique = append(unique, op)
			seen[k] = true
		}
	}
	targets, err := mergeAliases(reg, RegisterAliasesRequest{Caller: p.req.Caller, ProjectID: p.project.ID, Aliases: unique})
	if err != nil {
		return err
	}
	if len(targets) == 0 && !promoted {
		return nil
	}
	if p.req.ExpectedAliasesRevision != reg.Revision {
		err := domain.NewConflictError(p.project.UID().String(), reg.Revision, "alias registry revision changed")
		err.Details["reason"] = "aliases_revision_mismatch"
		return err
	}
	data, err := fsrepo.MarshalAliases(reg)
	if err != nil {
		return err
	}
	reg.Revision = markdown.ComputeRevision(data)
	p.registryChanged = true
	p.result.AliasesRevision = reg.Revision
	p.changes = append(p.changes, fsrepo.ImportFile{
		Path: path.Join(fsrepo.DirProjects, p.project.ID, "aliases.yaml"), UID: p.project.UID(),
		Original: original, Data: data, Revision: reg.Revision,
	})
	return nil
}

func (p *importPlan) stage(n *importNode) error {
	rel, err := fsrepo.EntityRelPath(n.uid)
	if err != nil {
		return err
	}
	data := n.original
	if n.changed {
		data, err = formatImport(n.entity, n.original)
		if err != nil {
			return err
		}
		p.changes = append(p.changes, fsrepo.ImportFile{Path: rel, UID: n.uid, Original: n.original, Data: data, Revision: markdown.ComputeRevision(data)})
	}
	rec, _, err := sqlite.BuildEntityRecord(rel, data, 0, p.project.Prefix)
	if err != nil {
		return err
	}
	p.records = append(p.records, rec)
	r := p.result
	m := ImportIDMapping{
		Type: n.uid.Type, UID: rec.UID, LocalID: n.uid.LocalID, Revision: rec.Revision, Ref: n.ref,
		ExternalSource: n.source, ExternalID: n.externalID, AlreadyExisted: n.original != nil, StatusDefaulted: n.defaulted,
	}
	r.Mappings = append(r.Mappings, m)
	if m.AlreadyExisted {
		r.ExistingCount++
	} else {
		r.CreatedCount++
	}
	switch e := n.entity.(type) {
	case *domain.ADR:
		e.Revision = rec.Revision
		r.ADRs = append(r.ADRs, e)
	case *domain.Doc:
		e.Revision = rec.Revision
		r.Docs = append(r.Docs, e)
	case *domain.Epic:
		e.Revision = rec.Revision
		r.Epics = append(r.Epics, e)
	case *domain.Ticket:
		if n.original == nil && len(e.Worklog) > 0 {
			saved, err := markdown.ParseTicket(data)
			if err != nil {
				return err
			}
			if !slices.EqualFunc(e.Worklog, saved.Worklog, func(a, b domain.WorklogEntry) bool {
				return a.Timestamp.Equal(b.Timestamp) && a.Actor == b.Actor && a.RunID == b.RunID && strings.Trim(markdown.NormalizeLF(a.Body), "\n") == b.Body
			}) {
				return domain.NewValidationError("worklog", "ambiguous_entry", "worklog cannot be stored without changing its entries")
			}
			e.Worklog = saved.Worklog
		}
		e.Revision = rec.Revision
		r.Tickets = append(r.Tickets, e)
	}
	return nil
}

func (p *importPlan) candidates(ctx context.Context) error {
	rows, err := p.svc.db.SQL().QueryContext(ctx, "SELECT artifact_id,rel_source FROM ticket_artifacts WHERE project_id=? AND rel_source<>'' ORDER BY artifact_id", p.project.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, rel string
		if err := rows.Scan(&id, &rel); err != nil {
			return err
		}
		p.result.Candidates = append(p.result.Candidates, ImportCandidate{UID: p.project.ID + ":artifact:" + id, Path: rel, Kind: "rel_source"})
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, n := range p.all {
		if _, _, sp, _, _ := importMetadata(n.entity); sp != nil {
			p.result.Candidates = append(p.result.Candidates, ImportCandidate{UID: n.uid.String(), Path: *sp, Kind: "source_path"})
		}
	}
	for _, a := range p.registry.Aliases {
		if a.Kind == "source_path" {
			p.result.Candidates = append(p.result.Candidates, ImportCandidate{UID: a.Target, Path: a.NormalizedPath, Kind: a.Kind})
		}
	}
	slices.SortFunc(p.result.Candidates, func(a, b ImportCandidate) int { return strings.Compare(a.UID, b.UID) })
	return nil
}

// A retry of the same saved request can include a consumed plan_id, old
// expected revisions or items without external IDs. Never reapply those writes.
func (p *importPlan) replay(ctx context.Context) (bool, error) {
	if p.req.PlanID == "" &&
		!slices.ContainsFunc(p.req.ADRs, func(v ImportADRItem) bool { return v.ExternalID == nil }) &&
		!slices.ContainsFunc(p.req.Epics, func(v ImportEpicItem) bool { return v.ExternalID == nil }) &&
		!slices.ContainsFunc(p.req.Tickets, func(v ImportTicketItem) bool { return v.ExternalID == nil }) &&
		!slices.ContainsFunc(p.req.Docs, func(v ImportDocItem) bool { return v.ExternalID == nil }) {
		return false, nil
	}
	events, err := p.svc.ListAuditEvents(ctx, sqlite.ListAuditOptions{
		RunID: p.req.Caller.RunID, EntityUID: p.project.UID().String(), Action: "import_batch", Limit: 1,
	})
	if err != nil || len(events) == 0 || events[0].Details["request_hash"] != p.requestHash {
		return false, err
	}
	data, err := json.Marshal(events[0].Details)
	if err != nil {
		return false, err
	}
	var saved ImportBatchResult
	if err := json.Unmarshal(data, &saved); err != nil {
		return false, err
	}
	for _, m := range saved.Mappings {
		uid, err := domain.ParseEntityUID(m.UID)
		if err != nil {
			return false, err
		}
		n := p.all[uid]
		if n == nil || markdown.ComputeRevision(n.original) != m.Revision || saved.AliasesRevision != p.registry.Revision {
			return false, domain.NewError(domain.ErrCodeConflict, "saved import targets changed", map[string]any{"reason": "stale_plan", "run_id": p.req.Caller.RunID})
		}
		n.ref, n.defaulted = m.Ref, m.StatusDefaulted
		p.items = append(p.items, n)
	}
	for _, n := range p.items {
		if err := p.stage(n); err != nil {
			return false, err
		}
	}
	p.result.IDMap, p.result.PlanID = saved.IDMap, saved.PlanID
	p.result.LinkSummary, p.result.ExpectedFileTargets = saved.LinkSummary, saved.ExpectedFileTargets
	p.result.Conflicts = saved.Conflicts
	return true, nil
}

func (p *importPlan) recordReceipt(ctx context.Context, op *fsrepo.DocOperation) error {
	c, r := p.req.Caller, p.result
	details := map[string]any{
		"created_count": r.CreatedCount, "existing_count": r.ExistingCount, "mappings": r.Mappings, "id_map": r.IDMap,
		"aliases_revision": r.AliasesRevision, "maintenance": p.req.Maintenance, "request_hash": p.requestHash,
		"plan_id": r.PlanID, "link_summary": r.LinkSummary, "expected_file_targets": r.ExpectedFileTargets, "conflicts": r.Conflicts,
	}
	if p.req.Maintenance {
		details["maintenance_reason"] = p.req.MaintenanceReason
		details["project_revision"] = p.project.Revision
	}
	return p.svc.recordDocReceipt(ctx, op, domain.AuditEvent{Role: c.Role, Details: details})
}

func (p *importPlan) audit(ctx context.Context) {
	c, r := p.req.Caller, p.result
	for _, f := range p.changes {
		uid := f.UID.String()
		action := string(f.UID.Type) + ".create"
		event := audit.EventEntityCreated
		prev := p.revisions[f.Path]
		info := map[string]any{"batch": true}
		if f.UID.Type == domain.EntityTypeProject {
			action, event = "aliases.register", audit.EventEntityUpdated
		} else {
			n := p.all[f.UID]
			if n.externalID != "" {
				info["external_source"], info["external_id"] = n.source, n.externalID
			}
			if prev != "" {
				action, event = string(f.UID.Type)+".update", audit.EventEntityUpdated
			}
			switch e := n.entity.(type) {
			case *domain.Ticket:
				info["status"], info["priority"], info["requires_evidence"], info["epic_id"] = e.Status, e.Priority, e.RequiresEvidence, e.EpicID
			case *domain.ADR:
				info["status"], info["supersedes"] = e.Status, e.Supersedes
				if prev != "" && e.SupersededBy != nil {
					action = "adr.supersede"
					info["superseded_by"] = *e.SupersededBy
				}
			case *domain.Epic:
				info["status"] = e.Status
			case *domain.Doc:
				info["status"] = e.Status
			}
		}
		p.svc.recordAudit(ctx, domain.AuditEvent{Timestamp: p.now, Actor: c.Actor, Role: c.Role, RunID: c.RunID, Action: action, EntityUID: uid, PrevRev: prev, NewRev: f.Revision, Details: info})
		p.svc.publishEvent(audit.Event{
			Type: event, Timestamp: p.now, Project: r.Project, EntityUID: uid, Actor: c.Actor, RunID: c.RunID,
			Payload: map[string]any{"entity_type": f.UID.Type, "action": "import_batch", "revision": f.Revision, "status": info["status"]},
		})
	}
}

// Read the durable receipt even if the SQLite mirror is unavailable.
func (s *AppService) lookupImport(req ImportBatchRequest) (*ImportBatchResult, error) {
	f, err := os.Open(s.auditLog.EventsPath())
	if err != nil {
		return nil, err
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	var found *ImportBatchResult
	for {
		var ev struct {
			RunID     string          `json:"run_id"`
			Action    string          `json:"action"`
			EntityUID string          `json:"entity_uid"`
			Details   json.RawMessage `json:"details"`
		}
		if err := dec.Decode(&ev); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, err
		}
		if ev.RunID == req.Caller.RunID && ev.Action == "import_batch" && ev.EntityUID == req.ProjectID+":project:"+req.ProjectID {
			found = &ImportBatchResult{Project: req.ProjectID, RunID: ev.RunID}
			if err := json.Unmarshal(ev.Details, found); err != nil {
				return nil, err
			}
		}
	}
	if found == nil {
		return nil, domain.NewNotFoundError(req.Caller.RunID, "no saved import for this run")
	}
	return found, nil
}
