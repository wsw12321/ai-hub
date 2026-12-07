"""Serve one read-only snapshot of the Gateway's CPA container logs on stdout."""

import re
import subprocess
import sys


DOCKER = ["docker", "--host", "unix:///run/docker.sock"]
PROJECT = "codex-gateway"
SERVICE = "codex-compat"
HEADER = b"CPA-LOGS/1\n"
END = b"CPA-LOGS/1 END\n"
# Check Docker's timestamp and CPA's caller and warning format. Docker CLI
# diagnostics, access logs and unrelated warnings stay off the Gateway socket.
DIAGNOSTIC = re.compile(
    rb"^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{9}(?:Z|[+-]\d\d:\d\d) "
    rb"\[\d{4}-\d\d-\d\d \d\d:\d\d:\d\d\] \[[A-Za-z0-9_-]{1,8}\] \[warn *\] "
    rb"(?:\[conductor_execution\.go:\d+\] (?:\d{3} \| [^|\n]{1,64}\| )?upstream execution failed: provider="
    rb"|\[conductor_refresh\.go:\d+\] credential refresh failed for )"
)
LINE_LIMIT = 16 * 1024  # Same bound as the Gateway log parser.


def copy_log_lines(source, output):
    started = False
    while line := source.readline(LINE_LIMIT + 1):
        if len(line) > LINE_LIMIT:
            # Discard the entire line, including any plausible marker in a
            # later fragment. CPA's bounded diagnostics fit in LINE_LIMIT.
            while line and not line.endswith(b"\n"):
                line = source.readline(LINE_LIMIT + 1)
            continue
        if not DIAGNOSTIC.match(line):
            continue
        if not started:
            output.write(HEADER)
            started = True
        output.write(line)
        if not line.endswith(b"\n"):
            output.write(b"\n")
    return started


def serve(output):
    result = subprocess.run(
        DOCKER + [
            "ps", "--all", "--quiet", "--no-trunc",
            "--filter", f"label=com.docker.compose.project={PROJECT}",
            "--filter", f"label=com.docker.compose.service={SERVICE}",
            "--filter", "label=com.docker.compose.oneoff=False",
        ],
        stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
        check=True, timeout=5,
    )
    # Bind this scan to one immutable ID even if the service is recreated.
    container = result.stdout.strip()
    if not re.fullmatch(rb"[0-9a-f]{64}", container):
        return False

    with subprocess.Popen(
        DOCKER + ["logs", "--timestamps", container.decode("ascii")],
        stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
    ) as logs:
        try:
            # Docker sends the container's stderr to the CLI's stderr too.
            # Take matching warning lines from both streams, in order.
            started = copy_log_lines(logs.stdout, output)
            if logs.wait() != 0:
                return False
            if not started:
                output.write(HEADER)
            output.write(END)
            output.flush()
            return True
        finally:
            if logs.poll() is None:
                logs.kill()


if __name__ == "__main__":
    try:
        success = serve(sys.stdout.buffer)
    except (OSError, subprocess.SubprocessError):
        success = False
    sys.exit(0 if success else 1)
