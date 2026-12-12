"""Offline checks for the two paths to publishing tested images."""

import ast
from pathlib import Path
import re
import unittest


CI = (Path(__file__).resolve().parents[2] / ".github/workflows/ci.yml").read_text()
CHECKS = {"go-test", "postgres-integration", "go-security", "supply-chain", "containers"}
JOBS = dict(re.findall(r"(?ms)^  ([\w-]+):\n(.*?)(?=^  [\w-]+:|\Z)", CI.split("\njobs:\n")[1]))


def enabled(job, context, cancelled=False):
    # Handle both inline and folded job guards without matching step-level ifs.
    guard = re.search(r"(?m)^    if: (.*(?:\n      .*)*)", JOBS[job]).group(1)
    guard = " ".join(guard.strip(" >-\n${}").split()).replace("!cancelled()", str(not cancelled))

    # Reduce string comparisons, then interpret only boolean constants, AND and
    # OR. This tests grouping of the real guards without executing workflow text.
    def compare(match):
        key, op, value = match.groups()
        return str((context[key] == value) == (op == "=="))

    def result(node):
        if isinstance(node, ast.Constant) and isinstance(node.value, bool):
            return node.value
        if not isinstance(node, ast.BoolOp):
            raise AssertionError(f"Unsupported job condition: {guard}")
        combine = all if isinstance(node.op, ast.And) else any
        return combine(result(child) for child in node.values)

    expr = re.sub(r"([\w.-]+) *(==|!=) *'([^']*)'", compare, guard)
    return result(ast.parse(expr.replace("&&", "and").replace("||", "or"), mode="eval").body)


class ImageWorkflowTests(unittest.TestCase):
    def test_only_the_publisher_can_write(self):
        self.assertEqual(re.findall(r"(?m)^\s*([\w-]+): write\b", CI), ["packages"])
        self.assertIn("packages: write", JOBS["publish-images"])
        self.assertNotIn("pull_request_target:", CI)

    def test_reuse_requires_a_successful_upload_in_this_run(self):
        ready = JOBS["reuse-images"].split("    steps:", 1)[0]
        self.assertIn("steps.stage.outcome == 'success'", ready)
        self.assertIn("steps.stage.outputs.artifact-id != ''", ready)

    def test_pr_export_matches_the_run_and_attempt_used_by_the_verifier(self):
        containers = JOBS["containers"]
        export = containers.index("Export tested images for ${{ github.sha }}")
        self.assertGreater(export, containers.index("Scan application images"))
        upload = containers.index("Save PR images for a matching merge", export)
        self.assertIn("github.base_ref == 'main'", containers[export:upload])
        self.assertIn("github.event.pull_request.head.repo.full_name == github.repository",
                      containers[export:upload])
        step = containers[upload:].split("\n      - name:", 1)[0]
        self.assertIn("tested-images-pr-${{ github.event.number }}-${{ github.run_attempt }}-${{ github.sha }}", step)
        self.assertIn("path: ${{ runner.temp }}/ci-images/images.tar.gz", step)
        self.assertIn("retention-days: 7", step)

    def test_reuse_is_push_only_and_manual_runs_need_main_to_publish(self):
        for event, branch, reuse, publish in [
            ("push", "main", True, True),
            ("workflow_dispatch", "main", False, True),
            ("workflow_dispatch", "automation/cpa-v8", False, False),
            ("pull_request", "main", False, False),
        ]:
            with self.subTest(event=event, branch=branch):
                ctx = {"github.event_name": event, "github.ref": "refs/heads/" + branch,
                       "needs.reuse-images.result": "skipped", "needs.reuse-images.outputs.ready": ""}
                ctx.update({f"needs.{job}.result": "success" for job in CHECKS})
                self.assertEqual(enabled("reuse-images", ctx), reuse)
                self.assertEqual(enabled("publish-images", ctx), publish)

    def test_publishing_requires_verified_reuse_or_all_checks_passing(self):
        for ready in ("true", "false", ""):
            ctx = {"github.event_name": "push", "github.ref": "refs/heads/main",
                   "needs.reuse-images.result": "success", "needs.reuse-images.outputs.ready": ready}
            for job in CHECKS:
                self.assertRegex(JOBS[job], r"(?m)^    needs: reuse-images$")
                self.assertEqual(enabled(job, ctx), ready != "true")
                ctx[f"needs.{job}.result"] = "skipped" if ready == "true" else "success"
            self.assertTrue(enabled("publish-images", ctx))
            self.assertFalse(enabled("publish-images", ctx, cancelled=True))
            if ready == "true":
                self.assertFalse(enabled("publish-images", {**ctx, "needs.reuse-images.result": "failure"}))
                self.assertFalse(enabled("publish-images", {**ctx, "github.event_name": "pull_request"}))
            for job in CHECKS:
                for bad in ("failure", "cancelled", "success" if ready == "true" else "skipped"):
                    broken = {**ctx, f"needs.{job}.result": bad}
                    self.assertFalse(enabled("publish-images", broken), broken)
