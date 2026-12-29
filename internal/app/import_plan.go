package app

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"scrolls/internal/domain"
	"scrolls/internal/markdown"
	"scrolls/internal/storage/fsrepo"
	"scrolls/internal/storage/sqlite"
)

type importEntity interface{ UID() domain.EntityUID }

type importNode struct {
	uid                     domain.EntityUID
	ref, source, externalID string
	original                []byte
	entity                  importEntity
	incoming                importEntity
	aliases                 []string
	defaulted, changed      bool
}

type externalKey struct{ source, id string }

type importPlan struct {
	svc             *AppService
	req             ImportBatchRequest
	project         *domain.Project
	now             time.Time
	result          *ImportBatchResult
	registry        *fsrepo.AliasRegistry
	registryChanged bool
	retired         map[string]bool
	requestHash     string

	all       map[domain.EntityUID]*importNode
	external  map[externalKey]*importNode
	refs      map[string]domain.EntityUID
	items     []*importNode
	revisions map[string]string
	lockUIDs  []string
	changes   []fsrepo.ImportFile
	records   []sqlite.EntityRecord
}

func newImportPlan(s *AppService, req ImportBatchRequest, project *domain.Project, res *ImportBatchResult, reg *fsrepo.AliasRegistry) *importPlan {
	return &importPlan{svc: s, req: req, project: project, now: s.now(), result: res, registry: reg,
		all: make(map[domain.EntityUID]*importNode), external: make(map[externalKey]*importNode), refs: make(map[string]domain.EntityUID), revisions: make(map[string]string)}
}

func importMetadata(e importEntity) (src, id, sourcePath *string, created, updated time.Time) {
	switch v := e.(type) {
	case *domain.ADR:
		return v.ExternalSource, v.ExternalID, v.SourcePath, v.CreatedAt, v.UpdatedAt
	case *domain.Epic:
		return v.ExternalSource, v.ExternalID, v.SourcePath, v.CreatedAt, v.UpdatedAt
	case *domain.Doc:
		return v.ExternalSource, v.ExternalID, v.SourcePath, v.CreatedAt, v.UpdatedAt
	case *domain.Ticket:
		return v.ExternalSource, v.ExternalID, v.SourcePath, v.CreatedAt, v.UpdatedAt
	}
	return
}

func (p *importPlan) load(ctx context.Context) error {
	project := p.project.ID
	if len(p.req.Docs) > 0 {
		retired, err := p.svc.repo.RetiredUIDs(project)
		if err != nil {
			return err
		}
		p.retired = retired
	}
	p.revisions[path.Join(fsrepo.DirProjects, project, "project.md")] = p.project.Revision
	p.revisions[path.Join(fsrepo.DirProjects, project, "aliases.yaml")] = p.registry.Revision
	// An index failure must never let a retry allocate another ID for a saved key.
	return p.svc.repo.WalkImportFiles(project, func(rel string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		raw, err := p.svc.repo.ReadFile(rel)
		if err != nil {
			return err
		}
		_, value, err := markdown.ParseAny(raw)
		if err != nil {
			return err
		}
		e := value.(importEntity)
		uid := e.UID()
		canonical, err := fsrepo.EntityRelPath(uid)
		if err != nil {
			return err
		}
		if canonical != rel {
			return domain.NewValidationError("id", "id_path_mismatch", "entity does not match its path")
		}
		n := &importNode{uid: uid, entity: e, original: raw}
		src, id, _, _, _ := importMetadata(e)
		if id != nil {
			n.source, n.externalID = *src, *id
			key := externalKey{*src, *id}
			if p.external[key] != nil {
				return domain.NewConflictError(uid.String(), "", "ambiguous external key in project")
			}
			p.external[key] = n
		}
		p.all[uid] = n
		p.revisions[rel] = markdown.ComputeRevision(raw)
		p.lockUIDs = append(p.lockUIDs, uid.String())
		return nil
	})
}

func (p *importPlan) register(n *importNode, ref string) error {
	ref = strings.TrimSpace(ref)
	n.ref = ref
	names := []string{ref}
	if n.externalID != "" {
		names = append(names, n.source+":"+n.externalID)
	}
	for _, name := range names {
		if name == "" {
			continue
		}
		if uid, ok := p.refs[name]; ok && uid != n.uid {
			return domain.NewValidationError("ref", "duplicate_ref", fmt.Sprintf("ambiguous batch ref %q", name))
		}
		if uid, err := domain.ParseEntityUID(name); err == nil && uid != n.uid {
			return domain.NewValidationError("ref", "ambiguous_ref", "a ref cannot redirect a canonical UID")
		}
		p.refs[name] = n.uid
		p.result.IDMap[name] = n.uid.LocalID
	}
	return nil
}

// Different sources can reuse a number. Keep the qualified keys and never
// resolve a shared bare external ID by input order.
func (p *importPlan) registerExternalIDs() {
	short := make(map[string]domain.EntityUID)
	for _, n := range p.items {
		id := n.externalID
		if id == "" {
			continue
		}
		if _, explicit := p.refs[id]; explicit {
			continue
		}
		if uid, ok := short[id]; ok && uid != n.uid {
			short[id] = domain.EntityUID{}
		} else {
			short[id] = n.uid
		}
	}
	for id, uid := range short {
		p.refs[id] = uid
		if !uid.IsZero() {
			p.result.IDMap[id] = uid.LocalID
		}
	}
	for _, n := range p.items {
		if n.ref == "" && n.externalID != "" {
			n.ref = n.externalID
			if p.refs[n.ref] != n.uid {
				n.ref = n.source + ":" + n.externalID
			}
		}
	}
}

func (p *importPlan) add(e importEntity, ref string, aliases []string, created, updated *time.Time, seq *int) (*importNode, error) {
	uid := e.UID()
	source, id, sp, _, _ := importMetadata(e)
	source, id, err := domain.NormalizeExternalRef(source, id)
	if err != nil {
		return nil, err
	}
	sp, err = markdown.NormalizeSourcePath(sp)
	if err != nil {
		return nil, err
	}
	var n *importNode
	if id != nil {
		n = p.external[externalKey{*source, *id}]
	}
	if n != nil {
		if n.uid.Type != uid.Type {
			return nil, domain.NewConflictError(n.uid.String(), "", "external key belongs to another entity type")
		}
		if n.incoming != nil {
			return nil, domain.NewValidationError("external_id", "duplicate_in_batch", "duplicate external key in batch")
		}
		uid = n.uid
	} else {
		if seq != nil {
			*seq++
			switch uid.Type {
			case domain.EntityTypeADR:
				uid.LocalID = fsrepo.FormatADRID(*seq)
			case domain.EntityTypeTicket:
				uid.LocalID = fsrepo.FormatTicketID(p.project.Prefix, *seq)
			case domain.EntityTypeEpic:
				uid.LocalID = fsrepo.FormatEpicID(*seq)
			}
		}
		rel, err := fsrepo.EntityRelPath(uid)
		if err != nil {
			return nil, err
		}
		if p.all[uid] != nil {
			return nil, domain.NewConflictError(uid.String(), p.revisions[rel], "entity already exists")
		}
		if p.retired[uid.String()] {
			return nil, domain.NewConflictError(uid.String(), "", "document UID is reserved by a retirement")
		}
		p.revisions[rel] = ""
		p.lockUIDs = append(p.lockUIDs, uid.String())
		n = &importNode{uid: uid, entity: e, changed: true}
		if id != nil {
			n.source, n.externalID = *source, *id
			p.external[externalKey{*source, *id}] = n
		}
		p.all[uid] = n
	}
	c, u, err := resolveCreateTimestamps(p.req.Caller.Role, p.now, created, updated)
	if err != nil {
		return nil, err
	}
	if n.original != nil {
		_, _, _, oldCreated, oldUpdated := importMetadata(n.entity)
		if created == nil {
			c = oldCreated
		}
		if updated == nil {
			u = oldUpdated
		}
	}
	switch v := e.(type) {
	case *domain.ADR:
		v.ID, v.ExternalSource, v.ExternalID, v.SourcePath, v.CreatedAt, v.UpdatedAt = uid.LocalID, source, id, sp, c, u
	case *domain.Epic:
		v.ID, v.ExternalSource, v.ExternalID, v.SourcePath, v.CreatedAt, v.UpdatedAt = uid.LocalID, source, id, sp, c, u
	case *domain.Ticket:
		v.ID, v.ExternalSource, v.ExternalID, v.SourcePath, v.CreatedAt, v.UpdatedAt = uid.LocalID, source, id, sp, c, u
	case *domain.Doc:
		v.ExternalSource, v.ExternalID, v.SourcePath, v.CreatedAt, v.UpdatedAt = source, id, sp, c, u
	}
	n.incoming, n.aliases = e, aliases
	return n, p.register(n, ref)
}

// Preserve the earlier numbering convention for ADR supersession chains.
func adrOrder(items []ImportADRItem) ([]int, error) {
	refs := make(map[string]int)
	for i, a := range items {
		if a.ExternalID != nil {
			id := strings.TrimSpace(*a.ExternalID)
			refs[id] = i
			if a.ExternalSource != nil {
				refs[strings.TrimSpace(*a.ExternalSource)+":"+id] = i
			}
		}
	}
	for i, a := range items {
		if ref := strings.TrimSpace(a.Ref); ref != "" {
			refs[ref] = i
		}
	}
	state := make([]int, len(items))
	var order []int
	var visit func(int) error
	visit = func(i int) error {
		if state[i] == 1 {
			return domain.NewValidationError("supersedes", "supersede_cycle", "cycle in ADR supersession")
		}
		if state[i] == 2 {
			return nil
		}
		state[i] = 1
		if ref := strings.TrimSpace(items[i].Supersedes); ref != "" {
			if j, ok := refs[ref]; ok {
				if err := visit(j); err != nil {
					return err
				}
			}
		}
		state[i] = 2
		order = append(order, i)
		return nil
	}
	for i := range items {
		if err := visit(i); err != nil {
			return nil, err
		}
	}
	return order, nil
}

func (p *importPlan) allocate() error {
	req, project := p.req, p.project.ID
	order, err := adrOrder(req.ADRs)
	if err != nil {
		return err
	}
	p.items = make([]*importNode, len(req.ADRs))
	seq := p.svc.repo.CurrentADRSeq(project)
	for _, i := range order {
		a := req.ADRs[i]
		e := &domain.ADR{
			Project: project, Title: strings.TrimSpace(a.Title), Status: a.Status, Body: a.Body,
			ExternalSource: a.ExternalSource, ExternalID: a.ExternalID, SourcePath: a.SourcePath,
		}
		if e.Status == "" {
			e.Status = domain.ADRStatusProposed
		}
		n, err := p.add(e, a.Ref, a.Aliases, a.CreatedAt, a.UpdatedAt, &seq)
		if err != nil {
			return err
		}
		n.defaulted = a.Status == ""
		p.items[i] = n
	}
	for _, d := range req.Docs {
		e := &domain.Doc{
			Project: project, ID: strings.TrimSpace(d.DocID), Title: strings.TrimSpace(d.Title),
			Status: d.Status, Tags: dedupStrings(d.Tags), Body: d.Body,
			ExternalSource: d.ExternalSource, ExternalID: d.ExternalID, SourcePath: d.SourcePath,
		}
		if _, err := fsrepo.EntityRelPath(e.UID()); err != nil {
			return err
		}
		if e.Status == "" {
			e.Status = domain.DocStatusActive
		}
		n, err := p.add(e, d.Ref, d.Aliases, d.CreatedAt, d.UpdatedAt, nil)
		if err != nil {
			return err
		}
		p.items = append(p.items, n)
	}
	seq = p.svc.repo.CurrentEpicSeq(project)
	for _, a := range req.Epics {
		e := &domain.Epic{
			Project: project, Title: strings.TrimSpace(a.Title), Status: a.Status, Body: a.Body,
			ExternalSource: a.ExternalSource, ExternalID: a.ExternalID, SourcePath: a.SourcePath,
		}
		if e.Status == "" {
			e.Status = domain.EpicStatusPlanned
		}
		n, err := p.add(e, a.Ref, a.Aliases, a.CreatedAt, a.UpdatedAt, &seq)
		if err != nil {
			return err
		}
		p.items = append(p.items, n)
	}
	seq = p.svc.repo.CurrentTicketSeq(project)
	for _, a := range req.Tickets {
		e := &domain.Ticket{
			Project: project, Title: strings.TrimSpace(a.Title), Status: a.Status, Body: a.Body,
			Priority: a.Priority, Labels: dedupStrings(a.Labels), RequiresEvidence: a.RequiresEvidence,
			ExternalSource: a.ExternalSource, ExternalID: a.ExternalID, SourcePath: a.SourcePath,
		}
		if e.Status == "" {
			e.Status = domain.TicketStatusBacklog
		}
		if e.Priority == "" {
			e.Priority = domain.TicketPriorityMedium
		}
		if a.Assignee != nil {
			if v := strings.TrimSpace(*a.Assignee); v != "" {
				e.Assignee = &v
			}
		}
		n, err := p.add(e, a.Ref, a.Aliases, a.CreatedAt, a.UpdatedAt, &seq)
		if err != nil {
			return err
		}
		e.Worklog, err = buildInitialWorklog(req.Caller, e.CreatedAt, a.Worklog)
		if err != nil {
			return err
		}
		if n.original != nil {
			stored := n.entity.(*domain.Ticket).Worklog
			for j, entry := range a.Worklog {
				if j >= len(stored) {
					break
				}
				if entry.RunID == "" {
					e.Worklog[j].RunID = stored[j].RunID
				}
				if entry.Actor == "" {
					e.Worklog[j].Actor = stored[j].Actor
				}
				if entry.Timestamp == nil {
					e.Worklog[j].Timestamp = stored[j].Timestamp
				}
			}
		}
		p.items = append(p.items, n)
	}
	return nil
}

func (p *importPlan) resolve(raw string, typ domain.EntityType, field string) (string, error) {
	ref := strings.TrimSpace(raw)
	if ref == "" {
		return "", domain.NewValidationError(field, "empty_ref", "empty batch reference")
	}
	uid, ok := p.refs[ref]
	if ok && uid.IsZero() {
		return "", domain.NewValidationError(field, "ambiguous_ref", "use a unique batch ref or a source-qualified external ID")
	}
	if !ok {
		var err error
		if strings.Contains(ref, ":") {
			uid, err = domain.ParseEntityUID(ref)
		} else {
			uid, err = domain.NewEntityUID(p.project.ID, typ, ref)
		}
		if err != nil {
			return "", err
		}
	}
	if uid.Type != typ {
		return "", domain.NewValidationError(field, "invalid_target_type", "unexpected reference type")
	}
	if uid.Project == p.project.ID {
		if p.all[uid] == nil {
			return "", domain.NewNotFoundError(uid.String(), "batch target not found")
		}
		return uid.LocalID, nil
	}
	if typ == domain.EntityTypeEpic || field == "supersedes" {
		return "", domain.NewValidationError(field, "wrong_project", "target must belong to this project")
	}
	for _, target := range []domain.EntityUID{{Project: uid.Project, Type: domain.EntityTypeProject, LocalID: uid.Project}, uid} {
		rel, err := fsrepo.EntityRelPath(target)
		if err != nil {
			return "", err
		}
		if _, ok := p.revisions[rel]; ok {
			continue
		}
		raw, err := p.svc.repo.ReadFile(rel)
		if err != nil {
			return "", err
		}
		_, v, err := markdown.ParseAny(raw)
		if err != nil {
			return "", err
		}
		if v.(importEntity).UID() != target {
			return "", domain.NewValidationError(field, "id_path_mismatch", "target does not match its path")
		}
		p.revisions[rel] = markdown.ComputeRevision(raw)
		p.lockUIDs = append(p.lockUIDs, target.String())
	}
	return uid.String(), nil
}

func (p *importPlan) resolveList(typ domain.EntityType, field string, lists ...[]string) ([]string, error) {
	out := []string{}
	seen := map[string]bool{}
	for _, list := range lists {
		for _, raw := range list {
			id, err := p.resolve(raw, typ, field)
			if err != nil {
				return nil, err
			}
			if seen[id] {
				if typ == domain.EntityTypeEpic {
					return nil, domain.NewValidationError(field, "duplicate_dependency", "duplicate epic dependency")
				}
				continue
			}
			seen[id] = true
			out = append(out, id)
		}
	}
	return out, nil
}

func (p *importPlan) resolveItems() error {
	var err error
	for i, a := range p.req.ADRs {
		n := p.items[i]
		e := n.incoming.(*domain.ADR)
		if strings.TrimSpace(a.Supersedes) == "" {
			continue
		}
		id, err := p.resolve(a.Supersedes, domain.EntityTypeADR, "supersedes")
		if err != nil {
			return err
		}
		if e.Status != domain.ADRStatusAccepted && e.Status != domain.ADRStatusSuperseded {
			return domain.NewValidationError("supersedes", "supersedes_requires_accepted", "supersession requires a confirmed decision")
		}
		e.Supersedes = &id
		target := p.all[domain.EntityUID{Project: e.Project, Type: domain.EntityTypeADR, LocalID: id}]
		old := target.entity.(*domain.ADR)
		if n.original != nil {
			saved := n.entity.(*domain.ADR)
			if saved.Supersedes == nil || *saved.Supersedes != id || target.original == nil {
				// This is a content mismatch, not authority to change the target.
				continue
			}
		}
		if target.incoming != nil {
			prev := target.incoming.(*domain.ADR)
			if prev.SupersededBy != nil && *prev.SupersededBy != e.ID {
				return domain.NewPreconditionFailedError("already_superseded", nil, "decision has multiple successors")
			}
			if prev.Status != domain.ADRStatusAccepted && prev.Status != domain.ADRStatusSuperseded {
				return domain.NewValidationError("supersedes", "invalid_target_status", "superseded decision must be confirmed")
			}
			prev.Status, prev.SupersededBy = domain.ADRStatusSuperseded, &e.ID
		}
		if n.original != nil {
			continue
		}
		if target.original != nil {
			if p.req.Maintenance {
				return domain.NewPreconditionFailedError("maintenance_status_change", nil, "maintenance cannot change an existing decision status")
			}
			if err := checkRevision(target.uid.String(), a.ExpectedSupersedesRevision, old.Revision); err != nil {
				return err
			}
			if err := domain.ValidateADRTransition(p.req.Caller.Role, old.Status, domain.ADRStatusSuperseded, target.uid.String()); err != nil {
				return err
			}
			if !slices.Contains(p.items, target) {
				p.items = append(p.items, target)
			}
			target.changed = true
		}
		old.Status, old.SupersededBy = domain.ADRStatusSuperseded, &e.ID
	}
	for _, n := range p.items[:len(p.req.ADRs)] {
		a := n.incoming.(*domain.ADR)
		if a.Status == domain.ADRStatusSuperseded && a.SupersededBy == nil {
			return domain.NewPreconditionFailedError("successor_required", nil, "superseded ADR requires a successor")
		}
	}
	offset := len(p.req.ADRs)
	for i, d := range p.req.Docs {
		e := p.items[offset+i].incoming.(*domain.Doc)
		e.RelatedADRs, err = p.resolveList(domain.EntityTypeADR, "related_adrs", d.RelatedADRs, d.RelatedADRRefs)
		if err != nil {
			return err
		}
	}
	offset += len(p.req.Docs)
	for i, a := range p.req.Epics {
		e := p.items[offset+i].incoming.(*domain.Epic)
		e.DependsOn, err = p.resolveList(domain.EntityTypeEpic, "depends_on", a.DependsOn)
		if err != nil {
			return err
		}
		e.RelatedDocs, err = p.resolveList(domain.EntityTypeDoc, "related_doc_refs", a.RelatedDocRefs)
		if err != nil {
			return err
		}
		e.RelatedADRs, err = p.resolveList(domain.EntityTypeADR, "related_adr_refs", a.RelatedADRRefs)
		if err != nil {
			return err
		}
	}
	offset += len(p.req.Epics)
	for i, a := range p.req.Tickets {
		e := p.items[offset+i].incoming.(*domain.Ticket)
		e.DependsOn, err = p.resolveList(domain.EntityTypeTicket, "depends_on", a.DependsOn)
		if err != nil {
			return err
		}
		e.RelatedADRs, err = p.resolveList(domain.EntityTypeADR, "related_adrs", a.RelatedADRs, a.RelatedADRRefs)
		if err != nil {
			return err
		}
		ref := a.EpicRef
		if a.EpicID != nil {
			if ref != "" {
				return domain.NewValidationError("epic_id", "multiple_targets", "provide only one epic reference")
			}
			ref = *a.EpicID
		}
		if ref != "" || a.EpicID != nil {
			id, err := p.resolve(ref, domain.EntityTypeEpic, "epic_ref")
			if err != nil {
				return err
			}
			e.EpicID = &id
		}
	}
	return nil
}

func (p *importPlan) existing(raw, revision string) (*importNode, error) {
	uid, err := domain.ParseEntityUID(raw)
	if err != nil {
		return nil, err
	}
	if uid.Project != p.project.ID {
		return nil, domain.NewValidationError("uid", "wrong_project", "expected a UID from this project")
	}
	n := p.all[uid]
	if n == nil || n.original == nil {
		return nil, domain.NewNotFoundError(raw, "existing import target not found")
	}
	if err := checkRevision(raw, revision, markdown.ComputeRevision(n.original)); err != nil {
		return nil, err
	}
	if !slices.Contains(p.items, n) {
		p.items = append(p.items, n)
	}
	return n, nil
}

func (p *importPlan) assign() error {
	existing := make(map[string]domain.EpicStatus)
	for _, n := range p.all {
		if e, ok := n.entity.(*domain.Epic); ok && n.original != nil {
			existing[e.ID] = e.Status
		}
	}
	assigned := make(map[string]bool)
	for _, a := range p.req.Assignments {
		n, err := p.existing(a.TicketUID, a.ExpectedRevision)
		if err != nil {
			return err
		}
		t, ok := n.entity.(*domain.Ticket)
		if !ok {
			return domain.NewValidationError("ticket_uid", "invalid_target", "expected a ticket UID")
		}
		if assigned[a.TicketUID] {
			return domain.NewValidationError("ticket_uid", "duplicate_ticket", "duplicate assignment")
		}
		assigned[a.TicketUID] = true
		var to *string
		if a.EpicID != nil {
			id, err := p.resolve(*a.EpicID, domain.EntityTypeEpic, "epic_id")
			if err != nil {
				return err
			}
			to = &id
		}
		if !sameEpic(t.EpicID, to) {
			var existingTarget *string
			if to != nil {
				if _, ok := existing[*to]; ok {
					existingTarget = to
				}
			}
			if err := domain.ValidateTicketEpicChange(p.req.Caller.Role, p.project.ID, t.EpicID, existingTarget, existing); err != nil {
				return err
			}
			t.EpicID = to
			n.changed = true
		}
	}
	// A newly imported closed epic gets its entire historical membership
	// at once. A closed epic already on disk still requires a reopen.
	for _, n := range p.items {
		t, ok := n.entity.(*domain.Ticket)
		if !ok || t.EpicID == nil || n.original != nil {
			continue
		}
		if _, ok := existing[*t.EpicID]; !ok {
			continue
		}
		if err := domain.ValidateTicketEpicChange(p.req.Caller.Role, p.project.ID, nil, t.EpicID, existing); err != nil {
			return err
		}
	}
	return nil
}

func (p *importPlan) validateHistory() error {
	graph := make(map[string][]string)
	statuses := make(map[string]domain.EpicStatus)
	members := make(map[string]map[string]domain.TicketStatus)
	for uid, n := range p.all {
		var deps []string
		switch e := n.entity.(type) {
		case *domain.Epic:
			statuses[e.ID] = e.Status
			deps = e.DependsOn
		case *domain.Ticket:
			if e.EpicID != nil {
				if members[*e.EpicID] == nil {
					members[*e.EpicID] = make(map[string]domain.TicketStatus)
				}
				members[*e.EpicID][e.ID] = e.Status
			}
			deps = e.DependsOn
		case *domain.ADR:
			if e.Supersedes != nil {
				deps = []string{*e.Supersedes}
			}
		}
		for _, id := range deps {
			if !strings.Contains(id, ":") {
				id = uid.Project + ":" + string(uid.Type) + ":" + id
			}
			graph[uid.String()] = append(graph[uid.String()], id)
		}
	}
	if err := domain.ValidateDependenciesDAG(graph); err != nil {
		return err
	}
	for _, n := range p.items {
		if e, ok := n.entity.(*domain.Epic); ok && n.original == nil {
			goal, criteria := markdown.EpicDescription(e.Body)
			if err := domain.ValidateImportedEpic(*e, goal, criteria, statuses, members[e.ID]); err != nil {
				return err
			}
		}
	}
	return nil
}
