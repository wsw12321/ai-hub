#!/usr/bin/env python3
"""Prepare the mechanical CPA upgrade diff in a disposable repository checkout."""

import argparse
import hashlib
import json
from pathlib import Path
import re
import subprocess
import tempfile


ROOT = Path(__file__).resolve().parents[1]
COMPAT = ROOT / "deploy" / "codex-compat"
MODULE = "github.com/router-for-me/CLIProxyAPI/v8"


def replace_pins(path, replacements):
    content = path.read_text()
    for old, new in replacements:
        if content.count(old) != 1:
            raise ValueError(f"Expected exactly one occurrence of {old!r} in {path}")
        content = content.replace(old, new)
    path.write_text(content)


def prepare(tag):
    lock_path = COMPAT / "plugin.lock.json"
    lock = json.loads(lock_path.read_text())
    if not re.fullmatch(r"v8\.[0-9]+\.[0-9]+", tag):
        raise ValueError(f"Expected a stable CPA v8 tag, got {tag!r}")

    with tempfile.TemporaryDirectory() as upstream:
        git = ["git", "-C", upstream]
        subprocess.run([*git, "init", "--quiet", "--bare"], check=True)
        subprocess.run([*git, "fetch", "--depth=1", "--no-tags", lock["repository"],
                        f"refs/tags/{tag}"], check=True)
        commit = subprocess.check_output([*git, "rev-parse", "FETCH_HEAD^{commit}"], text=True).strip()
        catalog = subprocess.check_output([*git, "show", f"{commit}:internal/registry/models/models.json"])
    digest = hashlib.sha256(catalog).hexdigest()
    image = f"codex-gateway-compat:{tag}-{commit[:8]}-{lock['residual_patch_sha256'][:16]}-plugin"

    plugin = COMPAT / "plugin"
    subprocess.run(["go", "mod", "edit", f"-require={MODULE}@{tag}"], cwd=plugin, check=True)
    subprocess.run(["go", "mod", "tidy"], cwd=plugin, check=True)

    replace_pins(ROOT / "docker-compose.yml", [
        (f"image: {lock['image']}\n", f"image: {image}\n"),
        (f"CLIPROXY_VERSION: {lock['tag']}\n", f"CLIPROXY_VERSION: {tag}\n"),
        (f"CLIPROXY_COMMIT: {lock['commit']}\n", f"CLIPROXY_COMMIT: {commit}\n"),
    ])
    replace_pins(COMPAT / "plugin.Dockerfile", [(lock["model_catalog_sha256"], digest)])
    replace_pins(ROOT / "THIRD_PARTY_NOTICES", [
        (f"CLIProxyAPI {lock['tag']} ", f"CLIProxyAPI {tag} "),
        (lock["commit"], commit),
    ])
    lock.update(tag=tag, commit=commit, model_catalog_sha256=digest, image=image)
    lock_path.write_text(json.dumps(lock, indent=2) + "\n")
    print(f"Prepared {tag} at {commit} ({image})")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("tag", help="upstream stable v8 release tag")
    prepare(parser.parse_args().tag)
