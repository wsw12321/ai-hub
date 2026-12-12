"""Pin a main CI release to its immutable GHCR digests, including on rollback."""

import hashlib
from http.client import HTTPException
import io
import json
from pathlib import Path
import re
from urllib.error import HTTPError
from urllib.parse import urlsplit
from urllib.request import HTTPRedirectHandler, Request, build_opener
import zipfile
import zlib

from common import Failure, REPOSITORY, SERVICES, SHA_RE, STATE, TOKEN_FILE, atomic

MAX_MANIFEST = 16 * 1024
MAX_ZIP = 128 * 1024


class ArtifactRedirect(HTTPRedirectHandler):
    """Only the ZIP endpoint may redirect to GitHub's signed blob URL."""

    def redirect_request(self, req, fp, code, msg, headers, newurl):
        target = urlsplit(newurl)
        if (req.host != "api.github.com" or not req.selector.endswith("/zip")
                or target.scheme != "https" or target.username is not None or target.port not in (None, 443)
                or not (target.hostname or "").endswith((".blob.core.windows.net", ".githubusercontent.com"))):
            return None
        # A fresh request intentionally drops all API headers, especially the PAT.
        return Request(newurl)


def _get(endpoint, token, limit):
    req = Request(f"https://api.github.com/repos/{REPOSITORY}/actions/{endpoint}")
    req.add_unredirected_header("Authorization", f"Bearer {token}")
    req.add_header("Accept", "application/vnd.github+json")
    req.add_header("X-GitHub-Api-Version", "2022-11-28")
    with build_opener(ArtifactRedirect).open(req, timeout=25) as response:
        data = response.read(limit + 1)
        if response.status != 200 or len(data) > limit:
            raise Failure("GitHub 返回内容异常或过大。")
        return data


def _download(revision):
    try:
        token = TOKEN_FILE.read_text(encoding="ascii").strip()
    except OSError:
        raise Failure("无法读取 GitHub Actions 令牌，请检查宿主机配置。") from None
    if not re.fullmatch(r"[a-zA-Z0-9_]+", token):
        raise Failure("GitHub Actions 令牌格式错误。")

    def api(endpoint):
        return json.loads(_get(endpoint, token, 1024 * 1024))

    runs = api(f"workflows/ci.yml/runs?branch=main&head_sha={revision}&per_page=20")
    candidates = [run for run in runs["workflow_runs"]
                  if run["event"] in ("push", "workflow_dispatch")
                  and run["head_branch"] == "main" and run["head_sha"] == revision
                  and run["path"] == ".github/workflows/ci.yml"
                  and run["repository"]["full_name"].lower() == REPOSITORY
                  and (run["head_repository"] or {}).get("full_name", "").lower() == REPOSITORY]
    run = max(candidates, key=lambda item: item["run_number"], default=None)
    if (not run or type(run["id"]) is not int or run["status"] != "completed"
            or run["conclusion"] != "success"):
        raise Failure("该提交在 main 上的最新发布尚未通过 CI。")

    name = f"deployment-images-{revision}"
    artifacts = api(f"runs/{run['id']}/artifacts?name={name}")["artifacts"]
    if (len(artifacts) != 1 or artifacts[0]["name"] != name
            or artifacts[0]["expired"] is not False or type(artifacts[0]["id"]) is not int):
        raise Failure("未找到唯一有效的 CI 发布清单，产物可能已过期。")
    artifact = artifacts[0]
    data = _get(f"artifacts/{artifact['id']}/zip", token, MAX_ZIP)
    if artifact.get("digest") != "sha256:" + hashlib.sha256(data).hexdigest():
        raise Failure("CI 发布清单压缩包的 SHA-256 校验失败。")
    with zipfile.ZipFile(io.BytesIO(data)) as archive:
        member, = archive.infolist()
        if (member.orig_filename != "deployment-images.json" or member.file_size > MAX_MANIFEST
                or member.compress_type not in (zipfile.ZIP_STORED, zipfile.ZIP_DEFLATED)):
            raise Failure("CI 发布清单压缩包内容异常。")
        return archive.read(member)


def _validate(data, revision, tree):
    if len(data) > MAX_MANIFEST:
        raise Failure("CI 发布清单过大。")
    item = json.loads(data.decode("utf-8"))
    images = item["images"]
    if (type(item["schema_version"]) is not int or item["schema_version"] != 1
            or item["revision"] != revision or item["repository"] != REPOSITORY
            or item["platform"] != "linux/amd64" or images.keys() != set(SERVICES)):
        raise Failure("发布清单与目标仓库、提交、平台或服务不符。")
    # Legacy manifests lack both fields. Reused builds have a different SHA
    # from main, but their Git tree must match the deployment commit exactly.
    if "tree_sha" in item or "build_revision" in item:
        if item.get("tree_sha") != tree or not SHA_RE.fullmatch(item.get("build_revision", "")):
            raise Failure("镜像构建与目标提交的 Git 代码树不符。")
    for service in SERVICES:
        prefix = f"ghcr.io/{REPOSITORY}/{service}@sha256:"
        if not re.fullmatch(re.escape(prefix) + "[0-9a-f]{64}", images[service]):
            raise Failure("发布清单中的镜像来源或 SHA-256 格式错误。")


def manifest(revision: str, tree: str) -> Path:
    """Cache only verified releases in the service's private state directory."""
    if not re.fullmatch(r"[a-z0-9][a-z0-9-]*/[a-z0-9][a-z0-9_.-]*", REPOSITORY):
        raise Failure("GitHub 仓库配置无效。")
    if not SHA_RE.fullmatch(revision) or not SHA_RE.fullmatch(tree):
        raise Failure("Git 提交或代码树标识无效。")
    path = STATE / "releases" / f"{revision}.json"
    try:
        path.parent.mkdir(mode=0o700, exist_ok=True)
        if path.is_symlink() or path.parent.is_symlink() or (path.exists() and not path.is_file()):
            raise Failure("发布清单缓存路径异常。")
        if path.exists():
            with path.open("rb") as source:
                _validate(source.read(MAX_MANIFEST + 1), revision, tree)
            return path
        data = _download(revision)
        _validate(data, revision, tree)
        atomic(path, data)
        return path
    except HTTPError as exc:
        raise Failure(f"GitHub 请求失败（HTTP {exc.code}），请检查 Actions 读取权限和请求限额。") from None
    except (OSError, HTTPException, ValueError, KeyError, TypeError, AttributeError, RuntimeError,
            zipfile.BadZipFile, zlib.error):
        raise Failure("无法读取或验证 CI 发布清单，请检查网络、缓存和产物格式。") from None
