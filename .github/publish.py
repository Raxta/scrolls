"""Publish one complete, verified artifact from the release workflow."""

import base64
import json
import os
import re
import subprocess
import sys
from urllib.request import Request, urlopen

from release import (MANIFEST, OUTPUT, SIGNATURE, SUMS, TARGETS, archive, check,
                     manifest, require, sha256)


REPO = "Raxta/scrolls"
WORKFLOW = ".github/workflows/release.yml"


def download(tag, revision, run_id):
    """Use the same checks on the owner's machine and the publishing runner."""
    check(tag, revision)
    require(re.fullmatch("[1-9][0-9]*", run_id), "Invalid preparation run")
    require(not OUTPUT.exists(), "Use a clean checkout without dist/release")
    run = json.loads(subprocess.check_output(
        ["gh", "api", f"repos/{REPO}/actions/runs/{run_id}"]))
    require(run["event"] == "push" and run["path"] == WORKFLOW and
            run["conclusion"] == "success" and run["head_sha"] == revision and
            run["head_repository"]["full_name"] == REPO, "Unexpected release workflow or revision")
    subprocess.run(["gh", "run", "download", run_id, "--repo", REPO, "--name",
                    f"candidate-{run['run_attempt']}", "--dir", OUTPUT], check=True)
    expected = manifest(tag, revision, prepared=True)
    require(MANIFEST.read_bytes() == expected, "Manifest does not match this release")
    files = [archive(tag, target) for target in TARGETS] + [SUMS, MANIFEST]
    for path in files:
        subprocess.run(["gh", "attestation", "verify", path, "--repo", REPO,
                        "--signer-workflow", f"{REPO}/{WORKFLOW}", "--source-ref", f"refs/tags/{tag}",
                        "--source-digest", revision, "--deny-self-hosted-runners"], check=True)
    return files


def signed_files(tag, revision, run_id, signature):
    files = download(tag, revision, run_id)
    SIGNATURE.write_bytes(base64.b64decode(signature, validate=True))
    # Verify all platforms against the public key embedded in this checkout.
    for target in TARGETS:
        subprocess.run(["go", "run", "./cmd/releasecheck", tag, revision, target, OUTPUT], check=True)
    return files + [SIGNATURE]


def api(path, *, method="GET", data=None, upload=None):
    host = "uploads" if upload else "api"
    request = Request(f"https://{host}.github.com/repos/{REPO}/{path}", method=method)
    request.add_header("Authorization", "Bearer " + os.environ["GH_TOKEN"])
    if upload:
        request.add_header("Content-Type", "application/octet-stream")
        request.data = upload.read_bytes()
    elif data:
        request.add_header("Content-Type", "application/json")
        request.data = json.dumps(data).encode()
    with urlopen(request, timeout=120) as response:
        return json.load(response)


def check_tag(tag, revision):
    require(api(f"commits/tags/{tag}")["sha"] == revision, "Tag changed after push")


def publish(tag, revision, run_id, signature):
    notes = check(tag, revision)
    files = signed_files(tag, revision, run_id, signature)
    expected = {path.name: "sha256:" + sha256(path) for path in files}
    page = 1
    while True:
        releases = api(f"releases?per_page=100&page={page}")
        require(all(item["tag_name"] != tag for item in releases), "Release or draft already exists")
        if len(releases) < 100:
            break
        page += 1

    check_tag(tag, revision)
    draft = api("releases", method="POST", data={
        "tag_name": tag, "target_commitish": revision, "name": "Scrolls " + tag,
        "body": notes, "draft": True, "prerelease": "-rc." in tag,
    })
    require(draft["draft"] and draft["tag_name"] == tag, "Unexpected release")
    # Address only the draft created above. Leave it private on any failure.
    path = "releases/" + str(draft["id"])
    for file in files:
        api(f"{path}/assets?name={file.name}", method="POST", upload=file)
    current = api(path)
    require(current["draft"] and current["tag_name"] == tag and
            current["prerelease"] == ("-rc." in tag), "Draft changed during upload")
    assets = current["assets"]
    require(len(assets) == len(expected) and all(item["state"] == "uploaded" for item in assets) and
            {item["name"]: item["digest"] for item in assets} == expected,
            "Incomplete or changed assets")
    check_tag(tag, revision)
    result = api(path, method="PATCH", data={"draft": False})
    require(not result["draft"], "Release is still a draft")
    print(result["html_url"])


if __name__ == "__main__":
    if len(sys.argv) == 5 and sys.argv[1] == "download":
        download(*sys.argv[2:])
    else:
        require(len(sys.argv) == 1 and os.environ["GITHUB_REPOSITORY"] == REPO and
                os.environ["GITHUB_EVENT_NAME"] == "workflow_dispatch" and
                os.environ["GITHUB_REF_TYPE"] == "tag" and os.environ["GITHUB_REF_PROTECTED"] == "true",
                "Expected the protected publication workflow")
        publish(os.environ["GITHUB_REF_NAME"], os.environ["GITHUB_SHA"],
                os.environ["PREPARATION_RUN"], os.environ["MANIFEST_SIGNATURE"])
