"""Local Compose operations. Only the three published application images are mutable."""
import json
import re
import time

from common import SERVICES, Failure, run

IMAGE_ID = re.compile(r"sha256:[0-9a-f]{64}")
# Do not request container environment, mounts or health check output.
INSPECT = """{{index .Config.Labels "com.docker.compose.service"}} {{.Config.Image}} {{.Image}} {{.State.Status}} {{.State.ExitCode}} {{if .State.Health}}{{.State.Health.Status}}{{else}}none{{end}}"""


def inventory():
    ids = run("docker", "ps", "-aq", "--filter", "label=com.docker.compose.project=codex-gateway",
              "--filter", "label=com.docker.compose.oneoff=False",
              timeout=4, error="无法查询本机容器").split()
    if not ids:
        return {}
    lines = run("docker", "inspect", "--type", "container", "--format", INSPECT, *ids,
                timeout=4, error="无法读取容器状态")
    result = {}
    for line in lines.splitlines():
        name, image, ident, status, code, health = line.split()
        if name in result or not IMAGE_ID.fullmatch(ident):
            raise Failure("请确认这是单实例 Compose 部署")
        result[name] = dict(name=name, image=image, ident=ident, status=status,
                            code=code, health=health if health != "none" else "")
    return result


def running(refs):
    services = inventory()
    for name in SERVICES:
        if services.get(name, {}).get("status") != "running" or services[name]["health"] != "healthy":
            raise Failure(f"{name} 未健康运行，请先检查现有部署")
        if services[name]["image"] != refs[name]:
            raise Failure(f"{name} 运行镜像与部署配置不一致，请先核实当前版本")
    return {name: services[name]["ident"] for name in SERVICES}


def pull(path, log):
    # Never assign shared local tags during a prefetch. CPA and account-egress
    # tags can be the same for different releases.
    images = json.loads(path.read_bytes())["images"]
    ids = {}
    for index, name in enumerate(SERVICES, 1):
        log(f"正在按摘要拉取镜像 {index}/{len(SERVICES)} · {name}")
        ref = images[name]
        run("docker", "pull", "--quiet", "--platform", "linux/amd64", ref,
            timeout=1800, error=f"无法拉取 {name}，请检查 GHCR 权限和磁盘空间")
        result = run("docker", "image", "inspect", "--format", "{{.Os}}/{{.Architecture}} {{.Id}}", ref,
                     error=f"无法验证 {name} 镜像")
        platform, _, ident = result.partition(" ")
        if platform != "linux/amd64" or not IMAGE_ID.fullmatch(ident):
            raise Failure(f"{name} 镜像平台或标识异常")
        ids[name] = ident
    log("三个应用镜像均已就绪")
    return ids


def compose(*args, **kwargs):
    return run("./scripts/compose.sh", "--auto-oidc", *args, **kwargs)


def model(revision):
    config = json.loads(compose("config", "--format", "json", error="无法读取 Compose 部署配置"))
    services = config["services"]
    gateway = services["gateway"]
    args = gateway["build"]["args"]
    if (config["name"] != "codex-gateway" or args["REVISION"] != revision or
            args["VERSION"] != revision or gateway["image"] != "codex-gateway-gateway:" + revision):
        raise Failure("Git、Compose 和 .env 版本不一致，请使用完整的发布提交号")
    return services


def tag(ids, refs):
    for name in SERVICES:
        run("docker", "image", "tag", ids[name], refs[name], error=f"无法保留或标记 {name} 的镜像")


def aliases(model):
    return {name: model[name]["image"] for name in SERVICES}


def validate(model):
    oidc = model["gateway"]["environment"]["OIDC_ENABLED"] == "true"
    run("./scripts/validate-compose.sh", *(["--oidc"] if oidc else []),
        timeout=300, error="Compose 安全检查失败，请核对配置、权限、密钥和基础镜像")


def drain():
    compose("stop", "--timeout", "45", "gateway", timeout=70, error="停止 Gateway 失败")
    gateway = inventory().get("gateway", {})
    if gateway.get("status") != "exited" or gateway.get("code") != "0":
        raise Failure("Gateway 未正常排空，请待长请求结束后再试")


def start(name):
    compose("up", "-d", "--no-deps", "--no-build", "--pull", "never", "--wait",
            "--wait-timeout", "180", name, timeout=210, error=f"{name} 启动或健康检查失败")


def start_dependencies(service):
    # Only one CPA process may own the OAuth volume.
    for name in ("account-egress", "codex-compat"):
        if not service or name == service:
            start(name)


def verify(expected, refs):
    if running(refs) != expected:
        raise Failure("实际运行的镜像与目标发布不一致")


def runtime(config):
    # Compare settings after checking the actual immutable image IDs separately.
    return {k: v for k, v in config.items() if k not in ("build", "image")}


def restart(service, log):
    log(f"正在重启 {service}")
    compose("restart", "--no-deps", "--timeout", "45", service, timeout=70, error=f"{service} 重启失败")
    for _ in range(60):
        status = inventory().get(service, {})
        if status.get("status") == "running" and status.get("health") == "healthy":
            log(f"{service} 健康检查通过")
            return
        time.sleep(2)
    raise Failure(f"{service} 重启后健康检查未通过")
