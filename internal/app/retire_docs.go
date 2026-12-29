package app

import (
	"context"
	"encoding/json"
	"path"
	"slices"
	"strings"

	"scrolls/internal/domain"
	"scrolls/internal/markdown"
	"scrolls/internal/storage/artifacts"
	"scrolls/internal/storage/fsrepo"
	"scrolls/internal/storage/sqlite"
)

type RetireContentReview struct {
	Decision           string `json:"decision" jsonschema:"Use preserve_snapshot to clear only unique_content for this document and revision"`
	ExpectedBodySHA256 string `json:"expected_body_sha256" jsonschema:"Copy body_sha256 from the plan. SHA-256 of UTF-8 get_entity.body_md after the closing YAML delimiter with CRLF and CR converted to LF and all leading and trailing LF removed."`
	Reason             string `json:"reason" jsonschema:"Explain why preserving the reviewed text in the snapshot is sufficient"`
}

type RetireDoc struct {
	DocUID                string               `json:"doc_uid"`
	ExpectedRevision      string               `json:"expected_revision,omitempty"`
	TargetUID             string               `json:"target_uid,omitempty"`
	ViewURI               string               `json:"view_uri,omitempty"`
	NewOwnerUID           string               `json:"new_owner_uid,omitempty" jsonschema:"New owner of all attachments on this document"`
	ExpectedOwnerRevision string               `json:"expected_owner_revision,omitempty"`
	ContentReview         *RetireContentReview `json:"content_review,omitempty" jsonschema:"Requires expected_revision. Review the full body with get_entity first."`
}

type RetireDocsRequest struct {
	domain.ProjectMaintenanceOptions
	Caller                  Caller      `json:"-"`
	ProjectID               string      `json:"project"`
	DryRun                  bool        `json:"dry_run,omitempty"`
	Docs                    []RetireDoc `json:"docs,omitempty"`
	NameMask                string      `json:"name_mask,omitempty"`
	Tag                     string      `json:"tag,omitempty"`
	Prefix                  string      `json:"prefix,omitempty" jsonschema:"Prefix of external_id or document ID"`
	ExpectedAliasesRevision *string     `json:"expected_aliases_revision,omitempty"`
	ExpectedPlanChecksum    string      `json:"expected_plan_checksum,omitempty"`
}

type RetireAttachment struct {
	ArtifactID       string `json:"artifact_id"`
	RelSource        string `json:"rel_source"`
	Caption          string `json:"caption"`
	SHA256           string `json:"sha256"`
	SizeBytes        int64  `json:"size_bytes"`
	PreviousOwnerUID string `json:"previous_owner_uid"`
	NewOwnerUID      string `json:"new_owner_uid"`
}

type RetireContentSummary struct {
	TextLines   []int    `json:"text_lines,omitempty"`
	LinkTargets []string `json:"link_targets,omitempty"`
	RelatedADRs []string `json:"related_adrs,omitempty"`
}

type RetireDocPlan struct {
	RetireDoc
	State                string                `json:"state" jsonschema:"planned or applied for selected pages, blocked for skipped pages"`
	ExternalSource       *string               `json:"external_source,omitempty"`
	ExternalID           *string               `json:"external_id,omitempty"`
	SourcePath           *string               `json:"source_path,omitempty"`
	ImportedRevision     string                `json:"imported_revision,omitempty"`
	BodySHA256           string                `json:"body_sha256"`
	HiddenContent        RetireContentSummary  `json:"hidden_content"`
	UniqueContentReasons []string              `json:"unique_content_reasons,omitempty"`
	ReviewHint           string                `json:"review_hint,omitempty"`
	OldURI               string                `json:"old_uri"`
	Addresses            []string              `json:"addresses"`
	Incoming             []sqlite.IncomingLink `json:"incoming_links"`
	Artifacts            []RetireAttachment    `json:"artifacts"`
	TargetRevision       string                `json:"target_revision,omitempty"`
	ViewMembersChecksum  string                `json:"view_members_checksum,omitempty" jsonschema:"Checksum of the view members and their versions before this operation transfers any attachments"`
	TargetOwnerUID       string                `json:"target_owner_uid,omitempty"`
	TargetOwnerRevision  string                `json:"target_owner_revision,omitempty"`
	Blockers             []string              `json:"blockers"`
}

type OperationResult struct {
	OperationID  string              `json:"operation_id"`
	State        string              `json:"state"`
	ResumeFrom   string              `json:"resume_from"`
	PlanChecksum string              `json:"plan_checksum"`
	Bindings     []artifacts.Binding `json:"bindings"`
}

type RetireDocsResult struct {
	OperationResult
	AliasesRevision     string          `json:"aliases_revision"`
	NextAliasesRevision string          `json:"next_aliases_revision"`
	Docs                []RetireDocPlan `json:"docs"`
	Partial             bool            `json:"partial"`
}

func (p *RetireDocPlan) block(reason string) {
	if reason != "" && !slices.Contains(p.Blockers, reason) {
		p.Blockers = append(p.Blockers, reason)
	}
}

func (p *RetireDocPlan) target() string {
	if p.ViewURI != "" {
		return p.ViewURI
	}
	return p.TargetUID
}

func (s *AppService) retirementSnapshot(ctx context.Context) (*sqlite.DB, error) {
	if err := s.indexer.CheckDocIndex(); err != nil {
		return nil, err
	}
	db, err := sqlite.Open(ctx, ":memory:")
	if err != nil {
		return nil, err
	}
	idx, err := sqlite.NewIndexer(db, s.repo.DataDir())
	if err == nil {
		_, err = idx.FullReindex(ctx)
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func (s *AppService) RetireDocs(ctx context.Context, req RetireDocsRequest) (*RetireDocsResult, error) {
	if err := domain.CheckRolePermission(req.Caller.Role, domain.ActionRetireDocs); err != nil {
		return nil, err
	}
	unlock := s.locks.LockAll()
	defer unlock()
	project, err := s.projectForWrite(req.Caller, req.ProjectID, domain.ActionRetireDocs, req.ProjectMaintenanceOptions)
	if err != nil {
		return nil, err
	}
	filter := req.NameMask != "" || req.Tag != "" || req.Prefix != ""
	if filter && (!req.DryRun || len(req.Docs) > 0) || !filter && len(req.Docs) == 0 {
		return nil, domain.NewValidationError("docs", "explicit_selection", "use filters only for discovery and supply explicit document UIDs to apply")
	}
	if !req.DryRun && (req.ExpectedAliasesRevision == nil || req.ExpectedPlanChecksum == "") {
		return nil, domain.NewValidationError("expected_plan_checksum", "plan_required", "supply the dry_run checksum and registry revision")
	}
	reg, raw, err := s.repo.ReadAliases(project.ID)
	if err != nil {
		if !req.DryRun {
			return nil, domain.NewConflictError(project.ID, "", "alias registry is no longer readable")
		}
		return nil, err
	}
	if req.ExpectedAliasesRevision != nil && *req.ExpectedAliasesRevision != reg.Revision {
		return nil, domain.NewConflictError(project.ID, reg.Revision, "alias registry changed")
	}
	db, err := s.retirementSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	inputs, err := db.RetirementInputs(ctx, project.ID)
	if err != nil {
		return nil, err
	}
	if filter {
		if _, err := path.Match(req.NameMask, ""); err != nil {
			return nil, domain.NewValidationError("name_mask", "invalid_mask", err.Error())
		}
		for key := range inputs.Revisions {
			if !strings.HasPrefix(key, project.ID+":doc:") {
				continue
			}
			uid, _ := domain.ParseEntityUID(key)
			doc, _, err := s.repo.ReadDoc(project.ID, uid.LocalID)
			if err != nil {
				return nil, err
			}
			if req.Tag != "" && !slices.Contains(doc.Tags, req.Tag) {
				continue
			}
			if req.Prefix != "" && !strings.HasPrefix(doc.ID, req.Prefix) && (doc.ExternalID == nil || !strings.HasPrefix(*doc.ExternalID, req.Prefix)) {
				continue
			}
			if req.NameMask != "" {
				matched := false
				for _, name := range []string{doc.ID, doc.ID + ".md", path.Base(doc.ID), path.Base(doc.ID) + ".md", doc.Title} {
					if ok, _ := path.Match(req.NameMask, name); ok {
						matched = true
						break
					}
				}
				if !matched {
					continue
				}
			}
			req.Docs = append(req.Docs, RetireDoc{DocUID: key})
		}
	}
	items := slices.Clone(req.Docs)
	slices.SortFunc(items, func(a, b RetireDoc) int { return strings.Compare(a.DocUID, b.DocUID) })
	out := &RetireDocsResult{AliasesRevision: reg.Revision, NextAliasesRevision: reg.Revision, Docs: []RetireDocPlan{}}
	selected := map[string]bool{}
	views := map[string]string{}
	for _, item := range items {
		uid, err := domain.ParseEntityUID(item.DocUID)
		if err != nil || uid.Type != domain.EntityTypeDoc || uid.Project != project.ID || selected[item.DocUID] {
			return nil, domain.NewValidationError("doc_uid", "invalid_selection", "expected unique document UIDs in this project")
		}
		selected[item.DocUID] = true
		rev := inputs.Revisions[item.DocUID]
		if rev == "" {
			return nil, domain.NewConflictError(item.DocUID, "", "document is missing or invalid")
		}
		if item.ExpectedRevision != "" || item.ContentReview != nil || !req.DryRun {
			if err = checkRevision(item.DocUID, item.ExpectedRevision, rev); err != nil {
				return nil, err
			}
		}
		item.ExpectedRevision = rev
		p, err := s.planDocument(uid, item, inputs, reg)
		if err != nil {
			return nil, err
		}
		if item.ViewURI != "" && p.TargetRevision != "" {
			sum, ok := views[item.ViewURI]
			if !ok {
				sum, err = viewMembersChecksum(ctx, db, inputs, item.ViewURI)
				if err != nil {
					return nil, err
				}
				views[item.ViewURI] = sum
			}
			if sum == "" {
				p.block("missing_target")
			}
			p.ViewMembersChecksum = sum
		}
		out.Docs = append(out.Docs, *p)
	}
	for i := range out.Docs {
		p := &out.Docs[i]
		if selected[p.target()] || selected[p.NewOwnerUID] {
			p.block("retiring_target")
		}
	}
	after, err := previewRedirects(ctx, db, req, reg, out.Docs)
	if err != nil {
		return nil, err
	}
	op := &fsrepo.Retirement{Project: project.ID, Action: domain.ActionRetireDocs, Docs: map[string]string{}, Guards: map[string]string{project.UID().String(): project.Revision}, AliasesBefore: raw, AliasesAfter: after}
	if after != nil {
		out.NextAliasesRevision = markdown.ComputeRevision(after)
	}
	for i := range out.Docs {
		p := &out.Docs[i]
		if len(p.Blockers) > 0 {
			p.State = "blocked"
			out.Partial = true
			if out.ResumeFrom == "" {
				out.ResumeFrom = p.DocUID
			}
			continue
		}
		p.State = "planned"
		op.Docs[p.DocUID] = p.ExpectedRevision
		if p.ContentReview != nil {
			if op.ReviewReasons == nil {
				op.ReviewReasons = make(map[string]string)
			}
			op.ReviewReasons[p.DocUID] = p.ContentReview.Reason
		}
		op.Guards[p.target()] = p.TargetRevision
		// Views share the revision of their containing registry.
		if strings.HasPrefix(p.ViewURI, "scrolls://projects/"+project.ID+"/views/") {
			op.Guards[p.target()] = out.NextAliasesRevision
		}
		if len(p.Artifacts) > 0 {
			op.Guards[p.NewOwnerUID] = p.ExpectedOwnerRevision
		}
		for _, a := range p.Artifacts {
			op.Bindings = append(op.Bindings, artifacts.Binding{ArtifactID: a.ArtifactID, PreviousOwner: p.DocUID, NewOwner: p.NewOwnerUID, SHA256: a.SHA256})
		}
	}
	op.GraphChecksum, err = graphChecksum(op.Docs, inputs)
	if err != nil {
		return nil, err
	}
	op.Manifests, err = s.vault.PrepareRebind(project.ID, op.Bindings, s.repo.ReadFile)
	if err != nil {
		return nil, err
	}
	if err = s.identifyOperation(op, out.Docs, req.ProjectMaintenanceOptions); err != nil {
		return nil, err
	}
	out.OperationID, out.PlanChecksum, out.Bindings = op.ID, op.PlanChecksum, op.Bindings
	if !req.DryRun && req.ExpectedPlanChecksum != op.PlanChecksum {
		return nil, domain.NewError(domain.ErrCodeConflict, "retirement plan changed. Run dry_run again", map[string]any{"reason": "stale_plan"})
	}
	out.State = "planned"
	if len(op.Docs) == 0 {
		out.State = "blocked"
		return out, nil
	}
	if req.DryRun {
		if out.ResumeFrom == "" {
			out.ResumeFrom = "apply"
		}
		return out, nil
	}
	if err = s.commitRetirement(ctx, req.Caller, op, false, req.ProjectMaintenanceOptions); err != nil {
		return nil, err
	}
	out.State = op.State
	for i := range out.Docs {
		if len(out.Docs[i].Blockers) == 0 {
			out.Docs[i].State = op.State
		}
	}
	if out.ResumeFrom == "" {
		out.ResumeFrom = "complete"
	}
	return out, nil
}

// Keep line numbers aligned with get_entity even for multiline links.
func (p *RetireDocPlan) summarizeContent(doc *domain.Doc, links []sqlite.LinkOccurrence) {
	body := doc.Body
	var external, invalid bool
	for _, l := range links {
		target := l.CanonicalURI
		if target == "" {
			target = l.Raw
		} else if l.Fragment != "" {
			target += "#" + l.Fragment
		}
		p.HiddenContent.LinkTargets = append(p.HiddenContent.LinkTargets, target)
		external = external || l.ResolvedBy == "external"
		invalid = invalid || l.Broken
		body = strings.Replace(body, l.Raw, strings.Repeat("\n", strings.Count(l.Raw, "\n")), 1)
	}
	lineNumber := 0
	for line := range strings.SplitSeq(body, "\n") {
		lineNumber++
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "#") && strings.TrimSpace(strings.TrimLeft(line, "#")) == doc.Title {
			continue
		}
		if strings.Trim(line, " \t-*+") != "" {
			p.HiddenContent.TextLines = append(p.HiddenContent.TextLines, lineNumber)
		}
	}
	if len(p.HiddenContent.TextLines) > 0 {
		p.UniqueContentReasons = append(p.UniqueContentReasons, "text")
	}
	if external {
		p.UniqueContentReasons = append(p.UniqueContentReasons, "external_link")
	}
	if invalid {
		p.UniqueContentReasons = append(p.UniqueContentReasons, "invalid_link")
	}
	if len(doc.RelatedADRs) > 0 {
		p.HiddenContent.RelatedADRs = doc.RelatedADRs
		p.UniqueContentReasons = append(p.UniqueContentReasons, "related_adrs")
	}
}

func (p *RetireDocPlan) checkContentReview() error {
	r := p.ContentReview
	if r == nil {
		if len(p.UniqueContentReasons) > 0 {
			p.block("unique_content")
			p.ReviewHint = "Read get_entity.body_md. To preserve this version in a snapshot, repeat dry_run with expected_revision and content_review (decision preserve_snapshot, expected_body_sha256 from body_sha256, and reason)."
		}
		return nil
	}
	if r.Decision != "preserve_snapshot" || strings.TrimSpace(r.Reason) == "" || r.ExpectedBodySHA256 == "" {
		return domain.NewValidationError("content_review", "invalid_review", "supply preserve_snapshot, expected_body_sha256 and a non-empty reason")
	}
	if r.ExpectedBodySHA256 != p.BodySHA256 {
		return domain.NewConflictError(p.DocUID, p.ExpectedRevision, "reviewed body hash does not match this document")
	}
	return nil
}

func (s *AppService) planDocument(uid domain.EntityUID, item RetireDoc, inputs *sqlite.RetirementInputs, reg *fsrepo.AliasRegistry) (*RetireDocPlan, error) {
	doc, _, err := s.repo.ReadDoc(uid.Project, uid.LocalID)
	if err != nil {
		return nil, err
	}
	if doc.Revision != item.ExpectedRevision || doc.UID() != uid {
		return nil, domain.NewConflictError(item.DocUID, doc.Revision, "document changed during planning")
	}
	p := &RetireDocPlan{
		RetireDoc: item, OldURI: "scrolls://projects/" + uid.Project + "/" + doc.ID,
		ExternalSource: doc.ExternalSource, ExternalID: doc.ExternalID, SourcePath: doc.SourcePath,
		ImportedRevision: inputs.Imported[item.DocUID], BodySHA256: markdown.ComputeRevision([]byte(doc.Body)),
		Incoming: inputs.Incoming[item.DocUID], Blockers: []string{}, Artifacts: []RetireAttachment{},
	}
	p.summarizeContent(doc, inputs.Outgoing[item.DocUID])
	if err := p.checkContentReview(); err != nil {
		return nil, err
	}
	if p.Incoming == nil {
		p.Incoming = []sqlite.IncomingLink{}
	}
	p.Addresses = []string{p.OldURI, doc.ID, doc.ID + ".md"}
	if doc.SourcePath != nil {
		p.Addresses = append(p.Addresses, sourcePathEscaper.Replace(*doc.SourcePath))
	}
	for _, a := range reg.Aliases {
		if a.Target == item.DocUID {
			p.Addresses = append(p.Addresses, a.Raw)
		}
	}
	slices.Sort(p.Addresses)
	p.Addresses = slices.Compact(p.Addresses)
	switch {
	case p.ImportedRevision == "":
		p.block("unverified_import")
	case p.ImportedRevision != doc.Revision:
		p.block("changed_since_import")
	}
	if !slices.Contains(doc.Tags, "reference") && (doc.ExternalID == nil || !strings.HasPrefix(*doc.ExternalID, "navigation/")) {
		p.block("unknown_purpose")
	}
	p.block(inputs.Blocked[item.DocUID])
	target, err := aliasTarget(item.TargetUID, item.ViewURI)
	p.block(inputs.ArtifactIssues[target])
	if err != nil || inputs.Revisions[target] == "" {
		p.block("missing_target")
	} else if id, err := domain.ParseEntityUID(target); err == nil && id.Type == domain.EntityTypeProject {
		p.block("invalid_target")
	} else {
		p.TargetRevision = inputs.Revisions[target]
		// Moving a target artifact can leave its content hash unchanged.
		if id.Type == domain.EntityTypeArtifact {
			p.TargetOwnerUID = inputs.ArtifactOwners[target]
			p.TargetOwnerRevision = inputs.Revisions[p.TargetOwnerUID]
			if p.TargetOwnerRevision == "" {
				p.block("missing_owner")
			}
		}
	}
	entries, err := s.vault.ReadEntityManifest(uid)
	if err != nil {
		p.block("invalid_manifest")
		return p, nil
	}
	if len(entries) > 0 {
		owner, err := domain.ParseEntityUID(item.NewOwnerUID)
		rev := inputs.Revisions[item.NewOwnerUID]
		if err != nil || owner.Project != uid.Project || rev == "" || owner.Type == domain.EntityTypeArtifact {
			p.block("missing_owner")
		} else if item.ExpectedOwnerRevision != "" && item.ExpectedOwnerRevision != rev {
			return nil, domain.NewConflictError(item.NewOwnerUID, rev, "new owner changed")
		} else {
			p.ExpectedOwnerRevision = rev
		}
	}
	for _, a := range entries {
		p.Artifacts = append(p.Artifacts, RetireAttachment{
			ArtifactID: a.ArtifactID, RelSource: a.RelSource, Caption: a.Caption, SHA256: a.SHA256, SizeBytes: a.SizeBytes,
			PreviousOwnerUID: a.CanonicalEntityUID(), NewOwnerUID: item.NewOwnerUID,
		})
		if a.CanonicalEntityUID() != item.DocUID || a.ProjectID != uid.Project {
			p.block("invalid_owner")
		}
		if err := s.vault.VerifyStored(a); err != nil {
			p.block(batchReason(batchError(err)))
		} else if inputs.Revisions[a.UID().String()] != a.SHA256 {
			p.block("unverified_artifact")
		}
	}
	return p, nil
}

// A registry revision covers the filter, but not the current result of a
// query. Use the same pre-transfer index for dry_run and apply.
func viewMembersChecksum(ctx context.Context, db *sqlite.DB, in *sqlite.RetirementInputs, uri string) (string, error) {
	addr, err := markdown.ParseScrollsURI(uri)
	if err != nil {
		return "", err
	}
	view, err := db.GetView(ctx, addr.Project, addr.ViewID)
	if err != nil {
		if code, _ := domain.ErrorCodeOf(err); code == domain.ErrCodeNotFound {
			return "", nil
		}
		return "", err
	}
	type member struct {
		UID, Revision, OwnerUID, OwnerRevision string
	}
	members := make([]member, 0, len(view.UIDs))
	for _, uid := range view.UIDs {
		owner := in.ArtifactOwners[uid]
		// The revision of a file is its verified blob SHA-256.
		members = append(members, member{uid, in.Revisions[uid], owner, in.Revisions[owner]})
	}
	raw, err := json.Marshal(members)
	if err != nil {
		return "", err
	}
	return markdown.ComputeRevision(raw), nil
}

func graphChecksum(docs map[string]string, in *sqlite.RetirementInputs) (string, error) {
	incoming := map[string][]sqlite.IncomingLink{}
	for key := range docs {
		incoming[key] = in.Incoming[key]
	}
	raw, err := json.Marshal(incoming)
	if err != nil {
		return "", err
	}
	return markdown.ComputeRevision(raw), nil
}
