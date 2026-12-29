---
type: doc
id: docs/migration-runbook
project: scrolls
title: "Upgrade Scrolls, migrate data and roll back"
status: active
tags:
  - migration
  - operations
  - mcp
related_adrs:
  - ADR-001
  - ADR-002
  - ADR-006
  - ADR-007
created_at: 2026-12-26T15:13:00Z
updated_at: 2026-12-26T15:13:00Z
---

# Upgrade Scrolls, migrate data and roll back

[Русский](migration-runbook.ru.md) · [README](../README.md) · [MCP contract](integration.md#7-mcp-contract)

Test the build with synthetic data first (section 6). Then try the upgrade on a copy of your store. **Keep client writes disabled until verification is complete.** Upgrade the server and migrate content in separate operations.

The administrator replaces the executable, makes a backup and restores SQLite if necessary. The operator transfers data and checks the results through `/mcp/harness` without administrator commands. See sections 7–9 of the [integration guide](integration.md) for schemas, error handling and sample calls.

## Managed installation

Use the [ZIP instructions](first-run.md) for PowerShell or POSIX. To adopt data from `serve`, complete sections 1 and 2 first. Compare the relative paths, file sizes and SHA-256 values of the stopped store and its private backup. Include hidden files and empty directories. Keep the backup outside the installation and data trees. Use `install --data-dir DIR` with the original absolute path and confirm it. Verify the path in `status`. The remaining manual steps in sections 3 and 5 apply to portable servers.

1. Pause client writes and record the baseline in section 1. Keep both MCP credentials available privately. Run `update --check` through the installed command. Check the selected channel and version. See [release verification](release.md) for the signature and provenance checks.
2. Run `update`. Confirm the printed source, versions, data path, backup location and interruption with `yes`. The command stops the managed server if necessary. It saves the full tree and previous executable, compares checksums and runs `validate`, `reindex`, `validate` on separate copies. It checks the candidate UI and MCP roles before accepting requests. A stopped instance stays stopped.
3. Keep the verified `backups/ID` directory intact. Its `manifest.json` records the installation, version, UTC time, inventory and `verified` flag. To check a copy independently, compare every relative path, size and SHA-256 under `data` against the manifest and the executable hash against `installation.binary_sha256`. Reject missing or extra entries. Rehearse only on a separate copy. Check `status`, the board, both MCP roles and section 4 before resuming client work.
4. To undo a completed update, pause clients and run `rollback` or `rollback --snapshot ID`. Check the target time and version before confirming. Scrolls verifies the snapshot and retained program, saves the current state in a second verified snapshot and restores into a new directory next to the installation. Check `status` and record the new path. Later edits remain in the old directory and second backup. Review them separately with their matching version before reapplying changes through MCP.
5. If interrupted, keep all versions, both data directories, backups and `state/recovery.json`. Supply the original environment tokens again if used. Repeat the command to finish pending work locally. On Windows, if the stable entry is missing, run `update` through the version path printed before the move. Before accepting writes, a failure can return to the previous pair. Once writes are possible, recovery keeps that selection. If the state is uncertain, keep the server stopped, preserve the journal and verify copies before manual recovery. Never delete the journal to force a restart.

## 1. Compatibility and baseline

The new version reads older projects without `epics/`, `epic_id`, `source_path`, `aliases.yaml` or `_retired/`. Leave missing fields alone. Find tickets outside an epic with `without_epic: true`. For a missing registry, `list_aliases` returns `{"revision":"","aliases":[]}`. Reading leaves it absent. Use an empty string as `expected_revision` for the first registration.

You can open projects without importing again. Assign epics and transfer old addresses only with a verified plan. A previous executable may be unable to read newer data.

1. Record the running service’s absolute `--data-dir`, executable version or checksum, startup settings and each project’s `workspace_root`. Keep the old executable separately. Use your usual protected store for secrets.
2. Stop background jobs and block all client writes, including Harness. Wait for active requests and the index queue to finish. A project pause still permits Harness writes.
3. Use the old version to record a baseline. Include UIDs, revisions, statuses, `depends_on` dependencies, ticket histories, old addresses and a file inventory with owners, sizes and SHA-256. Include archived projects. Save initial diagnostics. Note any checks the old version lacks and run them on a copy before migration.
4. Stop the server cleanly and wait for the process to exit. Use only one Scrolls process per directory at any time.

## 2. Back up the data

Take a consistent snapshot of the **entire** data directory in a separate location. Record time, version and file checksums. Check that you can read the backup and restore it into an empty directory. A project commit alone leaves out part of the store.

| What to save | Purpose |
| --- | --- |
| `projects/<project>/` for every project | Preserve `project.md`, `tickets/`, `epics/`, `adr/`, `docs/` and all other files with the original paths and bytes. |
| `projects/<project>/aliases.yaml` | Address registry, source scopes and view definitions. Preserve the absence of the file in older projects. |
| Complete `projects/<project>/_retired/<operation_id>/` for each operation | Includes `operation.json` and original `docs/...` for retired pages. Losing them can prevent rollback. |
| `projects/<project>/_versions/` and `_proposals/` | All snapshots, manifests and batches, including unpublished text and recovery files from section 7. |
| Entire `_artifacts/` directory | All manifests and binary files. A file can retain its physical path after ownership changes. |
| `_audit/` including `events.jsonl` | Operation history, import confirmations and recovery data for interrupted operations. |
| Other root files and service settings | Preserve permissions, internal files and startup settings. You can rebuild SQLite in `_index/`. |

Back up the source repository separately if you may need to collect files again. During rehearsal, isolate the working tree or block access to the production `workspace_root`. Use `mode: "copy"` for migration. A Scrolls backup alone cannot restore originals removed from the working tree.

## 3. Upgrade and rebuild the index

Start on a separate working copy. Keep the backup snapshot unchanged. In the commands below, set `DATA` to the absolute path of the directory under test. Use the new executable as `./scrolls-new`. Run as the usual service account. Check that `DATA` contains the expected `projects/` and `_artifacts/`. An empty directory will invalidate the comparison.

1. Check data before writing. The `validate` command builds an in-memory index and leaves `_index/index.db` untouched.

```bash
./scrolls-new validate --data-dir "$DATA"
```

2. Investigate every discrepancy. For an incomplete operation, save a copy before recovery. At startup and on a full on-disk rebuild, Scrolls checks the journal against the audit log. It completes confirmed changes or reverts unconfirmed ones. Leave the journal and manifests intact.
3. With the service stopped, rebuild `_index/index.db`. If SQLite cannot open the database or you need to rehearse a rebuild from scratch, move the **entire** `_index/` directory to a separate location outside the working directory. Keep the database and related SQLite files together. Create an empty `_index/` with permissions for the service. Leave all other directories in place.

```bash
./scrolls-new reindex --data-dir "$DATA"
./scrolls-new validate --data-dir "$DATA"
```

4. Check each result before continuing. A `reindex` exit code of 0 can accompany a nonzero count of `validation error(s)`. Require zero errors, expected totals for entities and files and a successful `validate`. On failure, save the output and fix the cause on a copy.
5. Start the new version with the previous settings and a separate address for the rehearsal. Use `SCROLLS_HARNESS_TOKEN` and `SCROLLS_AGENT_TOKEN` for the tokens. Normal startup synchronizes the index with disk. The server creates a missing database and indexes the data again.

```bash
./scrolls-new serve --data-dir "$DATA" --listen 127.0.0.1:18080
```

6. Complete section 4. After a successful rehearsal, repeat the procedure on the stopped production service with a current snapshot. Switch the service to the new executable and restore its usual address. Keep the previous executable and snapshot until acceptance is complete.

If the server is available and SQLite opens, Harness can request a full rebuild. Do not run CLI `reindex` at the same time. The `reindex_links` tool rebuilds the **entire store** even with a project filter for counts. Compare `occurrences`, `edges`, `errors` and `warnings` in `before` and `after`. The `edges` count covers all link types.

```json
{"name":"reindex_links","arguments":{"actor":"operator","run_id":"rebuild-01"}}
```

## 4. Verify through Harness

All JSON examples in sections 4 and 5 are `params` for `tools/call` on `/mcp/harness`. Check before migration, after each batch and after a rebuild or rollback.

```json
{"name":"validate_project","arguments":{"rescan":true,"check_links":true,"check_artifact_links":true,"check_cross_project_links":true}}
```

- Repeat with `rescan: false`. Compare `total_entities`, `total_artifacts`, `total_audit_events` and diagnostics between disk and the index without concurrent writes. The audit log can grow between stages. Require `valid: true`, `dirty_queue_count: 0` and empty `skipped_checks`. Review all warnings. Use `next_cursor` to get all pages from `validate_project` and `list_broken_links`. On `INDEX_DIRTY` with `disk_saved=true`, follow section 8 of the integration guide and avoid a duplicate write.
- Use `list_entities` with `limit` and `offset` until an empty page to list projects and entities. In `get_entity`, compare UIDs, statuses, revisions, history and outgoing `depends_on` links. Count each dependency once at the source. Check progress and membership with `get_epic_context`.
- Use `list_aliases` and `resolve_links` on original addresses, including links from other projects. Check `view.uids` for dynamic views. Registry and snapshots should have no separate documents in `search` or `list_entities`.
- Compare `list_entity_artifacts` per owner, including the project UID. In `get_entity`, check each file’s owner UID, original path, size, caption and SHA-256. Match files by project and `artifact_id`.
- Separate a content-preserving upgrade from a planned migration. All original objects must match after an upgrade alone. After migration, accept only approved changes. Keep writes disabled if discrepancies remain unexplained.

## 5. Two types of rollback

### Restore retired pages

Use the new version. For dependent operations, start with the latest. Use the saved `operation_id` for each one. This example uses the `legacy` project from section 9 of the integration guide. Substitute the actual project and operation IDs.

```json
{"name":"list_aliases","arguments":{"project":"legacy"}}
```

```json
{"name":"rollback_retired_docs","arguments":{"actor":"operator","run_id":"restore-01","project":"legacy","operation_id":"<operation-id>","dry_run":true}}
```

1. Compare `list_aliases.revision`, `result.aliases_revision` and `next_aliases_revision` from the application response. Compare `restored_aliases_revision` with the revision before retirement. Check `plan_checksum`, `doc_revisions` and reverse `bindings`. Each file’s current `owner_uid` must equal `previous_owner_uid` in the rollback plan.
2. Confirm only if `state: "planned"` and all data matches. Stop on `CONFLICT`. Check new links, owner changes and registry changes. Preserve other people’s work.

```json
{"name":"rollback_retired_docs","arguments":{"actor":"operator","run_id":"restore-01","project":"legacy","operation_id":"<operation-id>"}}
```

3. Require `state: "rolled_back"`. Repeat `list_aliases` and compare `revision` with `restored_aliases_revision`. Use `resolve_links` on every old address in `docs[].addresses`, including the URI and path with and without its extension. Require the previous document UID and `broken: false`. Compare the revision with `doc_revisions`.
4. Use `get_entity` for each `<project>:artifact:<artifact_id>`. Verify that `owner_uid` matches `new_owner_uid` from the rollback plan. Compare both attachment lists, SHA-256 and previous bindings. Repeat section 4. Reversing one operation preserves other changes and the audit history.

### Restore the previous executable

1. Block writes, stop the new service and save a separate snapshot of the current state for investigation. Identify changes since the original backup. Agree on a transfer plan for any new records you must keep before switching. Restoring the snapshot will exclude them from the working store.
2. Restore the verified **pre-upgrade** snapshot into a separate empty directory. Keep file generations separate. Avoid using the new version’s SQLite database. Never point an older executable at the newer store. Prepare an empty `_index/` in the restored copy.
3. Restore the saved old executable and settings. Select the restored directory. With the old version, run `validate`, `reindex` and `validate` again. Check each command’s output and exit code.
4. Start one instance of the old version. Compare available metrics with section 1’s baseline. Verify cards, search and attachments. Resume writes only after verification. Keep both snapshots until you know the cause of the failure.

## 6. Synthetic test migration

### Reproduce the run

Use the Scrolls source root with Go 1.27 or later and Git 2.45 or later on `PATH`. The `go:embed` directive requires a built `web/dist`. If absent, run `npm --prefix web ci` and `npm --prefix web run build` (CI uses Node.js 26.15.1). Run `make test-migration` at the project root. Without Make, use the equivalent command.

```bash
go test ./e2e -count=1 -v -timeout=15m -run '^(TestMCPContract|TestAcceptance(Migration|M0[1-46]))$'
```

The tests in `e2e/acceptance_spec_e2e_test.go` and `e2e/synthetic_migration_fixture_test.go` create temporary directories, a Git repository and HTTP servers. They need no external server or production tokens. All migration writes use Harness. The tests also check Agent reads, count SQLite rows and compare SHA-256 for originals and copies. Only in this temporary environment do they simulate failures, stop the server, remove the test index and restart.

`TestMCPContract` checks the tables in section 7 against `tools/list` and `resources/templates/list` for both roles and verifies the saved JSON Schema. For an intentional API change, update both language tables and compare the translations with `node web/check-docs.mjs`. Regenerate with `go test ./e2e -run '^TestMCPContract$' -count=1 -args -update-mcp-schema` and review the changes to `docs/mcp.schema.json`.

### Expected results

The test builds two independent stores from the same input files. In `CleanImport_U02`, addresses replace navigation pages immediately. In `M05_U02`, the original set with navigation pages loads first. It already contains one epic and five view definitions. This case tests a migration of existing data.

The table shows measurements from the test. Total includes projects, epics, indexed documents, ADRs and tickets in all statuses across both projects. It excludes files, views and dependencies. Dependencies count only `depends_on` links.

| Stage | Total | Projects | Epics | Documents | ADRs | Tickets | Dependencies | Files |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Clean import | 782 | 2 | 1 | 141 | 26 | 612 | 1 138 | 1 013 |
| Clean import after rebuild | 782 | 2 | 1 | 141 | 26 | 612 | 1 138 | 1 013 |
| Before retiring navigation pages | 1 188 | 2 | 1 | 547 | 26 | 612 | 1 138 | 1 013 |
| After migration | 782 | 2 | 1 | 141 | 26 | 612 | 1 138 | 1 013 |
| Repeat run | 782 | 2 | 1 | 141 | 26 | 612 | 1 138 | 1 013 |
| After restart and full rebuild | 782 | 2 | 1 | 141 | 26 | 612 | 1 138 | 1 013 |
| Rollback by `operation_id` | 1 188 | 2 | 1 | 547 | 26 | 612 | 1 138 | 1 013 |
| Reapply after rollback | 782 | 2 | 1 | 141 | 26 | 612 | 1 138 | 1 013 |

- The active `demo-active` project kept 572 tickets and 944 files. The archived `demo-archive` kept 40 tickets and 69 files. Demo A1 progress stayed at 15/17.
- Immediately after each import, the test repeated the same request with `plan_id`. The active project reused 740 records for a clean import or 1,146 for the original set. The archive reused 40 in both cases. There were zero duplicates. The test created the two project records separately.
- The test retired 401 pointers and 5 tables of contents. Of those, 364 redirect to files, 29 to ADRs, 8 to documents and 5 to views. Ownership changed for 314 files (17 + 292 + 5). Repeating discovery found zero candidates. Repeating collection for the new owner gave 314 matches, zero copies and zero skips.
- The test checked 1,218 previous addresses, three per page. The five views contained 17, 292, 5, 26 and 609 objects after migration. The registry and snapshots stayed outside the document tree and full-text search. Zero files lacked an owner.
- Rebuilding preserved the logical index state. Rollback restored the previous registry revision, addresses, 406 pages and owners of all 314 files. Checks passed for history, metadata, file hashes and the unchanged source repository.

### Conflicts

The main case had no import conflicts or blocked pages. Separate negative tests produced the expected refusals.

| Check | Cause and result |
| --- | --- |
| M01 | Collection stopped after the first file reached the manifest. Resume reused its ID, copied the second file and added one Worklog entry. |
| M02 | A stale revision returned `CONFLICT`. A simulated index failure gave `INDEX_DIRTY` with `disk_saved=true`. One file remained after recovery. Startup reversed an interrupted owner change. |
| M03 | A normal Agent write to the archive failed with `project_archived`. Harness completed maintenance without changing the status. |
| M04 | For a tracked file, `copy` succeeded and `move` gave `tracked_git_file_cannot_be_moved`. A missing file gave `missing_file` and an incorrect checksum gave `hash_mismatch`. |
| M05, M06 | A new inbound link blocked rollback. Changes to a page or inbound link after planning blocked application. The server returned `CONFLICT` and preserved newer edits. |

### Skips and scope

- The main case skipped zero files. At all eight checkpoints, `validate_project` on the working index showed zero errors, zero warnings and empty `skipped_checks`. The expected failures above apply to separate checks.
- The test creates a synthetic snapshot. Use your own baseline and conflict decisions for a production store.
- The test runs a server from the source under test. It checks SQLite rebuilding and reversal of `retire_docs`. It does not switch a system service to an actual previous release. Rehearse an executable rollback on a copy with the operator’s saved release.
- The test migration command excludes the U01 browser run and the full suite with `-race`.

## 7. Upgrade with document history and recover publications

### 7.1. Scope of history and backup

Use one Scrolls process per data directory. Before upgrading, stop writes and the service as in section 1. Include the following in the section 2 backup.

| Path under the data directory | What to check |
| --- | --- |
| `projects/<project>/docs/` | Keep the current Markdown files of all projects with the original bytes and paths. |
| `projects/<project>/_versions/` | Copy every snapshot, manifest and any `pending.json`. Prevent line ending conversion. One changed byte breaks revision verification. |
| `_proposals/` | Save every batch, including published and canceled batches. This directory can contain unpublished text. Git ignores it by default. Restrict access to the backup. |
| `_audit/events.jsonl` | Save the entire audit log together with data from the same point in time. It contains publication confirmations and version pairs by UID. |
| `_artifacts/` | Copy manifests and attachment files. A text snapshot alone cannot restore attachments. |

For an older page with no history, Scrolls shows one `initial` version from the current file. The first edit through Scrolls saves the original bytes and a new version. Previous audit hashes cannot recover older texts. Ordinary document edits through Scrolls also create versions. Direct file changes create no history and can cause conflicts. Document history excludes the source repository, tickets and ADRs.

Each changed page requires a full snapshot with YAML and a manifest entry. Allow space for proposals, journals, temporary files and backups. For 100 small synthetic reports, the original Markdown occupied 35,145 bytes and history occupied 72,345 bytes. After one individual edit and publication of 99 changes, history occupied 153,785 bytes. These numbers sum file lengths in one project’s `_versions/`. Disk usage depends on the file system. Measure growth on a copy of your own store. History has no automatic cleanup.

### 7.2. Verify the upgrade

1. Run sections 3 and 4 on a copy. For selected UIDs, save the full chain of identifiers, revisions and `current` markers from `list_doc_versions`. Expect exactly one current version per UID. For older pages without history, compare it with the source file.
2. Check `get_doc_version.markdown` byte for byte including YAML. Compare the current version with `get_entity`. Check section links, search and attachments. Search indexes only the current published state. Verify batches with `get_doc_batch` and confirmations with `get_doc_publication`.
3. To restore text, use `stage_doc_restore` and publish again as in [section 10 of the integration guide](integration.md#10-update-several-reports-and-review-changes). Restore preserves the UID, status, metadata and attachment owners. It adds a version with the previous body. Review any intervening edit before a selective restore. To revert the executable, restore the entire backup as in section 5.

### 7.3. Recover after an interrupted write

- Stop new writes. Save the original request, `batch_id`, `operation_id` and response or error. Stop the service and copy the entire directory before any recovery work.
- If a snapshot write fails, check free space and service permissions. Prepared snapshots without a manifest entry do not establish publication. Leave them in place.
- If `pending.json` exists, start one instance of the new version on a copy or run offline `reindex` there as in section 3. Scrolls compares the journal with the audit log. It completes confirmed writes or restores the previous pages and manifests when confirmation is absent. On conflict with an external edit, stop and keep both versions for investigation.
- An operator must inspect an unknown damaged JSONL line manually. If the last JSON entry is incomplete and unconfirmed, Scrolls can restore pages while leaving the damaged audit tail in place. Do not truncate the log or add confirmations manually. Compare with the verified backup and operation records. Keep writes disabled until discrepancies are resolved.
- After restart and rebuild, repeat sections 4 and 7.2. On `INDEX_DIRTY` with `disk_saved: true`, the publication is already saved. Wait for the index and check by `operation_id`. If you lost only the reply and the operation is still authorized, you can repeat the original request exactly. If approval fails, stop writes and report the reason to the approver. Do not repeat a prohibited call.

### 7.4. Test on 100 reports

Run these commands at the repository root after installing web dependencies. The tests create separate temporary projects and synthetic files. For browser checks, select installed Chrome or give the full path to Chromium. Without `SCROLLS_BROWSER`, the test skips the interface check.

```powershell
npm --prefix web run build
$env:SCROLLS_BROWSER = 'chrome'
go test ./e2e -run '^Test(DocBatch100Reports|MCPContract)$' -count=1 -v
go test ./internal/storage/fsrepo -run '^TestDoc(PublicationRecovery|WriteFailure|WriteRecovery)$' -count=1 -v
```

To save examples, set `SCROLLS_REPORT_EVIDENCE` to the absolute path of a separate directory. Expect 100 proposals, 99 changed pages and one unchanged page. After publication and retry, history should hold 200 versions including the separate edit. On independent copies, restoring one page gives 201 versions and restoring the entire batch gives 299. A later edit blocks batch restoration. Storage tests separately simulate failure to prepare the snapshot for page 51 and interruption after writing 50 of the 100 pages.
