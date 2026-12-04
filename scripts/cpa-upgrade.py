#!/usr/bin/env python3
"""Propose a CLIProxyAPI (CPA) upgrade by rewriting every pin to a newer tag.

The pins follow docs/compatibility-upgrades.md ("升级 CPA", step 1): the plugin
lock, Compose, the model catalog digest in plugin.Dockerfile, THIRD_PARTY_NOTICES
and the plugin's go.mod/go.sum. The README's statement of the current version
is updated when it is still worded as expected.

The script edits text and reads upstream source; it never compiles or runs
upstream code. Building the image, which runs the residual patch, CPA's own
tests and the plugin's end-to-end suite, is left to CI. It writes a Markdown
report for the pull request: residual patch dry run, model catalog changes,
and what still needs a person.

Usage:
  scripts/cpa-upgrade.py [--tag vX.Y.Z] [--report FILE] [--dry-run]

Without --tag the target is the newest vMAJOR.MINOR.PATCH tag upstream within
the locked major version (a new major changes the Go module path and is never
taken automatically). Outputs go to $GITHUB_OUTPUT when it is set.
"""

import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile


ROOT = Path(__file__).resolve().parents[1]
COMPAT = Path("deploy/codex-compat")
LOCK = COMPAT / "plugin.lock.json"
DOCKERFILE = COMPAT / "plugin.Dockerfile"
ENTRYPOINT = COMPAT / "plugin-entrypoint.sh"
PLUGIN = COMPAT / "plugin"
COMPOSE = Path("docker-compose.yml")
NOTICES = Path("THIRD_PARTY_NOTICES")
README = Path("README.md")
PRICING = Path("internal/config/data/pricing.json")
ANTIGRAVITY = Path("internal/config/antigravity.go")
CATALOG = "internal/registry/models/models.json"
TAG_RE = re.compile(r"^v(\d+)\.(\d+)\.(\d+)$")
# The CPA catalog providers the Gateway serves.
PROVIDERS = ("codex-free", "codex-team", "codex-plus", "codex-pro", "claude", "antigravity")


class UpgradeError(RuntimeError):
    pass


def version(tag):
    match = TAG_RE.match(tag)
    if not match:
        raise UpgradeError(f"not a release tag: {tag!r}")
    return tuple(int(part) for part in match.groups())


def parse_ls_remote(text):
    """Map release tags to commits; a peeled entry (annotated tag) wins."""
    tags = {}
    peeled = {}
    for line in text.splitlines():
        if not line.strip():
            continue
        commit, ref = line.split("\t", 1)
        if not ref.startswith("refs/tags/"):
            continue
        name = ref[len("refs/tags/"):]
        target = peeled if name.endswith("^{}") else tags
        name = name.removesuffix("^{}")
        if TAG_RE.match(name) and re.fullmatch(r"[0-9a-f]{40}", commit):
            target[name] = commit
    tags.update(peeled)
    return tags


def choose_target(tags, current, requested=""):
    """Return (target tag, newer tags outside the locked major)."""
    current_version = version(current)
    newer_majors = sorted((tag for tag in tags if version(tag)[0] > current_version[0]), key=version)
    if requested:
        if requested not in tags:
            raise UpgradeError(f"upstream has no tag {requested}")
        if version(requested)[0] != current_version[0]:
            raise UpgradeError(f"{requested} changes the major version; that upgrade is manual")
        if version(requested) < current_version:
            raise UpgradeError(f"{requested} is older than the locked {current}")
        return requested, newer_majors
    same_major = [tag for tag in tags if version(tag)[0] == current_version[0]]
    if not same_major:
        raise UpgradeError(f"upstream lists no v{current_version[0]} tags")
    return max(same_major, key=version), newer_majors


def run(args, cwd=None, env=None, capture=True):
    result = subprocess.run(args, cwd=cwd, env=env, text=True, check=False,
                            stdout=subprocess.PIPE if capture else None,
                            stderr=subprocess.PIPE if capture else None)
    if result.returncode != 0:
        detail = (result.stderr or "").strip()
        raise UpgradeError("{} failed ({}){}".format(
            " ".join(args[:3]), result.returncode, ": " + detail if detail else ""))
    return result.stdout


def fetch_upstream(repository, locked_commit, tag, work):
    """Shallow-fetch the locked commit and the target tag; return the tag's commit."""
    run(["git", "init", "-q", str(work)])
    run(["git", "-C", str(work), "remote", "add", "origin", repository])
    run(["git", "-C", str(work), "fetch", "-q", "--depth=1", "--no-tags", "origin",
         locked_commit, f"refs/tags/{tag}:refs/tags/{tag}"])
    return run(["git", "-C", str(work), "rev-parse", f"{tag}^{{commit}}"]).strip()


def show(work, revision, path):
    result = subprocess.run(["git", "-C", str(work), "show", f"{revision}:{path}"],
                            check=False, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
    if result.returncode != 0:
        raise UpgradeError(f"{path} is missing at {revision}")
    return result.stdout


def catalog_ids(raw):
    catalog = json.loads(raw)
    return {provider: sorted({model["id"] for model in catalog.get(provider, [])}) for provider in PROVIDERS}


def catalog_changes(old, new):
    changes = {}
    for provider in PROVIDERS:
        added = sorted(set(new[provider]) - set(old[provider]))
        removed = sorted(set(old[provider]) - set(new[provider]))
        if added or removed:
            changes[provider] = {"added": added, "removed": removed}
    return changes


def antigravity_rules(root):
    entrypoint = (root / ENTRYPOINT).read_text(encoding="utf-8")
    block = re.search(r'^oauth-excluded-models:\n  antigravity:\n((?:    - "[^"\n]+"\n)+)', entrypoint, flags=re.M)
    if not block:
        raise UpgradeError("plugin-entrypoint.sh has no Antigravity exclusion block")
    return re.findall(r'^    - "([^"]+)"$', block.group(1), flags=re.M)


def reviewed_antigravity(root):
    source = (root / ANTIGRAVITY).read_text(encoding="utf-8")
    body = source[source.index("func AntigravityModels() []string {"):source.index("// RetiredAntigravityModels")]
    return set(re.findall(r'"([a-z0-9.-]+)"', body))


def unhandled_antigravity(root, models):
    """Catalog models neither reviewed nor excluded: TestAntigravityModelCatalog rejects them."""
    # CPA matches case-insensitively and knows no wildcard but "*".
    patterns = [re.compile(".*".join(map(re.escape, rule.lower().split("*")))) for rule in antigravity_rules(root)]
    reviewed = reviewed_antigravity(root)
    return sorted(model for model in models
                  if model not in reviewed and not any(pattern.fullmatch(model.lower()) for pattern in patterns))


def priced_models(root):
    return set(json.loads((root / PRICING).read_text(encoding="utf-8"))["models"])


def replace_once(text, old, new, where):
    count = text.count(old)
    if count != 1:
        raise UpgradeError(f"{where}: expected one {old!r}, found {count}")
    return text.replace(old, new)


def rewrite_pins(root, lock, tag, commit, catalog_sha256):
    """Rewrite every pin; return the paths changed and README notes."""
    old_tag, old_commit, old_catalog, old_image = (
        lock["tag"], lock["commit"], lock["model_catalog_sha256"], lock["image"])
    image = "codex-gateway-compat:{}-{}-{}-plugin".format(tag, commit[:8], lock["residual_patch_sha256"][:16])
    edits = {
        LOCK: [(f'"tag": "{old_tag}"', f'"tag": "{tag}"'),
               (f'"commit": "{old_commit}"', f'"commit": "{commit}"'),
               (f'"model_catalog_sha256": "{old_catalog}"', f'"model_catalog_sha256": "{catalog_sha256}"'),
               (f'"image": "{old_image}"', f'"image": "{image}"')],
        COMPOSE: [(f"    image: {old_image}\n", f"    image: {image}\n"),
                  (f"        CLIPROXY_VERSION: {old_tag}\n", f"        CLIPROXY_VERSION: {tag}\n"),
                  (f"        CLIPROXY_COMMIT: {old_commit}\n", f"        CLIPROXY_COMMIT: {commit}\n")],
        DOCKERFILE: [(f"'{old_catalog}'", f"'{catalog_sha256}'")],
        NOTICES: [(f"CLIProxyAPI {old_tag} from", f"CLIProxyAPI {tag} from"),
                  (f"  {old_commit}\n", f"  {commit}\n")],
    }
    changed = []
    for path, replacements in edits.items():
        text = (root / path).read_text(encoding="utf-8")
        for old, new in replacements:
            if old != new:
                text = replace_once(text, old, new, str(path))
        (root / path).write_text(text, encoding="utf-8")
        changed.append(path)

    updated = json.loads((root / LOCK).read_text(encoding="utf-8"))
    expected = dict(lock, tag=tag, commit=commit, model_catalog_sha256=catalog_sha256, image=image)
    if updated != expected:
        raise UpgradeError("plugin.lock.json did not rewrite to the expected pins")

    # The README only states the current version; reword it by hand if these
    # sentences change, and the report says so instead of failing the run.
    notes = []
    readme = (root / README).read_text(encoding="utf-8")
    statements = (
        (f"  CLIProxyAPI {old_tag} + Gateway 插件\n", f"  CLIProxyAPI {tag} + Gateway 插件\n"),
        (f"（当前为 `{old_tag}` / commit\n`{old_commit}`）", f"（当前为 `{tag}` / commit\n`{commit}`）"),
    )
    for old, new in statements:
        if readme.count(old) == 1:
            readme = readme.replace(old, new)
        else:
            notes.append(f"README 中没有找到 `{old.strip()}`，请手动更新当前版本的表述。")
    (root / README).write_text(readme, encoding="utf-8")
    changed.append(README)
    return changed, image, notes


def update_plugin_module(root, tag):
    """Move the plugin's CPA requirement to the tag; go.sum comes from the checksum DB."""
    plugin = root / PLUGIN
    go_mod = (plugin / "go.mod").read_text(encoding="utf-8")
    module = re.search(r"^require (github\.com/router-for-me/CLIProxyAPI/v\d+) v\S+$", go_mod, flags=re.M)
    if not module:
        raise UpgradeError("the plugin go.mod no longer requires CPA on one line")
    # Resolve with exactly the locked toolchain: a newer Go requirement upstream
    # must be a reviewed toolchain bump, not a silent download.
    toolchain = re.search(r"^toolchain (go\S+)$", (root / "go.mod").read_text(encoding="utf-8"), flags=re.M)
    if not toolchain:
        raise UpgradeError("go.mod has no toolchain line")
    env = dict(os.environ, GOTOOLCHAIN=toolchain.group(1), GOFLAGS="-mod=mod")
    run(["go", "get", f"{module.group(1)}@{tag}"], cwd=plugin, env=env)
    run(["go", "mod", "tidy"], cwd=plugin, env=env)
    go_mod = (plugin / "go.mod").read_text(encoding="utf-8")
    if f"require {module.group(1)} {tag}\n" not in go_mod:
        raise UpgradeError(f"plugin go.mod does not require {module.group(1)} {tag} after go get")
    return [PLUGIN / "go.mod", PLUGIN / "go.sum"]


def markdown_list(items):
    return ", ".join(f"`{item}`" for item in items) if items else "—"


def report(ctx):
    old, new = ctx["previous"], ctx["tag"]
    lines = [
        f"自动升级提案：CLIProxyAPI `{old}` → `{new}`。",
        "",
        f"- 上游提交：`{ctx['commit']}`",
        f"- 上游差异：{ctx['repository']}/compare/{old}...{new}",
        f"- 镜像标签：`{ctx['image']}`",
        "",
        "### 自动检查（不编译、不运行上游代码）",
        "",
        "| 检查 | 结果 |",
        "|---|---|",
        "| 残余补丁 `git apply --check`（无 fuzz） | {} |".format("通过" if ctx["patch_applies"] else "**失败**"),
        "| 锁定的 `{}` 仍指向 `{}` | {} |".format(old, ctx["locked_commit"][:12],
                                             "是" if ctx["old_tag_intact"] else "**否，上游移动了旧 tag**"),
        "| 上游 `LICENSE` | {} |".format("**已变化**" if ctx["license_changed"] else "未变"),
        "| 模型目录 SHA-256 | {} |".format(
            "未变" if not ctx["catalog_changed"] else f"`{ctx['catalog_sha256'][:16]}…`（已变化）"),
    ]
    if ctx["changes"]:
        lines += ["", "### 模型目录变化（Gateway 使用的 Provider）", "",
                  "| Provider | 新增 | 删除 |", "|---|---|---|"]
        for provider, change in ctx["changes"].items():
            lines.append(f"| `{provider}` | {markdown_list(change['added'])} | {markdown_list(change['removed'])} |")
    todo = []
    if not ctx["patch_applies"]:
        todo.append("残余补丁无法无 fuzz 应用：按 `docs/compatibility-upgrades.md` 升级步骤 4 重新生成补丁，"
                    "并更新锁文件中的 SHA-256 和镜像标签。")
    if not ctx["old_tag_intact"]:
        todo.append(f"上游的 `{old}` 不再指向锁定的提交，先确认原因再合并。")
    if ctx["license_changed"]:
        todo.append("上游 LICENSE 变化：核对并更新 `THIRD_PARTY_NOTICES` 中转载的许可证全文。")
    if ctx["unhandled_antigravity"]:
        todo.append("Antigravity 目录有未审也未排除的模型 {}，`TestAntigravityModelCatalog` 会失败："
                    "加入 `plugin-entrypoint.sh` 与端到端测试的排除规则，或评审定价后加入 `AntigravityModels()`。"
                    .format(markdown_list(ctx["unhandled_antigravity"])))
    if ctx["removed_priced"]:
        todo.append("已定价的模型被上游删除 {}：按 `docs/cpa-native-models.md` 处理。"
                    .format(markdown_list(ctx["removed_priced"])))
    todo += ctx["notes"]
    if todo:
        lines += ["", "### 需要人工处理", ""] + [f"- {item}" for item in todo]
    lines += [
        "",
        "### 合并前",
        "",
        "- [ ] CI 全部通过（`containers` 任务构建镜像时运行残余补丁测试、CPA 插件宿主测试、插件单测与全部端到端测试）",
        "- [ ] 按 `docs/cpa-provider-cache-audit.md`“CPA 升级时”一节比较新旧版本的缓存代码",
        "- [ ] 新增模型保持排除，或评审后在 `internal/config/data/pricing.json` 定价并更新价格测试",
        f"- [ ] 写 `docs/cpa-{new}-validation.md`，更新 README 与 `docs/compatibility-upgrades.md` 的验证记录链接",
        "- [ ] 部署后按 `docs/cpa-plugin-roadmap.md` 第 3 步的清单做真实账号冒烟",
        "",
        "本 PR 由 `.github/workflows/cpa-upgrade.yml` 生成，不会自动合并。",
    ]
    return "\n".join(lines) + "\n"


def write_outputs(values):
    target = os.environ.get("GITHUB_OUTPUT")
    lines = "".join(f"{key}={value}\n" for key, value in values.items())
    if target:
        with open(target, "a", encoding="utf-8") as handle:
            handle.write(lines)
    else:
        sys.stdout.write(lines)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--tag", default="", help="target tag; default: newest within the locked major")
    parser.add_argument("--report", type=Path, help="write the Markdown report here")
    parser.add_argument("--dry-run", action="store_true", help="resolve and report without changing files")
    parser.add_argument("--root", type=Path, default=ROOT, help=argparse.SUPPRESS)
    args = parser.parse_args(argv)
    root = args.root

    lock = json.loads((root / LOCK).read_text(encoding="utf-8"))
    repository = lock["repository"]
    previous = lock["tag"]
    tags = parse_ls_remote(run(["git", "ls-remote", "--tags", repository + ".git"]))
    tag, newer_majors = choose_target(tags, previous, args.tag.strip())
    for major in newer_majors[-1:]:
        print(f"::notice title=CPA major version::upstream has {major}; a major upgrade changes the "
              "Go module path and is not proposed automatically")
    if version(tag) <= version(previous):
        print(f"CPA is current: {previous}")
        write_outputs({"updated": "false", "previous": previous, "tag": previous})
        return 0

    with tempfile.TemporaryDirectory(prefix="cpa-upgrade-") as temp:
        work = Path(temp) / "src"
        locked = lock["commit"]
        commit = fetch_upstream(repository, locked, tag, work)
        if commit != tags[tag]:
            raise UpgradeError(f"{tag} peels to {commit}, but ls-remote listed {tags[tag]}")
        new_raw = show(work, tag, CATALOG)
        old_raw = show(work, locked, CATALOG)
        catalog_sha256 = hashlib.sha256(new_raw).hexdigest()
        license_changed = subprocess.run(
            ["git", "-C", str(work), "diff", "--quiet", locked, tag, "--", "LICENSE"], check=False).returncode != 0
        run(["git", "-C", str(work), "checkout", "-q", "--detach", tag])
        patch = (root / COMPAT / lock["residual_patch"]).resolve()
        patch_applies = subprocess.run(["git", "-C", str(work), "apply", "--check", str(patch)],
                                       check=False, stderr=subprocess.DEVNULL).returncode == 0

    old_ids, new_ids = catalog_ids(old_raw), catalog_ids(new_raw)
    removed = set().union(*old_ids.values()) - set().union(*new_ids.values())
    ctx = {
        "repository": repository, "previous": previous, "locked_commit": lock["commit"],
        "tag": tag, "commit": commit, "catalog_sha256": catalog_sha256,
        "catalog_changed": catalog_sha256 != lock["model_catalog_sha256"],
        "changes": catalog_changes(old_ids, new_ids),
        "unhandled_antigravity": unhandled_antigravity(root, new_ids["antigravity"]),
        "removed_priced": sorted(removed & priced_models(root)),
        "patch_applies": patch_applies, "old_tag_intact": tags.get(previous) == lock["commit"],
        "license_changed": license_changed, "notes": [],
        "image": "codex-gateway-compat:{}-{}-{}-plugin".format(tag, commit[:8], lock["residual_patch_sha256"][:16]),
    }
    if not args.dry_run:
        # The module update is the step most likely to fail (a newer Go
        # requirement), so it runs before any pin is rewritten.
        update_plugin_module(root, tag)
        _, image, notes = rewrite_pins(root, lock, tag, commit, catalog_sha256)
        ctx["image"], ctx["notes"] = image, notes

    text = report(ctx)
    if args.report:
        args.report.write_text(text, encoding="utf-8")
    else:
        sys.stdout.write(text)
    write_outputs({"updated": "false" if args.dry_run else "true", "previous": previous, "tag": tag,
                   "commit": commit, "branch": f"automation/cpa-{tag}"})
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except UpgradeError as error:
        print(f"cpa-upgrade: {error}", file=sys.stderr)
        sys.exit(1)
