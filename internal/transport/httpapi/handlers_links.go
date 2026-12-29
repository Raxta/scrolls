package httpapi

import (
	"encoding/json"
	"io"
	"net/http"

	"scrolls/internal/app"
	"scrolls/internal/domain"
	"scrolls/internal/storage/sqlite"
)

func (rt *Router) handleListAliases(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	result, err := rt.svc.ListAliases(r.Context(), app.ListAliasesRequest{
		ProjectID: r.PathValue("id"), ExternalSource: q.Get("external_source"), Prefix: q.Get("prefix"), Path: q.Get("path"), TargetUID: q.Get("target_uid"),
	})
	if err != nil {
		rt.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (rt *Router) handleListBrokenLinks(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, err := parseOptionalIntQuery(r, "limit")
	if err != nil {
		rt.writeError(w, err)
		return
	}
	result, err := rt.svc.ListBrokenLinks(r.Context(), app.ListBrokenLinksRequest{
		BrokenLinkFilter: sqlite.BrokenLinkFilter{ProjectID: r.PathValue("id"), SourceUID: q.Get("source_uid"), Kind: q.Get("kind"), Reason: q.Get("reason"), Severity: q.Get("severity")},
		Limit:            limit, Cursor: q.Get("cursor"),
	})
	if err != nil {
		rt.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (rt *Router) handleResolveLinks(w http.ResponseWriter, r *http.Request) {
	var req app.ResolveLinksRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil || decoder.Decode(new(any)) != io.EOF {
		rt.writeError(w, domain.NewValidationError("body", "invalid_json", "expected one link resolution request"))
		return
	}
	result, err := rt.svc.ResolveLinks(r.Context(), req)
	if err != nil {
		rt.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}
