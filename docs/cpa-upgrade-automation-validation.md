# CPA 每日升级提案验证

## 背景

CPA 上游发布频繁（2026-11-23 锁定 v8.1.1 之后的 11 天里出了 v8.1.2 到 v8.1.14）。每次升级的
第 1 步都是机械的：在锁文件、Compose、`plugin.Dockerfile`、`THIRD_PARTY_NOTICES`、插件
`go.mod`/`go.sum` 中改写同一组版本、提交和模型目录摘要。真正需要判断的是之后的构建、
端到端测试和模型目录评审。

现在由 `scripts/cpa-upgrade.py` 完成第 1 步，`.github/workflows/cpa-upgrade.yml` 每天运行它，
在提案分支上启动完整 CI 并打开 PR。合并仍由人决定。

## 行为

- **脚本**（`scripts/cpa-upgrade.py`）
  - 目标是锁定主版本内最新的 `vX.Y.Z` tag；`--tag` 可以指定，但不能回退、不能跨主版本。
  - 浅拉取锁定提交与目标 tag，核对 `ls-remote` 给出的提交与拉取到的一致，计算新模型目录的
    SHA-256。
  - 先用根 `go.mod` 的 `toolchain` 运行 `go get` 与 `go mod tidy`，成功后才改写文本，所以 Go
    版本不满足时不会留下半改的锁定点。每个锁定点必须恰好出现一次，否则失败。
  - 报告残余补丁 `git apply --check`、旧 tag 是否被移动、`LICENSE` 是否变化、三类 Provider
    的模型目录增删、预计会让 `TestAntigravityModelCatalog` 失败的 Antigravity 模型，以及被删除的
    已定价模型。
  - 不编译、不运行上游代码。
- **Workflow**（`.github/workflows/cpa-upgrade.yml`）
  - 每天北京时间 05:27（21:27 UTC）在 `main` 上运行，也可手动运行。顶层权限只读；唯一的 job 拿到
    `contents`、`pull-requests`、`actions` 写权限，只运行脚本、一致性测试、`git` 和 `gh`。
  - 推送 `automation/cpa-<tag>`，以 `workflow_dispatch` 启动 `ci`（`GITHUB_TOKEN` 打开的 PR
    不触发 `pull_request`），再以报告为正文打开 PR。
  - 同名分支已有任何状态的 PR 时什么也不做；旧提案只含机器人提交时关闭并删除分支，
    否则只留言。
  - 不合并、不强推。`ci` 的 `publish-images` 只在 `main` 上运行，提案分支上的 CI 不发布镜像。

## 验证

### 单元测试

```sh
python3 -m unittest scripts.tests.test_cpa_upgrade -v
python3 -m unittest discover -s scripts/tests -p 'test_*.py'
```

全部 `scripts/tests` 在本地共 119 个测试，失败的 28 个都在 `test_lock_images`（临时文件残留），
去掉本次改动后同样失败，与本次无关；其余全部通过。

`scripts/tests/test_cpa_upgrade.py`（15 个测试，离线）覆盖：

- tag 解析：只接受 `vX.Y.Z`，附注 tag 取解引用后的提交，分支和预发布 tag 被忽略；按数字比较
  版本（`v8.1.14` 新于 `v8.1.9`）；更高主版本只作提示；指定的 tag 不存在、更旧或跨主版本时失败。
- 改写：在仓库真实文件的副本上改写后，锁文件只变 `tag`、`commit`、`model_catalog_sha256`、
  `image` 四项，镜像标签公式与 `validate-compose.sh` 相同，`automatic_updates` 仍为 `false`，
  旧提交、旧目录摘要、旧镜像标签在任何文件中都不再出现；模型目录不变时也能改写；Compose
  缺少某个锁定点时失败；README 措辞变化时只在报告中提示。
- 目录：按 Provider 计算增删；Antigravity 的排除规则按 CPA 的语义匹配（不区分大小写，只有
  `*` 是通配符），精确规则不会遮住带后缀的新模型。
- 报告：没有问题时不出现“需要人工处理”；每类问题都列入该节。
- Workflow：所有 action 固定到 40 位 SHA；顶层权限只读，job 只多出三项写权限，只在 `main`
  上运行；写权限 job 中没有 `go build`、`go test`、`go vet`、`go run`、`docker`、
  `compose.sh`；`run` 脚本中没有 `${{ }}` 展开；用 `--state all` 查询已有提案；不含
  `--force`、`gh pr merge`、自动合并；`ci.yml` 可以手动触发，`publish-images` 仍限于 `main`。

把发布步骤中的 `$BRANCH` 改成 `${{ steps.bump.outputs.branch }}` 后，
`test_writer_never_builds_or_runs_upstream_code` 失败，确认这项检查有效。

### 对真实上游的演练（2026-12-04）

```sh
scripts/cpa-upgrade.py --dry-run
scripts/cpa-upgrade.py --report /tmp/report.md
python3 -m unittest scripts.tests.test_cpa_plugin_deploy
(cd deploy/codex-compat/plugin && GOTOOLCHAIN=go1.26.11 go vet ./... && go vet -tags e2e ./... && go test -count=1 ./...)
```

- 解析到 v8.1.14（`c5e4a6d61331dc9f5fde088a11f76b75a49db96b`），耗时约 4 秒。
- 残余补丁无 fuzz 应用；旧 tag 仍指向锁定提交；`LICENSE` 未变；模型目录摘要变为
  `144866f37fe78987d25683e755d084c3f9b49f8506527257b888802cbddc00a7`。三类 Provider 中只有
  `codex-free` 删除了 `gpt-6.1-terra`（其他 Codex 套餐仍提供，未出现在“已定价模型被删除”中）；
  Antigravity 没有新增模型。
- 改写涉及 7 个文件、16 行：锁文件 4 行，Compose 3 行，Dockerfile 1 行，NOTICES 2 行，`go.mod`
  1 行，`go.sum` 2 行，README 3 行。改写后 `test_cpa_plugin_deploy` 的 9 个测试通过。
- 插件对 v8.1.14 的 `go vet`（含 `-tags e2e`）与单测通过。端到端测试需要镜像构建，
  留给提案分支上的 CI。
- 演练后已还原，本次提交不包含 CPA 版本变化；合并后第一次定时运行会提出 v8.1.14。
- 本地 PATH 上的 Go 为 1.24.7 时，第一版脚本使用 `GOTOOLCHAIN=local` 而失败，且失败前已改写
  文本。据此改为使用锁定的工具链，并把模块更新放到文本改写之前。

### Workflow 发布步骤

从 workflow 中取出发布步骤的脚本，用本地裸仓库作为 `origin`、用记录参数的假 `gh` 运行四种情况：

| 情况 | 结果 |
|---|---|
| 新版本，无分支无 PR | 以 `github-actions[bot]` 提交并推送；启动 `ci`；打开 PR；关闭只含机器人提交的 #5，在含人工提交的 #6 留言，跳过新 PR 自身；一致性测试失败的警告进入报告和摘要 |
| 已有该分支的 PR | 只查询一次，退出 0，不推送 |
| 分支已存在、无 PR | 不推送、不重复启动 CI，补开 PR |
| 不允许 Actions 创建 PR | 分支已推送、CI 已启动，以 `::error` 提示所需的仓库设置并退出 1 |

YAML 用 PyYAML 解析通过，每个 `run` 脚本 `bash -n` 通过。actionlint 未在本地运行。

## 未验证

- 在 GitHub 上的实际运行：定时触发、`gh workflow run` 在提案分支上启动的 `ci`、PR 上显示的
  检查结果。需要合并后在 Actions 页面手动运行一次确认。
- 提案分支上完整 CI（含镜像构建与端到端测试）对 v8.1.14 的结果。
