"""Exercise the host daemon over real Unix HTTP without touching Git or Docker."""

import http.client
import json
import os
from pathlib import Path
import socket
import sys
import tempfile
import threading
import time
import unittest
from unittest.mock import patch


SOURCE = Path(__file__).resolve().parents[2] / "deploy/version-manager"
sys.path.insert(0, str(SOURCE))
try:
    import manager
finally:
    sys.path.pop(0)

ACTOR = "00000000-0000-0000-0000-000000000001"
SHA = "a" * 40
BACKUP = "gateway-20260401T000000Z.dump.age"


class VersionManagerTests(unittest.TestCase):
    def test_request_allowlist(self):
        for data in [
            dict(action="fetch"), dict(action="backup"), dict(action="drill", backup=BACKUP),
            dict(action="restart", service="gateway"), dict(action="upgrade", revision=SHA),
            dict(action="upgrade", revision=SHA, service="codex-compat"),
            dict(action="pull", revision=SHA), dict(action="select", revision=SHA),
            dict(action="rollback", revision=SHA),
        ]:
            with self.subTest(data=data):
                self.assertTrue(manager.valid_request(dict(data, actor=ACTOR)))
                self.assertFalse(manager.valid_request(data))
                self.assertFalse(manager.valid_request(dict(data, actor=ACTOR, extra="")))
        for data in [
            dict(action="backup", revision=SHA), dict(action="pull", revision=SHA + "\n"),
            dict(action="select", revision="main"), dict(action="rollback", revision=42),
            dict(action="shell"), dict(action="restart", service="postgres"),
            dict(action="upgrade", revision=SHA, service="--help"), dict(action="upgrade"),
            dict(action="rollback", service="gateway", revision=SHA),
            dict(action="drill", backup="../" + BACKUP), dict(action="drill", backup=BACKUP + ".sha256"),
        ]:
            with self.subTest(data=data):
                self.assertFalse(manager.valid_request(dict(data, actor=ACTOR)))

    def test_interrupted_job_is_not_replayed(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "jobs.json"
            path.write_text(json.dumps([dict(status="running", finished_at="", logs=[])]))
            with patch.object(manager.operations, "execute") as execute:
                restored, = manager.Jobs(path.parent).snapshot()
                execute.assert_not_called()
            self.assertEqual(restored["status"], "failed")
            self.assertTrue(restored["finished_at"])
            self.assertIn("中断", restored["logs"][-1])
            self.assertEqual(json.loads(path.read_text()), [restored])
            self.assertEqual(path.stat().st_mode & 0o777, 0o600)

    def test_journal_failure_blocks_dispatch(self):
        with tempfile.TemporaryDirectory() as directory:
            jobs = manager.Jobs(Path(directory))
            with patch.object(manager.operations, "execute") as execute, \
                    patch.object(jobs, "save", side_effect=OSError):
                with self.assertRaises(OSError):
                    jobs.submit(dict(action="fetch", actor=ACTOR))
                execute.assert_not_called()
                self.assertEqual(jobs.snapshot(), [])


@unittest.skipUnless(hasattr(socket, "SO_PEERCRED"), "requires Linux Unix peer credentials")
class VersionSocketTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.path = str(Path(tmp.name) / "versions.sock")
        listener = socket.socket(socket.AF_UNIX)
        self.addCleanup(listener.close)
        listener.bind(self.path)
        listener.listen()
        self.jobs = manager.Jobs(Path(tmp.name))
        self.server = manager.Server(listener, self.jobs)
        self.addCleanup(self.server.server_close)
        uid = patch.object(manager, "GATEWAY_UID", os.getuid())
        snapshot = patch.object(manager.operations, "snapshot", return_value={"commits": []})
        execute = patch.object(manager.operations, "execute", return_value=None)
        for mock in (uid, snapshot, execute):
            self.addCleanup(mock.stop)
        uid.start()
        snapshot.start()
        self.execute = execute.start()
        thread = threading.Thread(target=self.server.serve_forever, args=(0.01,))
        thread.start()
        self.addCleanup(thread.join)
        self.addCleanup(self.server.shutdown)

    def request(self, body=None, path=None, length=None):
        conn = http.client.HTTPConnection("manager")
        try:
            conn.sock = socket.socket(socket.AF_UNIX)
            conn.sock.settimeout(2)
            conn.sock.connect(self.path)
            if body is None:
                conn.request("GET", path or "/state")
            else:
                if isinstance(body, dict):
                    body = json.dumps(dict(body, actor=ACTOR))
                headers = {"Content-Type": "application/json"}
                if length is not None:
                    headers["Content-Length"] = str(length)
                conn.request("POST", path or "/jobs", body, headers)
            response = conn.getresponse()
            return response.status, json.loads(response.read())
        finally:
            conn.close()

    def wait_for_job(self):
        deadline = time.monotonic() + 3
        while time.monotonic() < deadline:
            job = self.jobs.snapshot()[0]
            if job["status"] != "running":
                return job
            time.sleep(0.01)
        self.fail("worker did not finish")

    def test_job_survives_client_disconnect_and_excludes_second_job(self):
        started, resume = threading.Event(), threading.Event()

        def execute(request, log):
            log("正在拉取")
            started.set()
            resume.wait(3)

        self.execute.side_effect = execute
        try:
            code, accepted = self.request(dict(action="pull", revision=SHA))
            self.assertEqual(code, 202)
            self.assertEqual(accepted["status"], "running")
            self.assertTrue(started.wait(2))
            self.assertEqual(self.request(dict(action="backup"))[0], 409)
            code, state = self.request()
            self.assertEqual(code, 200)
            self.assertEqual(state["commits"], [])
            self.assertEqual(state["jobs"][0]["logs"], ["正在拉取"])
        finally:
            resume.set()
        done = self.wait_for_job()
        self.assertEqual(done["id"], accepted["id"])
        self.assertEqual(done["actor"], ACTOR)
        self.assertEqual(done["status"], "succeeded")
        self.assertTrue(done["finished_at"])
        self.assertEqual(json.loads(self.jobs.path.read_text()), [done])
        self.execute.assert_called_once()

    def test_failure_diagnostics_and_history_are_bounded(self):
        with patch.object(manager, "HISTORY_LIMIT", 2), patch.object(manager, "LOG_LIMIT", 2):
            self.execute.side_effect = OSError("sensitive stderr")
            self.assertEqual(self.request(dict(action="backup"))[0], 202)
            self.assertEqual(self.wait_for_job()["status"], "failed")
            self.assertNotIn("sensitive stderr", self.jobs.path.read_text())

            def fail(request, log):
                log("old")
                log("进度" * 1000)
                raise manager.Failure("校验失败")

            self.execute.side_effect = fail
            for _ in range(2):
                self.assertEqual(self.request(dict(action="fetch"))[0], 202)
                failed = self.wait_for_job()
                self.assertEqual(failed["status"], "failed")
                self.assertEqual(len(failed["logs"]), 2)
                self.assertLessEqual(len(failed["logs"][0].encode()), 384)
                self.assertEqual(failed["logs"][1], "校验失败")
            self.assertEqual(len(self.request()[1]["jobs"]), 2)

    def test_reject_invalid_input_and_wrong_peer(self):
        self.assertEqual(self.request(path="/state?debug")[0], 404)
        for body in ['{"action":"backup","action":"fetch","actor":"' + ACTOR + '"}',
                     "{", "[]", "{}", dict(action="backup", file="/tmp/x")]:
            self.assertEqual(self.request(body)[0], 400)
        # The daemon rejects an oversized length before reading the body.
        # Sending a second HTTP chunk could race its close and raise EPIPE.
        self.assertEqual(self.request(b"", length=2049)[0], 400)
        with patch.object(manager, "GATEWAY_UID", os.getuid() + 1):
            with self.assertRaises(ConnectionError):
                self.request(dict(action="backup"))
        self.execute.assert_not_called()
