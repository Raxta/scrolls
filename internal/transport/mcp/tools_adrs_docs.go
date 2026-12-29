package mcp

import (
	"context"
	"strings"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"scrolls/internal/app"
	"scrolls/internal/domain"
)

type createADRInput struct {
	Actor          string  `json:"actor" jsonschema:"Identifier of the actor performing the operation"`
	RunID          string  `json:"run_id" jsonschema:"Execution run identifier for audit correlation"`
	Project        string  `json:"project" jsonschema:"Project slug identifier"`
	Title          string  `json:"title" jsonschema:"ADR title"`
	Status         string  `json:"status,omitempty" jsonschema:"Initial ADR status: proposed (default; agent: proposed only) or accepted, rejected (harness)"`
	Supersedes     string  `json:"supersedes,omitempty" jsonschema:"Optional existing accepted ADR ID to supersede atomically (harness only; defaults status to accepted)"`
	ExternalSource *string `json:"external_source,omitempty" jsonschema:"Optional external system/source key for idempotent deduplication (requires external_id)"`
	ExternalID     *string `json:"external_id,omitempty" jsonschema:"Optional external ADR identifier; returns existing ADR if (external_source, external_id) already exists"`
	Body           string  `json:"body,omitempty" jsonschema:"Markdown body of the ADR"`
	CreatedAt      string  `json:"created_at,omitempty" jsonschema:"Optional historical RFC3339 created_at timestamp (harness only)"`
	UpdatedAt      string  `json:"updated_at,omitempty" jsonschema:"Optional historical RFC3339 updated_at timestamp (harness only)"`
	DryRun         bool    `json:"dry_run,omitempty" jsonschema:"Validate and preview without allocating SEQ or writing to disk; returns {dry_run: true, persisted: false, result: ...}"`
}

type updateProposedADRInput struct {
	Actor            string  `json:"actor" jsonschema:"Identifier of the actor performing the operation"`
	RunID            string  `json:"run_id" jsonschema:"Execution run identifier for audit correlation"`
	Project          string  `json:"project" jsonschema:"Project slug identifier"`
	ADRID            string  `json:"adr_id" jsonschema:"ADR local ID (e.g. ADR-001)"`
	ExpectedRevision string  `json:"expected_revision" jsonschema:"Current SHA-256 revision of the ADR for optimistic locking"`
	Title            *string `json:"title,omitempty" jsonschema:"Updated ADR title"`
	Body             *string `json:"body,omitempty" jsonschema:"Updated Markdown body of the ADR"`
	DryRun           bool    `json:"dry_run,omitempty" jsonschema:"Validate and preview without writing to disk; returns {dry_run: true, persisted: false, result: ...}"`
}

type transitionADRInput struct {
	Actor            string `json:"actor" jsonschema:"Identifier of the actor performing the operation"`
	RunID            string `json:"run_id" jsonschema:"Execution run identifier for audit correlation"`
	Project          string `json:"project" jsonschema:"Project slug identifier"`
	ADRID            string `json:"adr_id" jsonschema:"ADR local ID (e.g. ADR-001)"`
	ExpectedRevision string `json:"expected_revision" jsonschema:"Current SHA-256 revision of the ADR for optimistic locking"`
	DryRun           bool   `json:"dry_run,omitempty" jsonschema:"Validate and preview without writing to disk; returns {dry_run: true, persisted: false, result: ...}"`
}

type supersedeADRInput struct {
	Actor            string  `json:"actor" jsonschema:"Identifier of the actor performing the operation"`
	RunID            string  `json:"run_id" jsonschema:"Execution run identifier for audit correlation"`
	Project          string  `json:"project" jsonschema:"Project slug identifier"`
	OldADRID         string  `json:"old_adr_id" jsonschema:"Accepted ADR local ID to supersede (e.g. ADR-001)"`
	ExpectedRevision string  `json:"expected_revision" jsonschema:"Current SHA-256 revision of the old ADR for optimistic locking"`
	Title            string  `json:"title" jsonschema:"Title of the new accepted ADR"`
	ExternalSource   *string `json:"external_source,omitempty" jsonschema:"Optional external system/source key for the new ADR"`
	ExternalID       *string `json:"external_id,omitempty" jsonschema:"Optional external identifier for the new ADR"`
	Body             string  `json:"body,omitempty" jsonschema:"Markdown body of the new accepted ADR"`
	CreatedAt        string  `json:"created_at,omitempty" jsonschema:"Optional historical RFC3339 created_at timestamp for the new ADR"`
	UpdatedAt        string  `json:"updated_at,omitempty" jsonschema:"Optional historical RFC3339 updated_at timestamp for the new ADR"`
	DryRun           bool    `json:"dry_run,omitempty" jsonschema:"Validate and preview without allocating SEQ or writing to disk; returns {dry_run: true, persisted: false, result: ...}"`
}

type linkADRSupersedeInput struct {
	Actor               string `json:"actor" jsonschema:"Identifier of the actor performing the operation"`
	RunID               string `json:"run_id" jsonschema:"Execution run identifier for audit correlation"`
	Project             string `json:"project" jsonschema:"Project slug identifier"`
	OldADRID            string `json:"old_adr_id" jsonschema:"Existing accepted ADR local ID to mark as superseded (e.g. ADR-001)"`
	ExpectedOldRevision string `json:"expected_old_revision" jsonschema:"Current SHA-256 revision of old_adr_id"`
	NewADRID            string `json:"new_adr_id" jsonschema:"Existing proposed or accepted ADR local ID that supersedes old_adr_id (e.g. ADR-002)"`
	ExpectedNewRevision string `json:"expected_new_revision" jsonschema:"Current SHA-256 revision of new_adr_id"`
	DryRun              bool   `json:"dry_run,omitempty" jsonschema:"Validate and preview without writing to disk; returns {dry_run: true, persisted: false, result: ...}"`
}

type createDocInput struct {
	Actor          string   `json:"actor" jsonschema:"Identifier of the actor performing the operation"`
	RunID          string   `json:"run_id" jsonschema:"Execution run identifier for audit correlation"`
	Project        string   `json:"project" jsonschema:"Project slug identifier"`
	DocID          string   `json:"doc_id" jsonschema:"Document local ID starting with docs/ (e.g. docs/architecture)"`
	Title          string   `json:"title" jsonschema:"Document title"`
	Status         string   `json:"status,omitempty" jsonschema:"Initial status: draft (default; agents only draft), active, or deprecated (harness)"`
	Tags           []string `json:"tags,omitempty" jsonschema:"Optional list of document tags"`
	RelatedADRs    []string `json:"related_adrs,omitempty" jsonschema:"Optional list of related ADR IDs or UIDs"`
	ExternalSource *string  `json:"external_source,omitempty" jsonschema:"Optional external system/source key for idempotent deduplication (requires external_id)"`
	ExternalID     *string  `json:"external_id,omitempty" jsonschema:"Optional external document identifier; returns existing doc if (external_source, external_id) already exists"`
	Body           string   `json:"body,omitempty" jsonschema:"Initial Markdown body of the document"`
	CreatedAt      string   `json:"created_at,omitempty" jsonschema:"Optional historical RFC3339 created_at timestamp (harness only)"`
	UpdatedAt      string   `json:"updated_at,omitempty" jsonschema:"Optional historical RFC3339 updated_at timestamp (harness only)"`
	DryRun         bool     `json:"dry_run,omitempty" jsonschema:"Validate and preview without writing to disk; returns {dry_run: true, persisted: false, result: ...}"`
}

type updateDocSectionInput struct {
	Actor            string `json:"actor" jsonschema:"Identifier of the actor performing the operation"`
	RunID            string `json:"run_id" jsonschema:"Execution run identifier for audit correlation"`
	Project          string `json:"project" jsonschema:"Project slug identifier"`
	DocID            string `json:"doc_id" jsonschema:"Document local ID starting with docs/"`
	Heading          string `json:"heading" jsonschema:"Exact H2 or H3 heading text to update (fence-aware)"`
	Content          string `json:"content" jsonschema:"Replacement Markdown content for the target section"`
	ExpectedRevision string `json:"expected_revision" jsonschema:"Current SHA-256 revision of the document for optimistic locking"`
	DryRun           bool   `json:"dry_run,omitempty" jsonschema:"Validate and preview without writing to disk; returns {dry_run: true, persisted: false, result: ...}"`
}

type appendDocInput struct {
	Actor            string `json:"actor" jsonschema:"Identifier of the actor performing the operation"`
	RunID            string `json:"run_id" jsonschema:"Execution run identifier for audit correlation"`
	Project          string `json:"project" jsonschema:"Project slug identifier"`
	DocID            string `json:"doc_id" jsonschema:"Document local ID starting with docs/"`
	Content          string `json:"content" jsonschema:"Markdown content to append to the end of the document"`
	ExpectedRevision string `json:"expected_revision" jsonschema:"Current SHA-256 revision of the document for optimistic locking"`
	DryRun           bool   `json:"dry_run,omitempty" jsonschema:"Validate and preview without writing to disk; returns {dry_run: true, persisted: false, result: ...}"`
}

type replaceDocBodyInput struct {
	Actor            string `json:"actor" jsonschema:"Identifier of the actor performing the operation"`
	RunID            string `json:"run_id" jsonschema:"Execution run identifier for audit correlation"`
	Project          string `json:"project" jsonschema:"Project slug identifier"`
	DocID            string `json:"doc_id" jsonschema:"Document local ID starting with docs/"`
	Body             string `json:"body" jsonschema:"Complete replacement Markdown body of the document"`
	ExpectedRevision string `json:"expected_revision" jsonschema:"Current SHA-256 revision of the document for optimistic locking"`
	DryRun           bool   `json:"dry_run,omitempty" jsonschema:"Validate and preview without writing to disk; returns {dry_run: true, persisted: false, result: ...}"`
}

type setDocStatusInput struct {
	Actor            string `json:"actor" jsonschema:"Identifier of the actor performing the operation"`
	RunID            string `json:"run_id" jsonschema:"Execution run identifier for audit correlation"`
	Project          string `json:"project" jsonschema:"Project slug identifier"`
	DocID            string `json:"doc_id" jsonschema:"Document local ID starting with docs/"`
	Status           string `json:"status" jsonschema:"Target document status: draft, active, or deprecated"`
	ExpectedRevision string `json:"expected_revision" jsonschema:"Current SHA-256 revision of the document for optimistic locking"`
	DryRun           bool   `json:"dry_run,omitempty" jsonschema:"Validate and preview without writing to disk; returns {dry_run: true, persisted: false, result: ...}"`
}

func registerADRTools(s *sdkmcp.Server, svc *app.AppService, role domain.Role) {
	registerTool(s, "create_adr", "Create a new Architectural Decision Record (ADR) with optional historical status, supersedes link, external_id deduplication, and dry_run.", func(ctx context.Context, in createADRInput) (any, error) {
		caller, err := makeCaller(role, in.Actor, in.RunID)
		if err != nil {
			return nil, err
		}
		createdAt, err := parseOptionalRFC3339("created_at", in.CreatedAt)
		if err != nil {
			return nil, err
		}
		updatedAt, err := parseOptionalRFC3339("updated_at", in.UpdatedAt)
		if err != nil {
			return nil, err
		}
		out, err := svc.CreateADR(ctx, app.CreateADRRequest{
			Caller:         caller,
			ProjectID:      strings.TrimSpace(in.Project),
			Title:          in.Title,
			Status:         domain.ADRStatus(strings.TrimSpace(in.Status)),
			Supersedes:     strings.TrimSpace(in.Supersedes),
			ExternalSource: in.ExternalSource,
			ExternalID:     in.ExternalID,
			Body:           in.Body,
			CreatedAt:      createdAt,
			UpdatedAt:      updatedAt,
			DryRun:         in.DryRun,
		})
		return wrapDryRun(in.DryRun, out, err)
	})

	registerTool(s, "update_proposed_adr", "Update title and/or body of an ADR while it is still in proposed status.", func(ctx context.Context, in updateProposedADRInput) (any, error) {
		caller, err := makeCaller(role, in.Actor, in.RunID)
		if err != nil {
			return nil, err
		}
		rev, err := requireExpectedRevision(in.ExpectedRevision)
		if err != nil {
			return nil, err
		}
		out, err := svc.UpdateProposedADR(ctx, app.UpdateProposedADRRequest{
			Caller:           caller,
			ProjectID:        strings.TrimSpace(in.Project),
			ADRID:            strings.TrimSpace(in.ADRID),
			ExpectedRevision: rev,
			Title:            in.Title,
			Body:             in.Body,
			DryRun:           in.DryRun,
		})
		return wrapDryRun(in.DryRun, out, err)
	})

	if role == domain.RoleHarness {
		registerTool(s, "accept_adr", "Accept a proposed ADR, freezing it as immutable (harness only).", func(ctx context.Context, in transitionADRInput) (any, error) {
			caller, err := makeCaller(role, in.Actor, in.RunID)
			if err != nil {
				return nil, err
			}
			rev, err := requireExpectedRevision(in.ExpectedRevision)
			if err != nil {
				return nil, err
			}
			out, err := svc.AcceptADR(ctx, app.AcceptADRRequest{
				Caller:           caller,
				ProjectID:        strings.TrimSpace(in.Project),
				ADRID:            strings.TrimSpace(in.ADRID),
				ExpectedRevision: rev,
				DryRun:           in.DryRun,
			})
			return wrapDryRun(in.DryRun, out, err)
		})

		registerTool(s, "reject_adr", "Reject a proposed ADR, freezing it as immutable (harness only).", func(ctx context.Context, in transitionADRInput) (any, error) {
			caller, err := makeCaller(role, in.Actor, in.RunID)
			if err != nil {
				return nil, err
			}
			rev, err := requireExpectedRevision(in.ExpectedRevision)
			if err != nil {
				return nil, err
			}
			out, err := svc.RejectADR(ctx, app.RejectADRRequest{
				Caller:           caller,
				ProjectID:        strings.TrimSpace(in.Project),
				ADRID:            strings.TrimSpace(in.ADRID),
				ExpectedRevision: rev,
				DryRun:           in.DryRun,
			})
			return wrapDryRun(in.DryRun, out, err)
		})

		registerTool(s, "supersede_adr", "Create a new accepted ADR and transition an existing accepted ADR to superseded with reciprocal links (harness only).", func(ctx context.Context, in supersedeADRInput) (any, error) {
			caller, err := makeCaller(role, in.Actor, in.RunID)
			if err != nil {
				return nil, err
			}
			rev, err := requireExpectedRevision(in.ExpectedRevision)
			if err != nil {
				return nil, err
			}
			createdAt, err := parseOptionalRFC3339("created_at", in.CreatedAt)
			if err != nil {
				return nil, err
			}
			updatedAt, err := parseOptionalRFC3339("updated_at", in.UpdatedAt)
			if err != nil {
				return nil, err
			}
			out, err := svc.SupersedeADR(ctx, app.SupersedeADRRequest{
				Caller:           caller,
				ProjectID:        strings.TrimSpace(in.Project),
				OldADRID:         strings.TrimSpace(in.OldADRID),
				ExpectedRevision: rev,
				Title:            in.Title,
				ExternalSource:   in.ExternalSource,
				ExternalID:       in.ExternalID,
				Body:             in.Body,
				CreatedAt:        createdAt,
				UpdatedAt:        updatedAt,
				DryRun:           in.DryRun,
			})
			return wrapDryRun(in.DryRun, out, err)
		})

		registerTool(s, "link_adr_supersede", "Retroactively link two already-created ADRs so new_adr_id supersedes old_adr_id with reciprocal links (harness only).", func(ctx context.Context, in linkADRSupersedeInput) (any, error) {
			caller, err := makeCaller(role, in.Actor, in.RunID)
			if err != nil {
				return nil, err
			}
			oldRev := strings.TrimSpace(in.ExpectedOldRevision)
			if oldRev == "" {
				return nil, domain.NewValidationError("expected_old_revision", "empty", "expected_old_revision must not be empty")
			}
			newRev := strings.TrimSpace(in.ExpectedNewRevision)
			if newRev == "" {
				return nil, domain.NewValidationError("expected_new_revision", "empty", "expected_new_revision must not be empty")
			}
			out, err := svc.LinkADRSupersede(ctx, app.LinkADRSupersedeRequest{
				Caller:              caller,
				ProjectID:           strings.TrimSpace(in.Project),
				OldADRID:            strings.TrimSpace(in.OldADRID),
				ExpectedOldRevision: oldRev,
				NewADRID:            strings.TrimSpace(in.NewADRID),
				ExpectedNewRevision: newRev,
				DryRun:              in.DryRun,
			})
			return wrapDryRun(in.DryRun, out, err)
		})
	}
}

func registerDocTools(s *sdkmcp.Server, svc *app.AppService, role domain.Role) {
	registerTool(s, "create_doc", "Create a new Markdown documentation page under docs/ with optional external_id deduplication and dry_run.", func(ctx context.Context, in createDocInput) (any, error) {
		caller, err := makeCaller(role, in.Actor, in.RunID)
		if err != nil {
			return nil, err
		}
		createdAt, err := parseOptionalRFC3339("created_at", in.CreatedAt)
		if err != nil {
			return nil, err
		}
		updatedAt, err := parseOptionalRFC3339("updated_at", in.UpdatedAt)
		if err != nil {
			return nil, err
		}
		out, err := svc.CreateDoc(ctx, app.CreateDocRequest{
			Caller:         caller,
			ProjectID:      strings.TrimSpace(in.Project),
			DocID:          strings.TrimSpace(in.DocID),
			Title:          in.Title,
			Status:         domain.DocStatus(strings.TrimSpace(in.Status)),
			Tags:           in.Tags,
			RelatedADRs:    in.RelatedADRs,
			ExternalSource: in.ExternalSource,
			ExternalID:     in.ExternalID,
			Body:           in.Body,
			CreatedAt:      createdAt,
			UpdatedAt:      updatedAt,
			DryRun:         in.DryRun,
		})
		return wrapDryRun(in.DryRun, out, err)
	})

	registerTool(s, "update_doc_section", "Fence-aware replacement of a single H2/H3 section in a non-deprecated document.", func(ctx context.Context, in updateDocSectionInput) (any, error) {
		caller, err := makeCaller(role, in.Actor, in.RunID)
		if err != nil {
			return nil, err
		}
		rev, err := requireExpectedRevision(in.ExpectedRevision)
		if err != nil {
			return nil, err
		}
		out, err := svc.UpdateDocSection(ctx, app.UpdateDocSectionRequest{
			Caller:           caller,
			ProjectID:        strings.TrimSpace(in.Project),
			DocID:            strings.TrimSpace(in.DocID),
			Heading:          in.Heading,
			Content:          in.Content,
			ExpectedRevision: rev,
			DryRun:           in.DryRun,
		})
		return wrapDryRun(in.DryRun, out, err)
	})

	registerTool(s, "append_doc", "Append Markdown content to the end of a non-deprecated document.", func(ctx context.Context, in appendDocInput) (any, error) {
		caller, err := makeCaller(role, in.Actor, in.RunID)
		if err != nil {
			return nil, err
		}
		rev, err := requireExpectedRevision(in.ExpectedRevision)
		if err != nil {
			return nil, err
		}
		out, err := svc.AppendDoc(ctx, app.AppendDocRequest{
			Caller:           caller,
			ProjectID:        strings.TrimSpace(in.Project),
			DocID:            strings.TrimSpace(in.DocID),
			Content:          in.Content,
			ExpectedRevision: rev,
			DryRun:           in.DryRun,
		})
		return wrapDryRun(in.DryRun, out, err)
	})

	registerTool(s, "replace_doc_body", "Replace the entire Markdown body of a document (agents: draft only; harness: draft or active).", func(ctx context.Context, in replaceDocBodyInput) (any, error) {
		caller, err := makeCaller(role, in.Actor, in.RunID)
		if err != nil {
			return nil, err
		}
		rev, err := requireExpectedRevision(in.ExpectedRevision)
		if err != nil {
			return nil, err
		}
		out, err := svc.ReplaceDocBody(ctx, app.ReplaceDocBodyRequest{
			Caller:           caller,
			ProjectID:        strings.TrimSpace(in.Project),
			DocID:            strings.TrimSpace(in.DocID),
			Body:             in.Body,
			ExpectedRevision: rev,
			DryRun:           in.DryRun,
		})
		return wrapDryRun(in.DryRun, out, err)
	})

	if role == domain.RoleHarness {
		registerTool(s, "set_doc_status", "Transition a document status between draft, active, and deprecated (harness only).", func(ctx context.Context, in setDocStatusInput) (any, error) {
			caller, err := makeCaller(role, in.Actor, in.RunID)
			if err != nil {
				return nil, err
			}
			rev, err := requireExpectedRevision(in.ExpectedRevision)
			if err != nil {
				return nil, err
			}
			out, err := svc.SetDocStatus(ctx, app.SetDocStatusRequest{
				Caller:           caller,
				ProjectID:        strings.TrimSpace(in.Project),
				DocID:            strings.TrimSpace(in.DocID),
				Status:           domain.DocStatus(strings.TrimSpace(in.Status)),
				ExpectedRevision: rev,
				DryRun:           in.DryRun,
			})
			return wrapDryRun(in.DryRun, out, err)
		})
	}
}
