"""Exercise GitHub release verification without accessing GitHub or Docker."""

import hashlib
import io
import json
from pathlib import Path
import sys
import tempfile
import unittest
from unittest.mock import patch
from urllib.error import HTTPError
from urllib.request import Request
import zipfile

sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "deploy/version-manager"))
try:
    import release
finally:
    sys.path.pop(0)

REPO = "example/gateway"
REVISION, TREE, BUILD = [c * 40 for c in "abc"]
NAME = f"deployment-images-{REVISION}"


class ReleaseTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.token = self.root / "token"
        self.token.write_text("test_token\n")
        self.cache = self.root / "releases" / f"{REVISION}.json"
        self.run = {
            "event": "push", "id": 44, "run_number": 2, "head_branch": "main", "head_sha": REVISION,
            "path": ".github/workflows/ci.yml", "repository": {"full_name": REPO},
            "head_repository": {"full_name": REPO}, "status": "completed", "conclusion": "success",
        }
        self.runs = [self.run]
        self.artifact = {"name": NAME, "expired": False, "id": 73}
        self.artifacts = [self.artifact]
        self.item = {
            "schema_version": 1, "revision": REVISION, "tree_sha": TREE, "build_revision": BUILD,
            "repository": REPO, "platform": "linux/amd64",
            "images": {name: f"ghcr.io/{REPO}/{name}@sha256:" + "a" * 64 for name in release.SERVICES},
        }
        self.pack()
        config = patch.multiple(release, STATE=self.root, REPOSITORY=REPO, TOKEN_FILE=self.token)
        config.start()
        self.addCleanup(config.stop)
        get = patch.object(release, "_get", side_effect=self.fetch)
        self.get = get.start()
        self.addCleanup(get.stop)

    def pack(self, filename="deployment-images.json", data=None):
        stream = io.BytesIO()
        with zipfile.ZipFile(stream, "w", compression=zipfile.ZIP_DEFLATED) as archive:
            archive.writestr(filename, json.dumps(self.item) if data is None else data)
        self.archive = stream.getvalue()
        self.artifact["digest"] = "sha256:" + hashlib.sha256(self.archive).hexdigest()

    def fetch(self, endpoint, token, limit):
        self.assertEqual(token, "test_token")
        if endpoint == f"workflows/ci.yml/runs?branch=main&head_sha={REVISION}&per_page=20":
            return json.dumps({"workflow_runs": self.runs})
        if endpoint == f"runs/44/artifacts?name={NAME}":
            return json.dumps({"artifacts": self.artifacts})
        self.assertEqual(endpoint, "artifacts/73/zip")
        self.assertEqual(limit, release.MAX_ZIP)
        return self.archive

    def assert_rejected(self):
        with self.assertRaises(release.Failure):
            release.manifest(REVISION, TREE)
        self.assertFalse(self.cache.exists())

    def test_reused_build_and_private_offline_cache(self):
        self.assertEqual(release.manifest(REVISION, TREE), self.cache)
        self.assertEqual(json.loads(self.cache.read_bytes()), self.item)
        self.assertEqual(self.cache.stat().st_mode & 0o777, 0o600)
        self.token.unlink()
        self.assertEqual(release.manifest(REVISION, TREE), self.cache)
        with self.assertRaises(release.Failure):
            release.manifest(REVISION, BUILD)
        self.cache.write_text("{}")
        with self.assertRaises(release.Failure):
            release.manifest(REVISION, TREE)
        self.assertEqual(self.get.call_count, 3)

    def test_legacy_manual_main_release(self):
        del self.item["tree_sha"], self.item["build_revision"]
        self.run["event"] = "workflow_dispatch"
        self.pack()
        self.assertEqual(release.manifest(REVISION, TREE), self.cache)

    def test_reject_untrusted_runs_and_artifacts(self):
        for obj, key, value in [
            (self.run, "head_branch", "other"), (self.run, "event", "pull_request"),
            (self.run, "head_sha", BUILD), (self.run, "head_repository", {"full_name": "fork/gateway"}),
            (self.run, "repository", {"full_name": "fork/gateway"}), (self.run, "status", "in_progress"),
            (self.run, "path", ".github/workflows/other.yml"), (self.run, "conclusion", "failure"),
            (self.artifact, "expired", True), (self.artifact, "digest", "sha256:" + "f" * 64),
            (self.artifact, "name", "unrelated"), (self.artifact, "id", "../../other"),
        ]:
            with self.subTest(key=key, value=value), patch.dict(obj, {key: value}):
                self.assert_rejected()
        self.runs.append(dict(self.run, run_number=3, conclusion="failure"))
        self.assert_rejected()
        self.runs.pop()
        self.artifacts.append(self.artifact)
        self.assert_rejected()

    def test_manifest_must_match_release(self):
        for obj, key, value in [
            (self.item, "revision", BUILD), (self.item, "tree_sha", BUILD),
            (self.item, "build_revision", BUILD + "\n"), (self.item, "platform", "linux/arm64"),
            (self.item, "repository", "fork/gateway"), (self.item, "schema_version", True),
            (self.item["images"], "untrusted", "unexpected"),
            (self.item["images"], "gateway", self.item["images"]["codex-compat"]),
            (self.item["images"], "gateway", self.item["images"]["gateway"] + "\n"),
        ]:
            with self.subTest(key=key, value=value), patch.dict(obj, {key: value}):
                self.pack()
                self.assert_rejected()
        del self.item["build_revision"]
        self.pack()
        self.assert_rejected()

    def test_archive_name_and_size(self):
        self.pack("../outside")
        self.assert_rejected()
        self.pack(data=json.dumps(self.item) + " " * release.MAX_MANIFEST)
        self.assert_rejected()

    def test_invalid_repository_revision_or_cache_never_downloads(self):
        with patch.object(release, "REPOSITORY", "owner/repo/../other"):
            self.assert_rejected()
        with self.assertRaises(release.Failure):
            release.manifest("../outside", TREE)
        self.cache.parent.mkdir()
        self.cache.symlink_to(self.token)
        with self.assertRaises(release.Failure):
            release.manifest(REVISION, TREE)
        self.get.assert_not_called()

    def test_no_token_or_download_link_in_error(self):
        self.get.side_effect = HTTPError("https://download.invalid/?secret", 403, "test_token", {}, None)
        with self.assertRaises(release.Failure) as err:
            release.manifest(REVISION, TREE)
        self.assertNotIn("test_token", str(err.exception))
        self.assertNotIn("secret", str(err.exception))


class GitHubRequestTests(unittest.TestCase):
    def test_only_the_api_receives_authorization_and_large_responses_fail(self):
        with patch.object(release, "build_opener") as opener:
            stream = io.BytesIO(b"oversized")
            stream.status = 200
            client = opener.return_value
            client.open.return_value = stream
            with self.assertRaises(release.Failure):
                release._get("artifacts/73/zip", "test_token", 3)
            req = client.open.call_args.args[0]
            self.assertEqual(req.host, "api.github.com")
            self.assertEqual(req.get_header("Authorization"), "Bearer test_token")
            self.assertNotIn("test_token", req.full_url)

    def test_token_never_follows_redirects(self):
        handler = release.ArtifactRedirect()
        req = Request("https://api.github.com/repos/example/gateway/actions/artifacts/73/zip",
                      headers={"Authorization": "Bearer test_token"})
        location = "https://example.blob.core.windows.net/artifact?id=abc"
        redirected = handler.redirect_request(req, None, 302, "", {}, location)
        self.assertEqual(redirected.full_url, location)
        self.assertIsNone(redirected.get_header("Authorization"))
        for url in ("http://example.blob.core.windows.net/", "https://other.example/",
                    "https://example.blob.core.windows.net.example.com/"):
            self.assertIsNone(handler.redirect_request(req, None, 302, "", {}, url))
        self.assertIsNone(handler.redirect_request(redirected, None, 302, "", {}, location))
