# GitHub Actions 构建，服务器免登录拉取

适用于 `linux/amd64` 服务器。只有 `main` 的 `ci` 工作流会将 Gateway、CPA 兼容层
（含 Gateway 插件）和账号出口运行时推送到 GitHub Container Registry（GHCR）。
CI 不连接生产服务器。无论复用 PR 镜像还是完整重建，部署和回滚步骤都相同。

已完成首次部署的服务器可安装[网页版本管理服务](version-management.md)，
自动下载发布清单、校验镜像、备份演练和更新应用。下文保留手动流程。

## 1. 启用发布

在仓库 **Actions → ci** 查看进度。

1. 以 `main` 为目标的同仓库 PR 运行完整 CI。容器测试和漏洞扫描通过后，
   `containers` 将镜像包 `tested-images-pr-*` 保存 7 天。PR 不发布镜像。
2. 合并后，`main` 的 `reuse-images` 用只读权限确认对应 PR 的最新运行及五项检查
   全部通过，核对临时合并提交的父提交、最终代码树和镜像包的 SHA-256。验证通过后，
   它按 `main` 的 Compose 配置重新导出这三个镜像，交给 `publish-images` 发布。
   此时 `main` 的五项检查显示为跳过，软件物料清单（`sbom`）保留在原 PR 运行中。
3. 来自 fork 的 PR、直接推送、`ci.yml` 变更、代码树不一致、产物缺失或过期，
   以及其他无法验证或导入镜像的情况，都会在 `main` 重新构建并执行全部检查，
   全部通过后才发布。

需要强制完整重建时，在 **Run workflow** 选择 `main`。手动运行其他分支不会发布镜像。

发布使用 GitHub 自动提供的 `GITHUB_TOKEN`，只有发布任务具有
`packages: write` 权限，不需要配置 PAT、服务器 SSH 密钥或生产环境 secret。
如果账户或组织限制了 Actions/Packages，需要在相应设置中允许该工作流发布。

三个镜像的标签始终使用本次发布的 `main` 提交号。

```text
ghcr.io/wsw12321/ai-hub/gateway:sha-<完整 Git SHA>
ghcr.io/wsw12321/ai-hub/codex-compat:sha-<完整 Git SHA>
ghcr.io/wsw12321/ai-hub/account-egress:sha-<完整 Git SHA>
```

其他 GitHub 仓库运行时，地址中的 `wsw12321/ai-hub` 自动替换为该仓库的
小写 owner/repository。

镜像发布产物只包含构建完成的应用镜像。`.env`、`deploy/secrets/`、备份和
`upload-test*.bin` 已在 Git 和 Docker 的忽略规则中排除。流水线使用临时生成的
非生产配置，不挂载生产 OAuth volume。

## 2. 首次发布后，将三个镜像包设为 Public

GitHub 新建镜像包默认是 Private，即使代码仓库本身是公开的，也需要检查包的
可见性。首次 `publish-images` 成功后：

1. 打开 GitHub 个人主页的 **Packages**。
2. 分别打开 `ai-hub/gateway`、`ai-hub/codex-compat`、`ai-hub/account-egress`。
3. 进入 **Package settings → Danger Zone → Change visibility → Public**。

完成后，服务器无需 `docker login` 即可下载。包会一直保持公开，后续版本不必重复
设置；代码仓库可以保持私有。公开包中的镜像可被任何人下载，GitHub 不支持再改回
私有。参见 [GitHub 镜像包可见性说明](https://docs.github.com/en/packages/learn-github-packages/configuring-a-packages-access-control-and-visibility)。

## 3. 下载本次发布清单

在 **Actions → ci** 打开 `main` 发布成功的运行，从 **Artifacts** 下载
`deployment-images-<完整 Git SHA>`，解压获得 `deployment-images.json`。清单仍为
`schema_version: 1`，包含仓库、平台和三个镜像的 SHA-256 digest。

- `revision` 是部署用的 `main` 提交号。服务器检出、`.env` 和本地标签仍使用它。
- `build_revision` 是实际构建提交号。复用时它是 PR 的临时合并提交号，
  因此 Gateway 启动日志和 `gateway version` 显示的值可能与 `revision` 不同。
- `tree_sha` 是构建和部署提交共有的 Git 代码树哈希。拉取前脚本会核对
  `HEAD^{tree}`，无需服务器检出临时提交。

历史 v1 清单仍可使用。新字段 `build_revision` 和 `tree_sha` 必须成对出现。

只需将清单上传到服务器。上传和下方拉取命令请使用相同的实际文件路径。

```sh
scp deployment-images.json wsw@45.91.81.12:/tmp/deployment-images.json
```

请保留清单以便回滚。CI 中清单保留 90 天，`main` 中转用的 `tested-images-<SHA>`
或 `reused-images-<SHA>` 只保留 1 天。服务器按清单中的 digest 拉取，
避免同名标签重新发布导致内容变化。

## 4. 在服务器拉取镜像

进入服务器已有项目目录，检出清单对应的提交；保留服务器自己的 `.env` 和 secret。
以下命令需要在同一个 shell 中依次执行：

```sh
git pull
revision=$(jq -er '.revision' ~/tmp/deployment-images.json)

sed -i \
  -e "s/^GATEWAY_IMAGE_TAG=.*/GATEWAY_IMAGE_TAG=$revision/" \
  -e "s/^GATEWAY_VERSION=.*/GATEWAY_VERSION=$revision/" \
  -e "s/^GATEWAY_REVISION=.*/GATEWAY_REVISION=$revision/" \
  .env

./scripts/pull-ci-images.sh ~/tmp/deployment-images.json
```

脚本会检查提交号、版本配置、镜像仓库路径、digest 和架构，然后拉取三个镜像并
标记为现有 Compose 使用的本地名称。只有全部拉取成功后才更新本地标签，不重启
服务。若 Docker 需要 sudo，在调用脚本前加 `sudo`。

此处使用 GHCR 登录凭据与 Git 仓库登录凭据是两回事：公开镜像无需登录，但私有
代码仓库的 `git fetch` 仍需要原有 SSH key 或其他 Git 认证。

## 5. 手动更新服务

沿用 [部署与运维手册](operations.md) 和 [CPA v8 升级流程](cpa-v8-cutover.md)
完成备份、排空和版本对应的迁移准备，然后执行。价格目录随镜像发布；`pricing.sh check` 用新镜像核对本地覆盖文件（没有覆盖文件时只报告使用内置目录），仍在 `.env` 中保留旧 `GATEWAY_USAGE_PRICING_JSON` 时先按[迁移到内置价格目录](operations.md#迁移到内置价格目录)处理。已有 v8.0.30 升至 v8.0.48（以及 v8.0.20 升至 v8.0.30）需要执行模型目录与价格迁移，此后升至 v8.0.58 和 v8.0.59 没有新增迁移；凭据迁移范围和回滚步骤见该文档的补丁升级步骤。

```sh
./scripts/bootstrap-secrets.sh
./scripts/validate-compose.sh
./scripts/pricing.sh check
./scripts/compose.sh up -d --no-build --pull never \
  postgres account-egress egress-allowlist codex-compat gateway caddy cloudflared
./scripts/compose.sh ps
```

`--pull never` 让应用使用刚导入的本地镜像，避免 Compose 去 Docker Hub 查找本地
名称；上述命令要求基础设施镜像已经存在。本流程针对已有部署，首次部署仍须先按
运维手册准备基础镜像、配置和 secret。

CPA 在同一进程中处理 Codex、Claude 与 Antigravity；旧 Antigravity 桥接及其镜像已删除。

检查 Gateway 的 `/readyz`，按升级规程完成真实 OAuth 冒烟。需要回退时，使用上次
保存的清单、对应 Git 提交和版本配置重新拉取；涉及数据库变更时遵循其回退约束。

镜像包仍保留在 GHCR，重复部署只下载本机缺少的层。服务器到 GHCR 的速度需要以
实际拉取为准，不能用其他测速源的结果替代。
