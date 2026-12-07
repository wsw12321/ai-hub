import io
import json
import os
from pathlib import Path
import runpy
import subprocess
import sys
import tempfile
import unittest


READER = Path(__file__).resolve().parents[2] / "deploy/cpa-log-reader/reader.py"
CONTAINER = "ab" * 32
STAMP = b"2026-12-07T01:02:03.000000000Z "
LOG = STAMP + b"[2026-12-07 01:02:03] [--------] [warn ] "
EXECUTION = LOG + (b"[conductor_execution.go:4240] 429 |   1.5ms | upstream execution failed: "
                   b"provider=codex model=test auth=auth_file=test.json err=rate limit")
REFRESH = LOG + b"[conductor_refresh.go:2739] credential refresh failed for codex (test.json): token expired"
HEADER = b"CPA-LOGS/1\n"
END = b"CPA-LOGS/1 END\n"


class CPALogReaderTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.directory = Path(tmp.name)
        docker = self.directory / "docker"
        docker.write_text(f"""#!{sys.executable}
import json, os, sys

with open(os.environ['CALLS'], 'a') as calls:
    calls.write(json.dumps(sys.argv[1:]) + '\\n')
assert sys.stdin.buffer.read() == b''
if sys.argv[3] == 'ps':
    print(os.environ['IDS'])
else:
    os.write(2, b'Docker CLI diagnostic\\n')
    os.write(1, {LOG!r} + b'[other.go:123] credential refresh failed for keep-private\\n')
    if os.environ['WITH_LOGS'] == 'yes':
        os.write(1, {EXECUTION!r} + b'\\n')
        os.write(2, {REFRESH!r})
    sys.exit(int(os.environ['EXIT_CODE']))
""")
        docker.chmod(0o755)

    def query(self, ids=CONTAINER, with_logs=True, exit_code=0):
        calls = self.directory / "calls"
        calls.write_text("")
        env = dict(os.environ, PATH=f"{self.directory}:{os.environ['PATH']}",
                   CALLS=str(calls), IDS=ids, WITH_LOGS="yes" if with_logs else "no",
                   EXIT_CODE=str(exit_code))
        result = subprocess.run([sys.executable, "-I", str(READER)], env=env,
                                input=b"untrusted client-selected container\n",
                                capture_output=True, timeout=10)
        return result, [json.loads(line) for line in calls.read_text().splitlines()]

    def test_fixed_service_both_streams_and_complete_frame(self):
        result, calls = self.query()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, HEADER + EXECUTION + b"\n" + REFRESH + b"\n" + END)
        host = ["--host", "unix:///run/docker.sock"]
        self.assertEqual(calls, [
            host + ["ps", "--all", "--quiet", "--no-trunc",
                    "--filter", "label=com.docker.compose.project=codex-gateway",
                    "--filter", "label=com.docker.compose.service=codex-compat",
                    "--filter", "label=com.docker.compose.oneoff=False"],
            host + ["logs", "--timestamps", CONTAINER],
        ])

    def test_empty_success_is_distinguishable_from_failure(self):
        result, _ = self.query(with_logs=False)
        self.assertEqual((result.returncode, result.stdout), (0, HEADER + END))
        result, _ = self.query(with_logs=False, exit_code=1)
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(result.stdout, b"")

    def test_partial_scan_has_no_end_frame(self):
        result, _ = self.query(exit_code=1)
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(result.stdout, HEADER + EXECUTION + b"\n" + REFRESH + b"\n")

    def test_long_lines_keep_their_original_timestamp_boundary(self):
        noise = b"a" * 65536 + REFRESH + b"\n" + REFRESH + b"x" * 65000 + b"\n"
        entry = LOG + (b"[conductor_execution.go:4240] upstream execution failed: provider=claude "
                       b"model=test auth=auth_file=test.json duration=100ms err=unavailable\n")
        out = io.BytesIO()
        self.assertTrue(runpy.run_path(str(READER))["copy_log_lines"](io.BytesIO(noise + entry), out))
        self.assertEqual(out.getvalue(), HEADER + entry)

    def test_only_one_full_container_id_can_be_read(self):
        for ids in ("", CONTAINER + "\n" + "cd" * 32, CONTAINER[:12], "--help"):
            with self.subTest(ids=ids):
                result, calls = self.query(ids=ids)
                self.assertEqual(len(calls), 1)
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual(result.stdout, b"")


if __name__ == "__main__":
    unittest.main()
