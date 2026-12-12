"""Exercise the main push verifier with GitHub API fixtures and real ZIPs."""

import hashlib
import importlib.util
import io
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch
import zipfile


SCRIPT = Path(__file__).resolve().parents[1] / "reuse-ci-images.py"
SPEC = importlib.util.spec_from_file_location("reuse", SCRIPT)
reuse = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(reuse)

REPO = "example/gateway"
BEFORE, HEAD, BUILD, MERGE, TREE = (c * 40 for c in "abcde")
NAME = f"tested-images-pr-43-2-{BUILD}"


class ReuseTests(unittest.TestCase):
    def setUp(self):
        self.pr = {
            "number": 43, "merged_at": "2026-12-08T15:04:29Z", "merge_commit_sha": MERGE,
            "head": {"sha": HEAD, "repo": {"full_name": REPO}},
            "base": {"ref": "main", "repo": {"full_name": REPO}},
        }
        self.run_info = {
            "id": 321, "run_number": 7, "run_attempt": 2, "event": "pull_request",
            "path": ".github/workflows/ci.yml", "head_sha": HEAD, "pull_requests": [{"number": 43}],
            "repository": {"full_name": REPO}, "head_repository": {"full_name": REPO},
            "status": "completed", "conclusion": "success",
        }
        self.jobs = [{"name": name, "conclusion": "success"} for name in
                     ("go-test", "go-security", "postgres-integration (postgres:17)", "supply-chain", "containers")]
        self.jobs[-1]["steps"] = [
            {"name": f"Export tested images for {BUILD}", "conclusion": "success"},
            {"name": "Save PR images for a matching merge", "conclusion": "success"},
        ]
        self.commit = {"sha": BUILD, "tree": {"sha": TREE}, "parents": [{"sha": BEFORE}, {"sha": HEAD}]}
        self.artifact = {"id": 42, "name": NAME, "expired": False}
        self.artifacts = [self.artifact]
        self.runs = [self.run_info]
        root = f"repos/{REPO}"
        self.responses = {
            f"{root}/commits/{MERGE}/pulls": [self.pr],
            f"{root}/actions/workflows/ci.yml/runs?event=pull_request&head_sha={HEAD}&per_page=100":
                {"workflow_runs": self.runs},
            f"{root}/actions/runs/321/attempts/2/jobs?per_page=100": {"jobs": self.jobs},
            f"{root}/git/commits/{BUILD}": self.commit,
            f"{root}/actions/runs/321/artifacts?name={NAME}": {"artifacts": self.artifacts},
        }
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.directory = Path(tmp.name)
        self.output = self.directory / "output"
        self.images = self.directory / "pr-images.tar.gz"
        self.make_zip()
        self.git = {
            ("rev-parse", "HEAD"): MERGE, ("rev-parse", "HEAD^1"): BEFORE,
            ("rev-parse", "HEAD^{tree}"): TREE,
            ("diff", "--name-only", BEFORE, MERGE, "--", ".github/workflows/ci.yml"): "",
        }

    def make_zip(self, filename="images.tar.gz"):
        stream = io.BytesIO()
        with zipfile.ZipFile(stream, "w") as archive:
            archive.writestr(filename, b"tested images")
        self.data = stream.getvalue()
        self.artifact["digest"] = "sha256:" + hashlib.sha256(self.data).hexdigest()

    def verify(self):
        def download(args, *, stdout, **kwargs):
            self.assertEqual(args, ["gh", "api", f"repos/{REPO}/actions/artifacts/42/zip"])
            stdout.write(self.data)

        with patch.dict(os.environ, GITHUB_REPOSITORY=REPO, GITHUB_SHA=MERGE, BEFORE=BEFORE,
                        RUNNER_TEMP=str(self.directory), GITHUB_OUTPUT=str(self.output)), \
                patch.object(reuse, "git", side_effect=lambda *args: self.git[args]), \
                patch.object(reuse, "api", side_effect=self.responses.__getitem__), \
                patch.object(subprocess, "run", side_effect=download):
            reuse.main()

    def test_exact_build_only_outputs_verified_sha_and_image_file(self):
        self.verify()
        self.assertEqual(self.output.read_text(), f"build_revision={BUILD}\n")
        self.assertEqual(self.images.read_bytes(), b"tested images")

    def test_latest_failed_run_cannot_reuse_older_success(self):
        self.runs.append({**self.run_info, "run_number": 8, "conclusion": "failure"})
        self.assert_rebuild()

    def assert_rebuild(self):
        with self.assertRaises(reuse.Rebuild):
            self.verify()
        self.assertFalse(self.output.exists())
        self.assertFalse(self.images.exists())

    def test_ineligible_run_or_commit_cannot_be_promoted(self):
        for obj, key, invalid in [
            (self.pr, "merged_at", None), (self.pr, "merge_commit_sha", BEFORE),
            (self.pr["head"]["repo"], "full_name", "fork/gateway"),
            (self.pr["base"], "ref", "staging"), (self.run_info, "event", "workflow_dispatch"),
            (self.run_info, "head_sha", BUILD), (self.run_info, "path", ".github/workflows/other.yml"),
            (self.run_info, "head_repository", None), (self.run_info, "status", "in_progress"),
            (self.run_info, "pull_requests", [{"number": 44}]), (self.jobs[0], "conclusion", "skipped"),
            (self.jobs[-1]["steps"][1], "conclusion", "skipped"),
            (self.commit["tree"], "sha", HEAD), (self.commit["parents"][0], "sha", MERGE),
            (self.commit["parents"][1], "sha", BEFORE), (self.artifact, "expired", True),
            (self.artifact, "name", NAME.replace("-2-", "-1-")), (self.artifact, "digest", None),
            (self.artifact, "digest", "sha256:" + "0" * 64),
            (self.git, ("rev-parse", "HEAD^1"), HEAD),
            (self.git, next(k for k in self.git if k[0] == "diff"), ".github/workflows/ci.yml"),
        ]:
            with self.subTest(key=key, value=invalid), patch.dict(obj, {key: invalid}):
                self.assert_rebuild()

    def test_incomplete_attempt(self):
        self.jobs.pop(1)
        self.assert_rebuild()

    def test_missing_or_ambiguous_artifact(self):
        self.artifacts.clear()
        self.assert_rebuild()
        self.artifacts.extend([self.artifact, self.artifact])
        self.assert_rebuild()

    def test_no_arbitrary_files_extracted_even_with_matching_digest(self):
        self.make_zip("../unexpected")
        self.assert_rebuild()
