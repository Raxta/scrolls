package e2e

import (
	"bytes"
	"encoding/json"
	"flag"
	"maps"
	"os"
	"reflect"
	"regexp"
	"slices"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"scrolls/internal/app"
	"scrolls/internal/domain"
	"scrolls/internal/storage/sqlite"
	"scrolls/internal/transport/mcp"
)

var updateMCPSchema = flag.Bool("update-mcp-schema", false, "write the MCP reference in docs")

// Scrolls returns JSON in TextContent. The SDK does not advertise outputSchema.
func responseSchemas(t *testing.T) map[string]*jsonschema.Schema {
	t.Helper()
	defs := map[string]*jsonschema.Schema{}
	opts := &jsonschema.ForOptions{TypeSchemas: map[reflect.Type]*jsonschema.Schema{}}
	add := func(name string, value any) {
		s, err := jsonschema.ForType(reflect.TypeOf(value), opts)
		check(t, err)
		defs[name] = s
	}
	// An embedded *ArtifactFields is nil on non-file cards. Its promoted
	// fields must not become required on every EntityDetail.
	fields, err := jsonschema.For[sqlite.ArtifactFields](nil)
	check(t, err)
	opts.TypeSchemas[reflect.TypeFor[*sqlite.ArtifactFields]()] = &jsonschema.Schema{Type: "object", Properties: fields.Properties}

	add("EntityDetail", sqlite.EntityDetail{})
	opts.TypeSchemas[reflect.TypeFor[sqlite.EntityDetail]()] = &jsonschema.Schema{Ref: "#/$defs/EntityDetail"}
	add("ViewDetail", sqlite.ViewDetail{})
	add("ProjectContext", sqlite.ProjectContext{})
	add("EpicContext", sqlite.EpicContext{})
	add("EntityList", struct {
		Entities []sqlite.EntitySummary `json:"entities"`
	}{})
	add("SearchResults", struct {
		Results []sqlite.SearchResult `json:"results"`
	}{})
	add("ArtifactList", struct {
		Artifacts []domain.ArtifactMeta `json:"artifacts"`
	}{})
	add("Validation", app.ProjectValidationReport{})
	add("Diagnostics", app.DiagnosticPage{})
	add("Aliases", app.ListAliasesResult{})
	add("Links", app.ResolveLinksResult{})
	add("Project", domain.Project{})
	add("Ticket", domain.Ticket{})
	add("TicketCommitList", app.TicketCommitList{})
	add("ADR", domain.ADR{})
	add("Doc", domain.Doc{})
	add("DocVersionList", app.DocVersionList{})
	add("DocVersionDetail", app.DocVersionDetail{})
	add("DocVersionDiff", app.DocVersionDiff{})
	add("DocBatch", app.DocBatchResult{})
	add("DocBatchPlan", app.DocBatchPlan{})
	add("DocBatchDiff", app.DocBatchDiff{})
	add("DocPublication", app.DocPublication{})
	add("Epic", struct {
		UID string `json:"uid"`
		domain.Epic
	}{})
	add("EpicStatus", struct {
		UID string `json:"uid"`
		app.UpdateEpicStatusResult
	}{})
	add("Supersession", app.SupersedeADRResult{})
	add("TicketFiles", app.CollectTicketArtifactsResult{})
	add("EntityFiles", app.CollectEntityArtifactsResult{})
	add("RegistryUpdate", app.RegisterAliasesResult{})
	add("Reindex", app.ReindexLinksResult{})
	add("Import", app.ImportBatchResult{})
	add("Collection", app.CollectArtifactsBatchResult{})
	add("Operation", app.OperationResult{})
	add("Retirement", app.RetireDocsResult{})
	add("Rollback", app.RollbackRetiredDocsResult{})
	add("DomainError", domain.DomainError{})
	for _, code := range domain.AllErrorCodes() {
		defs["DomainError"].Properties["code"].Enum = append(defs["DomainError"].Properties["code"].Enum, code)
	}
	defs["DomainError"].Properties["code"].Enum = append(defs["DomainError"].Properties["code"].Enum, "INTERNAL_ERROR")
	add("DryRunEnvelope", mcp.DryRunEnvelope{})
	envelope := defs["DryRunEnvelope"].Properties
	envelope["dry_run"].Const = jsonschema.Ptr[any](true)
	envelope["persisted"].Const = jsonschema.Ptr[any](false)
	envelope["result"].Type = "object"
	return defs
}

func TestMCPContract(t *testing.T) {
	s := startStand(t, t.TempDir())
	defs := responseSchemas(t)
	guide, err := os.ReadFile("../docs/integration.md")
	check(t, err)
	rows := regexp.MustCompile("(?m)^\\| `([^`]+)` \\| yes \\| (yes|no) \\| `(\\w+)` \\|").FindAllStringSubmatch(string(guide), -1)
	for _, role := range []struct {
		name   string
		client *sdkmcp.ClientSession
	}{{"harness", s.harness}, {"agent", s.agent}} {
		listed := map[string]bool{}
		for tool, err := range role.client.Tools(t.Context(), nil) {
			check(t, err)
			raw, err := json.Marshal(tool.InputSchema)
			check(t, err)
			var schema jsonschema.Schema
			check(t, json.Unmarshal(raw, &schema))
			if role.name == "agent" && reflect.DeepEqual(&schema, defs["harness."+tool.Name]) {
				schema = jsonschema.Schema{Ref: "#/$defs/harness." + tool.Name}
			}
			defs[role.name+"."+tool.Name] = &schema
			listed[tool.Name] = true
		}
		count := len(listed)
		for tpl, err := range role.client.ResourceTemplates(t.Context(), nil) {
			check(t, err)
			listed[tpl.URITemplate] = true
		}
		t.Logf("%s: %d input schemas, %d resource templates", role.name, count, len(listed)-count)
		for _, row := range rows {
			if role.name == "agent" && row[2] == "no" {
				continue
			}
			if !listed[row[1]] || defs[row[3]] == nil {
				t.Errorf("%s: check matrix entry %s", role.name, row[0])
			}
			delete(listed, row[1])
		}
		if len(listed) != 0 {
			t.Errorf("%s: missing from matrix: %v", role.name, slices.Sorted(maps.Keys(listed)))
		}
	}
	checkFixesContract(t, defs)
	checkReportExamples(t, guide, defs)
	for _, path := range []string{"../docs/ticket-commits.md", "../docs/ticket-commits.ru.md"} {
		guide, err := os.ReadFile(path)
		check(t, err)
		seen := checkMCPExamples(t, guide, defs)
		for tool := range seen {
			if agent := defs["agent."+tool]; agent == nil || agent.Ref != "#/$defs/harness."+tool {
				t.Fatalf("%s must give both roles the same schema for %s", path, tool)
			}
		}
		if !seen[verificationTool] || !seen["list_entities"] || !seen["list_ticket_commits"] {
			t.Errorf("%s must show how to report, filter and read verification results", path)
		}
	}
	for _, tool := range []string{"stage_doc_batch", "stage_doc_restore", "get_doc_batch", "preview_doc_batch", "diff_doc_batch", "cancel_doc_batch", "publish_doc_batch", "get_doc_publication"} {
		if defs["harness."+tool] == nil || defs["agent."+tool] != nil {
			t.Fatalf("%s must be available only to Harness", tool)
		}
	}
	if len(defs["harness.stage_doc_restore"].OneOf) != 2 {
		t.Error("a restore must select either a document version or a publication")
	}
	for _, key := range []string{"project", "batch_id", "operation_id", "plan_id", "actor", "run_id"} {
		if !slices.Contains(defs["harness.publish_doc_batch"].Required, key) {
			t.Errorf("publication must require %s", key)
		}
	}
	proposal := defs["harness.stage_doc_batch"].Properties["docs"].Items
	for _, key := range []string{"uid", "expected_revision", "body"} {
		if !slices.Contains(proposal.Required, key) || proposal.Properties[key].Type != "string" {
			t.Errorf("staging must require a string %s for each document", key)
		}
	}
	for _, tool := range []string{"list_doc_versions", "get_doc_version", "diff_doc_versions"} {
		if defs["harness."+tool] == nil || defs["agent."+tool] == nil || defs["agent."+tool].Ref != "#/$defs/harness."+tool {
			t.Errorf("%s must provide the same read input schema to both roles", tool)
		}
	}
	for _, version := range []*jsonschema.Schema{defs["DocVersionList"].Properties["versions"].Items, defs["DocVersionDetail"]} {
		if version.Properties["uid"].Type != "string" || !slices.Contains(version.Required, "version_id") {
			t.Error("published versions must expose a canonical UID and a version ID")
		}
	}
	schema := jsonschema.Schema{Schema: "https://json-schema.org/draft/2020-12/schema", Defs: defs}
	_, err = schema.Resolve(nil)
	check(t, err)
	data, err := json.MarshalIndent(schema, "", "  ")
	check(t, err)
	data = append(data, '\n')
	const path = "../docs/mcp.schema.json"
	if *updateMCPSchema {
		check(t, os.WriteFile(path, data, 0644))
	}
	want, err := os.ReadFile(path)
	check(t, err)
	if !bytes.Equal(bytes.ReplaceAll(want, []byte("\r\n"), []byte("\n")), data) {
		t.Fatal("MCP schema changed. Review docs/integration.md and regenerate with -args -update-mcp-schema")
	}
}

func checkReportExamples(t *testing.T, guide []byte, defs map[string]*jsonschema.Schema) {
	t.Helper()
	_, section, ok := bytes.Cut(guide, []byte("\n## 10. "))
	if !ok {
		t.Fatal("missing report workflow in integration guide")
	}
	section, _, _ = bytes.Cut(section, []byte("\n## "))
	seen := checkMCPExamples(t, section, defs)
	for _, tool := range []string{"stage_doc_batch", "preview_doc_batch", "diff_doc_batch", "publish_doc_batch", "get_doc_publication", "stage_doc_restore"} {
		if !seen[tool] {
			t.Errorf("missing example for %s", tool)
		}
	}
}

func checkMCPExamples(t *testing.T, section []byte, defs map[string]*jsonschema.Schema) map[string]bool {
	t.Helper()
	examples := regexp.MustCompile("(?s)```json\\s+(.*?)```").FindAllSubmatch(section, -1)
	seen := map[string]bool{}
	for _, example := range examples {
		var request struct {
			Name      string
			Arguments args
		}
		check(t, json.Unmarshal(example[1], &request))
		schema := defs["harness."+request.Name]
		if schema == nil {
			t.Fatalf("unknown MCP tool in example: %s", request.Name)
		}
		resolved, err := schema.Resolve(nil)
		check(t, err)
		if err := resolved.Validate(request.Arguments); err != nil {
			t.Errorf("%s example: %v", request.Name, err)
		}
		seen[request.Name] = true
	}
	return seen
}

// Regenerating the reference must not hide a permission or compatibility change.
func checkFixesContract(t *testing.T, defs map[string]*jsonschema.Schema) {
	t.Helper()
	for _, tool := range []string{"import_batch", "collect_artifacts_batch", "register_aliases", "rebind_artifacts", "retire_docs", "rollback_retired_docs"} {
		schema := defs["harness."+tool]
		if schema == nil || defs["agent."+tool] != nil {
			t.Fatalf("%s must be restricted to Harness", tool)
		}
		for _, name := range []string{"maintenance", "maintenance_reason", "expected_project_revision"} {
			if schema.Properties[name] == nil || slices.Contains(schema.Required, name) {
				t.Errorf("%s must accept optional %s", tool, name)
			}
		}
	}
	snapshot := defs["harness.get_retired_doc"]
	if snapshot == nil || !slices.Equal(snapshot.Required, []string{"operation_id"}) || snapshot.Properties["doc_uid"] == nil || defs["agent.get_retired_doc"] != nil {
		t.Fatal("only Harness can read a snapshot by operation_id and optional doc_uid")
	}
	doc := defs["harness.retire_docs"].Properties["docs"].Items
	review := doc.Properties["content_review"]
	if review == nil || slices.Contains(doc.Required, "content_review") ||
		!slices.Equal(slices.Sorted(slices.Values(review.Required)), []string{"decision", "expected_body_sha256", "reason"}) {
		t.Fatal("content_review must be optional and bind a decision, body hash and reason")
	}
	result := defs["Retirement"].Properties["docs"].Items
	for _, key := range []string{"body_sha256", "state", "hidden_content", "incoming_links", "artifacts", "blockers"} {
		if !slices.Contains(result.Required, key) {
			t.Errorf("missing required plan field %s", key)
		}
	}
	for name, list := range map[string]string{"EntityDetail": "link_occurrences", "Links": "results", "Diagnostics": "issues", "Validation": "issues"} {
		if defs[name].Properties[list].Items.Properties["path_hint"] == nil {
			t.Errorf("%s.%s does not expose path_hint", name, list)
		}
	}
}
