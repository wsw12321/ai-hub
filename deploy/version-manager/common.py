"""Shared constants and bounded, non-interactive host commands."""
import os
from pathlib import Path
import re
import signal
import subprocess
import tempfile

ROOT = Path.cwd()
STATE = Path(os.environ.get("STATE_DIRECTORY", "/var/lib/codex-gateway-versions"))
REPOSITORY = os.environ.get("VERSION_REPOSITORY", "wsw12321/ai-hub").lower()
TOKEN_FILE = Path(os.environ.get("VERSION_TOKEN_FILE", "/etc/codex-gateway-versions/github-token"))
SERVICES = ("gateway", "codex-compat", "account-egress")
SHA_RE = re.compile(r"[0-9a-f]{40}")
BACKUP_RE = re.compile(r"gateway-[0-9]{8}T[0-9]{6}Z\.dump\.age")


class Failure(Exception):
    """An operator-facing error. Never interpolate process output or secrets."""


def run(*args, cwd=ROOT, timeout=60, error="宿主机命令执行失败"):
    # Keep deployment credentials on the host. In particular, don't inherit a
    # remote Docker context or credential paths in child scripts.
    env = {k: os.environ[k] for k in ("PATH", "HOME", "USER", "LANG") if k in os.environ}
    env.update(GIT_TERMINAL_PROMPT="0", GIT_SSH_COMMAND="ssh -oBatchMode=yes",
               DOCKER_HOST="unix:///var/run/docker.sock", LC_ALL="C.UTF-8")
    try:
        with subprocess.Popen(args, cwd=cwd, env=env, stdin=subprocess.DEVNULL,
                              stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                              start_new_session=True) as proc:
            try:
                output, _ = proc.communicate(timeout=timeout)
            except subprocess.TimeoutExpired:
                try:
                    os.killpg(proc.pid, signal.SIGTERM)
                    proc.communicate(timeout=30)
                except subprocess.TimeoutExpired:
                    os.killpg(proc.pid, signal.SIGKILL)
                except ProcessLookupError:
                    pass
                proc.communicate()
                raise Failure(error + "（超时）") from None
            if proc.returncode:
                raise Failure(error)
            return output.decode("utf-8", errors="replace").strip()
    except OSError:
        raise Failure(error) from None


def atomic(path, data):
    """Write private state or .env without ever truncating the active file."""
    with tempfile.NamedTemporaryFile(dir=path.parent, delete=False) as f:
        tmp = Path(f.name)
        try:
            f.write(data)
            f.flush()
            os.fsync(f.fileno())
            os.replace(tmp, path)
            directory = os.open(path.parent, os.O_DIRECTORY)
            try:
                os.fsync(directory)
            finally:
                os.close(directory)
        finally:
            tmp.unlink(missing_ok=True)
