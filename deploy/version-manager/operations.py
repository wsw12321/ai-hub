"""Serial, fail-closed deployment of a verified release to the local Compose project."""
from contextlib import contextmanager
import fcntl
import os

import containers
import database
import release
import repository as repo
from common import ROOT, STATE, SERVICES, SHA_RE, Failure, atomic, run

PENDING = STATE / "pending.json"


def snapshot():
    # History should remain readable while Git is switching worktrees or a
    # container is being replaced, even if a dependency is unavailable.
    result = dict(current="", selected="", previous="", commits=repo.commits(), services=[], backups=[])
    try:
        services = containers.inventory()
        for item in services.values():
            result["services"].append({k: item[k] for k in ("name", "image", "status", "health")})
        revision = services.get("gateway", {}).get("image", "").removeprefix("codex-gateway-gateway:")
        if SHA_RE.fullmatch(revision):
            result["current"] = revision
    except Failure:
        pass
    try:
        result["selected"] = repo.selected()
        result["previous"] = repo.previous().get("revision", "")
    except (Failure, OSError, ValueError):
        pass
    try:
        result["backups"] = database.backups()
    except Failure:
        pass
    return result


@contextmanager
def deployment_lock():
    # Share the host lock with scripts/apply-egress.sh.
    fd = os.open(ROOT / ".egress-apply.lock", os.O_CREAT | os.O_WRONLY | os.O_NOFOLLOW, 0o600)
    with os.fdopen(fd, "w") as lock:
        try:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            raise Failure("另一个部署或出口切换操作正在进行") from None
        if PENDING.exists():
            raise Failure("上次部署未完成，请先在宿主机核实 pending.json 和实际运行状态")
        yield


def deploy(revision, ids, service, rollback, log):
    repo.clean(ROOT)
    old = repo.git("rev-parse", "HEAD")
    if not (repo.STAGE / "deploy/version-manager/manager.py").is_file():
        raise Failure("目标版本不支持网页运维，请使用该版本的手动部署规程")
    if repo.ENV.is_symlink() or not repo.ENV.is_file():
        raise Failure("项目根目录缺少常规 .env 文件")
    raw = repo.ENV.read_bytes()
    replacement = repo.version_env(raw, revision)
    old_model = containers.model(old)
    old_refs = containers.aliases(old_model)
    active = containers.running(old_refs)
    if service and any(ids[name] != active[name] for name in SERVICES if name != service):
        raise Failure("其他应用的镜像也发生了变化，请选择整组升级")
    log("正在核对数据库迁移记录与目标 SQL 校验值")
    database.check(ROOT, allow_pending=False)
    pending = database.check(repo.STAGE, allow_pending=not rollback and service in ("", "gateway"))
    log(f"待执行迁移 {pending} 项" + ("，一旦开始迁移将禁用自动回退" if pending else ""))
    if repo.ENV.read_bytes() != raw:
        raise Failure("检查期间 .env 已变化，请重试")

    # Keep immutable local handles even when two releases share a Compose tag.
    baseline = dict(revision=old, images=active, aliases=old_refs)
    containers.tag(active, {k: f"codex-gateway-previous-{k}:{old}" for k in SERVICES})
    repo.save(PENDING.name, dict(target=revision, baseline=baseline))
    stopped = started = False
    try:
        log("切换部署提交并验证 Compose、密钥和价格配置")
        repo.checkout(revision)
        atomic(repo.ENV, replacement)
        model = containers.model(revision)
        containers.validate(model)
        if service and any(containers.runtime(model[k]) != containers.runtime(old_model[k])
                           for k in SERVICES if k != service):
            raise Failure("其他应用的配置也发生了变化，请选择整组升级")
        # Infrastructure services remain operator-managed. Do not silently
        # deploy a release that changes their runtime configuration.
        infra = (model.keys() | old_model.keys()) - set(SERVICES)
        if any(model.get(k) != old_model.get(k) for k in infra) or repo.git(
                "diff", "--name-only", old, revision, "--", "deploy/Caddyfile", "deploy/egress"):
            raise Failure("此版本涉及基础设施变更，请按运维手册部署")
        refs = containers.aliases(model)
        containers.tag(ids, refs)
        run("./scripts/pricing.sh", "check", timeout=180, error="目标镜像的价格配置验证失败")
        log("正在排空 Gateway 请求，面板将暂时断开")
        stopped = True
        containers.drain()
        database.drill(database.backup(log), log)
        if database.check(ROOT, allow_pending=bool(pending)) != pending:
            raise Failure("维护期间数据库迁移记录发生变化")
        repo.clean(ROOT)
        if repo.ENV.read_bytes() != replacement or repo.git("rev-parse", "HEAD") != revision:
            raise Failure("维护期间部署配置或提交发生变化")
        log("按依赖顺序更新应用并等待健康检查")
        containers.start_dependencies(service)
        started = True
        containers.start("gateway")
        containers.verify(ids, refs)
        database.check(ROOT, allow_pending=False)
        if revision != old:
            repo.save("previous.json", baseline)
        PENDING.unlink()
    except Exception as exc:
        log(str(exc) if isinstance(exc, Failure) else "部署中断，请检查宿主机")
        if started and pending:
            raise Failure("数据库可能已迁移，已禁止自动回退。请在宿主机检查迁移状态和备份") from None
        try:
            if started:
                containers.compose("stop", "--timeout", "45", "gateway", timeout=70)
            if repo.ENV.read_bytes() not in (raw, replacement):
                raise Failure("配置在部署过程中被外部修改")
            repo.checkout(old)
            atomic(repo.ENV, raw)
            containers.tag(active, baseline["aliases"])
            if stopped:
                database.check(ROOT, allow_pending=False)
                containers.start_dependencies("")
                containers.start("gateway")
                containers.verify(active, old_refs)
            PENDING.unlink()
        except Exception:
            raise Failure("自动恢复未完成，已停止后续部署，请在宿主机核对 pending.json") from None
        raise Failure("本次部署失败，已恢复原版本及配置") from None
    log(f"部署成功，{revision[:12]} 已通过容器和数据库检查")


def execute(request, log):
    action = request["action"]
    if action == "fetch":
        return repo.fetch(log)
    if action == "backup":
        return database.backup(log)
    if action == "drill":
        return database.drill(request["backup"], log)
    if action == "restart":
        with deployment_lock():
            return containers.restart(request["service"], log)

    revision = request["revision"]
    rollback = action == "rollback"
    if rollback:
        previous = repo.previous()
        if previous.get("revision") != revision:
            raise Failure("上一版本已变化或不存在，请刷新后重试")
    else:
        repo.fetch(log)
    tree = repo.stage(revision, log)
    if action == "select":
        return
    if rollback:
        log("使用上一次部署保留的本机镜像")
        ids = previous["images"]
    else:
        log("正在核验 main 的 CI 发布清单")
        ids = containers.pull(release.manifest(revision, tree), log)
        if action == "pull":
            return
    with deployment_lock():
        deploy(revision, ids, request.get("service", ""), rollback, log)
