package httpapi

import (
	"net/http"

	"scrolls/internal/app"
)

func docVersionScope(r *http.Request) app.DocVersionScope {
	return app.DocVersionScope{Project: r.PathValue("id"), UID: r.URL.Query().Get("uid")}
}

func docVersionPage(r *http.Request) (int, int, error) {
	limit, err := parseOptionalIntQuery(r, "limit")
	if err != nil {
		return 0, 0, err
	}
	offset, err := parseOptionalIntQuery(r, "offset")
	return limit, offset, err
}

func (rt *Router) handleListDocVersions(w http.ResponseWriter, r *http.Request) {
	limit, offset, err := docVersionPage(r)
	if err != nil {
		rt.writeError(w, err)
		return
	}
	result, err := rt.svc.ListDocVersions(r.Context(), app.ListDocVersionsRequest{
		DocVersionScope: docVersionScope(r), Limit: limit, Offset: offset,
	})
	if err != nil {
		rt.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (rt *Router) handleGetDocVersion(w http.ResponseWriter, r *http.Request) {
	result, err := rt.svc.GetDocVersion(r.Context(), app.GetDocVersionRequest{
		DocVersionScope: docVersionScope(r), VersionID: r.PathValue("version_id"),
	})
	if err != nil {
		rt.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (rt *Router) handleDiffDocVersions(w http.ResponseWriter, r *http.Request) {
	limit, offset, err := docVersionPage(r)
	if err != nil {
		rt.writeError(w, err)
		return
	}
	q := r.URL.Query()
	result, err := rt.svc.DiffDocVersions(r.Context(), app.DiffDocVersionsRequest{
		DocVersionScope: docVersionScope(r), Limit: limit, Offset: offset,
		FromVersionID: q.Get("from_version_id"), ToVersionID: q.Get("to_version_id"),
	})
	if err != nil {
		rt.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}
