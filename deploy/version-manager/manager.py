"""Socket-activated, single-writer version manager for the Owner dashboard."""

from copy import deepcopy
from datetime import datetime, timezone
import fcntl
from http.server import BaseHTTPRequestHandler
import json
import os
import re
import socket
import socketserver
import struct
import sys
import threading
import uuid

from common import BACKUP_RE, Failure, SERVICES, SHA_RE, STATE, atomic
import operations


HISTORY_LIMIT = 20
LOG_LIMIT = 40
GATEWAY_UID = 10001


def valid_request(data):
    if not isinstance(data, dict) or not all(isinstance(v, str) for v in data.values()):
        return False
    if not re.fullmatch(r"[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}", data.get("actor", "")):
        return False
    action = data.get("action")
    fields = data.keys() - {"actor", "action"}
    if action in ("fetch", "backup"):
        return not fields
    if action == "drill":
        return fields == {"backup"} and bool(BACKUP_RE.fullmatch(data["backup"]))
    if action == "restart":
        return fields == {"service"} and data["service"] in SERVICES
    if action == "upgrade" and data.get("service") in SERVICES:
        fields.remove("service")
    return (action in ("select", "pull", "upgrade", "rollback") and fields == {"revision"}
            and bool(SHA_RE.fullmatch(data["revision"])))


def now():
    return datetime.now(timezone.utc).isoformat(timespec="seconds")


def append_line(job, message):
    line = " ".join(message.split()).encode("utf-8")[:384].decode("utf-8", "ignore")
    job["logs"].append(line)
    del job["logs"][:-LOG_LIMIT]


class Jobs:
    """Only the worker mutates an accepted job. HTTP disconnects never cancel it."""

    def __init__(self, directory):
        self.path = directory / "jobs.json"
        self.lock = threading.Lock()
        self.history = json.loads(self.path.read_text("utf-8")) if self.path.exists() else []
        # Never replay a potentially destructive step after a host restart.
        for job in self.history:
            if job["status"] == "running":
                job.update(status="failed", finished_at=now())
                append_line(job, "运维服务意外中断，请检查容器和数据库状态后再操作。")
                self.save()

    def save(self):
        atomic(self.path, json.dumps(self.history, ensure_ascii=False).encode("utf-8"))

    def snapshot(self):
        with self.lock:
            return deepcopy(self.history)

    def submit(self, data):
        with self.lock:
            if self.history and self.history[0]["status"] == "running":
                return None
            job = dict(revision="", service="", backup="")
            job.update(data, id=uuid.uuid4().hex, status="running", started_at=now(),
                       finished_at="", logs=[])
            previous = self.history
            self.history = [job, *previous[:HISTORY_LIMIT - 1]]
            try:
                self.save()
                threading.Thread(target=self.run, args=(data, job)).start()
            except Exception:
                self.history = previous
                raise
            return deepcopy(job)

    def run(self, data, job):
        def record(message, status=None):
            with self.lock:
                if message:
                    append_line(job, message)
                if status:
                    job.update(status=status, finished_at=now())
                try:
                    self.save()
                except OSError:
                    # A full disk must not prevent recovery of a stopped Gateway.
                    # Further submissions must still pass the initial save.
                    print("Cannot persist version job progress", file=sys.stderr)

        try:
            operations.execute(data, record)
        except Failure as exc:
            record(str(exc), "failed")
        except Exception:
            # Exception text and command output can carry deployment secrets.
            record("运维任务异常，请在宿主机检查部署环境。", "failed")
        else:
            record("", "succeeded")


def unique_fields(pairs):
    result = dict(pairs)
    if len(result) != len(pairs):
        raise ValueError("duplicate field")
    return result


class Handler(BaseHTTPRequestHandler):
    timeout = 5

    def log_message(self, *args):
        pass  # No client-controlled paths, request fragments or parameters in journald.

    def reply(self, status, value=None):
        body = json.dumps(value or {}, ensure_ascii=False).encode("utf-8")
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        if self.path != "/state":
            return self.reply(404)
        try:
            # Poll once more if a job completes while collecting container state.
            jobs = self.server.jobs.snapshot()
            state = operations.snapshot()
            state["jobs"] = jobs
        except Exception:
            return self.reply(503)
        self.reply(200, state)

    def do_POST(self):
        if self.path != "/jobs":
            return self.reply(404)
        if ("Transfer-Encoding" in self.headers or self.headers.get_content_type() != "application/json"
                or len(self.headers.get_all("Content-Length", [])) != 1):
            return self.reply(400)
        try:
            length = int(self.headers["Content-Length"])
            if not 0 < length <= 2048:
                return self.reply(400)
            raw = self.rfile.read(length)
            data = json.loads(raw.decode("utf-8"), object_pairs_hook=unique_fields)
            if len(raw) != length or not valid_request(data):
                return self.reply(400)
        except (ValueError, RecursionError):
            return self.reply(400)
        try:
            job = self.server.jobs.submit(data)
        except Exception:
            return self.reply(503)
        self.reply(202 if job else 409, job)


class Server(socketserver.UnixStreamServer):
    def __init__(self, listener, jobs):
        # systemd owns the listening socket and the permission policy.
        socketserver.BaseServer.__init__(self, listener.getsockname(), Handler)
        self.socket = listener
        self.jobs = jobs

    def verify_request(self, request, client_address):
        creds = request.getsockopt(socket.SOL_SOCKET, socket.SO_PEERCRED, struct.calcsize("iII"))
        return struct.unpack("iII", creds)[1] == GATEWAY_UID

    def handle_error(self, request, client_address):
        # The Gateway is expected to disconnect while it is being replaced.
        pass


def main():
    if os.environ.get("LISTEN_PID") != str(os.getpid()) or os.environ.get("LISTEN_FDS") != "1":
        raise SystemExit("Start the manager via its systemd socket")
    with socket.socket(fileno=3) as listener, (STATE / "manager.lock").open("a") as lock:
        listener.set_inheritable(False)
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        with Server(listener, Jobs(STATE)) as server:
            server.serve_forever()


if __name__ == "__main__":
    main()
