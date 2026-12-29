# Your first Scrolls ticket

[Русский](first-run.ru.md)

Follow the [release verification guide](https://github.com/Raxta/scrolls/blob/main/docs/release.md) before extraction. Open a new terminal in the folder with the verified executable. You need a browser and an MCP client that supports Streamable HTTP and Bearer authentication. You can run this example without Go, Node.js or Git.

## Install and run in the background

Use this route for a persistent server. For a temporary demo only, skip to section 1. Both routes use the same MCP clients. Keep HTTP on loopback on a trusted computer. Anyone with access to the port can read the data without a token.

Use the tag and revision confirmed independently with the owner. Before extraction, check the GitHub attestation and the ML-DSA-65 manifest with a trusted verifier as described above. Stop if verification or system policy blocks the download. Keep the ZIP, `SHA256SUMS`, `manifest.json` and `manifest.json.sig` beside the extracted executable. Keep this folder for removal and recovery. A development build cannot install itself.

Use a terminal with no `SCROLLS_*` overrides. Pick one shell and **one** installation option. Run each command separately. Stop on failure. Use `$LASTEXITCODE` in PowerShell or `$?` in a POSIX shell immediately after a command.

**New store.** Run from the extracted folder. Check the printed version against the expected tag and revision before installing. The default address is `127.0.0.1:8080` and the default store is `data` under the installation root below.

```powershell
.\scrolls.exe --version
.\scrolls.exe install
```

```sh
./scrolls --version
./scrolls install
```

**Existing store from `serve` or a previous installation.** Record the absolute data path and settings. Stop client writes. Press Ctrl+C in the portable server terminal and wait for exit. Save a private copy of the whole directory, including hidden and ignored files. Compare paths, sizes and SHA-256 hashes with the stopped original. Keep the old program too. Set `$data` to the original absolute path. Check that it exists. A typo can select a new empty directory. Use this command instead of a fresh install. Confirm the existing path with `yes`. The files stay in place.

```powershell
.\scrolls.exe install --data-dir "$data"
```

```sh
./scrolls install --data-dir "$data"
```

**Start.** Use the path printed by `install`. It does not change `PATH`. The first line for PowerShell or the first two lines for POSIX set `$app`. Set it again in each new terminal. The paths below cover Windows, Linux and macOS. These examples do not certify a build for a platform.

```powershell
$app = Join-Path $env:LOCALAPPDATA 'Scrolls\bin\scrolls.exe'
& $app start
& $app status
```

```sh
app="$HOME/.local/share/scrolls/bin/scrolls"
if [ "$(uname -s)" = Darwin ]; then app="$HOME/Library/Application Support/Scrolls/bin/scrolls"; fi
"$app" start
"$app" status
```

At the hidden prompts, enter two different random tokens from a password manager. Scrolls saves them in `config/tokens.json` under the installation root, the parent of `bin`. This private file contains plaintext. Keep it out of reports. An environment pair overrides it for one run. To replace both saved values, stop the server, clear both token variables, run `start --set-tokens` through the installed command and update both clients.

Check the version, address, absolute data path and log path in `status`. Closing the terminal leaves the server running. After logout or restart, check again and start it if stopped. If the port is busy, check the log. Leave unrelated processes alone. Once stopped, use `start --listen 127.0.0.1:18081` for one run and change both clients to match. To try your first ticket on an **empty** managed installation, follow sections 2–5 with the actual port in place of `18080`. Restart with `stop` and `start` instead of Ctrl+C.

**Commands.** Use the extracted executable for `install` and `uninstall` and the installed path for the other commands. Append `--help` to see details. Success or help returns 0, failure or cancellation 1 and invalid syntax 2. For `status`, 0 means ready, 1 failed or unknown, 3 stopped, 4 starting or stopping and 5 absent.

```text
scrolls install [--data-dir DIR] [--listen ADDR]
scrolls start [--listen ADDR] [--max-artifact-mb N] [--set-tokens]
scrolls status
scrolls stop
scrolls update [--check] [--channel stable|rc]
scrolls rollback [--snapshot ID]
scrolls uninstall
```

**Check and update.** Pause client writes for maintenance. Supply the original pair privately again if the server uses environment tokens. A check reads GitHub metadata, the signed manifest and checksums. It leaves the installation and server unchanged. Use the default stable channel or add `--channel rc` to include candidates.

```powershell
& $app update --check
```

```sh
"$app" update --check
```

If a newer release is available, check both versions, the source, data path, backup path and downtime. Type `yes` only to proceed. The updater uses its embedded public key, checks compatibility and verifies the ZIP against the signed manifest. GitHub provenance is checked separately during release and initial download. Stop on any mismatch.

```powershell
& $app update
```

```sh
"$app" update
```

The command stops a running server, saves the program and full store under `backups/ID`, checks hashes and rehearses both versions on copies. It checks the index, UI and both MCP roles before opening access. A running server resumes at the same address. A stopped server stays stopped. Keep the backup private. Check `status`, both clients and the board before resuming work.

**Roll back only if needed.** Check the snapshot ID, time, version and paths. To use a specific older snapshot, append `--snapshot ID`. Type `yes` to preserve the current state in another verified backup and restore the older pair into a new directory next to the installation. Record the printed paths. Later writes remain in the previous directory and the new backup. They will be absent from the restored view. Never open the newer store with the older executable.

```powershell
& $app rollback
```

```sh
"$app" rollback
```

A repeat of a completed rollback keeps subsequent changes. After interruption keep all copies, both data paths and `state/recovery.json`. With the original token pair, repeat the interrupted command. The first retry resolves pending work locally. On Windows, if the stable executable is missing, use the version path printed before the move with `update` for recovery. Before clients can write, a failure can restore the prior pair. After writes become possible Scrolls preserves that selection. Check `status` and the paths before continuing. If recovery cannot verify the pair, keep the server stopped. Validate a separate copy and retain the originals.

**Stop and remove only if needed.** Return to the extracted folder. Check the removal list, especially the retained data path, then type `yes`. Keep settings, logs, data and backups private. To revoke saved tokens, remove only `config/tokens.json` under the installation root and rotate both client credentials. To reinstall, use the existing store option with the retained path.

```powershell
& $app stop
.\scrolls.exe uninstall
```

```sh
"$app" stop
./scrolls uninstall
```

---

## 1. Start a separate server

Use a password manager to generate two different random tokens for this demo, one for Harness and one for Agent. Enter them at the prompts. Keep them out of commands, chats and configuration files.

Use test data only. Anyone who can reach the port can read the data without a token, including other users of this computer. HTTP traffic is unencrypted. Keep the address set to `127.0.0.1`. If port `18080` is busy, replace it in every step.

Choose your shell. The first block shows the version and creates a new temporary directory. Save the path it prints. Run the second block in the same shell to start the server.

### Windows PowerShell

```powershell
.\scrolls.exe --version
$path = Join-Path ([IO.Path]::GetTempPath()) ("scrolls-demo-" + [guid]::NewGuid())
$demo = (New-Item -ItemType Directory -Path $path -ErrorAction Stop).FullName
$demo
```

```powershell
try {
    $env:SCROLLS_HARNESS_TOKEN = [Net.NetworkCredential]::new('', (Read-Host 'Harness' -AsSecureString)).Password
    $env:SCROLLS_AGENT_TOKEN = [Net.NetworkCredential]::new('', (Read-Host 'Agent' -AsSecureString)).Password
    .\scrolls.exe serve --listen 127.0.0.1:18080 --data-dir "$demo"
} finally {
    $env:SCROLLS_HARNESS_TOKEN = $null
    $env:SCROLLS_AGENT_TOKEN = $null
}
```

### Linux and macOS, POSIX shell

```sh
./scrolls --version
demo=$(mktemp -d "${TMPDIR:-/tmp}/scrolls-demo.XXXXXXXX") && printf '%s\n' "$demo"
```

```sh
(
  set -e
  umask 077
  saved=$(stty -g)
  trap 'stty "$saved"' 0
  trap 'exit 1' HUP INT TERM
  stty -echo
  printf 'Harness: '
  IFS= read -r SCROLLS_HARNESS_TOKEN
  printf '\nAgent: '
  IFS= read -r SCROLLS_AGENT_TOKEN
  printf '\n'
  stty "$saved"
  trap - 0 HUP INT TERM
  export SCROLLS_HARNESS_TOKEN SCROLLS_AGENT_TOKEN
  exec ./scrolls serve --listen 127.0.0.1:18080 --data-dir "${demo:?}"
)
```

## 2. Check readiness

- **Background server.** Run `status` through the installed path. Check for exit code 0 and `State: running`. Verify `Listen` and `Data`. Use the reported port in place of `18080` throughout this example.
- **Portable server (`serve`).** Wait for `starting scrolls server` in the server terminal. Check that `listen` and `data_dir` match the address and the new directory. Open another terminal.

Run the health check for your system.

```powershell
Invoke-RestMethod http://127.0.0.1:18080/api/v1/health
```

```sh
curl -fsS http://127.0.0.1:18080/api/v1/health
```

Before the first write, check that `status` is `ok` and both `total_projects` and `total_entities` are zero. Otherwise, stop and check the address and directory. Open the [ticket board](http://127.0.0.1:18080/tickets). Leave the tab open.

## 3. Connect the MCP clients

Set up two separate Streamable HTTP profiles. Give each profile only its own secret from your password manager. The client must send the header `Authorization: Bearer <role token>`. Keep the Harness token private from Agent.

| Role | URL | Secret | Tools for this example |
| --- | --- | --- | --- |
| Harness | `http://127.0.0.1:18080/mcp/harness` | `SCROLLS_HARNESS_TOKEN` | `create_project`, `create_epic`, `create_ticket` |
| Agent | `http://127.0.0.1:18080/mcp/agent` | `SCROLLS_AGENT_TOKEN` | `get_entity` |

After connecting, check the tool list (`tools/list`). Only Harness can see `create_project`. The following examples show the parameters for `tools/call`. If your client has a form, select the tool by `name` and supply the `arguments` object.

## 4. Create the project, epic and ticket

Run these three calls in order in the Harness profile. First create the `demo` project.

```json
{
  "name": "create_project",
  "arguments": {
    "actor": "lead",
    "run_id": "first-run",
    "id": "demo",
    "prefix": "DEMO",
    "title": "Demo"
  }
}
```

Wait for the project to appear on the board. Create the epic.

```json
{
  "name": "create_epic",
  "arguments": {
    "actor": "lead",
    "run_id": "first-run",
    "project": "demo",
    "title": "First release",
    "external_source": "first-run",
    "external_id": "release"
  }
}
```

Check that the response contains `EPIC-001` in `id`. Pass this ID in `epic_id` and assign the ticket to `alex`.

```json
{
  "name": "create_ticket",
  "arguments": {
    "actor": "lead",
    "run_id": "first-run",
    "project": "demo",
    "title": "Check the board",
    "epic_id": "EPIC-001",
    "status": "ready",
    "assignee": "alex",
    "external_source": "first-run",
    "external_id": "check-board"
  }
}
```

## 5. Check the result and restart

Read the ticket with the Agent profile.

```json
{
  "name": "get_entity",
  "arguments": {
    "uid": "demo:ticket:DEMO-001"
  }
}
```

Check that `status` is `ready`, `assignee` is `alex` and `epic.id` is `EPIC-001`. The board should update automatically to show one ticket, `DEMO-001`, with the status “Ready”. If the connection drops, reload the page and reset the filters.

- **Background server.** Use the installed path to run `stop`, then `start` with the same options and tokens. Check the address and data path with `status`.
- **Portable server (`serve`).** Press `Ctrl+C` in the server terminal. Wait for the process to exit. The server normally logs `server stopped cleanly`. PowerShell may omit this line when you redirect stderr. Check that the old health URL no longer responds. In the same terminal, repeat only the second startup block for your shell in section 1 with the same `$demo` and tokens.

Reconnect the clients and repeat `get_entity`. The project and ticket should still be available.

To repeat the example in this directory, skip `create_project`. Repeat `create_epic` and `create_ticket` with the same pairs of `external_source` and `external_id`. The server returns the existing records. The health check will show one project and three entities. To start from scratch, create a new temporary directory.
