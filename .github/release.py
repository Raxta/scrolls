"""Build and test a release without creating tags or contacting GitHub."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import platform
import re
import secrets
import subprocess
import tempfile
import time
from urllib.request import build_opener, ProxyHandler
from zipfile import ZipFile, ZipInfo, ZIP_DEFLATED


TARGETS = ("windows-amd64", "linux-amd64", "darwin-arm64")
DOCUMENTS = ("LICENSE", "THIRD_PARTY_NOTICES.txt", "docs/first-run.md", "docs/first-run.ru.md")
OUTPUT = Path("dist/release")
SUMS = OUTPUT / "SHA256SUMS"
MANIFEST = OUTPUT / "manifest.json"
SIGNATURE = OUTPUT / "manifest.json.sig"
NUMBER = r"(?:0|[1-9][0-9]*)"


def require(condition, message):
    if not condition:
        raise SystemExit(message)


def check(tag, revision):
    require(re.fullmatch(rf"v{NUMBER}\.{NUMBER}\.{NUMBER}(-rc\.[1-9][0-9]*)?", tag), "Invalid tag")
    require(re.fullmatch("[0-9a-f]{40}", revision), "Expected a full commit SHA")
    notes = Path(".github/notes", tag.split("-")[0] + ".md").read_text(encoding="utf-8")
    require(notes.strip(), "Missing release notes")
    return notes.replace("{revision}", revision)


def archive(tag, target):
    return OUTPUT / f"scrolls-{tag}-{target}.zip"


def executable(target):
    return "scrolls.exe" if target == "windows-amd64" else "scrolls"


def sha256(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def archive_metadata(tag):
    archives = []
    for target in TARGETS:
        path = archive(tag, target)
        system, arch = target.split("-")
        size = path.stat().st_size
        require(size > 0, "Empty archive")
        archives.append(dict(os=system, arch=arch, name=path.name, size=size, sha256=sha256(path)))
    return archives


def encode_sums(archives):
    return "".join(f"{a['sha256']}  {a['name']}\n" for a in archives).encode()


def checksums(tag):
    return encode_sums(archive_metadata(tag))


def verify(tag):
    return [OUTPUT / item["name"] for item in checked_archives(tag)] + [SUMS]


def checked_archives(tag, *, prepared=False):
    files = [archive(tag, target) for target in TARGETS] + [SUMS]
    if prepared:
        files.append(MANIFEST)
    require(set(OUTPUT.iterdir()) == set(files), "Unexpected or missing release files")
    require(all(path.is_file() and not path.is_symlink() for path in files), "Expected regular files")
    archives = archive_metadata(tag)
    sums = encode_sums(archives)
    require(SUMS.read_bytes() == sums, "Archive checksum mismatch")
    if "EXPECTED_SUMS" in os.environ:
        require(hashlib.sha256(sums).hexdigest() == os.environ["EXPECTED_SUMS"], "Wrong manifest for this build")
    return archives


def manifest(tag, revision, *, prepared=False):
    metadata = dict(schema=1, tag=tag, channel="rc" if "-rc." in tag else "stable",
                    revision=revision, read_min=1, read_max=1, write_format=1,
                    archives=checked_archives(tag, prepared=prepared))
    return (json.dumps(metadata, separators=(",", ":")) + "\n").encode()


def package(tag, target):
    binary = executable(target)
    sources = {name: Path(name) for name in DOCUMENTS}
    sources[binary] = Path("dist", f"scrolls-{target}" + Path(binary).suffix)
    path = archive(tag, target)
    with ZipFile(path, "x") as bundle:
        for name, source in sources.items():
            # Use fixed timestamps and Unix permissions even on another build host.
            info = ZipInfo(name)
            info.create_system = 3
            info.external_attr = (0o100755 if name == binary else 0o100644) << 16
            bundle.writestr(info, source.read_bytes(), ZIP_DEFLATED)
    with ZipFile(path) as bundle:
        require(bundle.namelist() == list(sources), f"Unexpected contents of {path}")
        for name, source in sources.items():
            require(bundle.read(name) == source.read_bytes(), f"Archive mismatch for {name}")


def build(tag, revision):
    require(not OUTPUT.exists(), f"Use a clean build directory without {OUTPUT}")
    subprocess.run(["go", "run", "./cmd/releasecheck", "--check-key", tag], check=True)
    subprocess.run(["make", "web-install"], check=True)
    subprocess.run(["make", "build-all", "VERSION=" + tag, "REVISION=" + revision], check=True)
    OUTPUT.mkdir()
    for target in TARGETS:
        package(tag, target)
    SUMS.write_bytes(checksums(tag))
    verify(tag)
    print(SUMS.read_text(), end="")


def test_server(binary, root):
    env = dict(os.environ, SCROLLS_HARNESS_TOKEN=secrets.token_hex(32),
               SCROLLS_AGENT_TOKEN=secrets.token_hex(32))
    command = [binary, "serve", "--listen", "127.0.0.1:0", "--data-dir", root / "data"]
    log = root / "server.log"
    with log.open("wb") as output, subprocess.Popen(command, cwd=root, env=env, stderr=output) as server:
        try:
            for _ in range(200):
                require(server.poll() is None, "Server exited during startup")
                address = re.search(rb'"listen":"(127\.0\.0\.1:[0-9]+)"', log.read_bytes())
                if address:
                    break
                time.sleep(0.1)
            require(address, "Server startup timed out")
            base = "http://" + address[1].decode()
            local = build_opener(ProxyHandler({}))
            with local.open(base + "/api/v1/health", timeout=5) as response:
                health = json.load(response)
                require(health["status"] == "ok" and health["total_projects"] == 0 and
                        health["total_entities"] == 0, "Unexpected server state")
            with local.open(base + "/tickets", timeout=5) as response:
                script = re.search(rb'src="(/assets/[^"]+\.js)"', response.read())
                require(script, "Missing embedded interface")
            with local.open(base + script[1].decode(), timeout=5) as response:
                require("javascript" in response.headers.get_content_type() and response.read(1),
                        "Missing embedded JavaScript")
        finally:
            server.terminate()
            try:
                server.wait(timeout=15)
            except subprocess.TimeoutExpired:
                server.kill()
                raise


def smoke(tag, revision):
    verify(tag)
    arch = platform.machine().lower().replace("x86_64", "amd64")
    target = platform.system().lower() + "-" + arch
    require(target in TARGETS, f"Unexpected platform {target}")
    with tempfile.TemporaryDirectory() as folder, ZipFile(archive(tag, target)) as bundle:
        root = Path(folder).resolve()
        binary = root / executable(target)
        require(bundle.namelist() == [*DOCUMENTS, binary.name], "Unexpected ZIP contents")
        bundle.extractall(root)
        # Python's ZIP extractor ignores the stored mode.
        binary.chmod(bundle.getinfo(binary.name).external_attr >> 16 & 0o777)
        version = subprocess.check_output([binary, "--version"], cwd=root, text=True, timeout=10)
        require(version.strip() == f"scrolls {tag} (revision {revision})", "Wrong executable version")
        subprocess.run([binary, "--help"], cwd=root, stderr=subprocess.PIPE, check=True, timeout=10)
        test_server(binary, root)
        print(f"{target}: {version.strip()}, help, health and embedded interface OK")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("command", choices=("check", "build", "smoke", "manifest"))
    parser.add_argument("tag")
    parser.add_argument("revision")
    args = parser.parse_args()
    check(args.tag, args.revision)
    if args.command == "build":
        build(args.tag, args.revision)
    elif args.command == "smoke":
        smoke(args.tag, args.revision)
    elif args.command == "manifest":
        MANIFEST.write_bytes(manifest(args.tag, args.revision))
