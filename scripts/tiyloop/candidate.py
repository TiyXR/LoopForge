"""Publish one P01 build to GHCR. The delivery workstation exports the offline files."""

import json
import os
from pathlib import Path
from subprocess import check_call, check_output


REPO = "ghcr.io/tiyxr/loopforge-p01"
MYSQL = "mysql:8.4.13.1"
MYSQL_DIGEST = "sha256:5f6879400661ce93f2d9080c9855cb8b3e2a65b1a509986abb21e78f44268b00"
PLATFORM = os.environ["PLATFORM"]


def regctl(*args):
    return check_output(["regctl", *args], text=True).strip()


def verify_tag(ref, digest):
    if regctl("image", "digest", ref) != digest:
        raise SystemExit(f"Unexpected manifest digest for {ref}")


def put_file(ref, name, kind, media):
    digest = regctl("artifact", "put", ref, "--file-title", "--file", name,
                    "--artifact-type", f"application/vnd.tiyloop.{kind}.v1",
                    "--file-media-type", media, "--format", "{{.Manifest.GetDescriptor.Digest}}")
    verify_tag(ref, digest)
    data = check_output(["regctl", "artifact", "get", f"{REPO}@{digest}", "--file", name])
    if data != Path(name).read_bytes():
        raise SystemExit(f"Round trip failed for {name}")
    return digest


def component(digest, tag=None):
    ref = f"{REPO}@{digest}"
    manifest = json.loads(regctl("manifest", "get", ref, "--format", "raw-body"))
    config = manifest["config"]
    size = config["size"] + sum(layer["size"] for layer in manifest["layers"])
    result = {"digest": digest, "bytes": size}
    if tag:
        image = json.loads(regctl("image", "inspect", ref, "--format", "raw-body"))
        if f"{image['os']}/{image['architecture']}" != PLATFORM:
            raise SystemExit(f"Wrong platform for {tag}")
        result.update(id=config["digest"], tag=tag)
    return result


def check_build(tag):
    image = json.loads(check_output(["docker", "image", "inspect", tag]))[0]
    meta = json.loads(Path("build.json").read_text())
    # The classic store identifies images by config, containerd by manifest.
    digest = meta["containerimage.digest"]
    config = meta.get("containerimage.config.digest", digest)
    if image["Id"] not in (config, digest) or f"{image['Os']}/{image['Architecture']}" != PLATFORM:
        raise SystemExit(f"Local image does not match the build for {tag}")
    print(f"Local Docker ID {image['Id']}, config {config}", flush=True)
    return config


def main():
    env = os.environ
    os.chdir(env["RUNNER_TEMP"])
    sha = env["GITHUB_SHA"]
    run, attempt = env["GITHUB_RUN_ID"], env["GITHUB_RUN_ATTEMPT"]
    run_url = f"{env['GITHUB_SERVER_URL']}/{env['GITHUB_REPOSITORY']}/actions/runs/{run}/attempts/{attempt}"
    run_tag = f"run-{run}-{attempt}-linux-amd64"
    local = env["LOOPFORGE_IMAGE"]
    config = check_build(local)
    if regctl("image", "digest", f"docker.io/library/{MYSQL}", "--platform", PLATFORM) != MYSQL_DIGEST:
        raise SystemExit(f"Source digest changed for {MYSQL} on {PLATFORM}")

    # Verify artifact support before transferring image layers. Retain per-run tags on retries.
    install = put_file(f"{REPO}:install-{run_tag}", "install.tar", "install", "application/x-tar")
    platform_ref = f"{REPO}:loopforge-{run_tag}"
    check_call(["docker", "tag", local, platform_ref])
    check_call(["docker", "push", platform_ref])
    loopforge = component(regctl("image", "digest", platform_ref), local)
    if loopforge["id"] != config:
        raise SystemExit("Published image config differs from the verified build")

    mysql_ref = f"{REPO}:{MYSQL.replace(':', '-')}-linux-amd64"
    check_call(["regctl", "image", "copy", f"docker.io/library/mysql@{MYSQL_DIGEST}", mysql_ref])
    verify_tag(mysql_ref, MYSQL_DIGEST)
    candidate = {
        "schema": 1, "upstream": env["UPSTREAM"], "fork": sha, "platform": PLATFORM, "run": run_url,
        "components": {"install": component(install), "loopforge": loopforge,
                       "mysql": component(MYSQL_DIGEST, MYSQL)},
    }
    data = json.dumps(candidate, indent=2) + "\n"
    Path("candidate.json").write_text(data)
    ref = f"{REPO}:sha-{sha}-linux-amd64"
    digest = put_file(ref, "candidate.json", "candidate", "application/json")
    check_call(["regctl", "image", "copy", f"{REPO}@{digest}", f"{REPO}:{run_tag}"])
    verify_tag(f"{REPO}:{run_tag}", digest)
    summary = f"## [P01 candidate]({run_url})\n\n`{ref}`\n\n`{REPO}@{digest}`\n\n```json\n{data}```"
    print(summary)
    Path(env["GITHUB_STEP_SUMMARY"]).write_text(summary + "\n")


if __name__ == "__main__":
    main()
