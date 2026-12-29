package app

import (
	"context"

	"scrolls/internal/domain"
	"scrolls/internal/markdown"
	"scrolls/internal/storage/fsrepo"
)

type DocVersionScope struct {
	UID     string `json:"uid" jsonschema:"Canonical document UID such as demo:doc:docs/guide. Aliases and paths are not accepted."`
	Project string `json:"project,omitempty" jsonschema:"If present, must match the project in the UID."`
}

type ListDocVersionsRequest struct {
	DocVersionScope
	Limit  int `json:"limit,omitempty" jsonschema:"Versions per page. Default 100, maximum 1000."`
	Offset int `json:"offset,omitempty" jsonschema:"Number of versions to skip, newest first."`
}

type GetDocVersionRequest struct {
	DocVersionScope
	VersionID string `json:"version_id" jsonschema:"An immutable version_id from list_doc_versions."`
}

type DiffDocVersionsRequest struct {
	DocVersionScope
	FromVersionID string `json:"from_version_id" jsonschema:"Original version_id from list_doc_versions."`
	ToVersionID   string `json:"to_version_id" jsonschema:"Target version_id from the same document."`
	Limit         int    `json:"limit,omitempty" jsonschema:"Diff lines per page including context. Default 100, maximum 1000."`
	Offset        int    `json:"offset,omitempty" jsonschema:"Number of diff lines to skip. Use next_offset with the same pair of IDs."`
}

type DocVersionInfo struct {
	UID               string `json:"uid"`
	VersionID         string `json:"version_id"`
	PreviousVersionID string `json:"previous_version_id,omitempty"`
	Revision          string `json:"revision"`
	Current           bool   `json:"current"`
	fsrepo.DocVersionChange
}

func versionInfo(v fsrepo.DocVersion, current bool) DocVersionInfo {
	return DocVersionInfo{
		UID: v.UID.String(), VersionID: v.VersionID, PreviousVersionID: v.PreviousVersionID,
		Revision: v.Revision, Current: current, DocVersionChange: v.DocVersionChange,
	}
}

type DocPage struct {
	Total      int  `json:"total"`
	HasMore    bool `json:"has_more"`
	NextOffset int  `json:"next_offset,omitempty"`
}

type DocVersionList struct {
	DocPage
	Versions []DocVersionInfo `json:"versions"`
}

type DocVersionDetail struct {
	DocVersionInfo
	Doc      *domain.Doc `json:"doc"`
	Markdown string      `json:"markdown"`
}

type DocVersionDiff struct {
	UID           string `json:"uid"`
	FromVersionID string `json:"from_version_id"`
	ToVersionID   string `json:"to_version_id"`
	DocDiff
}

func docPageLimit(limit, offset int) (int, error) {
	if limit < 0 {
		return 0, domain.NewValidationError("limit", "negative", "limit must be non-negative")
	}
	if offset < 0 {
		return 0, domain.NewValidationError("offset", "negative", "offset must be non-negative")
	}
	if limit > 1000 {
		return 0, domain.NewValidationError("limit", "out_of_range", "limit must be between 0 and 1000")
	}
	if limit == 0 {
		return 100, nil
	}
	return limit, nil
}

func (p *DocPage) bounds(limit, offset int) (int, int) {
	start := min(p.Total, offset)
	end := start + min(p.Total-start, limit)
	if end < p.Total {
		p.HasMore, p.NextOffset = true, end
	}
	return start, end
}

// Hold the project lock while reading the live page and the selected snapshots.
// The manifest alone must not grant access to a retired page.
func (s *AppService) readDocHistory(ctx context.Context, scope DocVersionScope, ids ...string) ([]fsrepo.DocVersion, []DocVersionDetail, error) {
	uid, err := domain.ParseEntityUID(scope.UID)
	if err != nil {
		return nil, nil, err
	}
	if uid.Type != domain.EntityTypeDoc {
		return nil, nil, domain.NewValidationError("uid", "invalid_entity_type", "history requires a document UID")
	}
	if scope.Project != "" && scope.Project != uid.Project {
		return nil, nil, domain.NewValidationError("project", "project_mismatch", "project does not match the document UID")
	}
	for _, id := range ids {
		if id == "" {
			return nil, nil, domain.NewValidationError("version_id", "empty", "version ID is required")
		}
	}
	unlock := s.locks.LockProject(uid.Project)
	defer unlock()
	if err := s.indexer.CheckDocIndex(); err != nil {
		return nil, nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	live, _, err := s.repo.ReadDoc(uid.Project, uid.LocalID)
	if err != nil {
		return nil, nil, err
	}
	if live.UID() != uid {
		return nil, nil, domain.NewValidationError("uid", "id_path_mismatch", "document does not match its path")
	}
	versions, err := s.repo.ListDocVersions(uid)
	if err != nil {
		return nil, nil, err
	}
	current := versions[len(versions)-1]
	if current.Revision != live.Revision {
		return nil, nil, domain.NewConflictError(scope.UID, live.Revision, "document does not match the last recorded version")
	}
	selected := make([]DocVersionDetail, len(ids))
	for i, id := range ids {
		v, raw, err := s.repo.ReadDocVersion(uid, id)
		if err != nil {
			return nil, nil, err
		}
		doc, err := markdown.ParseDoc(raw)
		if err != nil {
			return nil, nil, err
		}
		selected[i] = DocVersionDetail{
			DocVersionInfo: versionInfo(v, v.VersionID == current.VersionID),
			Doc:            doc, Markdown: string(raw),
		}
	}
	return versions, selected, nil
}

func (s *AppService) ListDocVersions(ctx context.Context, req ListDocVersionsRequest) (*DocVersionList, error) {
	limit, err := docPageLimit(req.Limit, req.Offset)
	if err != nil {
		return nil, err
	}
	versions, _, err := s.readDocHistory(ctx, req.DocVersionScope)
	if err != nil {
		return nil, err
	}
	out := &DocVersionList{DocPage: DocPage{Total: len(versions)}}
	start, end := out.bounds(limit, req.Offset)
	out.Versions = make([]DocVersionInfo, 0, end-start)
	for i := start; i < end; i++ {
		out.Versions = append(out.Versions, versionInfo(versions[len(versions)-1-i], i == 0))
	}
	return out, nil
}

func (s *AppService) GetDocVersion(ctx context.Context, req GetDocVersionRequest) (*DocVersionDetail, error) {
	_, selected, err := s.readDocHistory(ctx, req.DocVersionScope, req.VersionID)
	if err != nil {
		return nil, err
	}
	return &selected[0], nil
}

func (s *AppService) DiffDocVersions(ctx context.Context, req DiffDocVersionsRequest) (*DocVersionDiff, error) {
	_, selected, err := s.readDocHistory(ctx, req.DocVersionScope, req.FromVersionID, req.ToVersionID)
	if err != nil {
		return nil, err
	}
	diff, err := CompareDocs(ctx, selected[0].Doc, selected[1].Doc, req.Limit, req.Offset)
	if err != nil {
		return nil, err
	}
	return &DocVersionDiff{UID: req.UID, FromVersionID: req.FromVersionID, ToVersionID: req.ToVersionID, DocDiff: diff}, nil
}
