import base64
import json
import os
from pathlib import Path
import subprocess
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch
from zipfile import ZipFile

import publish
import release


TAG = "v0.1.0-rc.1"
SHA = "0123456789abcdef0123456789abcdef01234567"
SIG = base64.b64encode(b"signature").decode()


class ReleaseTest(unittest.TestCase):
    def setUp(self):
        directory = TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.addCleanup(os.chdir, Path.cwd())
        os.chdir(directory.name)
        Path(".github/notes").mkdir(parents=True)
        Path(".github/notes/v0.1.0.md").write_text("Revision {revision}")
        release.OUTPUT.mkdir(parents=True)
        Path("docs").mkdir()
        for name in (*release.DOCUMENTS, ".env", "dist/debug.log"):
            Path(name).write_text(name)
        for target in release.TARGETS:
            suffix = Path(release.executable(target)).suffix
            Path("dist", "scrolls-" + target + suffix).write_text(target)

    def package(self, tag=TAG):
        for target in release.TARGETS:
            release.package(tag, target)
        release.SUMS.write_bytes(release.checksums(tag))
        return release.verify(tag)

    def test_metadata(self):
        for tag in ("v01.0.0", "v0.1.00", "v0.1.0-rc.0", "v0.1.0-rc.01", "v0.1.0-beta",
                    "v0.1.0-rc.1\n", "v0.1.0$(echo)", "v0.1.0+build"):
            with self.subTest(tag=tag), self.assertRaisesRegex(SystemExit, "Invalid tag"):
                release.check(tag, SHA)
        with self.assertRaisesRegex(SystemExit, "full commit SHA"):
            release.check(TAG, "HEAD")

    def test_contents_and_integrity(self):
        files = self.package()
        with ZipFile(files[0]) as bundle:
            self.assertEqual(set(bundle.namelist()), {"LICENSE", "THIRD_PARTY_NOTICES.txt",
                             "docs/first-run.md", "docs/first-run.ru.md", "scrolls.exe"})
        files[1].write_bytes(b"altered")
        with self.assertRaisesRegex(SystemExit, "checksum mismatch"):
            release.verify(TAG)
        with patch.dict(os.environ, EXPECTED_SUMS=release.sha256(release.SUMS)):
            release.SUMS.write_bytes(release.checksums(TAG))
            with self.assertRaisesRegex(SystemExit, "Wrong manifest"):
                release.verify(TAG)

    def test_manifest(self):
        tag = "v0.1.0"
        files = self.package(tag)
        encoded = release.manifest(tag, SHA)
        metadata = json.loads(encoded)
        self.assertEqual(metadata["channel"], "stable")
        self.assertEqual(metadata["tag"], tag)
        self.assertEqual(metadata["revision"], SHA)
        self.assertEqual(encoded, release.manifest(tag, SHA))
        self.assertEqual(len(metadata["archives"]), 3)
        for item, path in zip(metadata["archives"], files):
            self.assertEqual(item["name"], path.name)
            self.assertEqual(item["size"], path.stat().st_size)
            self.assertEqual(item["sha256"], release.sha256(path))
        with patch.dict(os.environ, EXPECTED_SUMS="0" * 64):
            with self.assertRaisesRegex(SystemExit, "Wrong manifest"):
                release.manifest(tag, SHA)
        files[0].unlink()
        with self.assertRaisesRegex(SystemExit, "missing release files"):
            release.manifest(tag, SHA)

    def test_no_signing_before_provenance(self):
        release.OUTPUT.rmdir()
        run = dict(event="push", path=publish.WORKFLOW, conclusion="success", head_sha=SHA,
                   head_repository={"full_name": publish.REPO}, run_attempt=1)
        for field, value in (("event", "pull_request"), ("path", "other.yml"), ("conclusion", "failure"),
                             ("head_sha", "b" * 40), ("head_repository", {"full_name": "fork/scrolls"})):
            with self.subTest(field=field), patch.object(subprocess, "run") as command, \
                    patch.object(subprocess, "check_output", return_value=json.dumps({**run, field: value})):
                with self.assertRaisesRegex(SystemExit, "Unexpected release"):
                    publish.download(TAG, SHA, "123")
                command.assert_not_called()

    def test_publish_verified_inputs(self):
        run = dict(event="push", path=publish.WORKFLOW, conclusion="success", head_sha=SHA,
                   head_repository={"full_name": publish.REPO}, run_attempt=1)
        for failure in ("manifest", "attest", "signature", None):
            def execute(args, check):
                self.assertTrue(check)
                if args[:3] == ["gh", "run", "download"]:
                    release.OUTPUT.mkdir()
                    self.package()
                    data = release.manifest(TAG, SHA)
                    release.MANIFEST.write_bytes(data + b" " if failure == "manifest" else data)
                elif args[:3] == ["gh", "attestation", "verify"]:
                    for option, expected in (("--source-ref", "refs/tags/" + TAG), ("--source-digest", SHA),
                                             ("--repo", publish.REPO),
                                             ("--signer-workflow", publish.REPO + "/" + publish.WORKFLOW)):
                        self.assertEqual(args[args.index(option) + 1], expected)
                    if failure == "attest":
                        raise subprocess.CalledProcessError(1, args)
                else:
                    self.assertEqual(args[:5], ["go", "run", "./cmd/releasecheck", TAG, SHA])
                    self.assertEqual(release.SIGNATURE.read_bytes(), b"signature")
                    if failure == "signature":
                        raise subprocess.CalledProcessError(1, args)

            release.OUTPUT.rmdir()
            with self.subTest(failure=failure), patch.object(subprocess, "run", side_effect=execute) as command, \
                    patch.object(subprocess, "check_output", return_value=json.dumps(run)), \
                    patch.object(publish, "api") as api:
                if failure:
                    with self.assertRaises(SystemExit if failure == "manifest" else subprocess.CalledProcessError):
                        publish.publish(TAG, SHA, "123", SIG)
                    api.assert_not_called()
                else:
                    files = publish.signed_files(TAG, SHA, "123", SIG)
                    self.assertEqual(len(files), 6)
                    self.assertEqual([c.args[0][3] for c in command.call_args_list[1:6]], files[:-1])
                    self.assertEqual([c.args[0][5] for c in command.call_args_list[6:]], list(release.TARGETS))
                for path in release.OUTPUT.iterdir():
                    path.unlink()

    def simulate(self, tag, failure=None):
        files = self.package(tag)
        release.MANIFEST.write_bytes(release.manifest(tag, SHA))
        release.SIGNATURE.write_bytes(b"signature")
        files += [release.MANIFEST, release.SIGNATURE]
        draft = {"id": 12, "draft": True, "tag_name": tag, "prerelease": "-rc." in tag}
        assets = [{"name": file.name, "state": "uploaded", "digest": "sha256:" + release.sha256(file)}
                  for file in files]
        if failure == "partial":
            assets.pop()
        if failure == "corrupt":
            assets[0]["digest"] = "sha256:wrong"
        current = {"sha": SHA}
        moved = {"sha": "f" * 40}
        results = [
            [draft] if failure == "duplicate" else [],
            moved if failure == "moved" else current,
            draft,
            {}, OSError("upload") if failure == "upload" else {}, {}, {}, {}, {},
            dict(draft, assets=assets),
            moved if failure == "retagged" else current,
            {"draft": False, "html_url": "simulation"},
        ]
        with patch.object(publish, "api", side_effect=results) as api, \
                patch.object(publish, "signed_files", return_value=files):
            if failure:
                with self.assertRaises(OSError if failure == "upload" else SystemExit):
                    publish.publish(tag, SHA, "123", SIG)
                self.assertFalse(any(call.kwargs.get("method") == "PATCH" for call in api.call_args_list))
                if failure in ("duplicate", "moved"):
                    self.assertTrue(all("method" not in call.kwargs for call in api.call_args_list))
            else:
                publish.publish(tag, SHA, "123", SIG)
                data = api.call_args_list[2].kwargs["data"]
                self.assertTrue(data["draft"])
                self.assertEqual(data["prerelease"], tag == TAG)
                self.assertEqual(data["body"], "Revision " + SHA)
                self.assertEqual([call.kwargs["upload"] for call in api.call_args_list[3:9]], files)
                api.assert_called_with("releases/12", method="PATCH", data={"draft": False})

    def test_candidate(self):
        self.simulate(TAG)

    def test_stable(self):
        self.simulate("v0.1.0")

    def test_no_publication_on_failure(self):
        for failure in ("duplicate", "moved", "upload", "partial", "corrupt", "retagged"):
            with self.subTest(failure=failure):
                self.simulate(TAG, failure)
                for path in release.OUTPUT.iterdir():
                    path.unlink()
