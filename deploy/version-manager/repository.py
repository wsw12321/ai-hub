"""Manage an isolated selection and a clean, detached deployment checkout."""
import json
import re

from common import ROOT, STATE, REPOSITORY, SHA_RE, Failure, atomic, run

MAIN = "refs/remotes/origin/main"
STAGE = STATE / "selection"
ENV = ROOT / ".env"
VERSION_KEYS = ("GATEWAY_IMAGE_TAG", "GATEWAY_VERSION", "GATEWAY_REVISION")


def git(*args, cwd=None, error="读取 Git 仓库失败"):
    return run("git", "-c", "core.hooksPath=/dev/null", *args, cwd=cwd or ROOT, error=error, timeout=120)


def fetch(log):
    url = git("remote", "get-url", "origin").lower().removesuffix(".git")
    if url not in {p + REPOSITORY for p in ("https://github.com/", "git@github.com:",
                                           "ssh://git@github.com/")}:
        raise Failure("origin 与运维服务配置的 GitHub 仓库不符")
    log("正在获取 main 提交")
    git("fetch", "--no-tags", "--no-recurse-submodules", "origin", "refs/heads/main:" + MAIN,
        error="获取 main 失败，请检查 Git 只读凭据或网络")
    log("最新提交 " + git("rev-parse", MAIN)[:12])


def commits():
    try:
        lines = git("log", "-50", "--first-parent", "--format=%H%x09%cI%x09%s", MAIN)
    except Failure:
        return []  # A fresh deployment may not have a remote tracking branch yet.
    result = []
    for line in lines.splitlines():
        fields = line.split("\t", 2)
        if len(fields) >= 2 and SHA_RE.fullmatch(fields[0]):
            result.append(dict(revision=fields[0], date=fields[1],
                               subject=fields[2][:240] if len(fields) > 2 else ""))
    return result


def clean(path):
    if git("status", "--porcelain", "--untracked-files=normal", cwd=path):
        raise Failure("工作区存在未提交文件，请在宿主机处理后重试")


def selected():
    return git("rev-parse", "HEAD", cwd=STAGE) if STAGE.is_dir() else ""


def stage(revision, log):
    if not SHA_RE.fullmatch(revision):
        raise Failure("提交号格式错误")
    git("merge-base", "--is-ancestor", revision, MAIN, error="提交不在 main 的历史中")
    if not STAGE.exists():
        git("worktree", "add", "--detach", str(STAGE), revision, error="无法创建独立的 Git 工作区")
    else:
        clean(STAGE)
        checkout(revision, STAGE)
    clean(STAGE)
    if selected() != revision:
        raise Failure("独立工作区与目标提交不符")
    log(f"已在独立工作区检出 {revision[:12]}")
    return git("rev-parse", "HEAD^{tree}", cwd=STAGE)


def checkout(revision, path=None):
    git("checkout", "--no-overwrite-ignore", "--detach", revision, cwd=path,
        error="切换提交失败，请检查工作区和本地配置")


def version_env(raw, revision):
    # Do not parse, expand or reserialize other Compose settings. Reject
    # duplicate keys, export syntax and quoted values for the three release IDs.
    for key in VERSION_KEYS:
        if len(re.findall(rb"(?m)^[ \t]*(?:export[ \t]+)?" + key.encode() + rb"[ \t]*=", raw)) != 1:
            raise Failure(".env 中缺少版本字段或存在重复定义")
        raw, count = re.subn(rb"(?m)^" + key.encode() + rb"=[\w.-]+(?=\r?$)",
                             key.encode() + b"=" + revision.encode(), raw)
        if count != 1:
            raise Failure(".env 中的三个版本字段需使用不带引号的单行赋值")
    return raw


def previous():
    path = STATE / "previous.json"
    return json.loads(path.read_bytes()) if path.exists() else {}


def save(name, data):
    atomic(STATE / name, json.dumps(data).encode())
