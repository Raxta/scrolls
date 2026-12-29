package e2e

import (
	"os"
	"testing"

	"scrolls/internal/app"
	"scrolls/internal/domain"
	"scrolls/internal/storage/fsrepo"
)

func TestUIBrowser(t *testing.T) {
	if os.Getenv("SCROLLS_BROWSER") == "" {
		t.Skip("set SCROLLS_BROWSER to a Playwright channel or browser executable")
	}
	s := startStand(t, t.TempDir())
	s.project(t, "empty", "")
	for _, language := range []string{"en", "ru"} {
		project := "atlas-" + language
		local := func(en, ru string) string {
			if language == "ru" {
				return ru
			}
			return en
		}
		callToolJSON[domain.Project](t, s.harness, "create_project", args{
			"actor": "mira", "run_id": "setup", "id": project, "prefix": local("MAP", "GEO"),
			"title": local("Atlas Trails", "Тропы Атласа"),
		})
		var tickets []args
		for _, row := range []struct{ status, priority, owner, tag, title string }{
			{"in_progress", "high", "mira", "mobile", local("Resume map downloads", "Продолжить загрузку карт")},
			{"in_progress", "medium", "nico", "web", local("Show trail elevation", "Показать профиль высоты")},
			{"backlog", "low", "alex", "design", local("Add a night map", "Добавить ночную карту")},
			{"backlog", "medium", "nico", "api", local("Import GPX routes", "Загрузить треки GPX")},
			{"ready", "high", "lena", "mobile", local("Check free space", "Проверить место на диске")},
			{"ready", "medium", "mira", "design", local("Mark water stops", "Отметить источники воды")},
			{"blocked", "high", "alex", "data", local("Update river crossings", "Обновить переправы")},
			{"review", "medium", "lena", "docs", local("Write a field guide", "Описать работу без сети")},
			{"review", "low", "nico", "web", local("Label steep sections", "Обозначить крутые склоны")},
			{"done", "high", "mira", "api", local("Cache trail tiles", "Сохранить тайлы карт")},
			{"done", "medium", "lena", "mobile", local("Save route pins", "Запомнить точки пути")},
			{"canceled", "low", "alex", "web", local("Embed a weather widget", "Встроить прогноз погоды")},
		} {
			tickets = append(tickets, args{"title": row.title, "status": row.status, "priority": row.priority,
				"assignee": row.owner, "labels": []string{row.tag}, "epic_ref": "maps"})
		}
		tickets[0]["body"] = local(
			"Keep the saved part of the map when a hiker loses signal. Download only the missing tiles when the connection returns.\n\n## Acceptance criteria\n\n- Keep the selected area after a restart.\n- Show the remaining download size.\n- Open the saved map in airplane mode.",
			"Если связь пропала, сохраните загруженную часть карты. Когда связь восстановится, скачайте только недостающие тайлы.\n\n## Критерии приёмки\n\n- Сохранить выбранную область при перезапуске.\n- Показать оставшийся объём загрузки.\n- Открыть сохранённую карту в авиарежиме.")
		tickets[0]["related_adr_refs"] = []string{"tiles"}
		tickets[0]["created_at"] = "2026-09-15T09:30:00Z"
		tickets[0]["updated_at"] = "2026-09-16T15:45:00Z"
		tickets[0]["worklog"] = []args{{"actor": "mira", "run_id": "offline", "timestamp": tickets[0]["updated_at"],
			"body": local("The trail map now opens without a signal. The download resumes at the last saved tile.",
				"Карта открывается без связи. Загрузка продолжается с последнего сохранённого тайла.")}}
		batch := callToolJSON[app.ImportBatchResult](t, s.harness, "import_batch", writeArgs(project, "trails", args{
			"actor": "mira", "tickets": tickets,
			"epics": []args{{"ref": "maps", "status": "active", "title": local("Offline trails", "Маршруты без сети"),
				"body": "## Goal\nDownload trail maps.\n\n## Completion criteria\nAll trails open without a signal."}},
			"adrs": []args{{"ref": "tiles", "status": "accepted", "title": local("Tile storage", "Хранение тайлов"),
				"body": local("Save tiles by region.", "Храним тайлы по регионам.")}},
			"docs": []args{{"doc_id": "docs/guide", "status": "draft", "title": local("Trail guide", "Руководство по подготовке к походу без доступа к сети"),
				"body": local("Select a trail.", "Выберите маршрут.")}},
		}))
		doc := batch.Docs[0]
		callToolJSON[domain.Doc](t, s.agent, "replace_doc_body", writeArgs(project, "guide", args{
			"doc_id": doc.ID, "expected_revision": doc.Revision, "body": local("Download the trail map.", "Скачайте карту маршрута."),
		}))
		callToolJSON[app.RegisterAliasesResult](t, s.harness, "register_aliases", writeArgs(project, "mobile", args{
			"expected_revision": "", "views": []fsrepo.View{{ViewID: "mobile", Kind: "list", Filter: &fsrepo.ViewFilter{Tag: "mobile"}}},
		}))
	}
	runBrowserScript(t, s, "ui.mjs", func(line string) {
		if line == "Offline" || line == "Live" {
			owner := "alex"
			if line == "Live" {
				owner = "mira"
			}
			callToolJSON[domain.Ticket](t, s.harness, "update_ticket_fields", writeArgs("atlas-en", "assign", args{
				"ticket_id": "MAP-001", "expected_revision": s.entity(t, "atlas-en:ticket:MAP-001").Revision, "assignee": owner,
			}))
		}
	})
}
