---
type: doc
id: docs/integration
project: scrolls
title: "Scrolls integration and operations guide"
status: active
tags:
  - integration
  - onboarding
  - mcp
  - agents
  - workflow
related_adrs:
  - ADR-001
  - ADR-002
  - ADR-003
  - ADR-004
  - ADR-005
  - ADR-006
  - ADR-007
created_at: 2026-12-25T21:25:00Z
updated_at: 2026-12-26T15:17:42Z
---

# Scrolls integration and operations guide

[Русский](integration.ru.md) · [First ticket](first-run.md) · [README](../README.md)

Start with section 2 to connect a client. See section 7 for MCP permissions and schemas, section 8 for error handling and section 9 for import and rollback through Harness. The [migration runbook](migration-runbook.md) covers server upgrades and the results of a test migration.

---

## 1. How Scrolls works

Three participants share the work.

| Participant | Interface | Responsibilities |
| --- | --- | --- |
| **Coordinator (`harness`)** | `POST/GET /mcp/harness` (`Bearer <harness-token>`) | Create and configure projects, prioritize and split tickets, set `ready`, `done` or `canceled`, review changes, accept, reject or supersede ADRs and change document status. |
| **AI agent (`agent`)** | `POST/GET /mcp/agent` (`Bearer <agent-token>`) | Read project context, work on tickets (`ready -> in_progress -> review` or `blocked`), maintain `## Worklog`, collect evidence (`collect_ticket_artifacts`), propose tickets (`backlog`), ADRs (`proposed`) and documents (`draft`) and edit sections. |
| **Human reviewer** | Web UI `http://127.0.0.1:8080/` (read-only with SSE) | Inspect the board, ticket cards, Worklog, screenshots, logs, scripts, ADRs, document tree, audit log and index health. |

### Storage

- Projects, epics, tickets, architecture decision records (ADRs) and documents use Markdown with YAML front matter. In each project, `aliases.yaml` stores addresses and view definitions. The `_retired/<operation_id>/` directory holds the journal and snapshots for rollback. Keep them together with the attachments and audit log.
- **SQLite and FTS5.** At startup the server synchronizes `<data-dir>/_index/index.db` with the files on disk. Stop the server before running `scrolls reindex`. To rebuild the index while the server runs, send `POST /admin/reindex` with the `harness` Bearer token.
- **Attachments.** Scrolls stores the files and `manifest.jsonl` under `<data-dir>/_artifacts/`. You can keep them outside the source repository.
- **Multiple projects.** One server can use a single `--data-dir` for several projects, each with its own `workspace_root`.

---

## 2. Build, start and connect

**Managed server from a release.** Follow the [installation examples for PowerShell and POSIX](first-run.md) and [verify the package](release.md) before extraction. Use the installed path for `start`, `status` and `stop`. To switch from `serve`, pause clients, stop the foreground process and [back up the complete store](migration-runbook.md). Confirm the original absolute directory with `install --data-dir DIR`. Check it in `status` before allowing writes. Never start both modes on this directory.

Use the effective address from `status` in steps 2.4 and 2.5. A port conflict can mean that the URL belongs to another service. Check the log and the managed instance before sending any credentials. Use `start --listen 127.0.0.1:18081` while stopped for a different port. Update the board URL and each endpoint separately. Close the terminal and verify both connections again. A reboot or logout can stop the server.

To rotate the pair, stop the managed instance, clear both token environment variables and run `start --set-tokens` from an interactive terminal. Replace each client's private Bearer token and check its tool list again. Keep `config/tokens.json` private. See [managed settings and exit codes](managed-install.md).

**Portable server or development build.** Use steps 2.1–2.3 for a foreground process.

### Step 2.1. Build the executable

Use Go 1.27 or later, Node.js and npm. CI uses Go 1.27.4 and Node.js 26.15.1. The commands below use a POSIX shell. For local commit checks, use Git 2.45 or later on `PATH`.

```bash
make web-install
make build
```

To build without Make, run these commands.

```bash
npm --prefix web ci
npm --prefix web run build
CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags "-s -w" -o scrolls ./cmd/scrolls
```

Use `make build-all` for cross-compilation after installing web dependencies. The outputs are `dist/scrolls-windows-amd64.exe`, `dist/scrolls-linux-amd64` and `dist/scrolls-darwin-arm64`.

### Step 2.2. Choose a data directory (`--data-dir`)

1. **Separate store for several projects.** Choose a directory outside the source repositories such as `$HOME/scrolls-data` or `E:/scrolls-data`. You can keep it in a separate Git repository. Scrolls creates a `.gitignore` for `_index/`, `_artifacts/` and `_proposals/` and a `.gitattributes` file for LF line endings.
2. **Store in a project directory.** Add `scrolls-data/` to the main repository’s `.gitignore` if you use `./scrolls-data`. If you intentionally track Markdown with code, exclude at least `scrolls-data/_index/`, `scrolls-data/_artifacts/` and `scrolls-data/_proposals/`. Check all files for sensitive data before you share them.

### Step 2.3. Start the server

Scrolls listens on `127.0.0.1:8080` by default. Run it where only trusted users and processes can reach the port. Other users of the same computer can reach a loopback address. Readers can access all projects on the server.

| Interface | Access | Operations |
| --- | --- | --- |
| Web UI `/` and REST `/api/v1/*` | Anyone without a token | Read projects, cards, version history, audit logs and validation errors. `POST /api/v1/resolve` checks links without writing. |
| SSE `GET /api/v1/events` | Anyone without a token | Receive change events. A project filter narrows the results. |
| `GET /api/v1/artifacts/{id}` and `…/{id}/content` | Anyone without a token | Read metadata and download the attachment. |
| `POST /admin/reindex` | `harness` Bearer token only | Rebuild the index for the entire store. |
| `/mcp/harness` | `harness` Bearer token only | Manage projects, assignments, epics, statuses, imports and publications. |
| `/mcp/agent` | `agent` Bearer token only | Make permitted edits, update the Worklog and collect attachments. Cannot set `done`, accept an ADR or run `reindex_links`. |
| CLI `validate` and `reindex` | File access, no token | Check data with an in-memory index or rebuild `_index/index.db` on disk. Stop the server before CLI `reindex`. |

MCP permissions cover every project on the server. The audit log records `actor` and `run_id`. Users with write access to the directory can change files directly. Restrict access to the directory and backups, including `projects/`, `_artifacts/`, `_audit/events.jsonl`, `_index/` and `_proposals/`. Limit `workspace_root` to the required working tree. Both roles can collect files there as attachments. Keep secrets out of the tree, text, logs and reports.

**Before changing the address**, consider that `0.0.0.0:8080`, `[::]:8080`, `:8080` and network interface addresses may enable reads from other computers. HTTP sends data and tokens without encryption. For a network address, the server warns before handling requests. The warning does not block access. Port forwarding and proxies can expose even a local address. Keep the port off untrusted networks.

Prepare two different random tokens. A missing token, an empty value or equal values after trimming whitespace prevent startup. Use environment variables for the server process. Flag values are visible on the command line. Keep the server environment separate from the clients.

For Bash, see [Start the server](../README.md#start-the-server). In a separate PowerShell session with support for `Read-Host -MaskInput`, run these commands and enter the tokens when prompted.

```powershell
try {
    $env:SCROLLS_HARNESS_TOKEN = Read-Host 'Harness' -MaskInput
    $env:SCROLLS_AGENT_TOKEN = Read-Host 'Agent' -MaskInput
    .\scrolls.exe serve --listen 127.0.0.1:8080 --data-dir "$HOME\scrolls-data"
} finally {
    $env:SCROLLS_HARNESS_TOKEN = $null
    $env:SCROLLS_AGENT_TOKEN = $null
}
```

Both examples store data in `scrolls-data` under your home directory. The default directory is `./scrolls-data` relative to the current working directory. Press `Ctrl+C` or send `SIGTERM` on Unix. Wait for the process to exit before restarting. Scrolls normally logs `server stopped cleanly`. PowerShell may omit this line when you redirect stderr.

Command-line flags override environment variables.

| Flag | Environment variable | Default | Purpose |
| --- | --- | --- | --- |
| `--listen` | `SCROLLS_LISTEN` | `127.0.0.1:8080` | HTTP address and port |
| `--data-dir` | `SCROLLS_DATA_DIR` | `./scrolls-data` | Scrolls data directory |
| `--harness-token` | `SCROLLS_HARNESS_TOKEN` | *Required* | Bearer token for `/mcp/harness` and `/admin/reindex` |
| `--agent-token` | `SCROLLS_AGENT_TOKEN` | *Required* | Bearer token for `/mcp/agent` |
| `--max-artifact-mb` | `SCROLLS_MAX_ARTIFACT_MB` | `50` | Maximum size per file in MiB. Use a positive integer. |

### Step 2.4. Check readiness

1. Open `http://127.0.0.1:8080/` in the browser.
2. Check the index and validation status.

```bash
curl -s http://127.0.0.1:8080/api/v1/health
```

### Step 2.5. Connect MCP clients

Scrolls uses **Streamable HTTP MCP** with Bearer authentication. Give each client only its own role token. These examples are templates. Use your client’s secret store to substitute the value. Keep tokens out of plain JSON, URLs and logs.

Use this template for an agent (`/mcp/agent`).

```json
{
  "mcpServers": {
    "scrolls": {
      "url": "http://127.0.0.1:8080/mcp/agent",
      "headers": {
        "Authorization": "Bearer <SCROLLS_AGENT_TOKEN>"
      }
    }
  }
}
```

For the coordinator or reviewer, use `/mcp/harness` with a separate token.

```json
{
  "mcpServers": {
    "scrolls-harness": {
      "url": "http://127.0.0.1:8080/mcp/harness",
      "headers": {
        "Authorization": "Bearer <SCROLLS_HARNESS_TOKEN>"
      }
    }
  }
}
```

> **Important.** Keep the `harness-token` away from workers. With the Agent role, a worker cannot set `done`, accept an ADR or edit acceptance criteria.

---

## 3. Start a new project

### Step 1. Initialize a repository and start Scrolls

1. Create a Git repository for the code, for example `/path/to/my-app` or `E:/Projects/my-app`, and make the first commit.
2. Use the managed server in section 2 or start `scrolls serve` as in section 2.3.

### Step 2. Create a project through `/mcp/harness`

Call `create_project` with these fields.

- `actor` identifies the coordinator, such as `"lead"` or `"harness"`.
- `run_id` identifies the session, for example `"init-001"`.
- `id` is a lowercase project slug such as `"my-app"`.
- `prefix` is the uppercase ticket prefix. For `"APP"`, the first two tickets are `APP-001` and `APP-002`.
- `title` is the display name.
- `workspace_root` is the **absolute path** to the repository root. You need it to collect files with `collect_ticket_artifacts`.
- `body` gives a short Markdown description of the goals, stack and system boundaries.

### Step 3. Record initial architecture decisions

Use `/mcp/harness`.

1. Use `create_adr` to record decisions about the stack, storage, API contracts and tests. Each starts as `proposed`.
2. Use `accept_adr` for agreed decisions. Pass the revision from `create_adr` as `expected_revision`. The text of the accepted ADR is immutable.

### Step 4. Create basic documentation

On `/mcp/harness`, use `create_doc` with `status: "active"`.

- `docs/architecture` describes the repository, components and data flows. Include `related_adrs: ["ADR-001", ...]`.
- `docs/conventions` describes code, test, build and commit conventions.

### Step 5. Prepare the first tickets

On `/mcp/harness`, call `create_ticket` for each task.

- Set `priority` (`low`, `medium`, `high` or `critical`), `labels` and `related_adrs`.
- Set the order with `depends_on`. Scrolls checks the dependency graph for cycles.
- Set `requires_evidence: true` when the task requires screenshots, test results, migration reports or benchmarks.
- Put the goal, context and **acceptance criteria** in `body`. Scrolls adds `## Worklog` automatically.
- Use `status: "ready"` for work that can start now and `backlog` for the rest.

### Step 6. Add rules to `AGENTS.md`

Copy the template in section 5 to `AGENTS.md` at the repository root. Replace `project-slug` and `PREFIX` with your values.

### Step 7. Start the first agent

Give the agent MCP access to `/mcp/agent` and a task.

> Read the `my-app` project context in Scrolls. Take `APP-001`, implement the change, check its acceptance criteria and move it to `review`.

Follow progress at `http://127.0.0.1:8080/tickets`.

---

## 4. Adopt Scrolls in an existing project

### Step 1. Prepare Git and the server

1. Choose `--data-dir` outside the repository or add `./scrolls-data` to `.gitignore`.
2. Put `git` on `PATH` so that `collect_ticket_artifacts` can check whether Git tracks a file before moving it.
3. Use the managed server or start `scrolls serve`. Connect `/mcp/harness` and `/mcp/agent`.

### Step 2. Register the project

On `/mcp/harness`, call `create_project`. Set `workspace_root` to the absolute path of the existing repository.

> **Tip.** Reuse an established ticket prefix from Jira or Linear in `prefix` so the team and agents recognize it.

### Step 3. Transfer context and history

Use `/mcp/harness` to bring over multiple ID series, closed tasks, chains of ADRs, diagrams and mockups.

1. **Repeatable batch import (`import_batch`).**
   - Import `epics`, `adrs`, `docs` and `tickets` with historical statuses in one call. Use `bindings` to map addresses to existing UIDs and `assignments` to assign tickets to epics.
   - Keep old identifiers with the pair `external_source` (for example `"legacy"`) and `external_id` (for example `"EXT-001"`). A retry after interruption returns existing records without duplicates or extra `SEQ` numbers. Find them with `list_entities(external_source, external_id)`.
   - In `depends_on`, `related_adrs` and `supersedes`, refer to another item in the same batch by its old `external_id` or `ref`. Scrolls sorts ADRs in dependency order, checks for cycles and returns `id_map`.
   - Harness can supply historical RFC3339 dates (`created_at`, `updated_at`) and `worklog` entries, including `timestamp` and `entry_actor` for `append_ticket_worklog`. The audit log `_audit/events.jsonl` records the actual import time.
   - Request a plan with `dry_run: true`. Check `conflicts`, `mappings`, `link_summary` and `expected_file_targets`. To apply, pass `plan_id` as in section 9.
   - Use `link_adr_supersede` to connect two previously independent ADRs. The older one becomes `superseded`.
2. **Document and ADR attachments (`collect_entity_artifacts`).**
   - Attach diagrams, mockups and reports by UID, for example `<project>:doc:docs/...`, `<project>:adr:ADR-NNN` or `<project>:ticket:<PREFIX>-NNN`.
   - Harness can attach historical files to `accepted` ADRs without changing the text or SHA-256 revision of the `.md` file.
   - Embed images with `![Architecture](artifact:art_...)` in Markdown. Click to enlarge in the browser. To show a reference, use `[artifact:art_...]`.
3. **Integrity check (`validate_project`).**
   - Use `rescan: true` after import to check files, attachments, dependency cycles, links, symmetric ADR references and unique external IDs in memory through MCP.

### Step 4. Check attachment handling in the Git repository

- Save temporary screenshots, test logs, scripts and reports as **untracked** files under `workspace_root`. With `mode: "move"`, `collect_ticket_artifacts` copies them into `_artifacts/`, computes SHA-256, records a link in `## Worklog` and removes the originals.
- For files **tracked by Git**, use `mode: "copy"`. A move fails with `PRECONDITION_FAILED` to protect the original.

### Step 5. Add `AGENTS.md` and run a pilot

1. Add the rules in section 5 to `AGENTS.md` or your agent’s system instructions.
2. Take one ticket through `ready` → `in_progress` → `Worklog` and `artifacts` → `review` → `done`.
3. Call `validate_project` with `rescan: true` and check every result page.

---

## 5. Templates for `AGENTS.md`

### 5.1. Worker rules (`/mcp/agent`)

Copy the block into `AGENTS.md` in the target repository. Replace `<project-slug>` and `<PREFIX>`.

```markdown
## Scrolls tracker and knowledge base (MCP)

Keep tasks, architecture decisions (ADRs), documentation and evidence in **Scrolls** under project `<project-slug>` with ticket prefix `<PREFIX>`.

### 1. General rules
- **Use MCP only.** Use Scrolls tools for all changes to `scrolls-data/` to keep locks, audit records and the SQLite index consistent.
- **Identify calls.** For every write, provide a stable `actor` (agent name or role) and the current session’s `run_id`.
- **Optimistic locking.** Before an edit, get the current revision from `get_entity` or `list_entities`. Supply it as `expected_revision`.
  - On `CONFLICT`, read the entity again with `get_entity`, reconcile changes and retry with `current_revision`.
  - On `INDEX_DIRTY` with `disk_saved: true`, do not repeat the write. Save the response, wait for the index to catch up and check the content and revision through `get_entity`. Stop and notify the coordinator on a mismatch.
- **UID format.** Use `<project>:<type>:<local_id>`, for example `<project-slug>:ticket:<PREFIX>-001`, `<project-slug>:adr:ADR-001` or `<project-slug>:doc:docs/architecture`.

### 2. Start a task
1. Use `get_project_context` for accepted ADRs, open tickets and documents. Read the ticket with `get_entity`.
2. Use `search` and `list_entities` to find the relevant documents.
3. Follow `accepted` ADRs. Their text is immutable. Record any conflict with a task in the ticket and propose a new ADR.

### 3. Ticket workflow for `agent`
- **Take a ticket.** Check `assignee` in `get_entity`. Report any conflict with the assignment to the coordinator. Call `update_ticket_status` to move the ticket from `ready` to `in_progress`. The `actor` identifies the caller. A status change preserves the assignment, including an empty one. For unmet dependencies (`depends_on`), the server returns `PRECONDITION_FAILED` and a list of blocking tickets. Wait for those dependencies.
- **Report a blocker.** Describe the cause with `append_ticket_worklog`. Move to `blocked`, then back to `in_progress` when the blocker clears.
- **New tasks and defects.** Use `create_ticket` in `backlog`. An agent cannot create a ticket with an active status.
- **Submit for review** (`in_progress -> review`).
  1. Use `append_ticket_worklog` to add a structured summary to `## Worklog`. Describe changes, commands, tests, results and known limits.
  2. For `requires_evidence: true`, use `collect_ticket_artifacts` to add evidence. Check existing files with `list_ticket_artifacts`.
  3. Move the ticket to `review` with `update_ticket_status`.
- **Role limits.** Only `harness` can set `done`, change fields (`update_ticket_fields`) or edit the description (`update_ticket_body`).

### 4. Collect evidence with `collect_ticket_artifacts`
- Create temporary screenshots, logs, reports and scripts as **untracked** files under `workspace_root`. Use `mode: "move"` (the default) to transfer them to the vault.
- For files tracked by Git, use `mode: "copy"`. A move fails with `PRECONDITION_FAILED`.
- Supply `caption` and `kind` (`screenshot`, `script`, `log`, `report`, `archive` or `other`).

### 5. ADRs and documents
- Use `create_adr` to propose an ADR (`proposed`). Use `update_proposed_adr` to revise it. Only `harness` can accept (`accept_adr`), reject (`reject_adr`) or supersede (`supersede_adr`) a decision.
- Use `create_doc` with `doc_id` in the form `docs/<slug>`. Agents can create only `draft` pages.
- Use `update_doc_section` with an exact H2 or H3 heading, or use `append_doc`. Check for duplicate headings on `AMBIGUOUS_SECTION`.
- Use `replace_doc_body` only for `draft` pages.
```

### 5.2. Additional rules for a coordinator or reviewer (`/mcp/harness`)

For a separate coordinating agent connected to `/mcp/harness`, include these rules in its instructions.

```markdown
## Scrolls coordinator rules for `harness`

- **Prepare tickets.** Use `update_ticket_status` to move a ticket from `backlog` to `ready` only after defining acceptance criteria, `depends_on`, `related_adrs` and `requires_evidence`.
- **Assign work.** Check `assignee` before handoff. Assign a new ticket in `create_ticket` or `import_batch.tickets[]`. For an existing unassigned ticket, set `assignee` with `update_ticket_fields`. Keep an existing assignment unless the team agrees to change it.
- **Edit tickets.** Use `update_ticket_fields` for metadata and `update_ticket_body` for the description. Scrolls preserves `## Worklog`.
- **Review tickets** (`review`).
  1. Call `get_entity` and `list_ticket_artifacts`. Check `## Worklog` and the evidence.
  2. If the work meets the acceptance criteria, move to `done`.
  3. If changes are needed, add specific feedback with `append_ticket_worklog` and return the ticket to `in_progress`.
- **Manage ADRs.** Use `accept_adr` or `reject_adr` for a `proposed` decision. To change an accepted decision, use `supersede_adr`. The old ADR becomes `superseded`. Each ADR links to the other.
- **Publish documents.** After review, use `set_doc_status` to change `draft` to `active` or mark an outdated page as `deprecated`.
```

---

## 6. Typical workflow

```mermaid
flowchart LR
    H1["Harness: create_ticket (ready, assignee)"] --> A1["Agent: get_project_context + get_entity"]
    A1 --> A2["Agent: update_ticket_status (in_progress)"]
    A2 --> A3["Agent: implement and test"]
    A3 --> A4["Agent: collect_ticket_artifacts + append_ticket_worklog"]
    A4 --> A5["Agent: update_ticket_status (review)"]
    A5 --> H2{"Harness / Human: review"}
    H2 -->|"Pass"| H3["Harness: update_ticket_status (done)"]
    H2 -->|"Changes"| H4["Harness: append_ticket_worklog + status (in_progress)"]
    H4 --> A3
```

If a ticket has no assignee, Harness assigns it before handoff. For example, to assign `APP-003` in project `demo`, substitute the revision from `get_entity`.

```json
{
  "name": "update_ticket_fields",
  "arguments": {
    "project": "demo", "ticket_id": "APP-003",
    "actor": "coordinator", "run_id": "handoff",
    "expected_revision": "<revision>", "assignee": "worker"
  }
}
```

Check `assignee` in the response. Use the new revision for the next write. On `CONFLICT`, read the ticket again and check whether another user assigned it. Omitting `assignee` in `update_ticket_fields` preserves the current value. An empty string clears it and another name replaces it. An unassigned ticket has `assignee: null` in Markdown. The field can be absent in `get_entity` and `list_entities`.

---

## 7. MCP contract

Open a Streamable HTTP session for your role. After `initialize` and `notifications/initialized`, call `tools/list` and `resources/templates/list`. Follow `nextCursor` to the end of both lists. The test server exposes 57 tools for `harness` and 28 for `agent`. Both roles have 7 resource templates.

### Read the schemas

The [request and response schemas](mcp.schema.json) use JSON Schema Draft 2020-12. The root is a catalog. Select a definition from `$defs` with `$ref`. For example, `mcp.schema.json#/$defs/harness.import_batch` describes `params.arguments` and `mcp.schema.json#/$defs/Import` describes the parsed response. The last column in each table explains additional checks beyond field types.

- Use `<role>.<tool>` for input. The definitions come from `tools/list` on both endpoints. Identical schemas share a definition. The `agent.create_ticket` schema has no `epic_id`. Status and historical field restrictions apply even when schemas match.
- For `tools/call`, supply `params.name` and `params.arguments`. The server sends JSON as a **string** in `result.content[0].text`. Check `result.isError`, then parse the string once. Use `DomainError` on failure or the schema in the Response column on success. The server does not advertise `outputSchema`. Response schemas come from the types the handlers serialize.
- Include `actor` and `run_id` in each write. For an edit, take `revision` from a fresh card. Entity, project and registry revisions are independent. Use RFC 3339 for dates. Only `harness` can set historical dates, import a Worklog or supply a different entry author.
- All writes in the tables below except `reindex_links` accept `dry_run: true`. On success, validate `DryRunEnvelope` and then its `result` against the tool’s response schema. Preview leaves files and counters unchanged. Omit `dry_run` or set it to `false` to write.

This is a complete JSON-RPC read request.

```json
{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_aliases","arguments":{"project":"demo"}}}
```

A project without a registry returns a response like this.

```json
{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"{\"revision\":\"\",\"aliases\":[]}"}]}}
```

For rollback, see [harness.rollback_retired_docs arguments](mcp.schema.json#/$defs/harness.rollback_retired_docs). Supply `actor`, `run_id` and `operation_id`. Scrolls identifies the project from the stored operation. You can include `project` for verification. A mismatch returns `VALIDATION_ERROR` with reason `wrong_project`. For an archived project, add `maintenance: true`, `maintenance_reason` and `expected_project_revision` as in section 9.3.

After parsing the text, check a successful preview against `DryRunEnvelope`. For the rollback example, the nested `result` must match `mcp.schema.json#/$defs/Rollback`.

```json
{
  "type": "object",
  "required": ["dry_run", "persisted", "result"],
  "additionalProperties": false,
  "properties": {
    "dry_run": {"const": true},
    "persisted": {"const": false},
    "result": {"type": "object"}
  }
}
```

### Read and diagnose

| Tool | harness | agent | Response | Arguments and result |
| --- | --- | --- | --- | --- |
| `get_project_context` | yes | yes | `ProjectContext` | `project`. Summary, `active_epics` and `unassigned_epic_ticket_count`. |
| `get_epic_context` | yes | yes | `EpicContext` | `project`, `epic_id`. Goal, criteria, progress, links and materials. Pass each list’s `next_cursor` in the matching field of `cursors`. |
| `list_entities` | yes | yes | `EntityList` | `entities[]` without bodies. Filter by project, type, status, priority, assignee, label, external key or epic. `query` matches an exact address. `needs_verification: true` selects tickets with commits that lack a current successful test report. |
| `get_entity` | yes | yes | `EntityDetail` | `uid` accepts a UID or URI. For an old path, include `project` and, if necessary, `source_uid`. Check `view` for a view. |
| `list_doc_versions` | yes | yes | `DocVersionList` | Use the canonical document `uid`. The current version comes first (`current: true`). Use `next_offset` as `offset` for the next page. |
| `get_doc_version` | yes | yes | `DocVersionDetail` | For `uid` and `version_id`, get version details, `doc` and full `markdown` including YAML. |
| `diff_doc_versions` | yes | yes | `DocVersionDiff` | Compare `from_version_id` to `to_version_id` for one `uid`. `added`, `removed` and `metadata` cover all pages. While `has_more` is `true`, set `offset` to `next_offset`. |
| `search` | yes | yes | `SearchResults` | `query`. Full-text and address search. Read `results[]`. |
| `list_ticket_artifacts` | yes | yes | `ArtifactList` | `project`, `ticket_id`. Ticket attachments. |
| `list_ticket_commits` | yes | yes | `TicketCommitList` | `project`, `ticket_id`. Link history, dates, descriptions, changed paths, command to inspect the commit, `verification` summary and `verifications` history. See the examples in [English](ticket-commits.md) and [Russian](ticket-commits.ru.md). |
| `list_entity_artifacts` | yes | yes | `ArtifactList` | Owner `uid`, including `demo:project:demo`. Read `artifacts[]`. |
| `list_aliases` | yes | yes | `Aliases` | `project`. Returns `revision`, `aliases` and optional `views`. Filter by `external_source`, `prefix`, `path` or `target_uid`. |
| `resolve_links` | yes | yes | `Links` | `project`, `links[]` with `raw` and optional `kind`. Set `source_uid` for relative links. `results[]` follows input order. |
| `list_broken_links` | yes | yes | `Diagnostics` | Filter by `project`, `source_uid`, `kind`, `reason` or `severity`. Levels are `error`, `warning` and `info`. |
| `validate_project` | yes | yes | `Validation` | Omit `project` to check the entire store. The default `rescan: true` builds a separate in-memory index. Set it to `false` to check the working index. |

Use `limit` and `offset` for `search` and `list_entities`. Choose either `epic_id` or `without_epic: true`. Epic progress is `done / (total - canceled)` or `null` for a zero denominator. Completing the last ticket leaves the epic open.

For diagnostics, pass `next_cursor` as `cursor` with the same filters until `truncated` is `false`. Pages default to 100 entries with a limit of 1,000. The counts `total`, `occurrences`, `sources`, `unique_targets`, `errors`, `warnings` and `info` cover all matching records. Do not add them across pages. A result of `valid: true` means no errors. Check `skipped_checks` separately.

Required link errors (`error`) appear first, followed by warnings (`warning`) and informational entries (`info`). For `unresolved_hint`, check `severity`. An unmatched path to a specific document, ticket, ADR or epic produces a warning. Another technical path usually has level `info`. Both have `broken: false`.

Compare `errors` in a full check with `list_broken_links` filtered by `severity: "error"`. For `unique_targets`, first filter the full check by the same severity and group by target. Repeating a link on another line adds an occurrence. At the same revision, compare `source_uid`, `line`, `col`, `target_uid`, `fragment` and `reason` with `link_occurrences` in `get_entity` and the source page resource. The second UID component gives the target type.

### How Scrolls selects a target

In plain text, Scrolls checks short ticket numbers against the project prefix. Other prefixes require an unambiguous `external_id` or an alias scoped to the source. Technical terms such as SHA-256 alone do not create tickets. Scrolls always checks `ADR-…`, `EPIC-…` and explicit URIs. For `ambiguous_target`, inspect `candidates` and register an exact alias for the source. Matching text in another project does not select a target.

Supply `source_uid` for a relative Markdown link. If the original directory is unknown, `invalid_path` may include `path_hint`. Check the original path, read a fresh revision with `get_entity` and supply `uid`, `source_path` and `expected_revision` in `import_batch.bindings` as in section 9.2. Check both link directions. Leave old Worklog entries intact. A `workspace_path` without a leading `./` or `../` starts at the root. If a path leaves the root, correct the link.

Duplicate Markdown headings get suffixes `-1`, then `-2`. Use `<a name="part"></a>` or `<a id="part"></a>` with a single quoted attribute for an explicit target. The first match wins. Code blocks declare no targets. The interface does not execute arbitrary HTML. Scrolls decodes URL fragments once. In a `text/html` attachment, `#chat` and `#general` can denote states of one file. Scrolls stores these in `fragment` without checking headings and safely shows the source text.

After searching the index, Scrolls checks the path without its fragment under the project’s absolute `workspace_root`. A file or directory match returns `resolved_by: "workspace"` and `target_type: "workspace"`. It has no UID and grants no file access. The directory can contain files outside Git. After a disk change, use `reindex_links` to refresh stored results.

For an attached JSON Schema, Scrolls checks definition names in top-level `$defs` and `definitions`. Escape a tilde as `~0` and a slash as `~1`. A JSON filename with a fragment in document text resolves relative to `source_path`. For example, `mcp.schema.json#/$defs/Import` points to `Import` in an adjacent attachment. A missing definition in an existing attachment gives `missing_fragment`.

### Projects, epics and tickets

| Tool | harness | agent | Response | Conditions |
| --- | --- | --- | --- | --- |
| `create_project` | yes | no | `Project` | `id`, `prefix`, `title`. For file collection, set an absolute `workspace_root` on the server. |
| `update_project` | yes | no | `Project` | Edit `title`, `workspace_root` and `body`. |
| `set_project_status` | yes | no | `Project` | `active`, `paused`, `archived`. A pause blocks Agent writes. See section 9 for an archive migration. |
| `create_epic` | yes | no | `Epic` | Starts as `planned`. Use `import_batch` for historical statuses. |
| `update_epic` | yes | no | `Epic` | Edit the title, body and links. An empty list clears links of that kind. |
| `update_epic_status` | yes | no | `EpicStatus` | `active` requires a goal and criteria. `done` requires complete dependencies, at least one `done` ticket and no open tickets. Supply `reason` to cancel or reopen. |
| `create_ticket` | yes | yes | `Ticket` | Agent can create only `backlog` tickets without `epic_id`. Even `null` is forbidden. Harness can set the status and epic. |
| `update_ticket_fields` | yes | no | `Ticket` | Set `epic_id` to assign, pass `null` to clear or omit to preserve. Closed epics have protected membership. |
| `update_ticket_body` | yes | no | `Ticket` | Replace the description before the Worklog. |
| `update_ticket_status` | yes | yes | `Ticket` | Agent can use `ready → in_progress`, `in_progress ↔ blocked` and `in_progress → review`. |
| `append_ticket_worklog` | yes | yes | `Ticket` | Append `body` to the history. Only Harness can set `timestamp` and override the author with `entry_actor`. |
| `link_ticket_commits` | yes | yes | `Ticket` | Link `commits[]` by full `commit_id` from local Git at `workspace_root`. Use `replaces[]` for previous links. Supply the ticket’s `expected_revision`. |
| `record_ticket_verification` | yes | yes | `Ticket` | Record a run and append a Worklog entry. Supply `expected_revision`, `tested_commit`, `covered_commits[]`, `scope`, `outcome` and `worktree`. An optional `artifact_id` must belong to the ticket. |
| `collect_ticket_artifacts` | yes | yes | `TicketFiles` | `project`, `ticket_id`, `expected_revision`, `items`. Returns the updated ticket and attachments. |
| `collect_entity_artifacts` | yes | yes | `EntityFiles` | `entity_uid`, `items`. Agent can use tickets, `proposed` ADRs and `draft` or `active` pages. Both single-owner collection tools default to `move`. |

### ADRs and documents

| Tool | harness | agent | Response | Conditions |
| --- | --- | --- | --- | --- |
| `create_adr` | yes | yes | `ADR` | Agent creates `proposed` decisions. Harness can also create `accepted` or `rejected` decisions. |
| `update_proposed_adr` | yes | yes | `ADR` | Edit the title or body only in `proposed`. |
| `accept_adr` | yes | no | `ADR` | Accept a proposal. |
| `reject_adr` | yes | no | `ADR` | Reject a proposal. |
| `supersede_adr` | yes | no | `Supersession` | `old_adr_id`, `expected_revision` and `title`. Creates a replacement. Returns `old_adr` and `new_adr`. |
| `link_adr_supersede` | yes | no | `Supersession` | Link existing ADRs by `old_adr_id`, `new_adr_id`, `expected_old_revision` and `expected_new_revision`. |
| `create_doc` | yes | yes | `Doc` | `doc_id` starts with `docs/`. Agent can create only `draft`. |
| `update_doc_section` | yes | yes | `Doc` | `heading` and `content` for one H2 or H3 section in `draft` or `active`. |
| `append_doc` | yes | yes | `Doc` | Append `content` to a `draft` or `active` page. |
| `replace_doc_body` | yes | yes | `Doc` | Agent can replace a draft body. Harness can also replace an active page body. |
| `set_doc_status` | yes | no | `Doc` | Change status between `draft`, `active` and `deprecated` subject to transition rules. |
| `stage_doc_batch` | yes | no | `DocBatch` | Save a group of proposals without publishing. Supply `project`, `batch_id` and `docs`. Each item contains `uid`, `expected_revision` and `body`. |
| `stage_doc_restore` | yes | no | `DocBatchPlan` | Prepare a separate batch and preview changes. Give `project`, a new `batch_id` and one source. For a page, give `uid`, `version_id` and `expected_revision`. For a publication, give `source_operation_id`. |
| `get_doc_batch` | yes | no | `DocBatch` | Use `project` and `batch_id` to read batch status, revision and contents with hashes and without bodies. |
| `preview_doc_batch` | yes | no | `DocBatchPlan` | Check the entire batch by `project` and `batch_id` without writing. Use `decisions` for text removals. |
| `diff_doc_batch` | yes | no | `DocBatchDiff` | To inspect one page, give `project`, `batch_id`, `batch_revision` from the plan and `uid`. |
| `publish_doc_batch` | yes | no | `DocPublication` | Supply `project`, `batch_id`, `operation_id`, `plan_id` and the same `decisions` you used for the ready plan. |
| `get_doc_publication` | yes | no | `DocPublication` | Read the publication result from the audit log by `project` and `operation_id`. |
| `cancel_doc_batch` | yes | no | `DocBatch` | Supply `project`, `batch_id` and the batch revision as `expected_revision`. |

Harness chooses `batch_id` (1 to 128 UTF-8 bytes without leading or trailing whitespace). Use one key within a project for all groups. Each call accepts up to 100 distinct UIDs of `draft` or `active` pages. The JSON arguments must fit in 4 MiB. Filters, wildcards and prefixes are invalid. One invalid item rejects the entire group. For a preview of staging or cancellation, set `dry_run: true`.

Use the complete Markdown body without YAML in `body`. An empty string proposes clearing the text. Scrolls converts CRLF and CR to LF, removes leading and trailing LF characters and computes `body_sha256` from the remaining UTF-8 bytes. If you lose a reply, repeat the same group or call `get_doc_batch`, even after a restart. To correct a proposal, put the returned `proposal_revision` into `expected_proposal_revision` on the item in `docs`. If the page changed, read it again with `get_entity`, reconcile the edit and explicitly supply the new `expected_revision`. A change to the text, base revision or membership changes the batch `revision`. Check the plan again.

Before publication, proposals live separately in `<data-dir>/_proposals/` outside page history. Cancellation replaces the batch file and its texts with a `canceled` record that retains identifiers and revisions indefinitely. Choose a new `batch_id` for new proposals.

In `preview_doc_batch`, check `ready` and `docs`. The `state` can be `changed`, `unchanged` or `conflict`. The counts `added` and `removed` refer to lines. Use `diff_doc_batch` for the full diff. An entry with `kind: remove` identifies a removed line by `old_line`. Set `limit` to 1 through 1,000 lines including context (default 100). While `has_more` is `true`, supply `next_offset` as `offset` with the same UID and batch revision. Repeat the preview if the batch or source page changes.

The `empty` field marks an empty result. Check `sections` for sections that disappeared (`removed`), lost their content (`emptied`) or changed names (`renamed`). For each `needs_decision: true`, correct the proposal or add a record in `decisions` with `uid`, `expected_revision`, `body_sha256` from the plan and the reason for deletion in `reason`. Repeat the preview with all decisions. They contribute to `plan_id` along with the project, batch revision, membership, link check results and page revisions. Preview does not save decisions.

Check `links` for `removed` links, including references to evidence. The field `source_uid` identifies the source. The server checks all proposed texts together, including inbound links to anchors from other projects. It distinguishes `existing_issue`, `resolved_issue` and `new_issue`. A new error with `broken: true` blocks the entire batch regardless of `decisions`. When you rename an anchor, update all links that refer to it.

For publication, choose an `operation_id` unique within the project (1 to 128 UTF-8 bytes without leading or trailing whitespace). Pass the plan ID with `ready: true` to `publish_doc_batch`. Scrolls checks the entire batch again. On conflict, check `entity_uid` and `reason`, fix the cause and repeat the preview. If the index has a pending edit, the server returns `PRECONDITION_FAILED` with reason `index_pending` before writing. Wait for the index to catch up and retry. With `dry_run: true`, revisions and version IDs are provisional because they depend on the write time.

After publication, `get_doc_batch` returns `status: published` and `operation_id`. You can no longer edit or cancel the batch. The `docs` field in `DocPublication` lists only changed pages. For each UID it maps `previous_version_id` and `previous_revision` to `version_id` and `revision`. When all texts match, the list is empty. Scrolls saves the operation result without adding versions or page change events.

After a lost response, call `get_doc_publication` or repeat the original call with the same arguments, including `actor` and `run_id`. A retry with different data returns `CONFLICT`. An `INDEX_DIRTY` error with `disk_saved: true` means Scrolls has saved the publication. Use `operation_id` to get the result. Until background recovery completes, page reads, search, history and link checks return `PRECONDITION_FAILED` with reason `index_pending`. For an immediate rebuild, use `reindex_links`.

#### Restore previous text

Call `stage_doc_restore` with `dry_run: true` to preview the plan without writing. For one page, select a version from `list_doc_versions` and supply the current revision from `get_entity`. For a batch, set `source_operation_id` to a successful publication ID. Scrolls takes previous bodies only for the pages that publication changed. An empty list returns `PRECONDITION_FAILED` with reason `no_changes`. If a single version or revision on the list has changed, Scrolls rejects the whole batch with `CONFLICT`.

Repeat the call without `dry_run` to save proposals. Check them with `diff_doc_batch`. If necessary, provide decisions to `preview_doc_batch`. You cannot edit a restore batch with `stage_doc_batch`. To restore one page after another edit, review its text and request a new plan with a different `batch_id` and an explicit `expected_revision`.

Send the ready plan to `publish_doc_batch` with a new `operation_id`. Scrolls preserves the current status, addresses, metadata and attachment owners. For each changed body, it adds a version and updates the modification time. The history and publication result include `source_version_id` and, for a batch restore, `source_operation_id`. Intermediate versions remain available.

### Migration and maintenance

| Tool | harness | agent | Response | Conditions |
| --- | --- | --- | --- | --- |
| `register_aliases` | yes | no | `RegistryUpdate` | Use `expected_revision` from `list_aliases`, including `""` for a new registry. Supply `aliases` or `views`. Check `incoming_links`, `changed` and `revision`. |
| `reindex_links` | yes | no | `Reindex` | Rebuild all projects. `project` limits only `before` and `after` counts. No `dry_run`. |
| `import_batch` | yes | no | `Import` | One project per call. Check `conflicts` even after a successful preview. |
| `collect_artifacts_batch` | yes | no | `Collection` | `groups[]` by owner. Defaults to `copy`. Can return partial results. |
| `rebind_artifacts` | yes | no | `Operation` | `owner_uid` with `expected_revision`, `new_owner_uid` with `expected_owner_revision` and `artifact_ids`. Keep both owners in one project. Keep the last required piece of evidence on its ticket. |
| `retire_docs` | yes | no | `Retirement` | Find candidates, plan an explicit list of pages and apply it with a checksum. |
| `get_retired_doc` | yes | no | `Doc` | Read a snapshot by `operation_id` without rollback. For multiple pages, specify `doc_uid`. Read saved text from `body` and the original revision from `revision`. The snapshot remains available after rollback. |
| `rollback_retired_docs` | yes | no | `Rollback` | Undo one `retire_docs` operation by `operation_id`. Reverse a separate `rebind_artifacts` with a new, opposite binding and fresh revisions. |

### Read-only resources

For `resources/read`, supply `params` such as `{"uri":"scrolls://projects/demo/epics/EPIC-001"}`. Parse the JSON in `result.contents[0].text` with MIME type `application/json`. For a retired page, the result describes the final redirect target.

| Template | harness | agent | Response | Contents |
| --- | --- | --- | --- | --- |
| `scrolls://projects/{project}` | yes | yes | `EntityDetail` | Project card. |
| `scrolls://projects/{project}/tickets/{id}` | yes | yes | `EntityDetail` | Ticket with history and attachments. |
| `scrolls://projects/{project}/epics/{id}` | yes | yes | `EntityDetail` | Epic. Use `get_epic_context` for paginated membership. |
| `scrolls://projects/{project}/adr/{id}` | yes | yes | `EntityDetail` | Decision and supersession links. |
| `scrolls://projects/{project}/docs/{+slug}` | yes | yes | `EntityDetail` | For `docs/guide/start`, substitute `guide/start`. |
| `scrolls://projects/{project}/artifacts/{artifact_id}` | yes | yes | `EntityDetail` | `artifact_id`, `owner_uid`, `rel_source`, `sha256`, `size_bytes`, `content_url` and other metadata. Download bytes from `content_url`. |
| `scrolls://projects/{project}/views/{view_id}` | yes | yes | `ViewDetail` | `canonical_uri`, `view_id`, `kind`, `revision` and current `uids` without a card wrapper. |

In `register_aliases.views[]`, set `view_id`, `kind` (for example `gallery`, `materials` or `registry`) and exactly one membership option, either a nonempty ordered `uids` list or a `filter`. Scrolls evaluates filters for `type`, `status`, `tag`, `owner_uid`, `rel_source_prefix` and `source_uid` at read time. A view consumes no document ID.

An alias address consists of `raw` and `scope_source` (default `*`). For `add`, supply one target, either `target_uid` or `view_uri`. For `replace`, add the previous target as `previous_target_uid` or `previous_view_uri`. For `remove`, omit the new target. Check relative paths in their actual source context, especially when projects share external IDs.

## 8. Errors and recovery

HTTP 401 indicates a missing or invalid token. HTTP 403 indicates a token for the other role. Handle JSON-RPC errors, such as an unknown tool or unavailable resource, before reading `result`. A tool error has `isError: true`. Even after a successful `collect_artifacts_batch` call, check each group and file for `error`.

### DomainError

```json
{
  "type": "object",
  "required": ["code", "message"],
  "additionalProperties": false,
  "properties": {
    "code": {"enum": ["CONFLICT", "NOT_FOUND", "AMBIGUOUS_SECTION", "FORBIDDEN",
      "INVALID_TRANSITION", "IMMUTABLE_ENTITY", "PRECONDITION_FAILED",
      "VALIDATION_ERROR", "INDEX_DIRTY", "INTERNAL_ERROR"]},
    "message": {"type": "string"},
    "details": {
      "type": "object",
      "properties": {
        "reason": {"type": "string"}, "field": {"type": "string"},
        "disk_saved": {"type": "boolean"}, "new_revision": {"type": "string"},
        "current_revision": {"type": "string"}, "operation_id": {"type": "string"},
        "blocking_uids": {"type": "array", "items": {"type": "string"}}
      }
    }
  }
}
```

Read `code` and, when present, `details.reason`. The `message` field is for people. A revision conflict may give only `entity_uid` and `current_revision`. Epic write errors include `reason` and `blocking_uids`. The list can be empty.

| Code | Causes and actions |
| --- | --- |
| `CONFLICT` | Read the entity, project or registry again on `revision_conflict`, `project_revision_mismatch` or `aliases_revision_mismatch`. Make a new plan on `stale_plan`. Compare `conflicts[].fields` on `external_mismatch`. For `alias_conflict` or `ambiguous_target`, check scope, previous target and `candidates`. |
| `NOT_FOUND` | Check `target`, project and UID. Use `resolve_links` for old addresses. Collection groups can return `not_found`. |
| `AMBIGUOUS_SECTION` | Compare `heading` and `occurrences`. Select a unique heading. |
| `FORBIDDEN` | For `role_not_allowed` or `maintenance_not_allowed`, check role, tool and permitted fields. |
| `INVALID_TRANSITION` | Compare `from`, `to` and `allowed`. Give a reason when you reopen or cancel an epic. |
| `IMMUTABLE_ENTITY` | Check `entity_uid` and `status`. Create a replacement ADR or use Harness to change the document status. |
| `PRECONDITION_FAILED` | Address the cause in the next table. For dependencies, check `blocking_uids` or `blocking_items`. |
| `VALIDATION_ERROR` | Correct `details.field`. For a write without maintenance support, `maintenance: true` gives `maintenance_not_allowed`. Check section 9.3. Other reasons include `empty`, `invalid_json`, `invalid_timestamp`, `invalid_status`, `duplicate_ref`, `ambiguous_ref`, `wrong_project`, `invalid_cursor`, `explicit_selection` and `plan_required`. Restart pagination after a stale cursor. |
| `INDEX_DIRTY` | On `disk_saved: true`, pause writes and follow the checks below. |
| `INTERNAL_ERROR` | Transport or storage error. Save `run_id` and the response. Verify the actual state before retrying. |

| Common reasons for rejection | Action |
| --- | --- |
| `project_paused`, `project_archived`, `project_not_archived` | Check the status. Use `maintenance` only for archived projects. |
| `plan_required`, `maintenance_status_change` | Get an import plan. Keep existing ADR statuses unchanged during archive maintenance. |
| `unmet_dependencies`, `worklog_required`, `evidence_required` | Complete dependencies, add a Worklog entry or keep verified evidence on the ticket. |
| `epic_description_required`, `epic_closed`, `epic_reopen_blocked`, `done_ticket_required`, `epic_completion_blocked` | Check the goal, criteria, membership and dependencies with `get_epic_context`. |
| `already_superseded`, `already_supersedes`, `successor_required` | Check both sides of the ADR replacement. |
| `workspace_root_not_configured`, `workspace_root_unavailable`, `outside_workspace`, `symlink_escape`, `git_dir_forbidden`, `data_dir_forbidden` | Check the root and source path. Leave internal directories in place. |
| `tracked_git_file_cannot_be_moved`, `hash_mismatch`, `missing_blob`, `file_too_large` | Use `copy` for tracked files. Check the original, SHA-256, availability and size. |
| `version_policy_required`, `version_conflict` | Inspect both versions. Choose `keep_both`, `skip` or `fail` explicitly. |
| `interrupted`, `storage_error`, `worklog_write_failed`, `index_dirty` | Check each result and the Worklog. On `worklog_write_failed`, the manifest may exist without a ticket entry. |
| `operation_failed` | Check `disk_saved`, `state` and `resume_from`. On `disk_saved: false`, fix the cause and start with a new plan. |

### Checks for `INDEX_DIRTY` with `disk_saved=true`

1. Save the original request, `run_id` and the full response, including `details.new_revision`, `mappings`, `operation_id`, `state` and `resume_from` when present. The write has reached disk. Do not repeat it based on an old index response.
2. For imports, call `import_batch` with the same `project`, `actor`, `run_id` and `lookup_run: true` without items or `dry_run`. Check saved `mappings`. For the registry, use `list_aliases`. Check disk with `validate_project` and `rescan: true`.
3. Wait for the queue. If the index is still incomplete or `resume_from` is `reindex`, use `reindex_links` through Harness. Run `validate_project` with `rescan: false` and `true`. Check `dirty_queue_count: 0`, `valid: true`, counts, errors and warnings. An in-memory scan leaves the working index unchanged.
4. Verify actual changes with `get_entity`. For one object, compare `revision` with `new_revision`. For a batch, check every UID and revision pair in `mappings`. For files, compare `list_entity_artifacts`, `owner_uid`, SHA-256 and the Worklog entry. For retirement or rollback, verify the registry and `resolve_links` against the saved plan. The overall operation revision can be empty.
5. Continue only from a verified state. On a mismatch, save diagnostics and stop. For partial collection, retry only the unconfirmed part as in section 9.

## 9. Migration through Harness MCP

The following JSON blocks give `params` for `tools/call` on `/mcp/harness`. Replace `<…>` with actual response values. You need an MCP client and Harness access. The server reads working tree files.

The example uses three projects. `demo` is empty, `archive` is already `archived` and `legacy` has an imported `docs/old` page. Its `workspace_root` contains `reports/a.txt` and `reports/b.txt`. For a rehearsal, use separate test projects. Create them with `create_project` (section 3), then archive `archive` through `set_project_status` with its revision. To prepare the old navigation page in an empty environment, apply `import_batch` with `docs: [{"doc_id":"docs/old","title":"Reports","external_source":"repo","external_id":"navigation/old","tags":["reference"]}]`. Skip this step if the page already exists.

### 9.1. Import into an empty project

Call `list_aliases` with `{"project":"demo"}`. A missing registry has `revision` equal to `""`. In this example, the ADR, page, epic and ticket have distinct external keys. References within the batch use `ref`.

```json
{
  "name": "import_batch",
  "arguments": {
    "actor": "lead", "run_id": "demo-01", "project": "demo", "dry_run": true,
    "expected_aliases_revision": "",
    "adrs": [{"ref":"format","title":"Format","status":"accepted","external_source":"repo","external_id":"decision-1"}],
    "docs": [{"ref":"guide","doc_id":"docs/guide","title":"Guide","external_source":"repo","external_id":"manual",
              "source_path":"docs/guide.md","aliases":["wiki/start.md"],"related_adr_refs":["format"]}],
    "epics": [{"ref":"a1","title":"Demo A1","status":"active","external_source":"repo","external_id":"demo-a1",
               "body":"## Goal\nShip A1.\n\n## Completion criteria\nTests pass.","related_doc_refs":["guide"]}],
    "tickets": [{"title":"Install","status":"ready","epic_ref":"a1","external_source":"repo","external_id":"EXT-027",
                 "source_path":"docs/tasks/install.md","aliases":["old/install.md"]}]
  }
}
```

1. In the preview `result`, expect `created_count: 4`, no `conflicts` and four `mappings`. Check `link_summary.unresolved`, `by_reason`, `expected_file_targets` and `candidates`. Check `status_defaulted` for omitted statuses.
2. **For every `import_batch` example with `dry_run: true`**, repeat the call with `dry_run: false` and add `plan_id` from `result.plan_id`. Keep every other field, including `actor` and `run_id`. Get a new plan if input or revisions change or if the server restarts. An archive requires `plan_id`.
3. Save `mappings[].uid`, `revision`, `id_map` and `aliases_revision` from the write. Check `get_epic_context` with the local ID in the map. Call `resolve_links` with the imported ticket’s `source_uid` and `links: [{"raw":"wiki/start.md","kind":"workspace_path"}]`. This path starts at the working tree root. The default `markdown_link` uses the source file’s directory. Check the final page UID.
4. Repeating the unchanged application request immediately after the write should give `created_count: 0` and `existing_count: 4`. After a lost reply, first look up the saved mapping by `run_id`. The lookup reads the latest saved import for that project and run. Use a separate `run_id` for each new batch.

```json
{"name":"import_batch","arguments":{"actor":"lead","run_id":"demo-01","project":"demo","lookup_run":true}}
```

If the same external key points to different data, compare versions before writing. Request another plan with `keep_existing: true` only if you decide to keep the saved versions.

### 9.2. Bind an existing UID

Call `list_entities` with `{"project":"demo","type":"adr","external_source":"repo","external_id":"decision-1"}`. Verify the single match with `get_entity`. Get its `uid` and `revision`, then get `list_aliases.revision` separately. For an accepted ADR, Scrolls records the original path in the registry and preserves the Markdown revision.

```json
{
  "name": "import_batch",
  "arguments": {
    "actor": "lead", "run_id": "bind-01", "project": "demo", "dry_run": true,
    "expected_aliases_revision": "<demo-registry>",
    "bindings": [{"uid":"<adr-uid>","expected_revision":"<adr-rev>",
                  "source_path":"docs/decisions/format.md","aliases":["legacy/format.md"]}]
  }
}
```

After applying the plan, check `created_count: 0`, the original UID and the ADR revision. Resolve both addresses with `kind: "workspace_path"` in the `repo` context. For an existing ticket, `assignments` in `import_batch` accepts items like `{"ticket_uid":"<uid>","expected_revision":"<rev>","epic_id":"EPIC-001"}`. Set `epic_id` to `null` to clear membership. The `tools/list` result has no separate `assign_tickets_epic` tool.

### 9.3. Maintain an archive without changing its status

Call `get_entity` with `{"uid":"archive:project:archive"}`. Check `status: "archived"` and get the project revision.

```json
{
  "name": "import_batch",
  "arguments": {
    "actor": "lead", "run_id": "archive-01", "project": "archive", "dry_run": true,
    "maintenance": true, "maintenance_reason": "Import a completed task from the old registry.",
    "expected_project_revision": "<archive-rev>",
    "tickets": [{"title":"Old client","external_source":"history","external_id":"EXT-027","status":"done"}]
  }
}
```

Apply the plan as in section 9.1. Check that the project status and revision stayed the same. Find the ticket by project and external key pair.

Only Harness can maintain an archive. Permission applies to one call to `import_batch`, `collect_artifacts_batch`, `register_aliases`, `rebind_artifacts`, `retire_docs` or `rollback_retired_docs`. For discovery, preview, application, resume and rollback, always supply `maintenance: true`, a nonempty `maintenance_reason` and the current `expected_project_revision`. Supply registry, owner and document revisions separately. File collection needs no `plan_id`. For `retire_docs`, keep the reason and revision from the verified plan. After a change to status or operation membership, get a new plan.

A regular archive write returns `PRECONDITION_FAILED` with reason `project_archived`. A stale revision gives `CONFLICT`. During rollback, the server identifies the project by the operation and rejects a mismatch. Check `archived` through `get_entity`. Check the reason and affected UIDs in the audit log. If a JSONL write fails during alias maintenance, the server restores the previous registry. On `INDEX_DIRTY` with `disk_saved: true`, wait for index recovery and verify the registry and log. Avoid repeating a confirmed write.

### 9.4. Resume file collection

Get `revision` with `get_entity` and `{"uid":"legacy:doc:docs/old"}`. Include both items in a single group to check everything before writing.

```json
{
  "name": "collect_artifacts_batch",
  "arguments": {
    "actor": "lead", "run_id": "reports-01", "project": "legacy", "mode": "copy", "dry_run": true,
    "groups": [{"entity_uid":"legacy:doc:docs/old","expected_revision":"<doc-rev>",
                "items":[{"path":"reports/a.txt","required":true},{"path":"reports/b.txt","required":true}]}]
  }
}
```

Expect `complete: false` in a preview. Check `planned_count`, hashes, sizes and the absence of errors. To write, omit `dry_run`. Save `groups[].revision`, `items[].artifact_id`, `rel_source` and `sha256`. Inspect `complete`, `groups[].error`, `items[].error` and `items[].result`.

Suppose you know the first file was saved but have no confirmation for the second. To simulate this, first write only `a.txt`. Check `list_entity_artifacts`. Keep `actor`, `run_id`, mode and owner. For the remaining file, get the group revision from the response or read the card again. Compare SHA-256 with the preview.

```json
{
  "name": "collect_artifacts_batch",
  "arguments": {
    "actor": "lead", "run_id": "reports-01", "project": "legacy", "mode": "copy",
    "groups": [{"entity_uid":"legacy:doc:docs/old","expected_revision":"<group-rev>",
                "items":[{"path":"reports/b.txt","sha256":"<sha-b>","required":true}]}]
  }
}
```

Include files of unknown status in the retry. Matching owner, original path and SHA-256 give `deduplicated` with the original ID. After an interruption between the manifest and Worklog writes, repeat the same ticket collection and verify the entry. Expect `complete: true` with both IDs on the original owner. Count `skipped_excluded` and `skipped_version` separately even when `complete` is true. For `missing_file` or `size_exceeded` in `result`, check the source and size limit.

### 9.5. Retire a navigation page and transfer ownership

Create a dynamic gallery for project files. Get the current `list_aliases.revision` for `legacy`. After checking `incoming_links`, repeat the call without `dry_run`.

```json
{
  "name": "register_aliases",
  "arguments": {
    "actor":"lead","run_id":"gallery-01","project":"legacy","dry_run":true,
    "expected_revision":"<legacy-registry>",
    "views":[{"view_id":"reports","kind":"gallery","filter":{"owner_uid":"legacy:project:legacy","rel_source_prefix":"reports/"}}]
  }
}
```

For discovery, call `retire_docs` with `dry_run: true` and `prefix`, `tag` or `name_mask`. Filters cannot accompany `docs` or a write. A missing target is normal during discovery.

```json
{"name":"retire_docs","arguments":{"actor":"lead","run_id":"find-01","project":"legacy","dry_run":true,"prefix":"navigation/"}}
```

**Step 1.** Plan with explicit UIDs. Give each page one `view_uri` or `target_uid` (for example, an attachment UID). For attachments, add `new_owner_uid` in the same project.

```json
{
  "name": "retire_docs",
  "arguments": {
    "actor":"lead","run_id":"retire-01","project":"legacy","dry_run":true,
    "docs":[{"doc_uid":"legacy:doc:docs/old","view_uri":"scrolls://projects/legacy/views/reports",
             "new_owner_uid":"legacy:project:legacy"}]
  }
}
```

Save the full `result`. Check `state: "planned"`, `partial: false`, `docs[].addresses`, `old_uri`, `incoming_links`, `artifacts`, `bindings` and revisions. Verify old addresses with `resolve_links`. Both files must still belong to `legacy:doc:docs/old`.

With `partial: true`, the server can apply the unblocked part. Stop if you require a complete transfer. Inspect `docs[].blockers` and `resume_from`. For `unverified_import`, `changed_since_import`, `unknown_purpose` or `unique_content`, check the origin and text. For `missing_target`, `retiring_target`, `missing_owner`, `unverified_artifact`, `view_member`, `foreign_alias`, `alias_conflict` or `graph_conflict`, check the target, files and inbound links. With `state: "blocked"`, no pages are eligible.

**Review additional text.** On `unique_content`, read `unique_content_reasons`, `hidden_content` and the whole page through `get_entity`. If the import revision is the only record of the original version, compare `imported_revision` with the current revision. On `changed_since_import`, keep the page active. For a verified version, repeat the plan with a separate decision in the relevant `docs[]` item. This is a separate example for an existing page in `demo`.

```json
{
  "name":"retire_docs",
  "arguments":{
    "actor":"lead","run_id":"check-text","project":"demo","dry_run":true,
    "expected_aliases_revision":"<registry-revision>",
    "docs":[{
      "doc_uid":"demo:doc:docs/decisions/android-client",
      "expected_revision":"<doc-revision>","target_uid":"demo:adr:ADR-001",
      "content_review":{
        "decision":"preserve_snapshot","expected_body_sha256":"<body_sha256>",
        "reason":"Reviewed the text and the link to the decision list. Keep the full page in a snapshot."
      }
    }]
  }
}
```

Copy `body_sha256` from the plan for this UID. The server computes SHA-256 over the UTF-8 bytes of `get_entity.body_md` after the closing YAML delimiter. It converts CRLF and CR to LF and trims leading and trailing LF characters. Do not hash HTML. A review clears only `unique_content`. It changes `plan_checksum`. The check also covers view membership before file transfer via `view_members_checksum`. Request a new plan if any address, target, owner, inbound link or file changes.

**Step 2.** Supply `result.aliases_revision` (including `""`), `result.plan_checksum` from the last plan and selection fields from each `result.docs[]` item. Copy `expected_revision`, `content_review` when present and `expected_owner_revision` for attachments. Omit computed lists and `target_revision`. Check `docs[].state` (`planned`, `applied` or `blocked`) for each page. The audit log keeps the reason by UID in `review_reasons` without the full page text.

```json
{
  "name": "retire_docs",
  "arguments": {
    "actor":"lead","run_id":"retire-01","project":"legacy",
    "expected_aliases_revision":"<before-rev>","expected_plan_checksum":"<checksum>",
    "docs":[{"doc_uid":"legacy:doc:docs/old","expected_revision":"<doc-rev>",
             "view_uri":"scrolls://projects/legacy/views/reports",
             "new_owner_uid":"legacy:project:legacy","expected_owner_revision":"<owner-rev>"}]
  }
}
```

Require `state: "applied"` and `partial: false`. Save `operation_id`, `aliases_revision`, `next_aliases_revision`, `plan_checksum` and bindings from the result. Compare `list_aliases.revision` with `next_aliases_revision`. Use this call to check the addresses.

```json
{"name":"resolve_links","arguments":{"project":"legacy","links":[{"raw":"scrolls://projects/legacy/docs/old"},{"raw":"docs/old"},{"raw":"docs/old.md"}]}}
```

Expect `broken: false` and `canonical_uri: "scrolls://projects/legacy/views/reports"` for each result. Use `get_entity` on this URI to check `view.uids`. For each file UID, verify `owner_uid: "legacy:project:legacy"`, original path and SHA-256. Start the next run with fresh discovery. Never reuse an old plan for already retired pages.

### 9.6. Check the index and roll back by operation_id

On an isolated test server, rebuild the index via Harness. Compare `before` and `after`. Check addresses, gallery membership and owners again.

```json
{"name":"reindex_links","arguments":{"actor":"lead","run_id":"verify-01","project":"legacy"}}
```

Use `operation_id` from a confirmed operation. Read the saved page to compare the original text and metadata. This read preserves addresses and owners.

```json
{"name":"get_retired_doc","arguments":{"operation_id":"<operation-id>","doc_uid":"legacy:doc:docs/old"}}
```

Preview the rollback first.

```json
{"name":"rollback_retired_docs","arguments":{"actor":"lead","run_id":"undo-01","project":"legacy","operation_id":"<operation-id>","dry_run":true}}
```

1. Check `state: "planned"`, `plan_checksum` and `doc_revisions`. Compare the current `list_aliases.revision` with `result.aliases_revision` and the saved `next_aliases_revision`. The `restored_aliases_revision` should match the revision before retirement.
2. Match `bindings` by `artifact_id` and `sha256`. In the rollback plan, `previous_owner_uid` identifies the current owner and `new_owner_uid` the original. Investigate changes in registry, snapshot, owner, target or inbound links. On `CONFLICT`, protect newer data.
3. Apply the rollback. Omit `expected_aliases_revision` and `expected_plan_checksum`. The server compares the current state with the journal.

```json
{"name":"rollback_retired_docs","arguments":{"actor":"lead","run_id":"undo-01","project":"legacy","operation_id":"<operation-id>"}}
```

4. Check `state: "rolled_back"` and compare `list_aliases.revision` with `restored_aliases_revision`. A retry on an operation already reversed returns `rolled_back`. For a fresh application, save a new `operation_id`.
5. Repeat `resolve_links` for all `addresses`. All three example addresses should again point to `target_uid: "legacy:doc:docs/old"`. Compare `get_entity.revision` with `doc_revisions`. Compare `list_entity_artifacts` for both owners with the original inventory. Verify each file’s `owner_uid`, `artifact_id`, `rel_source`, size, caption and SHA-256. Compare affected ticket histories.
6. Check disk and working index for all projects. Repeat the following call with `rescan: false`. Review all diagnostic pages as in section 7.

```json
{"name":"validate_project","arguments":{"rescan":true,"check_links":true,"check_artifact_links":true,"check_cross_project_links":true}}
```

Rollback restores the state just before `retire_docs`. Earlier imports, view creation and file collection remain in place. For a server version rollback, see the [migration runbook](migration-runbook.md).

### 9.7. Check fixes in a temporary environment

The shared [Scrolls Fixes v1](../e2e/testdata/scrolls-fixes-v1.json) fixture contains 19 requests. In `TestScrollsFixesV1`, codes L01–L08, D01–D06, A01–A03 and V01–V02 refer only to this set. Older `TestAcceptance…` checks use different data. Each test environment creates its project and files in temporary directories.

For navigation checks, build the web interface and select an installed Chrome with `SCROLLS_BROWSER=chrome` or supply the absolute path to Chromium. Without this variable, browser checks are skipped. Run this example from the repository root in PowerShell after installing web dependencies.

```powershell
npm --prefix web run build
$env:SCROLLS_BROWSER = 'chrome'
go test ./e2e -count=1 -v -run '^(TestScrollsFixesV1|TestMarkdownTargets|TestSourcePathBinding|TestReviewedRetirement|TestArchiveMaintenance|TestArchiveInvalidatesActivePlan|TestMCPContract)$'
```

V01 and V02 use saved copies of L01–L05. Expect two `missing_target` and one `missing_fragment`. A repeated link adds a fourth occurrence for the same three targets. Expect `valid: true` after correcting the data. D06 also verifies application, snapshot reads after restart, old bookmarks and rollback.

## 10. Update several reports and review changes

The examples contain `params` for `tools/call` on `/mcp/harness`. Replace values in angle brackets with server response values. Use new batch and operation IDs for each independent run. Both roles can read published versions. Only Harness can save, check and publish proposals.

### 10.1. Prepare a batch and resume later

The example page has a `## Results` section with `PASS 001` and a `## Duplicate` section with a copy of that result. Save the current body, revision and attachment inventory. Check all qualifications and links. Propose the complete body without YAML.

```json
{"name":"get_entity","arguments":{"uid":"demo:doc:docs/reports/a"}}
```

```json
{"name":"stage_doc_batch","arguments":{"project":"demo","actor":"reviewer","run_id":"prepare-01","batch_id":"reports-01","docs":[{"uid":"demo:doc:docs/reports/a","expected_revision":"<revision>","body":"## Results\nPASS 001\nPASS 002"}]}}
```

After a break, compare membership, `expected_revision` and `body_sha256` with your inventory. Stage the remaining pages in groups with the same `batch_id`. One call accepts up to 100 distinct UIDs and 4 MiB of arguments. Readers and search see the old text until publication.

```json
{"name":"get_doc_batch","arguments":{"project":"demo","batch_id":"reports-01"}}
```

### 10.2. Review removals

```json
{"name":"preview_doc_batch","arguments":{"project":"demo","batch_id":"reports-01"}}
```

```json
{"name":"diff_doc_batch","arguments":{"project":"demo","batch_id":"reports-01","batch_revision":"<batch_revision>","uid":"demo:doc:docs/reports/a"}}
```

Read every `kind: remove` line for each changed page. On `has_more: true`, pass `next_offset` as `offset` in the next request. Inspect `sections` and `links`. Losing one line in a nonempty section may require no decision. If a required result disappeared, repeat `stage_doc_batch` for that UID with a corrected body and `expected_proposal_revision` from `docs[].proposal_revision`. Get a fresh plan and review the diff again.

If only a verified duplicate disappeared, give the reason. Get both hash values for this UID from the latest plan. For a newly broken link, fix the text or link. A removal decision leaves the link broken.

```json
{"name":"preview_doc_batch","arguments":{"project":"demo","batch_id":"reports-01","decisions":[{"uid":"demo:doc:docs/reports/a","expected_revision":"<expected_revision>","body_sha256":"<body_sha256>","reason":"Duplicate repeats PASS 001 from Results."}]}}
```

### 10.3. Publish and retry

When `ready: true`, save the request with `plan_id` from the latest plan and the same decisions. Run it after approval. For a check without writing, add `dry_run: true`.

```json
{"name":"publish_doc_batch","arguments":{"project":"demo","actor":"reviewer","run_id":"release-01","batch_id":"reports-01","plan_id":"<plan_id>","operation_id":"release-01","decisions":[{"uid":"demo:doc:docs/reports/a","expected_revision":"<expected_revision>","body_sha256":"<body_sha256>","reason":"Duplicate repeats PASS 001 from Results."}]}}
```

On `CONFLICT` from a source change, read the page again. Incorporate the edit with the new `expected_revision` and current `expected_proposal_revision`. Check the new plan and request approval for the changed data.

After a lost reply, check the result by `operation_id`. For a retry, use the complete saved request, including `actor`, `run_id`, `plan_id` and `decisions`. A successful operation returns the same record. The result omits unchanged pages from `docs`.

```json
{"name":"get_doc_publication","arguments":{"project":"demo","operation_id":"release-01"}}
```

**Stop if the external approval system refuses the operation.** Save the reason and identifiers. Do not retry the prohibited operation or switch channels or roles to bypass the decision. Contact the person responsible for approval. Use permitted reads to verify what has already been published.

### 10.4. Compare and restore text

Get `previous_version_id` and `version_id` for one page from the publication result. In the web interface, open the page and **Version history**. Select two versions and check the changes. REST exposes the same data through `GET /api/v1/projects/demo/doc-versions`, `/doc-versions/{version_id}` and `/doc-versions/diff` under the same project prefix. Supply `uid` and comparison fields as URL-encoded query parameters.

```json
{"name":"diff_doc_versions","arguments":{"uid":"demo:doc:docs/reports/a","from_version_id":"<previous_version_id>","to_version_id":"<version_id>"}}
```

Choose one of two options. For one page, get the current `revision` with `get_entity` and select a `version_id` from `list_doc_versions`.

```json
{"name":"stage_doc_restore","arguments":{"project":"demo","actor":"reviewer","run_id":"undo-01","batch_id":"undo-01","uid":"demo:doc:docs/reports/a","expected_revision":"<revision>","version_id":"<previous_version_id>","dry_run":true}}
```

To return all texts to their state before publication, supply only the source operation as the selector. A subsequent edit to any changed page blocks the entire restore.

```json
{"name":"stage_doc_restore","arguments":{"project":"demo","actor":"reviewer","run_id":"undo-01","batch_id":"undo-01","source_operation_id":"release-01","dry_run":true}}
```

Check `result.docs`. Repeat the selected call without `dry_run` to save proposals. Inspect them with `diff_doc_batch` and the new `batch_revision`. If necessary, repeat section 10.2 with the new `batch_id`. For a ready plan with no additional decisions, run this call.

```json
{"name":"publish_doc_batch","arguments":{"project":"demo","actor":"reviewer","run_id":"undo-01","batch_id":"undo-01","plan_id":"<restore_plan_id>","operation_id":"undo-01"}}
```

Compare the old body with the new current version and verify `source_version_id`. Intermediate versions must remain available. See section 7 of the [migration runbook](migration-runbook.md) for backup and recovery.
