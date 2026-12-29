# Test and release Scrolls

[Русский](release.ru.md) · [Build from source](../README.md) · [First run](first-run.md)

## Verify a download

Use a new folder for the platform ZIP, `SHA256SUMS`, `manifest.json` and `manifest.json.sig`. Verify the ZIP **before extracting or running it**. The owner signs the exact bytes of the manifest with ML-DSA-65. GitHub separately [attests the origin](https://docs.github.com/en/actions/concepts/security/artifact-attestations) of the build. Both checks must succeed.

Use a trusted checkout of the public release with Go 1.27 and an authenticated GitHub CLI. Confirm the public key fingerprint and revision with the owner through an independent channel. Never take a trust key or verifier from the download. Replace the sample tag, revision, folder and platform below. Run each command from the checkout and stop on any error.

```powershell
$tag = 'v0.1.0-rc.1'
$revision = '0123456789abcdef0123456789abcdef01234567'
$target = 'windows-amd64'
$dir = Join-Path $HOME 'Downloads\scrolls'
$zip = Join-Path $dir "scrolls-$tag-$target.zip"
gh attestation verify $zip --repo Raxta/scrolls `
  --signer-workflow Raxta/scrolls/.github/workflows/release.yml `
  --source-ref "refs/tags/$tag" --source-digest $revision --deny-self-hosted-runners
if ($LASTEXITCODE -ne 0) { throw 'Attestation failed' }
go run ./cmd/releasecheck $tag $revision $target $dir
if ($LASTEXITCODE -ne 0) { throw 'Release verification failed' }
```

```sh
set -e
tag=v0.1.0-rc.1
revision=0123456789abcdef0123456789abcdef01234567
target=linux-amd64
dir="$HOME/Downloads/scrolls"
gh attestation verify "$dir/scrolls-$tag-$target.zip" --repo Raxta/scrolls \
  --signer-workflow Raxta/scrolls/.github/workflows/release.yml \
  --source-ref "refs/tags/$tag" --source-digest "$revision" --deny-self-hosted-runners
go run ./cmd/releasecheck "$tag" "$revision" "$target" "$dir"
```

The verifier checks the signature, release identity, compatibility range, checksum list, selected ZIP and its five entries. Extract the ZIP into the download folder. Keep all four downloads beside the executable for `scrolls install`. It verifies the download again and rejects changed files before creating an installation. The target computer needs no Go or GitHub CLI if you verified the files on another trusted computer and transferred them securely.

Windows Authenticode signing, Apple Developer ID signing and Apple notarization are not part of this workflow. On Windows inspect `Get-AuthenticodeSignature .\scrolls.exe`. On macOS inspect `codesign -dv --verbose=4 ./scrolls`. An ad hoc signature does not identify the publisher. Test `--version` under normal OS policy. Record warnings or refusals from [SmartScreen](https://learn.microsoft.com/en-us/windows/apps/package-and-deploy/smartscreen-reputation) or [Gatekeeper](https://support.apple.com/en-us/102445) and stop. Keep all system protections enabled.

After verification, [install from the ZIP](first-run.md). In the following commands replace `scrolls` with the installed path printed by `install`. Keep the extracted program for removal.

## Check for updates

For a managed installation, run `scrolls update --check`. Add `--channel rc` to include release candidates. The command compares the installed version with the newest eligible GitHub release. It checks the tag revision, signed manifest and checksum list. It does not download a ZIP, change files or stop the server. Neither `start` nor `status` checks for releases.

An empty release list returns 0. If the check fails, it returns 1. Retry after a network error or rate limit. If verification fails, check the release and key with the owner before continuing. For a package manager installation use `brew upgrade scrolls` or `choco upgrade scrolls` as applicable.

## Apply an update

Run `scrolls update` for stable releases or `scrolls update --channel rc` to include candidates. If the running server uses environment tokens, supply the same pair privately. Check the versions, source, data and backup paths. Type `yes` to continue. A running server stops while Scrolls backs up the store, tests both versions on copies and switches releases. It starts again at the same address. A stopped server stays stopped.

After an interruption, keep the backup and `state/recovery.json`. Run `scrolls update` again to resolve the pending operation locally. On Windows, if the stable command is missing, use the PowerShell command printed before the move. It runs `update` from the previous version directory. Check `scrolls status`. Recovery never replaces newer writes with backup data. If validation fails, keep the server stopped and validate a separate copy of the data.

To undo a completed update, run `scrolls rollback`. Check the timestamp, version and paths before confirming. [Recovery](migration-runbook.md) preserves later writes in a separate backup and selects a new directory with the older data.

## Set up owner trust

The empty [trust configuration](../internal/release/trust.json) disables release builds and installation. Use the following commands **once** on the owner's trusted computer outside CI with [OpenSSL 3.5 or newer](https://docs.openssl.org/3.5/man7/EVP_SIGNATURE-ML-DSA/). Enter a strong passphrase at the prompt. For a rehearsal use an isolated checkout and a disposable key. Never commit rehearsal keys.

```bash
set -eu
umask 077
key_dir=$(mktemp -d "$HOME/scrolls-signing.XXXXXXXX")
key="$key_dir/owner.pem"
openssl genpkey -algorithm ML-DSA-65 -aes-256-cbc -out "$key"
openssl pkey -in "$key" -pubout -outform DER -out "$key_dir/public.der"
openssl dgst -sha256 "$key_dir/public.der"
openssl base64 -A -in "$key_dir/public.der"
```

Keep the encrypted private key outside every checkout. Store a separate protected backup and keep the passphrase separate. Never send either to GitHub, scripts, logs or chat. Share the SHA-256 fingerprint and the public DER through a separate trusted channel. Review the fingerprint independently. Put only the final Base64 output in the `current` field of `internal/release/trust.json`. This is a JSON string with a DER SubjectPublicKeyInfo. Commit the public configuration before tagging. Go embeds it in the executable and in the verifier.

For a planned rotation, independently confirm the new key. Set `current` to the new public key, `previous` to the old public key and `transition` to one exact bridge tag. Sign only that release with the old key. Existing installations can verify the bridge. Its verifier also selects the old key for that exact tag and uses the new key for later tags. Remove both optional fields in the next release. Users who missed the bridge need to install it first or verify the new key independently.

If the key is lost or compromised, suspend releases. Announce the revoked fingerprint and affected versions independently. Do not rely on a signature by the old key. Remove it, verify a new key outside GitHub and reinstall from independently verified sources. Previously installed copies cannot learn of revocation from an embedded key alone.

## Rehearse without publishing

Use a separate clean copy of the public source on Linux with GNU Make, Python 3.9 or later, Go 1.27.4 and Node.js 26.15.1 with npm. Start each run in a new copy without `dist/release`. The example uses a fictional revision. To test a specific public candidate, use its full commit SHA.

```bash
tag=v0.1.0-rc.1
revision=0123456789abcdef0123456789abcdef01234567
python3 -B -m unittest discover -s .github
python3 .github/release.py build "$tag" "$revision"
(cd dist/release && sha256sum -c SHA256SUMS)
python3 .github/release.py smoke "$tag" "$revision"
```

These are the packaging and startup commands from [Release](../.github/workflows/release.yml). They create no tags and publish no files. Dependency installation can require network access. Run all [CI checks](../.github/workflows/ci.yml) separately before release, including the Chrome tests.

The build runs `make web-install` and `make build-all`, then compares the bytes of each file. Expect `SHA256SUMS` and three ZIP files named `scrolls-<tag>-<platform>.zip` in `dist/release`. The platforms are `windows-amd64`, `linux-amd64` and `darwin-arm64`. Each ZIP must contain only `scrolls.exe` or `scrolls`, `LICENSE`, `THIRD_PARTY_NOTICES.txt` and a `docs` directory with `first-run.md` (English) and `first-run.ru.md` (Russian).

On Windows amd64 and macOS arm64, copy the whole `dist/release` directory to the same source revision. Repeat the `smoke` command. For PowerShell use `python .github/release.py smoke v0.1.0-rc.1 0123456789abcdef0123456789abcdef01234567`. The check verifies the checksums, extracts the matching archive into a temporary directory and tests the version, help, empty server health and embedded JavaScript. The server uses a random port on `127.0.0.1` and temporary tokens. Follow the [first run guide](first-run.md) to test the user workflow.

In another clean copy, press `Ctrl+C` during one platform build. The command must fail. The build creates `dist/release` only after all three builds finish. To test a failure after packaging, change a ZIP in a test copy. The `smoke` command must stop at the checksum check.

After all three local smoke checks have passed, create the test manifest. Use the local signature step below with a test key and stop before dispatch.

```bash
python3 .github/release.py manifest "$tag" "$revision"
```

## Release on GitHub

1. Before pushing a tag, set rules for `v*` in `Raxta/scrolls`. Allow only release maintainers to create tags. Block updates and deletions. Enable immutable releases. A tag can move between API calls even with SHA checks. The `github.ref_protected` flag confirms the presence of rules, without checking their content.
2. Provide changes, limitations, installation and upgrade steps in the [version file](../.github/notes/v0.1.0.md). Write the English section first, followed by the Russian translation. Use the base tag without `-rc.N` for the filename. Links use `{revision}` for the full SHA. Review the notices again after changes to Go, dependencies, platforms or ZIP contents.
3. Enable the `release` environment for protected release tags only. Require owner approval and prevent bypass. Keep the workflow on the default branch. Never give pull requests access to release permissions. No private signing material belongs in Actions.
4. After approval push a new protected tag, `vX.Y.Z` or `vX.Y.Z-rc.N`. Use decimal numbers without leading zeros. Start `N` at 1. The push runs `tag`, `ci`, `build`, all three `smoke` jobs and `attest`. It does not publish. After the last check the workflow creates and attests the candidate. Only `attest` has permission to request a signing identity and write attestations.
5. Set `run_id` to the successful push run ID. Use the approved `tag` and `revision` in a new trusted checkout. The following command downloads that run's candidate and checks the workflow, source, archive hashes and GitHub attestations.

```bash
set -eu
test "$(git rev-parse HEAD)" = "$revision"
python3 -B .github/publish.py download "$tag" "$revision" "$run_id"
```

Review the manifest before signing. Schema 1 is compact UTF-8 JSON with one final LF. It binds the tag, channel, full Git revision, inclusive format range `read_min` to `read_max`, `write_format` and the OS, architecture, name, size and SHA-256 of every ZIP. All three format values are currently 1. Set `key` to the path of the local encrypted private key. Sign the unmodified bytes on the owner's machine. Use the same step for a local rehearsal with the test key.

```bash
set -eu
dir=dist/release
openssl pkeyutl -sign -rawin -inkey "$key" -in "$dir/manifest.json" -out "$dir/manifest.json.sig"
for target in windows-amd64 linux-amd64 darwin-arm64
do
  go run ./cmd/releasecheck "$tag" "$revision" "$target" "$dir"
done
```

The detached signature is 3,309 raw bytes. To publish only after approval, send its Base64 encoding and the run ID. Skip this step during rehearsal.

```bash
gh workflow run release.yml --repo Raxta/scrolls --ref "$tag" \
  -f preparation="$run_id" -f signature="$(openssl base64 -A -in dist/release/manifest.json.sig)"
```

Only `publish` gets `contents: write`. It checks the source run and attestations again, verifies all three packages with the owner's signature, checks the tag and creates a draft without rebuilding. It compares the six uploaded files with the local SHA-256 values and checks the tag again. A failed upload leaves a draft. A retry stops if a draft or release already exists. Inspect the state manually after connection failures. Keep published files intact. Use a new tag after corrections.
