package httpapi

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"scrolls/internal/app"
	"scrolls/internal/domain"
	"scrolls/internal/storage/sqlite"
)

func (rt *Router) handleListProjects(w http.ResponseWriter, r *http.Request) {
	projects, err := rt.svc.ListProjectsWithStats(r.Context())
	if err != nil {
		rt.writeError(w, err)
		return
	}
	if projects == nil {
		projects = []sqlite.ProjectStats{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"projects": projects,
	})
}

func (rt *Router) handleListEpics(w http.ResponseWriter, r *http.Request) {
	epics, err := rt.svc.ListEpics(r.Context(), r.PathValue("id"))
	if err != nil {
		rt.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"epics": epics})
}

func (rt *Router) handleGetEpicContext(w http.ResponseWriter, r *http.Request) {
	limit, err := parseOptionalIntQuery(r, "limit")
	if err != nil {
		rt.writeError(w, err)
		return
	}
	q := r.URL.Query()
	result, err := rt.svc.GetEpicContext(r.Context(), app.GetEpicContextRequest{
		ProjectID: r.PathValue("id"), EpicID: r.PathValue("epic_id"), Limit: limit,
		TicketStatus: domain.TicketStatus(q.Get("ticket_status")),
		Cursors: sqlite.EpicCursors{
			Tickets:         q.Get("tickets_cursor"),
			BlockingTickets: q.Get("blocking_tickets_cursor"),
			Dependencies:    q.Get("dependencies_cursor"),
			Docs:            q.Get("docs_cursor"),
			ADRs:            q.Get("adrs_cursor"),
			Artifacts:       q.Get("artifacts_cursor"),
			Aliases:         q.Get("aliases_cursor"),
			IncomingLinks:   q.Get("incoming_links_cursor"),
		},
	})
	if err != nil {
		rt.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func parseWithoutEpic(raw string) (bool, error) {
	if strings.TrimSpace(raw) == "" {
		return false, nil
	}
	value, err := strconv.ParseBool(strings.TrimSpace(raw))
	if err != nil {
		return false, domain.NewValidationError("without_epic", "invalid_boolean", "without_epic must be a boolean")
	}
	return value, nil
}

func (rt *Router) handleListProjectEntities(w http.ResponseWriter, r *http.Request) {
	projectID := strings.TrimSpace(r.PathValue("id"))
	if projectID == "" {
		rt.writeError(w, domain.NewValidationError("id", "empty", "project id must not be empty"))
		return
	}

	q := r.URL.Query()
	limit, err := parseOptionalIntQuery(r, "limit")
	if err != nil {
		rt.writeError(w, err)
		return
	}
	offset, err := parseOptionalIntQuery(r, "offset")
	if err != nil {
		rt.writeError(w, err)
		return
	}

	withoutEpic, err := parseWithoutEpic(q.Get("without_epic"))
	if err != nil {
		rt.writeError(w, err)
		return
	}
	entities, err := rt.svc.ListEntities(r.Context(), sqlite.ListEntitiesOptions{
		Query:          strings.TrimSpace(q.Get("q")),
		Project:        projectID,
		Type:           domain.EntityType(strings.TrimSpace(q.Get("type"))),
		EpicID:         strings.TrimSpace(q.Get("epic_id")),
		WithoutEpic:    withoutEpic,
		Status:         strings.TrimSpace(q.Get("status")),
		Priority:       strings.TrimSpace(q.Get("priority")),
		Assignee:       strings.TrimSpace(q.Get("assignee")),
		Tag:            strings.TrimSpace(q.Get("tag")),
		ExternalSource: strings.TrimSpace(q.Get("external_source")),
		ExternalID:     strings.TrimSpace(q.Get("external_id")),
		Limit:          limit,
		Offset:         offset,
	})
	if err != nil {
		rt.writeError(w, err)
		return
	}
	// The board needs the closure time. Keep the shared MCP summary unchanged.
	type observerEntity struct {
		*sqlite.EntitySummary
		ClosedAt time.Time `json:"closed_at,omitzero"`
	}
	items := make([]observerEntity, len(entities))
	for i := range entities {
		items[i] = observerEntity{EntitySummary: &entities[i], ClosedAt: entities[i].ClosedAt}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"entities": items,
	})
}

func (rt *Router) handleGetEntity(w http.ResponseWriter, r *http.Request) {
	uid := strings.TrimSpace(r.PathValue("uid"))
	uid = strings.TrimPrefix(uid, "/")
	if uid == "" {
		rt.writeError(w, domain.NewValidationError("uid", "empty", "entity uid must not be empty"))
		return
	}

	detail, err := rt.svc.GetEntityAt(r.Context(), r.URL.Query().Get("project"), r.URL.Query().Get("source_uid"), uid)
	if err != nil {
		rt.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

func (rt *Router) handleSearch(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, err := parseOptionalIntQuery(r, "limit")
	if err != nil {
		rt.writeError(w, err)
		return
	}
	offset, err := parseOptionalIntQuery(r, "offset")
	if err != nil {
		rt.writeError(w, err)
		return
	}

	query := strings.TrimSpace(q.Get("q"))
	if query == "" {
		writeJSON(w, http.StatusOK, map[string]any{
			"results": []sqlite.SearchResult{},
		})
		return
	}

	withoutEpic, err := parseWithoutEpic(q.Get("without_epic"))
	if err != nil {
		rt.writeError(w, err)
		return
	}
	results, err := rt.svc.Search(r.Context(), sqlite.SearchOptions{
		Query:       query,
		Project:     strings.TrimSpace(q.Get("project")),
		Type:        domain.EntityType(strings.TrimSpace(q.Get("type"))),
		EpicID:      strings.TrimSpace(q.Get("epic_id")),
		WithoutEpic: withoutEpic,
		Status:      strings.TrimSpace(q.Get("status")),
		Tag:         strings.TrimSpace(q.Get("tag")),
		Limit:       limit,
		Offset:      offset,
	})
	if err != nil {
		rt.writeError(w, err)
		return
	}
	if results == nil {
		results = []sqlite.SearchResult{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"results": results,
	})
}

func (rt *Router) handleListAudit(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, err := parseOptionalIntQuery(r, "limit")
	if err != nil {
		rt.writeError(w, err)
		return
	}
	offset, err := parseOptionalIntQuery(r, "offset")
	if err != nil {
		rt.writeError(w, err)
		return
	}
	afterID, err := parseOptionalInt64Query(r, "after_id")
	if err != nil {
		rt.writeError(w, err)
		return
	}

	order := strings.ToLower(strings.TrimSpace(q.Get("order")))
	ascending := false
	switch order {
	case "", "desc":
		ascending = false
	case "asc":
		ascending = true
	default:
		rt.writeError(w, domain.NewValidationError("order", "invalid_order", "order must be \"asc\" or \"desc\""))
		return
	}

	events, err := rt.svc.ListAuditEvents(r.Context(), sqlite.ListAuditOptions{
		Actor:     strings.TrimSpace(q.Get("actor")),
		RunID:     strings.TrimSpace(q.Get("run_id")),
		Project:   strings.TrimSpace(q.Get("project")),
		EntityUID: strings.TrimSpace(q.Get("entity_uid")),
		Action:    strings.TrimSpace(q.Get("action")),
		AfterID:   afterID,
		Limit:     limit,
		Offset:    offset,
		Ascending: ascending,
	})
	if err != nil {
		rt.writeError(w, err)
		return
	}
	if events == nil {
		events = []domain.AuditEvent{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"events": events,
	})
}

type healthResponse struct {
	Status           string                         `json:"status"`
	TotalEntities    int                            `json:"total_entities"`
	EntitiesByType   map[domain.EntityType]int      `json:"entities_by_type"`
	TotalProjects    int                            `json:"total_projects"`
	TotalArtifacts   int                            `json:"total_artifacts"`
	TotalAuditEvents int                            `json:"total_audit_events"`
	ValidationErrors []sqlite.ValidationErrorRecord `json:"validation_errors"`
}

func (rt *Router) handleHealth(w http.ResponseWriter, r *http.Request) {
	stats, err := rt.svc.GetHealthStats(r.Context())
	if err != nil {
		rt.writeError(w, err)
		return
	}

	valErrs := stats.ValidationErrors
	if valErrs == nil {
		valErrs = []sqlite.ValidationErrorRecord{}
	}
	byType := stats.EntitiesByType
	if byType == nil {
		byType = map[domain.EntityType]int{}
	}

	status := "ok"
	if len(valErrs) > 0 {
		status = "degraded"
	}

	writeJSON(w, http.StatusOK, healthResponse{
		Status:           status,
		TotalEntities:    stats.TotalEntities,
		EntitiesByType:   byType,
		TotalProjects:    stats.TotalProjects,
		TotalArtifacts:   stats.TotalArtifacts,
		TotalAuditEvents: stats.TotalAuditEvents,
		ValidationErrors: valErrs,
	})
}
