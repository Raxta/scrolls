# Managed installation contract

[Русский](managed-install.ru.md) · [Installation and first run](first-run.md) · [Release format](release.md) · [Migration](migration-runbook.md)

[Verify the release](release.md) before extraction. Follow the [guide inside the ZIP](first-run.md) for PowerShell and POSIX examples. Use the extracted program for `install` and `uninstall`. For other managed commands use the installed path printed by `install`. The target platforms below describe file locations. Test each platform separately.

## Package managers

Starting with v0.1.1, a package can run the release executable directly. A plain file named `scrolls.package` beside the actual executable selects `chocolatey` on Windows or `homebrew` on macOS and Linux. Only the package manager supplies this file. Do not add it to a ZIP installation. Scrolls resolves executable links before looking for the file. The working directory has no effect. An unknown value or a linked marker causes an error.

Use `scrolls start`, `scrolls status` and `scrolls stop` from the package. Only the first start creates a profile. The package reuses its v0.1.0 profile and runs directly from the package directory. A standalone ZIP keeps its own profile.

| Package | Profile |
| --- | --- |
| Chocolatey | `%LOCALAPPDATA%\Scrolls-Chocolatey` |
| Homebrew on macOS | `~/Library/Application Support/Scrolls-Homebrew` |
| Homebrew on Linux | `~/.local/share/scrolls-homebrew` |

Stop the server for each user and back up the entire profile before an upgrade or removal. Use `choco upgrade scrolls` or `brew upgrade scrolls`. Use `choco uninstall scrolls` or `brew uninstall scrolls` to remove the application and keep the profile. The package rejects `scrolls install`, `update`, `update --check`, `rollback` and `uninstall`. If a previous release is still running, use `scrolls stop` before starting the new one.

## Commands and exit codes

The following contract applies to the standalone ZIP. One operating system user has one managed installation and one active data directory. Other directories can run separately with `serve`. Each version ships as one executable with the embedded UI and no CGO. No administrator, service, login hook or build tools are required.

Run `scrolls <command> --help` or `-h` for each managed command. Show its syntax below, defaults, effects, confirmation rules and exit codes. Help returns 0 without reading secrets, contacting a server or changing files. Invalid usage returns 2. A failure, refusal, cancellation or timeout returns 1 with a diagnostic and next action. Successful commands return 0 except for the state codes below. Never report success for incomplete work.

| Managed command and options | Required state and result | Repeat or special result |
| --- | --- | --- |
| `install [--data-dir DIR] [--listen ADDR]` | From a verified, extracted release, install a complete version and select the profile. Leave it stopped. Print the absolute launch command. | Same build and profile return 0 without changes, even when running. Reject a different selection. For another version use `update`. |
| `start [--listen ADDR] [--max-artifact-mb N] [--set-tokens]` | From stopped, start the selected build detached from the terminal. Return 0 only after verifying the instance, storage and readiness. | An identical running instance returns 0. Reject conflicting options or token changes while running. Concurrent calls must never start two writers. |
| `status` | Read only. Show state, version, effective address, absolute data path and log location where known. | Running and ready 0, stopped 3, starting or stopping 4, absent 5, failed or unknown 1. Recheck each time. |
| `stop` | Request graceful shutdown of the verified managed instance. Wait for exit. | Stopped or absent returns 0. Concurrent callers wait for the same exit. |
| `update --check [--channel stable\|rc]` | Installed, stopped or running. Show installed and available versions, channel and comparison. No download of packages or change to installation. | Same result with identical metadata. No available release returns 0. A failed check returns 1. |
| `update [--channel stable\|rc]` | With approval, switch a stopped or running installation to a verified newer version. Restore its initial run state and address. | Already current returns 0. Resolve interrupted work before another switch. |
| `rollback [--snapshot ID]` | Installed with a verified recovery point. Default to the last successful update's pre-update snapshot. Confirm, preserve later writes separately and restore the old pair. Restore the initial run state. | Same completed target returns 0 without another restore. Missing or invalid target returns 1. |
| `uninstall` | Show removal and retention paths. After confirmation remove owned application files and service records. Refuse while running or if ownership is uncertain. | Repeat from an extracted release after removal returns 0. Resume incomplete removal only for verified owned files. |

Serialize changes to the installation. Publish only complete files by atomic replacement. Never overwrite a running executable, a foreign file or a shell profile. Account for open files on Windows. Leave a pending record if cleanup must finish later. Keep settings, secrets, data and backups on removal. To revoke stored tokens, stop the server, remove only the protected token file and replace the credentials in clients. Require explicit selection and confirmation to reuse retained data on reinstall.

## Per-user paths

Use the operating system's absolute local application data or home directory. The table uses `R` for the platform root and `T` for a validated release tag. The version directory contains the exact [ZIP contents](release.md), including the license, notices and both first-run guides.

| Purpose | Windows amd64 | Linux amd64 | macOS arm64 |
| --- | --- | --- | --- |
| R | `%LOCALAPPDATA%\Scrolls` | `~/.local/share/scrolls` | `~/Library/Application Support/Scrolls` |
| Stable entry | `R\bin\scrolls.exe` | `R/bin/scrolls` | `R/bin/scrolls` |
| Version | `R\versions\T\scrolls.exe` | `R/versions/T/scrolls` | `R/versions/T/scrolls` |
| Settings | `R\config\profile.json` | `R/config/profile.json` | `R/config/profile.json` |
| Secrets | `R\config\tokens.json` | `R/config/tokens.json` | `R/config/tokens.json` |
| Installation | `R\state\install.json` | `R/state/install.json` | `R/state/install.json` |
| Process | `R\run\instance.json` | `R/run/instance.json` | `R/run/instance.json` |
| Default data | `R\data` | `R/data` | `R/data` |
| Server log | `R\logs\server.log` | `R/logs/server.log` | `R/logs/server.log` |
| Snapshots | `R\backups\ID` | `R/backups/ID` | `R/backups/ID` |

Create private directories and executables with mode `0700` and other files with `0600` on Unix. On Windows restrict access to the current user with a protected ACL. Check ownership and permissions before use. Do not change existing data permissions automatically. Reject inaccessible or unsafe paths, overlapping storage and application trees, link escapes and insufficient space. Preserve the previous selection on failure.

## Configuration and process identity

- Portable `serve`, `validate` and `reindex` ignore managed settings. Resolve `--data-dir`, then `SCROLLS_DATA_DIR`, then `./scrolls-data` relative to the caller. Keep the existing `serve` flags, including token flags. Valid flags override environment values. An invalid integer in `SCROLLS_MAX_ARTIFACT_MB` fails during environment parsing.
- For managed options use explicit flag, corresponding environment value, saved setting, then default. Use `SCROLLS_DATA_DIR` at install only, `SCROLLS_LISTEN` at install and start, and `SCROLLS_MAX_ARTIFACT_MB` at start. Defaults are the table's data path, `127.0.0.1:8080` and 50 MiB. Save the install selection. Start overrides apply to one run. Warn before exposing unencrypted HTTP outside loopback. Anyone with port access can read the UI, API, events and files.
- Only a fresh install may create a new data directory. Resolve the selection once to an absolute canonical path. Show it and require confirmation for any existing directory. Check its identity, contents and compatibility before reuse. Never move it automatically. Later commands use the recorded path even when the environment or working directory changes. If missing, replaced or invalid, fail without creating a store or falling back to another path.
- At first start, accept a complete pair from `SCROLLS_HARNESS_TOKEN` and `SCROLLS_AGENT_TOKEN`, a saved pair or hidden prompts, in that order. Environment overrides last one run. Save prompted values privately. Use `start --set-tokens` while stopped to replace both by hidden input. Refuse partial, empty or equal values, even on loopback. Keep the two MCP roles separate. Pass secrets privately to the child, never in arguments, reports, logs or diagnostics.
- Before the first write, acquire exclusive access to the actual data directory across aliases, ports, manual and managed servers, offline `reindex` and maintenance. Release on failure or exit. A stale owner must never release another owner's lock.
- Bind a private control channel to the user, a fresh instance identity and that directory. Verify the live peer for readiness and shutdown. A PID, file or HTTP response alone is insufficient. Never signal an unrelated process or expose a public stop route. On startup failure clean up the child. On stop reject new writes, finish or explicitly reject active operations, flush audit, close SQLite and release listener and lock. Block replacement after timeout until exit is proven.
- Closing a terminal leaves the managed process running. Logout or reboot can end it. No automatic restart occurs. After login check `status` and run `start` if stopped. A stale record alone cannot establish that the server is running.

### Replace the managed MCP tokens

1. Stop the managed server with `scrolls stop`. Clear both token variables in the terminal you use for managed starts. Otherwise the next ordinary start will use the environment again.
2. Run `scrolls start --set-tokens` in an interactive terminal. Enter two different, nonempty tokens at the hidden prompts. The command replaces the pair together in `config/tokens.json`. The file contains plaintext. Keep it private and exclude it from reports. If input fails, the previous pair stays in place.
3. Update both MCP clients with their respective tokens. Check each connection. For later restarts use `scrolls stop` and `scrolls start` from any directory. The saved data path and tokens remain in effect. If the selected directory disappears, restore it before restarting.

For a single run, supply both environment variables privately. The server does not save them. Never pass token values as command arguments. Reading the installation for `status` does not require access to the token file.

## Versions and recovery

Use `scrolls-<tag>-<platform>.zip` for `windows-amd64`, `linux-amd64` or `darwin-arm64`. Compare numeric components of `vX.Y.Z` and `vX.Y.Z-rc.N` without leading zeros. For the same base, `rc.2 < rc.10 < stable`. Select the newest stable by default. The explicit `rc` channel also admits candidates. Reject `dev`, downgrades and changed revisions under one tag. Only an explicit update request contacts the release source. Send no local paths, data or credentials.

Require an independently trusted signature over the release manifest before first execution and updates. Match channel, tag, full revision, platform, ZIP name, size, SHA-256 and compatibility. Keep `SHA256SUMS`. Verify archive contents and safe extraction before checking `--version` and the embedded UI in isolation. A checksum from the same download alone cannot authenticate a release.

Use UTF-8 JSON records with integer `schema: 1`. Reject unknown schemas, inconsistent references or missing required fields. Use UTC RFC 3339 timestamps, unique opaque IDs, absolute local paths and lowercase hexadecimal SHA-256 values. Keep secrets out of these records.

| Record | Required fields besides schema |
| --- | --- |
| Profile | `profile_id`, `data_dir`, `data_identity` (filesystem identity), `listen`, `max_artifact_mb` |
| Installation | `install_id`, `profile_id`, selected `tag`, `revision`, `platform`, `binary_sha256`, `data_format`, owned `files` with relative paths and hashes |
| Release compatibility | Positive integer `read_min`, `read_max`, `write_format`. Require the current format in the inclusive read range and test both versions on copies. Treat validated original portable data as format 1. Never guess the format of unrecognized data. |
| Process | `instance_id`, `install_id`, `pid`, `started_at`, `tag`, `data_dir`, `listen`, `state` |
| Snapshot `backups/ID/manifest.json` | `snapshot_id`, `created_at`, saved `installation` and `profile`, complete `files` array with `path` (relative), `size` (bytes) and `sha256`, boolean `verified` |
| Operation `state/recovery.json` | `operation_id`, `kind` (update or rollback), `phase`, `old` and `target` objects with `installation` and `profile`, `snapshot_ids` array, effective `listen`, booleans `was_running` and `writes_allowed` |

1. Before stopping, show versions, source, data and backup locations, downtime and rollback consequences. Require confirmation. Record each phase before its side effects. Use `prepare`, `backup`, `switch`, `verify`, `resume`, `complete`. Verify the actual state on retry.
2. Stop writes and the selected instance. Hold exclusive access through maintenance. Follow the [migration checks](migration-runbook.md) on separate copies. Preserve the old executable and full store, including exact Markdown bytes, counters, history, proposals, aliases, attachments and audit. Mark the snapshot verified only after checksum comparison and a successful old-version restore test. Rebuild disposable SQLite with `validate`, `reindex`, `validate` on each test copy. Check the baseline, UI and both MCP roles.
3. Switch only to a proven pair. For rollback verify snapshot ownership and the old executable first. Save a verified snapshot of current data too. Report its path. Restore into a separate empty directory and select it explicitly. Never open newer data with the old build.
4. Persist the write boundary before admitting clients. Before that boundary recover the previous verified pair on failure. After it, never discard possible new writes automatically. If the pair or write state is uncertain, stay stopped and report the recovery record, retained copies and next safe check.

After an update, `previous_snapshot_id` in `state/install.json` identifies the verified snapshot. After a rollback, `restored_snapshot_id` identifies the source and `preserved_snapshot_id` identifies the copy with later writes. Check the selected path with `status`. The restored directory `scrolls-restore-ID` is next to the installation root. Repeating a rollback to the same snapshot keeps subsequent changes. If interrupted, follow the [recovery procedure](migration-runbook.md).

## Acceptance examples

Use separate disposable Linux accounts for the two cases, verified extracted releases, two distinct test tokens at the hidden prompts and unused ports. Clear `SCROLLS_*` overrides unless specified. Check each exit code before continuing.

**Fresh install and change of directory.** Expect 0 throughout except for the final stopped status (3). Both status calls must show the same absolute data directory under the user's home. No `scrolls-data` should appear in the temporary directory.

```sh
./scrolls install --listen 127.0.0.1:18080
app="$HOME/.local/share/scrolls/bin/scrolls"
"$app" start
cd "$(mktemp -d)"
"$app" status
test ! -e ./scrolls-data
"$app" stop
"$app" status
```

**Portable data and two directories.** Set the two test token environment variables privately for `serve`. Create a test project via Harness on port 18081. Stop with Ctrl+C and wait for exit. Confirm the existing directory at install.

```sh
portable="$PWD/scrolls"
base=$(mktemp -d)
cd "$base"
"$portable" serve --listen 127.0.0.1:18081
"$portable" install --data-dir "$base/scrolls-data" --listen 127.0.0.1:18081
app="$HOME/.local/share/scrolls/bin/scrolls"
SCROLLS_DATA_DIR="$base/other" "$app" start
"$app" status
"$portable" serve --data-dir "$base/other" --listen 127.0.0.1:18082
```

Expect the original project only on 18081. From another terminal, try `serve` with the original absolute directory and a free third port. Expect exit 1 with unchanged project and audit bytes. Stop the managed instance. Port 18082 must remain available until Ctrl+C in its terminal. All ordinary starts and graceful stops must return 0.
