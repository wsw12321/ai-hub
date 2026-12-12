#!/usr/bin/env python3
"""Offline tests of the daily CPA upgrade proposal (scripts/cpa-upgrade.py and
.github/workflows/cpa-upgrade.yml). Nothing here reaches the network."""

import importlib.util
import json
from pathlib import Path
import re
import shutil
import tempfile
import unittest


ROOT = Path(__file__).resolve().parents[2]
SPEC = importlib.util.spec_from_file_location("cpa_upgrade", ROOT / "scripts" / "cpa-upgrade.py")
upgrade = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(upgrade)

NEW_TAG = "v8.99.0"
NEW_COMMIT = "f" * 40
NEW_CATALOG = "e" * 64


def read(path):
    return Path(path).read_text(encoding="utf-8")


class TagSelectionTests(unittest.TestCase):
    LS_REMOTE = "\n".join((
        "1111111111111111111111111111111111111111\trefs/tags/v8.1.1",
        "2222222222222222222222222222222222222222\trefs/tags/v8.1.9",
        "3333333333333333333333333333333333333333\trefs/tags/v8.1.14",
        # An annotated tag lists the tag object first and the commit peeled.
        "4444444444444444444444444444444444444444\trefs/tags/v8.2.0",
        "5555555555555555555555555555555555555555\trefs/tags/v8.2.0^{}",
        "6666666666666666666666666666666666666666\trefs/tags/v8.3.0-rc1",
        "7777777777777777777777777777777777777777\trefs/tags/v9.0.0",
        "8888888888888888888888888888888888888888\trefs/tags/nightly",
        "9999999999999999999999999999999999999999\trefs/heads/v8.9.9",
    ))

    def setUp(self):
        self.tags = upgrade.parse_ls_remote(self.LS_REMOTE)

    def test_only_release_tags_with_peeled_commits(self):
        self.assertEqual(set(self.tags), {"v8.1.1", "v8.1.9", "v8.1.14", "v8.2.0", "v9.0.0"})
        self.assertEqual(self.tags["v8.2.0"], "5" * 40)

    def test_newest_within_locked_major(self):
        # Versions compare numerically: v8.1.14 is newer than v8.1.9.
        self.assertEqual(upgrade.choose_target(self.tags, "v8.1.1"), ("v8.2.0", ["v9.0.0"]))
        tags = {tag: commit for tag, commit in self.tags.items() if tag != "v8.2.0"}
        self.assertEqual(upgrade.choose_target(tags, "v8.1.1")[0], "v8.1.14")
        self.assertEqual(upgrade.choose_target(tags, "v8.1.14")[0], "v8.1.14")

    def test_requested_tag_must_exist_and_move_forward_within_major(self):
        self.assertEqual(upgrade.choose_target(self.tags, "v8.1.1", "v8.1.9")[0], "v8.1.9")
        for requested in ("v8.1.2", "v9.0.0", "v8.3.0-rc1"):
            with self.assertRaises(upgrade.UpgradeError, msg=requested):
                upgrade.choose_target(self.tags, "v8.1.1", requested)
        with self.assertRaises(upgrade.UpgradeError):
            upgrade.choose_target(self.tags, "v8.1.14", "v8.1.9")


class RewriteTests(unittest.TestCase):
    FILES = (upgrade.LOCK, upgrade.COMPOSE, upgrade.DOCKERFILE, upgrade.NOTICES, upgrade.README)

    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        for path in self.FILES:
            (self.root / path).parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(ROOT / path, self.root / path)
        self.lock = json.loads(read(ROOT / upgrade.LOCK))

    def test_every_pin_moves_together(self):
        _, image, notes = upgrade.rewrite_pins(self.root, self.lock, NEW_TAG, NEW_COMMIT, NEW_CATALOG)
        self.assertEqual(notes, [])
        lock = json.loads(read(self.root / upgrade.LOCK))
        # Same formula as test_cpa_plugin_deploy and validate-compose.sh.
        self.assertEqual(image, "codex-gateway-compat:{}-{}-{}-plugin".format(
            NEW_TAG, NEW_COMMIT[:8], self.lock["residual_patch_sha256"][:16]))
        self.assertEqual(lock, dict(self.lock, tag=NEW_TAG, commit=NEW_COMMIT,
                                    model_catalog_sha256=NEW_CATALOG, image=image))
        self.assertIs(lock["automatic_updates"], False)
        compose = read(self.root / upgrade.COMPOSE)
        for line in (f"    image: {image}\n", f"        CLIPROXY_VERSION: {NEW_TAG}\n",
                     f"        CLIPROXY_COMMIT: {NEW_COMMIT}\n",
                     "        CLIPROXY_RESIDUAL_PATCH_SHA256: {}\n".format(self.lock["residual_patch_sha256"])):
            self.assertIn(line, compose)
        self.assertIn(f"'{NEW_CATALOG}'", read(self.root / upgrade.DOCKERFILE))
        notices = read(self.root / upgrade.NOTICES)
        self.assertIn(f"CLIProxyAPI {NEW_TAG} from", notices)
        self.assertIn(f"  {NEW_COMMIT}\n", notices)
        readme = read(self.root / upgrade.README)
        self.assertIn(f"  CLIProxyAPI {NEW_TAG} + Gateway 插件\n", readme)
        self.assertIn(f"（当前为 `{NEW_TAG}` / commit\n`{NEW_COMMIT}`）", readme)
        for path in self.FILES:
            text = read(self.root / path)
            for old in (self.lock["commit"], self.lock["model_catalog_sha256"], self.lock["image"]):
                self.assertNotIn(old, text, f"{path} still names {old}")

    def test_unchanged_catalog_is_allowed(self):
        upgrade.rewrite_pins(self.root, self.lock, NEW_TAG, NEW_COMMIT, self.lock["model_catalog_sha256"])
        self.assertIn(self.lock["model_catalog_sha256"], read(self.root / upgrade.DOCKERFILE))

    def test_a_missing_pin_stops_the_rewrite(self):
        compose = self.root / upgrade.COMPOSE
        compose.write_text(read(compose).replace("CLIPROXY_COMMIT:", "CLIPROXY_REVISION:"), encoding="utf-8")
        with self.assertRaisesRegex(upgrade.UpgradeError, "docker-compose.yml"):
            upgrade.rewrite_pins(self.root, self.lock, NEW_TAG, NEW_COMMIT, NEW_CATALOG)

    def test_reworded_readme_is_reported_not_fatal(self):
        readme = self.root / upgrade.README
        readme.write_text(read(readme).replace("（当前为 `", "（目前为 `"), encoding="utf-8")
        _, _, notes = upgrade.rewrite_pins(self.root, self.lock, NEW_TAG, NEW_COMMIT, NEW_CATALOG)
        self.assertEqual(len(notes), 1)
        self.assertIn("README", notes[0])


class CatalogTests(unittest.TestCase):
    def test_changes_are_per_served_provider(self):
        old = {provider: [] for provider in upgrade.PROVIDERS}
        new = {provider: [] for provider in upgrade.PROVIDERS}
        old["claude"], new["claude"] = ["claude-a", "claude-b"], ["claude-b", "claude-c"]
        self.assertEqual(upgrade.catalog_changes(old, new),
                         {"claude": {"added": ["claude-c"], "removed": ["claude-a"]}})
        raw = json.dumps({"claude": [{"id": "claude-b"}, {"id": "claude-b"}], "kimi": [{"id": "k"}]})
        ids = upgrade.catalog_ids(raw.encode())
        self.assertEqual(ids["claude"], ["claude-b"])
        self.assertNotIn("kimi", ids)

    def test_unhandled_antigravity_models_follow_the_deployment_rules(self):
        reviewed = sorted(upgrade.reviewed_antigravity(ROOT))
        self.assertIn("gemini-3.8-flash-high", reviewed)
        self.assertIn("gemini-pro-agent", reviewed)
        catalog = reviewed + ["claude-sonnet-4-6", "GPT-OSS-120B-medium", "gemini-4-neon-xhigh",
                              "gemini-4-neon-xhigh-preview", "gemini-5-flash"]
        # Exact rules hide only the exact model; "claude-*" and "gpt-*" hide
        # whole families, case-insensitively.
        self.assertEqual(upgrade.unhandled_antigravity(ROOT, catalog),
                         ["gemini-4-neon-xhigh-preview", "gemini-5-flash"])


class ReportTests(unittest.TestCase):
    def context(self, **overrides):
        ctx = {
            "repository": "https://github.com/router-for-me/CLIProxyAPI", "previous": "v8.1.1",
            "locked_commit": "a" * 40, "tag": NEW_TAG, "commit": NEW_COMMIT, "catalog_sha256": NEW_CATALOG,
            "catalog_changed": True, "changes": {}, "unhandled_antigravity": [], "removed_priced": [],
            "patch_applies": True, "old_tag_intact": True, "license_changed": False, "notes": [],
            "image": "codex-gateway-compat:x",
        }
        ctx.update(overrides)
        return ctx

    def test_clean_upgrade_needs_no_manual_section(self):
        text = upgrade.report(self.context())
        self.assertIn(f"compare/v8.1.1...{NEW_TAG}", text)
        self.assertNotIn("需要人工处理", text)
        self.assertIn("不会自动合并", text)

    def test_every_problem_is_listed_for_a_person(self):
        text = upgrade.report(self.context(
            patch_applies=False, old_tag_intact=False, license_changed=True,
            unhandled_antigravity=["gemini-5-flash"], removed_priced=["gpt-6-sol"], notes=["README note"]))
        manual = text[text.index("### 需要人工处理"):text.index("### 合并前")]
        for needle in ("残余补丁", "不再指向", "LICENSE", "`gemini-5-flash`", "`gpt-6-sol`", "README note"):
            self.assertIn(needle, manual)


class WorkflowTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.workflow = read(ROOT / ".github" / "workflows" / "cpa-upgrade.yml")
        cls.ci = read(ROOT / ".github" / "workflows" / "ci.yml")

    def test_actions_are_pinned_and_token_is_narrow(self):
        uses = re.findall(r"^\s+(?:- )?uses: (\S+)$", self.workflow, flags=re.M)
        self.assertTrue(uses)
        for action in uses:
            self.assertRegex(action, r"^[\w.-]+/[\w.-]+@[0-9a-f]{40}$")
        self.assertIn("\npermissions:\n  contents: read\n", self.workflow)
        job = self.workflow[self.workflow.index("\n  propose:\n"):]
        self.assertIn("    if: github.ref == 'refs/heads/main'\n", job)
        granted = re.findall(r"^      (\S+): (read|write)\b", job, flags=re.M)
        self.assertEqual(sorted(granted), [("actions", "write"), ("contents", "write"), ("pull-requests", "write")])

    def test_writer_never_builds_or_runs_upstream_code(self):
        # The image build in ci, with a read-only token, does that.
        code = "\n".join(line for line in self.workflow.splitlines() if not line.lstrip().startswith("#"))
        for command in ("go build", "go test", "go vet", "go run", "docker", "compose.sh", "make "):
            self.assertNotIn(command, code)
        # Untrusted text reaches the shell only through the environment.
        self.assertNotRegex(self.workflow, r"(?m)^\s+run: .*\$\{\{")
        for block in re.findall(r"(?ms)^\s+run: \|\n(.*?)(?=^\s+- name:|\Z)", self.workflow):
            self.assertNotIn("${{", block)
        self.assertIn("REQUESTED_TAG: ${{ inputs.tag }}", self.workflow)

    def test_ci_runs_on_the_proposal_and_cannot_publish_it(self):
        self.assertIn('gh workflow run ci.yml --ref "$BRANCH"', self.workflow)
        self.assertIn("\n  workflow_dispatch:\n", self.ci)
        publish = self.ci.split("\n  publish-images:\n", 1)[1].split("    steps:", 1)[0]
        self.assertIn("github.ref == 'refs/heads/main' && github.event_name != 'pull_request'",
                      " ".join(publish.split()))
        # The branch name the script reports is the one the workflow pushes
        # and the one stale proposals are recognized by.
        self.assertIn('startswith("automation/cpa-")', self.workflow)
        source = read(ROOT / "scripts" / "cpa-upgrade.py")
        self.assertIn('"branch": f"automation/cpa-{tag}"', source)

    def test_closed_proposals_stay_closed(self):
        self.assertIn('gh pr list --head "$BRANCH" --state all', self.workflow)
        self.assertNotIn("--force", self.workflow)
        self.assertNotIn("gh pr merge", self.workflow)
        self.assertNotIn("auto_merge", self.workflow)


if __name__ == "__main__":
    unittest.main()
