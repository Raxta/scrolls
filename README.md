# Scrolls

[Русский](README.ru.md) · [Download](https://github.com/Raxta/scrolls/releases) · [First ticket](docs/first-run.md) · [Screenshots](docs/screenshots.md) · [Integration](docs/integration.md) · [Contributing](CONTRIBUTING.md) · [Security](SECURITY.md) · [MIT license](LICENSE)

**Scrolls** is a local task tracker and knowledge base for developers and AI agents. Use MCP to assign tickets, record decisions and attach results. The embedded web interface is read-only. Anyone who can reach the HTTP port can read the data without a token.

See [Build from source](#build-from-source), [local access limits](#start-the-server) and [MCP examples](docs/first-run.md#4-create-the-project-epic-and-ticket). Until archives appear in Releases, build from source.

## Features

- **Files on disk.** Projects, epics, tickets, architecture decision records (ADRs) and documents use Markdown with YAML front matter. The `aliases.yaml` registry holds addresses and view definitions. The `_retired/` directory holds snapshots and journals for rollback.
- **Rebuildable SQLite and FTS5 index.** The database in `_index/index.db` (`modernc.org/sqlite` without CGO) speeds up search, filters and the link graph. Run `scrolls reindex` to rebuild from files. The server synchronizes the index when `scrolls serve` starts.
- **Two MCP endpoints with separate Bearer tokens.**
  - `/mcp/harness` manages projects, epics, tickets, ADRs and documents. It also handles bulk imports, attachment transfers and rollback of retired pages.
  - `/mcp/agent` lets workers handle tickets, update the Worklog, collect evidence and draft documents and ADRs.
- **Concurrent writes.** Scrolls locks the project before the entity (`projectMutex -> entityMutex`) and checks `expected_revision` (SHA-256). A stale revision returns `CONFLICT` and `current_revision`.
- **Attachment vault (`_artifacts`).** In `move` mode, `collect_ticket_artifacts` protects files tracked by Git from deletion. It moves untracked screenshots, scripts and logs into the vault and computes SHA-256. Downloads use `Content-Security-Policy` and `X-Content-Type-Options: nosniff`.
- **Live, read-only interface.** The executable embeds Vue 3 and Tailwind CSS with `embed.FS`. Server-sent events (SSE) arrive on `/api/v1/events`.

### Document versions

The current file is `projects/<project>/<doc_id>.md`. On a write, Scrolls compares `expected_revision` with SHA-256 of the exact bytes, including YAML, Markdown and line endings. Restoring identical bytes produces the same revision.

The `fsrepo` package keeps history in `projects/<project>/_versions/<doc_id>.history/`. The `manifest.json` registry lists published versions from first to last. The `version_id` is SHA-256 of the compact `DocVersion` JSON record without `version_id` itself. The record includes UID, predecessor ID, revision, UTC time, author, action, `run_id` and `operation_id`. The predecessor establishes order even for equal timestamps or repeated text. The `<version_id>.snapshot` file preserves the exact bytes. Scrolls checks the UID and SHA-256 when reading.

A page without a manifest has an `initial` version with the time from `updated_at`. The author, run and operation are unknown. Reads and SQLite rebuilds add no history. On the first edit, the store saves the initial bytes with the same version ID. Prepared snapshots become available after the atomic manifest write. The index, search and link graph cover only current pages. Use `validate_project` to check snapshots.

---

## Quick start

For a prebuilt release, [verify the download](docs/release.md) before extraction. Keep the ZIP, `SHA256SUMS`, `manifest.json` and `manifest.json.sig` beside the extracted program. Follow the [PowerShell or POSIX instructions](docs/first-run.md) ([Русский](docs/first-run.ru.md)) in the ZIP. A trusted verification computer can prepare these files for installation without build tools on the target.

- **Background server.** Run `install` from the extracted folder. To keep an existing store, stop `serve`, verify a full backup and use `install --data-dir DIR` with its absolute path. Confirm the path. Scrolls keeps the data in place.
- **Daily use.** Run `start`, `status` and `stop` through the installed path. The server stays up after the terminal closes. See [paths, tokens and exit codes](docs/managed-install.md). No login service or change to `PATH` is required.
- **Temporary demo or development build.** Use `serve` in the foreground as shown below. The [first ticket guide](docs/first-run.md) creates an assigned ticket in a disposable store through MCP.

### Build from source

- Go 1.27 or later. CI uses Go 1.27.4.
- Node.js and npm for `web/`. CI uses Node.js 26.15.1.
- Git on `PATH` to check tracked files when `collect_ticket_artifacts` uses `move`. For local commit links and tests, use Git 2.45 or later with `--no-lazy-fetch`.

From the repository root in a POSIX shell, build one executable.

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

### Start the server

**Anyone who can reach the HTTP port can read projects, document history, audit logs, SSE events and attachments without a token.** The server listens on `127.0.0.1:8080` by default. Other users on a shared computer can reach this address. Keep the loopback address. Setting `0.0.0.0:8080`, `[::]:8080`, `:8080` or a network IP may allow access from other computers. HTTP sends data and tokens without encryption.

Prepare two different random tokens in a password manager. At the Bash prompts, enter them without displaying them or saving them in shell history. The commands pass them through the environment. Empty or identical values after trimming whitespace prevent startup.

```bash
(
  set -e
  umask 077
  read -rsp 'Harness: ' SCROLLS_HARNESS_TOKEN
  printf '\n'
  read -rsp 'Agent: ' SCROLLS_AGENT_TOKEN
  printf '\n'
  export SCROLLS_HARNESS_TOKEN SCROLLS_AGENT_TOKEN
  ./scrolls serve --listen 127.0.0.1:8080 --data-dir "$HOME/scrolls-data"
)
```

Open the [web interface](http://127.0.0.1:8080/). Press `Ctrl+C` to stop and wait for the process to exit. The server normally logs `server stopped cleanly`. Files remain in `$HOME/scrolls-data`. Restrict access to this directory and backups. See [client permissions and a PowerShell example](docs/integration.md#step-23-start-the-server).

Flags override environment variables. Use the environment for tokens because command-line arguments may appear in history and process lists.

| Flag | Environment variable | Default | Purpose |
| --- | --- | --- | --- |
| `--listen` | `SCROLLS_LISTEN` | `127.0.0.1:8080` | HTTP server address |
| `--data-dir` | `SCROLLS_DATA_DIR` | `./scrolls-data` | Scrolls data directory |
| `--harness-token` | `SCROLLS_HARNESS_TOKEN` | *Required* | Bearer token for `/mcp/harness` and `/admin/reindex` |
| `--agent-token` | `SCROLLS_AGENT_TOKEN` | *Required* | Bearer token for `/mcp/agent` |
| `--max-artifact-mb` | `SCROLLS_MAX_ARTIFACT_MB` | `50` | Maximum size per file in MiB. Use a positive integer. |

### Other CLI commands

`./scrolls --version` prints the version on stdout. Use `./scrolls --help` for help. Both exit with code 0 and need no tokens, data directory or Git.

The `reindex` and `validate` commands use file access without tokens. Stop the server before rebuilding. Use the same directory as at startup.

```bash
# Rebuild the SQLite index from disk
./scrolls reindex --data-dir "$HOME/scrolls-data"

# Check Markdown entities, dependencies, links and attachments
./scrolls validate --data-dir "$HOME/scrolls-data"
```

### Upgrade and roll back

The new server reads older projects without `epics/`, `epic_id` or `aliases.yaml`. No repeat import is necessary. Find tickets outside an epic with `without_epic: true`. A missing registry has revision `""`.

For a managed installation, use the installed command with `update --check` and then `update`. Check the offered version, paths and interruption before typing `yes`. Keep the verified snapshot. To return to it, run `rollback`. This preserves later writes in another backup and selects a separate restored directory. If interrupted, keep all files and repeat the command with the same tokens. See [recovery and checks](docs/migration-runbook.md).

For a portable server, follow the manual procedure below.

1. Run `make test-migration` with synthetic data. Try the upgrade on a separate copy. Before switching, disable client writes, record a baseline and stop the service cleanly.
2. Keep the previous executable, settings and a verified backup of the entire data directory. Include all projects, `projects/<project>/aliases.yaml`, `projects/<project>/_versions/`, every `projects/<project>/_retired/<operation_id>/` directory, `_proposals/`, `_artifacts/` with manifests and `_audit/`. Include files that Git ignores.
3. With the service stopped, use the new executable to run `validate`, `reindex` and `validate` again with the same absolute `--data-dir`. For a fresh rebuild, move all of `_index/` aside and create an empty directory. Check that `_index/index.db` exists again and `reindex` reports zero validation errors.
4. Start the new version with the previous settings. Compare `validate_project` with `rescan: true` and `false`, counts, addresses and file owners. Enable writes after verification. Harness can rebuild the entire index on a running server with `reindex_links`.
5. To revert, stop the new version and save its data separately. Account for writes since backup. Restore the pre-upgrade snapshot to an empty directory without the old SQLite cache. Restore the previous executable and settings. Use that version to rebuild the index and validate the data. Compare with the baseline before enabling writes. Never run the previous executable against the modified store.

To reverse a single `retire_docs` operation, use `rollback_retired_docs` on the new version. The [migration runbook and test report](docs/migration-runbook.md) cover both cases.

### Browse a project

Open the [dashboard](http://127.0.0.1:8080/) and select a project. View the [ticket board](http://127.0.0.1:8080/tickets), [ADR registry](http://127.0.0.1:8080/adrs) and [documents](http://127.0.0.1:8080/docs). Use [MCP](docs/integration.md) to create projects and edit data.

**Assign a ticket.** Harness sets `assignee` in `create_ticket` or [update_ticket_fields](docs/integration.md#6-typical-workflow). Omitting the field during an edit preserves the assignment. An empty string clears it. The `actor` identifies the caller. Starting work or changing status keeps the current assignee.

Open **Settings** to choose Russian, English or the browser language, and a light, dark or system theme. These choices apply to all projects in this browser. Each project stores its own board view (table or Kanban) and collapsed columns. Resetting the view restores the table and expands all columns. The browser stores the selected project in `scrolls.selectedProject`. If `localStorage` is unavailable, changes last in the current tab until reload.

Link parameters `project`, `view=table` and `view=kanban` override stored choices. Opening a link preserves the default board view. The address supplies filters. When you return from a ticket, tab history restores the view, collapsed columns and scroll position.

### Diagnose links

Under **Audit & Health → Links**, choose a diagnostic level. Scrolls counts each occurrence separately.

- `error` means a required link is broken. Check the address, fragment or attachment.
- `warning` means a hint resembles a Scrolls data address without a matching target.
- `info` marks technical text that resembles a path. Check it if you expected a link.

Only errors fail validation. For local files and directories, set the project’s absolute `workspace_root`. Scrolls checks for paths inside it. To view a file in the browser, attach it. After an upgrade, rebuild the index as in the [runbook](docs/migration-runbook.md).

Use an explicit address for a required link. This also works for unusual file extensions the parser might interpret as code.

```markdown
[report](reports/data.custom)
```

If a page moves, register an alias for the old path with `register_aliases`. For an attachment, use its identifier `[artifact:art_…]`.

---

## Main HTTP endpoints

| Route | Method | Authorization | Purpose |
| --- | --- | --- | --- |
| `/mcp/harness` | `POST` / `GET` | `Bearer <harness-token>` | Streamable HTTP MCP for the coordinator |
| `/mcp/agent` | `POST` / `GET` | `Bearer <agent-token>` | Streamable HTTP MCP for workers |
| `/admin/reindex` | `POST` | `Bearer <harness-token>` | Full index rebuild |
| `/api/v1/projects` | `GET` | No token | Project list and statistics |
| `/api/v1/projects/{id}/entities` | `GET` | No token | Filtered project entities |
| `/api/v1/entities/{uid...}` | `GET` | No token | Card, links and attachments |
| `/api/v1/artifacts/{id}` | `GET` | No token | Attachment metadata |
| `/api/v1/artifacts/{id}/content` | `GET` | No token | Attachment bytes |
| `/api/v1/resolve` | `POST` | No token | Check links without writing |
| `/api/v1/search` | `GET` | No token | FTS5 full-text search |
| `/api/v1/audit` | `GET` | No token | Audit log (`_audit/events.jsonl`) |
| `/api/v1/health` | `GET` | No token | Index health and validation errors |
| `/api/v1/events` | `GET` | No token | Live event stream (SSE) |
| `/` | `GET` | No token | Embedded Vue 3 interface |

---

## Tests

Install the web dependencies and build the interface first. The race detector requires CGO and a C compiler. To include browser tests, set `SCROLLS_BROWSER` to `chrome` or an absolute Chromium path. Without it, browser tests are skipped.

```bash
node web/check-docs.mjs

# Run the extracted ZIP examples locally with disposable test keys
go test -count=1 -run '^TestZIPGuide$' ./cmd/scrolls

# Full suite with the race detector, including the multi-agent test
go test -race ./...

# End-to-end tests
go test -v -race ./e2e/...

# Role schemas and test migration
make test-migration
```

## Cross-compilation (`CGO_ENABLED=0`)

The first release targets three platforms. Other OS and architecture combinations have no planned builds or startup checks. The executable includes the web interface and SQLite. Running it requires neither Go nor Node.js.

| Platform | Make target | File in `dist/` | Check after extracting the archive |
| --- | --- | --- | --- |
| Windows amd64 | `build-windows-amd64` | `scrolls-windows-amd64.exe` | `.\scrolls.exe --version` |
| Linux amd64 | `build-linux-amd64` | `scrolls-linux-amd64` | `./scrolls --version` |
| macOS arm64 (Apple Silicon) | `build-darwin-arm64` | `scrolls-darwin-arm64` | `./scrolls --version` |

After `make web-install`, use `make build-all` to build the interface and all three executables. Run `make web-build` before building a single target.

### Version and release checks

See [verification, packaging and release on GitHub](docs/release.md). Before you extract a download, verify the ZIP and the ML-DSA-65 manifest. Builds with explicit release metadata need a trusted public key in `internal/release/trust.json`. Development builds do not need a key.

A regular build prints `scrolls dev`, including builds from source without Git. The `web/` package version is independent of the server version.

Use `vX.Y.Z` for a stable release and `vX.Y.Z-rc.N` for a release candidate. Start `N` at 1 and increment it for each attempt at that version. Use decimal numbers without leading zeros. Mark candidates as pre-releases. Keep published assets unchanged.

Before building, verify the tag format and its match to the tested public source commit. Supply the tag and full SHA of that commit to Make together. Never use a private repository revision. The `-trimpath` and `-buildvcs=false` flags exclude local build paths and automatic Git metadata.

Use a fictional revision for a rehearsal with Go 1.27.4.

```bash
make build-all VERSION=v0.1.0-rc.1 REVISION=0123456789abcdef0123456789abcdef01234567
```

On each target system, extract the matching archive into an empty directory. Run the command in the table. Compare the tag with the archive name and the revision with the tagged commit. The example should print `scrolls v0.1.0-rc.1 (revision 0123456789abcdef0123456789abcdef01234567)`.

Check help and exit codes. Start `serve` with a temporary data directory and different tokens. Open the embedded interface and stop the server. Cross-compilation checks the build only. Verify startup separately on each platform.

### Local PowerShell build without `make`

In a separate PowerShell session, run `npm --prefix web ci` and `npm --prefix web run build` first. The following commands change the Go target for that session.

```powershell
$env:CGO_ENABLED="0"; $env:GOOS="windows"; $env:GOARCH="amd64"; go build -trimpath -buildvcs=false -ldflags "-s -w" -o dist/scrolls-windows-amd64.exe ./cmd/scrolls
$env:CGO_ENABLED="0"; $env:GOOS="linux";   $env:GOARCH="amd64"; go build -trimpath -buildvcs=false -ldflags "-s -w" -o dist/scrolls-linux-amd64 ./cmd/scrolls
$env:CGO_ENABLED="0"; $env:GOOS="darwin";  $env:GOARCH="arm64"; go build -trimpath -buildvcs=false -ldflags "-s -w" -o dist/scrolls-darwin-arm64 ./cmd/scrolls
```

---

## Documentation

- [Integration and operations guide](docs/integration.md)
- [MCP request and response schemas](docs/mcp.schema.json). Both languages use this single reference and the same [test cases](e2e/testdata/scrolls-fixes-v1.json).
- [Upgrade, rollback and test migration report](docs/migration-runbook.md)
- [Link commits and record tests](docs/ticket-commits.md)
- Design studies on [desktop clients](docs/desktop.md) and [sharing a host between jobs](docs/resource-coordination.md).

Scrolls uses the [MIT license](LICENSE). See [third-party notices](THIRD_PARTY_NOTICES.txt) for dependency licenses and attributions. Both languages refer to the original license texts.
