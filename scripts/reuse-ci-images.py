#!/usr/bin/env python3
"""Find a verified PR image bundle for the current main push, or request full CI.

The only output consumed by Actions is build_revision, written after verification.
The caller treats absent output, errors and failed Docker imports as cache misses.
"""

import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import tempfile
import zipfile


class Rebuild(Exception):
    """A candidate is absent, ambiguous or unsuitable for publication."""


def require(condition, reason):
    if not condition:
        raise Rebuild(reason)


def api(path):
    return json.loads(subprocess.check_output(["gh", "api", path], timeout=30))


def git(*args):
    return subprocess.check_output(["git", *args], text=True).strip()


def find_candidate(repo, revision, before, tree):
    root = f"repos/{repo}"
    merged = [pr for pr in api(f"{root}/commits/{revision}/pulls")
              if pr["merged_at"] and pr["merge_commit_sha"] == revision
              and pr["base"]["ref"] == "main" and pr["base"]["repo"]["full_name"] == repo]
    require(len(merged) == 1, "no unique merged PR for this push")
    pr = merged[0]
    head = pr["head"]["sha"]
    require((pr["head"]["repo"] or {}).get("full_name") == repo, "external PR")
    require(re.fullmatch("[0-9a-f]{40}", head), "invalid PR head")

    # The Actions API indexes pull_request runs by head SHA. The actual
    # checkout (github.sha) is GitHub's temporary merge commit, not that head.
    runs = api(f"{root}/actions/workflows/ci.yml/runs?event=pull_request&head_sha={head}&per_page=100")
    require(runs["workflow_runs"], "no PR run for this head")
    run = max(runs["workflow_runs"], key=lambda item: item["run_number"])
    require(run["event"] == "pull_request" and run["path"] == ".github/workflows/ci.yml"
            and run["head_sha"] == head and run["repository"]["full_name"] == repo
            and (run["head_repository"] or {}).get("full_name") == repo
            and run["status"] == "completed" and run["conclusion"] == "success",
            "latest run is not a successful same-repository PR check")
    # GitHub can omit the association after the source branch is deleted.
    # The run-scoped artifact name below also binds the PR number and attempt.
    require(not run["pull_requests"] or any(p["number"] == pr["number"] for p in run["pull_requests"]),
            "run belongs to another PR")

    path = f"{root}/actions/runs/{run['id']}"
    attempt = run["run_attempt"]
    jobs = api(f"{path}/attempts/{attempt}/jobs?per_page=100")["jobs"]
    required = {"go-test", "postgres-integration", "go-security", "supply-chain", "containers"}
    checks = {}
    for job in jobs:
        name = job["name"].split(" (")[0]  # Drop the PostgreSQL matrix suffix.
        if name in required:
            require(job["conclusion"] == "success", "PR check did not pass")
            checks[name] = job
    require(checks.keys() == required, "incomplete PR checks")
    # Read the Actions-rendered SHA rather than relying on metadata supplied
    # inside the archive. The workflow must be unchanged from the main parent.
    steps = [s["name"] for s in checks["containers"]["steps"] if s["conclusion"] == "success"]
    exports = [name for name in steps if name.startswith("Export tested images for ")]
    require(len(exports) == 1 and "Save PR images for a matching merge" in steps,
            "missing successful image export or upload")
    build = exports[0].removeprefix("Export tested images for ")
    require(re.fullmatch("[0-9a-f]{40}", build), "invalid build revision")
    commit = api(f"{root}/git/commits/{build}")
    require(commit["sha"] == build and [p["sha"] for p in commit["parents"]] == [before, head]
            and commit["tree"]["sha"] == tree, "PR merge parents or tree changed")

    name = f"tested-images-pr-{pr['number']}-{attempt}-{build}"
    artifacts = [item for item in api(f"{path}/artifacts?name={name}")["artifacts"] if item["name"] == name]
    require(len(artifacts) == 1 and artifacts[0]["expired"] is False, "missing, ambiguous or expired artifact")
    print(f"Checking PR #{pr['number']}, run {run['id']}, attempt {attempt}, artifact {artifacts[0]['id']}")
    return build, artifacts[0]


def download(repo, artifact, destination):
    # Verify the immutable Actions ZIP digest before reading any member.
    # Never extract PR-controlled paths, scripts or Docker tag mappings.
    path = f"repos/{repo}/actions/artifacts/{artifact['id']}/zip"
    with tempfile.TemporaryFile(dir=destination.parent) as archive:
        subprocess.run(["gh", "api", path], stdout=archive, timeout=120, check=True)
        archive.seek(0)
        digest = hashlib.file_digest(archive, "sha256").hexdigest()
        require(artifact.get("digest") == f"sha256:{digest}", "artifact digest mismatch")
        with zipfile.ZipFile(archive) as bundle:
            require(bundle.namelist() == ["images.tar.gz"], "unexpected artifact contents")
            with bundle.open("images.tar.gz") as source, destination.open("wb") as out:
                shutil.copyfileobj(source, out)


def main():
    repo = os.environ["GITHUB_REPOSITORY"]
    revision = os.environ["GITHUB_SHA"]
    before = os.environ["BEFORE"]
    require(git("rev-parse", "HEAD") == revision and git("rev-parse", "HEAD^1") == before,
            "push is not a single update on top of main")
    require(not git("diff", "--name-only", before, revision, "--", ".github/workflows/ci.yml"),
            "CI workflow changed")
    build, artifact = find_candidate(repo, revision, before, git("rev-parse", "HEAD^{tree}"))
    download(repo, artifact, Path(os.environ["RUNNER_TEMP"]) / "pr-images.tar.gz")
    with open(os.environ["GITHUB_OUTPUT"], "a", encoding="utf-8") as output:
        print(f"build_revision={build}", file=output)
    print(f"Verified PR build {build} for {revision}")


if __name__ == "__main__":
    try:
        main()
    except Rebuild as exc:
        print(f"::notice::Running full CI: {exc}")
    except (OSError, subprocess.SubprocessError, ValueError, KeyError, TypeError, zipfile.BadZipFile) as exc:
        print(f"::warning::Cannot verify PR images ({type(exc).__name__}), running full CI")
