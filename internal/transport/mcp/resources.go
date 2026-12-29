package mcp

import (
	"context"
	"encoding/json"
	"fmt"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"scrolls/internal/app"
	"scrolls/internal/domain"
	"scrolls/internal/markdown"
)

const (
	templateArtifact = "scrolls://projects/{project}/artifacts/{artifact_id}"
	templateView     = "scrolls://projects/{project}/views/{view_id}"

	templateProject = "scrolls://projects/{project}"
	templateTicket  = "scrolls://projects/{project}/tickets/{id}"
	templateEpic    = "scrolls://projects/{project}/epics/{id}"
	templateADR     = "scrolls://projects/{project}/adr/{id}"
	templateDoc     = "scrolls://projects/{project}/docs/{+slug}"
)

func registerResources(s *sdkmcp.Server, svc *app.AppService) {
	s.AddResourceTemplate(&sdkmcp.ResourceTemplate{
		Name:        "project",
		Title:       "Scrolls Project",
		Description: "Read-only view of a Scrolls project entity including metadata, links, and body.",
		URITemplate: templateProject,
		MIMEType:    "application/json",
	}, func(ctx context.Context, req *sdkmcp.ReadResourceRequest) (*sdkmcp.ReadResourceResult, error) {
		return readScrollsResource(ctx, svc, req.Params.URI, domain.EntityTypeProject)
	})

	s.AddResourceTemplate(&sdkmcp.ResourceTemplate{
		Name:        "ticket",
		Title:       "Scrolls Ticket",
		Description: "Read-only view of a Scrolls ticket including description, Worklog, links, and artifacts.",
		URITemplate: templateTicket,
		MIMEType:    "application/json",
	}, func(ctx context.Context, req *sdkmcp.ReadResourceRequest) (*sdkmcp.ReadResourceResult, error) {
		return readScrollsResource(ctx, svc, req.Params.URI, domain.EntityTypeTicket)
	})

	s.AddResourceTemplate(&sdkmcp.ResourceTemplate{
		Name:        "epic",
		Title:       "Scrolls Epic",
		Description: "Read an epic with its revision, aliases and links.",
		URITemplate: templateEpic,
		MIMEType:    "application/json",
	}, func(ctx context.Context, req *sdkmcp.ReadResourceRequest) (*sdkmcp.ReadResourceResult, error) {
		return readScrollsResource(ctx, svc, req.Params.URI, domain.EntityTypeEpic)
	})

	s.AddResourceTemplate(&sdkmcp.ResourceTemplate{
		Name:        "adr",
		Title:       "Scrolls ADR",
		Description: "Read-only view of an Architectural Decision Record (ADR) and its supersede links.",
		URITemplate: templateADR,
		MIMEType:    "application/json",
	}, func(ctx context.Context, req *sdkmcp.ReadResourceRequest) (*sdkmcp.ReadResourceResult, error) {
		return readScrollsResource(ctx, svc, req.Params.URI, domain.EntityTypeADR)
	})

	s.AddResourceTemplate(&sdkmcp.ResourceTemplate{
		Name:        "doc",
		Title:       "Scrolls Documentation Page",
		Description: "Read-only view of a Markdown documentation page under docs/.",
		URITemplate: templateDoc,
		MIMEType:    "application/json",
	}, func(ctx context.Context, req *sdkmcp.ReadResourceRequest) (*sdkmcp.ReadResourceResult, error) {
		return readScrollsResource(ctx, svc, req.Params.URI, domain.EntityTypeDoc)
	})

	s.AddResourceTemplate(&sdkmcp.ResourceTemplate{
		Name:        "artifact",
		Title:       "Scrolls Artifact",
		Description: "File metadata, owner and relative content URL.",
		URITemplate: templateArtifact,
		MIMEType:    "application/json",
	}, func(ctx context.Context, req *sdkmcp.ReadResourceRequest) (*sdkmcp.ReadResourceResult, error) {
		return readScrollsResource(ctx, svc, req.Params.URI, domain.EntityTypeArtifact)
	})

	s.AddResourceTemplate(&sdkmcp.ResourceTemplate{
		Name:        "view",
		Title:       "Scrolls View",
		Description: "Current members of a saved collection.",
		URITemplate: templateView,
		MIMEType:    "application/json",
	}, func(ctx context.Context, req *sdkmcp.ReadResourceRequest) (*sdkmcp.ReadResourceResult, error) {
		return readScrollsResource(ctx, svc, req.Params.URI, "view")
	})
}

func readScrollsResource(ctx context.Context, svc *app.AppService, uri string, expectedType domain.EntityType) (*sdkmcp.ReadResourceResult, error) {
	addr, err := markdown.ParseScrollsURI(uri)
	resourceType := addr.Type
	if addr.ViewID != "" {
		resourceType = "view"
	}
	if err != nil || resourceType != expectedType {
		return nil, sdkmcp.ResourceNotFoundError(uri)
	}

	detail, err := svc.GetEntity(ctx, uri)
	if err != nil {
		if code, ok := domain.ErrorCodeOf(err); ok && (code == domain.ErrCodeNotFound || code == domain.ErrCodeValidationError) {
			return nil, sdkmcp.ResourceNotFoundError(uri)
		}
		return nil, err
	}

	var value any = detail
	if detail.View != nil {
		value = detail.View
	}
	data, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("marshal resource %s: %w", uri, err)
	}

	return &sdkmcp.ReadResourceResult{
		Contents: []*sdkmcp.ResourceContents{
			{
				URI:      uri,
				MIMEType: "application/json",
				Text:     string(data),
			},
		},
	}, nil
}
