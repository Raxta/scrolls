package mcp

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
	"testing"

	"scrolls/internal/app"
	"scrolls/internal/domain"
	"scrolls/internal/storage/sqlite"
)

func TestRetireContentReview(t *testing.T) {
	env := newMCPTestEnv(t)
	h := env.connectClient(t, PathHarness, testHarnessToken)
	callToolJSON[domain.Project](t, h, "create_project", map[string]any{
		"actor": "h", "run_id": "setup", "id": "demo", "prefix": "TST", "title": "Demo", "workspace_root": env.workspaceDir,
	})
	const body = "[Открыть ADR-001 · Android-клиент](scrolls://projects/demo/adr/ADR-001)\n\n[Все архитектурные решения](scrolls://projects/demo/docs/decisions)\n\nФайл решения в Git — `android-client.md`."
	batch := callToolJSON[app.ImportBatchResult](t, h, "import_batch", map[string]any{
		"actor": "h", "run_id": "import", "project": "demo",
		"adrs": []map[string]any{{"title": "Android"}},
		"docs": []map[string]any{
			{"doc_id": "docs/decisions", "title": "Decisions"},
			{"doc_id": "docs/decisions/android-client", "title": "Android", "external_source": "demo",
				"external_id": "navigation/docs/decisions/android-client", "source_path": "repo/android.md",
				"body": "\r\n" + strings.ReplaceAll(body, "\n", "\r\n") + "\r\n\r\n"},
		},
	})
	doc := batch.Docs[1]
	uid := doc.UID().String()
	args := map[string]any{"actor": "h", "run_id": "plan", "project": "demo", "dry_run": true, "prefix": "navigation/"}
	preview := func() app.RetireDocsResult {
		t.Helper()
		out := callToolJSON[struct {
			DryRun    bool                 `json:"dry_run"`
			Persisted bool                 `json:"persisted"`
			Result    app.RetireDocsResult `json:"result"`
		}](t, h, "retire_docs", args)
		if !out.DryRun || out.Persisted || len(out.Result.Docs) != 1 {
			t.Fatalf("preview: %+v", out)
		}
		return out.Result
	}
	found := preview().Docs[0]
	if found.DocUID != uid || found.ExpectedRevision != doc.Revision || !slices.Contains(found.Blockers, "missing_target") {
		t.Fatal(found)
	}
	delete(args, "prefix")
	item := map[string]any{"doc_uid": uid, "expected_revision": doc.Revision, "target_uid": "demo:adr:ADR-001"}
	args["docs"] = []map[string]any{item}
	args["expected_aliases_revision"] = batch.AliasesRevision
	blocked := preview()
	p := blocked.Docs[0]
	get := func() sqlite.EntityDetail {
		return callToolJSON[sqlite.EntityDetail](t, h, "get_entity", map[string]any{"uid": uid})
	}
	if get().BodyMD != body || p.BodySHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte(body))) || p.BodySHA256 != found.BodySHA256 ||
		p.ImportedRevision != doc.Revision || p.ExternalSource == nil || *p.ExternalSource != "demo" ||
		p.ExternalID == nil || *p.ExternalID != "navigation/docs/decisions/android-client" || !slices.Contains(p.Addresses, "repo/android.md") ||
		!slices.Equal(p.Blockers, []string{"unique_content"}) || !slices.Contains(p.UniqueContentReasons, "text") ||
		!slices.Equal(p.HiddenContent.TextLines, []int{5}) || len(p.HiddenContent.LinkTargets) < 2 || !strings.Contains(p.ReviewHint, "content_review") {
		t.Fatalf("content review details: %+v", p)
	}
	item["expected_revision"] = strings.Repeat("0", 64)
	callToolExpectDomainError(t, h, "retire_docs", args, domain.ErrCodeConflict)
	item["expected_revision"] = doc.Revision
	review := map[string]any{"decision": "preserve_snapshot", "expected_body_sha256": p.BodySHA256, "reason": "Checked both links and file name"}
	item["content_review"] = review
	approved := preview()
	if approved.State != "planned" || approved.Partial || approved.PlanChecksum == blocked.PlanChecksum || approved.Docs[0].ContentReview == nil {
		t.Fatalf("reviewed plan: %+v", approved)
	}
	delete(item, "expected_revision")
	callToolExpectDomainError(t, h, "retire_docs", args, domain.ErrCodeValidationError)
	item["expected_revision"] = doc.Revision
	for key, invalid := range map[string]string{"reason": " \t ", "decision": "force", "expected_body_sha256": ""} {
		prev := review[key]
		review[key] = invalid
		callToolExpectDomainError(t, h, "retire_docs", args, domain.ErrCodeValidationError)
		review[key] = prev
	}
	review["expected_body_sha256"] = strings.Repeat("0", 64)
	callToolExpectDomainError(t, h, "retire_docs", args, domain.ErrCodeConflict)
	review["expected_body_sha256"] = p.BodySHA256
	args["dry_run"] = false
	args["expected_plan_checksum"] = blocked.PlanChecksum
	callToolExpectDomainError(t, h, "retire_docs", args, domain.ErrCodeConflict)
	args["expected_plan_checksum"] = approved.PlanChecksum
	review["reason"] = "Changed reason"
	callToolExpectDomainError(t, h, "retire_docs", args, domain.ErrCodeConflict)
	review["reason"] = "Checked both links and file name"
	item["target_uid"] = batch.Docs[0].UID().String()
	callToolExpectDomainError(t, h, "retire_docs", args, domain.ErrCodeConflict)
	item["doc_uid"] = batch.Docs[0].UID().String()
	item["expected_revision"] = batch.Docs[0].Revision
	callToolExpectDomainError(t, h, "retire_docs", args, domain.ErrCodeConflict)
	if current := get(); current.UID != uid || current.Revision != doc.Revision || current.BodyMD != body {
		t.Fatal(current)
	}
}
