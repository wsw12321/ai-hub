"""Exercise the deployment transaction in a real, disposable Git repository."""
from contextlib import ExitStack
import json
from pathlib import Path
import sys
import tempfile
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "deploy/version-manager"))
try:
    import containers
    import database
    import operations
    import release
    import repository as repo
    from common import Failure, SERVICES
finally:
    sys.path.pop(0)


class DeploymentTests(unittest.TestCase):
    def setUp(self):
        stack = ExitStack()
        self.addCleanup(stack.close)
        tmp = Path(stack.enter_context(tempfile.TemporaryDirectory()))
        self.root = tmp / "checkout"
        self.state = tmp / "state"
        self.state.mkdir()
        self.root.mkdir()
        self.env = self.root / ".env"
        self.pending = self.state / "pending.json"
        stack.enter_context(patch.multiple(repo, STATE=self.state, ROOT=self.root,
                                           ENV=self.env, STAGE=self.state / "selection"))
        stack.enter_context(patch.multiple(operations, ROOT=self.root, PENDING=self.pending))
        repo.git("init", "-b", "main")
        repo.git("config", "user.email", "version@example.invalid")
        repo.git("config", "user.name", "Version test")
        repo.git("config", "commit.gpgsign", "false")
        (self.root / ".gitignore").write_text(".env\n.egress-apply.lock\n")
        marker = self.root / "deploy/version-manager/manager.py"
        marker.parent.mkdir(parents=True)
        marker.touch()
        repo.git("add", ".")
        repo.git("commit", "-m", "first")
        self.old = repo.git("rev-parse", "HEAD")
        (self.root / "second").touch()
        repo.git("add", "second")
        repo.git("commit", "-m", "second")
        self.new = repo.git("rev-parse", "HEAD")
        repo.git("update-ref", repo.MAIN, self.new)
        repo.checkout(self.old)
        self.original = ("# synthetic\nOTHER='unchanged'\n" + "".join(
            f"{key}={self.old}\n" for key in repo.VERSION_KEYS)).encode()
        self.env.write_bytes(self.original)

        def mock(module, name, **kwargs):
            return stack.enter_context(patch.object(module, name, **kwargs))

        self.events = []
        self.log = []
        self.current = {k: "sha256:" + "a" * 64 for k in SERVICES}
        self.target = {k: "sha256:" + "b" * 64 for k in SERVICES}
        self.real_fetch = repo.fetch
        self.fetch = mock(repo, "fetch")
        self.manifest = mock(release, "manifest")
        self.pull = mock(containers, "pull", return_value=self.target)
        self.tag = mock(containers, "tag")
        self.running = mock(containers, "running", return_value=self.current)
        self.models = mock(containers, "model", side_effect=lambda rev: {
            name: {"image": name + ":" + rev} for name in SERVICES})
        self.validate = mock(containers, "validate")
        self.compose = mock(containers, "compose")
        mock(operations, "run", side_effect=lambda *a, **kw: self.events.append("pricing"))
        self.check = mock(database, "check", return_value=0)
        self.drain = mock(containers, "drain", side_effect=lambda: self.events.append("drain"))
        self.backup = mock(database, "backup", side_effect=lambda log: self.events.append("backup"))
        self.drill = mock(database, "drill", side_effect=lambda name, log: self.events.append("drill"))
        self.start = mock(containers, "start", side_effect=self.events.append)
        self.verify = mock(containers, "verify", side_effect=lambda *a: self.events.append("verify"))

    def execute(self, action="upgrade", **kwargs):
        operations.execute(dict(action=action, revision=self.new, **kwargs), self.log.append)

    def assert_original(self):
        self.assertEqual(repo.git("rev-parse", "HEAD"), self.old)
        self.assertEqual(self.env.read_bytes(), self.original)
        self.assertFalse(self.pending.exists())

    def test_select_and_prefetch_do_not_change_live_tags_checkout_or_env(self):
        self.assertEqual([item["subject"] for item in repo.commits()], ["second", "first"])
        self.execute("select")
        self.assertEqual(repo.selected(), self.new)
        self.manifest.assert_not_called()
        self.execute("pull")
        self.manifest.assert_called_once_with(self.new, repo.git("rev-parse", self.new + "^{tree}"))
        self.tag.assert_not_called()
        self.assert_original()
        self.assertEqual(self.events, [])

    def test_unsupported_git_and_modified_checkout(self):
        with self.assertRaises(Failure):
            repo.stage("f" * 40, self.log.append)
        with self.assertRaises(Failure):
            repo.stage("--help", self.log.append)
        (self.root / "uncommitted").touch()
        with self.assertRaises(Failure):
            self.execute()
        self.tag.assert_not_called()
        self.assert_original()

    def test_reject_untrusted_origin_and_ambiguous_env(self):
        repo.git("remote", "add", "origin", "https://example.invalid/other/repo")
        with self.assertRaises(Failure):
            self.real_fetch(self.log.append)
        for data in (b"", self.original + b" export GATEWAY_VERSION=other\n",
                     self.original.replace(b"GATEWAY_VERSION=", b"GATEWAY_VERSION=\n")):
            with self.assertRaises(Failure):
                repo.version_env(data, self.new)

    def test_full_deploy_and_offline_rollback(self):
        self.execute()
        self.assertEqual(self.events, ["pricing", "drain", "backup", "drill",
                                      "account-egress", "codex-compat", "gateway", "verify"])
        self.assertEqual(repo.previous()["images"], self.current)
        self.assertEqual(self.env.read_bytes(), self.original.replace(self.old.encode(), self.new.encode()))
        self.assertEqual(repo.git("rev-parse", "HEAD"), self.new)
        self.running.return_value = self.target
        operations.execute(dict(action="rollback", revision=self.old), self.log.append)
        self.assert_original()
        self.assertEqual(repo.previous()["revision"], self.new)
        self.assertEqual(self.verify.call_args.args[0], self.current)
        self.assertEqual(self.pull.call_count, 1)
        self.assertEqual(self.fetch.call_count, 1)

    def test_partial_service_requires_matching_peers(self):
        with self.assertRaisesRegex(Failure, "整组"):
            self.execute(service="codex-compat")
        self.assert_original()
        self.pull.return_value = {**self.current, "codex-compat": self.target["codex-compat"]}
        self.execute(service="codex-compat")
        self.assertNotIn("account-egress", self.events)
        self.assertEqual(self.events[-3:], ["codex-compat", "gateway", "verify"])

    def test_validation_failure_before_outage(self):
        self.validate.side_effect = Failure("invalid")
        with self.assertRaises(Failure):
            self.execute()
        self.assert_original()
        self.drain.assert_not_called()
        self.assertEqual(self.tag.call_args.args[0], self.current)

    def test_restore_drill_failure_restores_previous_release(self):
        self.drill.side_effect = Failure("invalid")
        with self.assertRaisesRegex(Failure, "已恢复"):
            self.execute()
        self.assert_original()
        self.assertEqual(self.verify.call_args.args[0], self.current)
        self.assertEqual(self.start.call_count, 3)

    def test_unhealthy_gateway_without_migration_rolls_back(self):
        self.start.side_effect = [None, None, Failure("unhealthy"), None, None, None]
        with self.assertRaisesRegex(Failure, "已恢复"):
            self.execute()
        self.assert_original()
        self.assertEqual(self.verify.call_args.args[0], self.current)

    def test_dependency_failure_before_migration_recovers(self):
        self.check.side_effect = [0, 1, 1, 0]
        self.start.side_effect = [Failure("dependency"), None, None, None]
        with self.assertRaisesRegex(Failure, "已恢复"):
            self.execute()
        self.assert_original()

    def test_possible_migration_blocks_automatic_downgrade_and_subsequent_restart(self):
        self.check.side_effect = [0, 1, 1]
        self.start.side_effect = [None, None, Failure("unhealthy")]
        with self.assertRaisesRegex(Failure, "禁止自动回退"):
            self.execute()
        self.assertEqual(json.loads(self.pending.read_bytes())["baseline"]["revision"], self.old)
        self.assertEqual(repo.git("rev-parse", "HEAD"), self.new)
        with self.assertRaisesRegex(Failure, "pending"):
            operations.execute(dict(action="restart", service="gateway"), self.log.append)
        self.compose.assert_not_called()

    def test_stale_rollback_rejected(self):
        with self.assertRaisesRegex(Failure, "上一版本"):
            self.execute("rollback")
        self.assert_original()


class ContainerTests(unittest.TestCase):
    def test_running_requires_healthy_matching_images(self):
        refs = {k: k for k in SERVICES}
        ids = {k: "sha256:" + "a" * 64 for k in SERVICES}
        inventory = {k: dict(image=k, ident=ids[k], status="running", health="healthy")
                     for k in SERVICES}
        with patch.object(containers, "inventory", return_value=inventory):
            self.assertEqual(containers.running(refs), ids)
            inventory["gateway"]["image"] = "wrong"
            with self.assertRaises(Failure):
                containers.running(refs)
            inventory["gateway"].update(image="gateway", health="unhealthy")
            with self.assertRaises(Failure):
                containers.running(refs)

    def test_pull_only_uses_verified_refs_and_does_not_retag(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "manifest"
            images = {k: "ghcr.io/test/" + k + "@sha256:" + "a" * 64 for k in SERVICES}
            path.write_text(json.dumps({"images": images}))
            ident = "sha256:" + "b" * 64
            with patch.object(containers, "run", return_value="linux/amd64 " + ident) as run:
                self.assertEqual(containers.pull(path, lambda message: None), dict.fromkeys(SERVICES, ident))
                self.assertEqual(run.call_count, 6)
                for call in run.call_args_list:
                    self.assertIn(call.args[-1], images.values())
                    self.assertNotIn("tag", call.args)
                run.return_value = "linux/arm64 " + ident
                with self.assertRaises(Failure):
                    containers.pull(path, lambda message: None)
