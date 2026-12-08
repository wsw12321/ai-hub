# 上游账号凭据管理并入验证

## 背景

Owner 原先要在两个页面之间切换。“上游账号”页面管理权重、并发、权限、出口和额度保险，独立的“CPA 授权管理”面板（`/admin/cpa/`）负责新增、导入、刷新和删除凭据。面板是 Management Center v1.25.0 的受限派生构建，交互不如成员的“我的供应商”页面，还需要单独的 Bun 构建、资源摘要和校验脚本。

本次把面板的全部凭据操作并入“上游账号”页面，交互与“我的供应商”一致，然后删除面板。

## 功能对照

| 原面板功能 | 新位置 |
| --- | --- |
| 切换 Codex / Antigravity / Claude | 页面原有的供应商标签页 |
| 选择出口后授权登录、粘贴回调 | “添加账号”区的出口选择和“授权登录”，回调表单显示在该区下方 |
| 重新授权时保留出口 | 出口选项“保留已有绑定；新账号继承全局出口”（默认） |
| 导入凭据（粘贴 JSON） | “导入凭据”对话框，可粘贴 JSON 或选择文件 |
| 添加 API Key 供应商（含模型勾选） | “添加 API Key 供应商”（开启供应商功能时显示） |
| 更换供应商 API Key | 供应商卡片上的“更换 API Key” |
| 刷新凭据 | OAuth 卡片上的“刷新凭据” |
| 删除凭据（停用、排空后删除） | 卡片上的“删除凭据”，点“确认删除”后执行 |
| 启用 / 禁用 | 卡片原有的启停按钮 |
| 额度查询 | 卡片原有的额度区；Antigravity 显示“不支持即时额度查询” |
| 账号标题按别名、CPA 名称、脱敏邮箱排序，显示账号 ID | 卡片标题规则相同，账号 ID 显示在“账号详情与设置”中 |
| 验证过期时弹出验证窗口并重做操作 | 使用控制台的“再次验证身份”窗口：验证后重做一次，取消则放弃 |
| 吾水阁 SSO 验证后返回面板 | 返回发起验证的上游账号标签页 |

## 行为

- **共用流程。** 成员和 Owner 共用授权、轮询、回调、导入和供应商对话框的代码，由作用域区分（`credentialScopes`）：
  - 成员使用 `/admin/me/providers`，Owner 使用 `/admin/cpa/api`。
  - 对话框按 `dataset.scope` 判断属于哪一方。Owner 的操作在 Owner 身份失效、退出或切换供应商时一律作废。
- **授权与供应商绑定。** Owner 的授权流程只属于发起它的供应商标签页。轮询和回调都会检查当前标签页（`holds`），切换标签页、退出或身份变化都会结束流程。
- **出口选择。** 选“保留已有绑定”时请求不带 `egress_server_id`，选“继承全局出口”时带 `""`，选节点时带节点 ID。这与后端的语义一致。切换标签页后，选择恢复为“保留已有绑定”。
- **凭据导入。** 选了文件时以文件为准，文件最大 128 KiB。只发送令牌字段，结果无论成败都清空文件选择并丢弃凭据对象。
- **凭据写操作的互斥。** 刷新和删除与卡片上的其他操作共用 `upstreamAccountOperation` 互斥，经 `sensitiveAction` 处理再次验证，完成后刷新列表与统计。删除先显示说明，再点“确认删除”才执行。
- **添加账号区的折叠。** 该区是可折叠的 `<details>`：宽屏默认展开；窄于 760px 时启动即折叠，让手机先看到账号列表。授权回调表单在折叠区之外，进行中的授权不会被折叠藏起。
- **授权结果提示。** 成员的 Antigravity 账号仍只能授权登录，Owner 可以导入。授权完成提示“账号已添加”或“该账号已存在，已重新授权”。
- **修正的缺陷：回调表单。** `submitProviderCallback` 原先在 `await` 之后调用 `event.currentTarget.reset()`，事件派发结束后 `currentTarget` 已为空。现在先保存表单引用。
- **修正的缺陷：成员授权被误停。** `renderState` 原先只要当前用户不是成员就停止授权，Owner 的授权会被它停掉。现在按授权所属的一方判断。

## 删除内容

- **页面与资源。** `/admin/cpa/` 页面及 `/admin/cpa/assets/*`，`internal/server/assets/cpa/`。`GET /admin/cpa/` 改为 303 跳转到 `/#upstream-accounts`，仍需 Owner 会话。
- **面板专用接口。** `GET /admin/cpa/api/{provider}/accounts`、`GET /admin/cpa/api/{provider}/concurrency` 和 `PUT /admin/cpa/api/{provider}/accounts/{id}/status`。页面改用 `/admin/{upstream,antigravity,anthropic}-accounts` 的同名接口。这些路径现在落到 `/admin/cpa/` 的 404 允许列表。
- **源码与脚本。** `deploy/cpa-panel/`（派生源码、依赖锁、摘要）、`scripts/build-cpa-panel.sh`、`scripts/validate-cpa-panel.sh`，以及 `validate-compose.sh` 和 `test_relay_validation.py` 中对它们的调用。
- **许可声明。** `THIRD_PARTY_NOTICES` 中 Management Center 一节。已不再分发其派生组件。
- **测试与截图。** 浏览器脚本 `cpa_admin_browser.cjs`、`cpa_reauth_browser.cjs` 和 `docs/screenshots/cpa-*.png`。
- **SSO 返回分支。** 回调页 `oidc-callback.js` 中 `{"page":"cpa"}` 的返回分支。
- **SSH 授权说明。** Antigravity 页面中已失效的 SSH 端口转发说明。CPA 入口脚本早已拒绝命令行登录。

`deploy/cpa-v8-validation.lock.json` 是历史验证记录，保持不变。

## 安全影响

- **凭据写接口未变。** 写接口仍是原有的 `/admin/cpa/api/*`，经 `browserOrigin`、`requireRecentVerification`、`ownerOnly` 和操作审计处理，后端逻辑没有改动。删掉三个只读或启停接口后，攻击面变小。
- **凭据不落浏览器存储。** 令牌、API Key 和回调地址都不写入浏览器存储。导入和供应商请求结束后，页面丢弃持有的对象。浏览器回归检查了页面文本和 `sessionStorage`。
- **授权地址白名单。** 授权地址仍按供应商白名单校验，后端（`validCPAOAuthURL`）和前端（`validProviderAuthorizationURL`）都查，外域地址不会被打开。
- **CSP 不变。** 仍为 `script-src 'self'`，不新增内联脚本或外部资源。

## 验证

```sh
gofmt -l .                                     # 无输出
go vet ./...
go build ./cmd/gateway
go test -count=1 ./...
go test -race -count=1 ./internal/server
TEST_DATABASE_URL='postgres://gateway@127.0.0.1:55433/gateway_test?sslmode=disable' \
  go test -count=1 -tags=integration ./internal/store ./internal/server
for f in internal/server/testdata/*_test.cjs; do node --test "$f"; done
python3 -m unittest discover -s scripts/tests -p 'test_*.py'
PLAYWRIGHT_MODULE=… node internal/server/testdata/upstream_credentials_browser.cjs
PLAYWRIGHT_MODULE=… node internal/server/testdata/antigravity_accounts_browser.cjs
PLAYWRIGHT_MODULE=… node internal/server/testdata/anthropic_accounts_browser.cjs
PLAYWRIGHT_MODULE=… node internal/server/testdata/upstream_quota_guard_browser.cjs
```

结果：

- **Go 检查。** 格式、vet、构建、单元测试、竞态测试均通过。PostgreSQL 16 一次性库上的集成测试（`internal/store`、`internal/server`）通过，其中包括经 `/admin/cpa/api/codex/credentials` 导入的租户测试。
- **Go 新测试。** `TestFormerCPAPanelLeadsToUpstreamAccounts` 检查四点：旧页面地址跳转到 `/#upstream-accounts`；面板资源已不可用；三个面板专用接口已不可用；这些路径都落到 404 允许列表。`TestCPAManagementRoutesRequireOwnerSessionAndOrigin` 改用仍存在的供应商更换接口检查跨源 `PUT`。
- **Node 测试。** 全部 `*_test.cjs` 通过。`tenant_providers_ui_test.cjs` 新增三项：
  - Owner 授权：三种出口选择的请求体、轮询路径、完成后刷新列表；切换供应商后旧授权不再轮询。
  - 导入：只有 Owner 能导入 Antigravity 凭据，且只发送令牌。
  - 供应商：更换 API Key 只发送 `api_key`（`PUT`），新增供应商发送地址和所选出口。
- **`oidc_ui_test.cjs`。** 改为检查 SSO 返回到上游账号标签页（`#anthropic-accounts`）。
- **浏览器回归 `upstream_credentials_browser.cjs`。** 全部请求被拦截，使用合成账号，覆盖：
  - 经节点授权并提交回调；
  - 文件导入成功与失败后都清空文件、只发送令牌；
  - 保留出口时不发送 `egress_server_id`；
  - 新增供应商时先补选模型；更换 API Key；
  - 刷新凭据；删除的取消与确认；
  - Claude 标签页：出口选择已重置，可导入 `claudeAiOauth`，授权地址为 `claude.ai`；
  - Antigravity 导入；
  - 再次验证：取消后不重做，密码错误有提示，验证后只重做一次，页面不留下密码；
  - 手机打开时添加区折叠；320、390、850、1100 像素宽度无横向溢出；无控制台错误。
- **其他浏览器脚本。** `antigravity_accounts_browser.cjs` 去掉已删除的 SSH 说明，在手机尺寸折叠添加区后，仍检查首个账号摘要无需滚动可见。另外两个上游账号脚本照常通过。
- **环境原因的失败。** 在本环境中，有两组失败与本次改动无关：
  - `test_lock_images.py` 有 28 个失败。原因是该测试检查临时目录中的 `images.lock.env.tmp.*`，未修改的基线提交上同样失败。
  - `configure_client_test.cjs` 会读取会话环境里的 `ANTHROPIC_BASE_URL` 和 `CLAUDE_CODE_PROVIDER_MANAGED_BY_HOST`，去掉这两个变量后通过。

未在部署服务器上用真实账号验收 OAuth、导入、刷新后重启和生成请求。这些仍需按[运维手册](operations.md#5-上游账号授权)完成。

## 截图

- [桌面：添加账号区与卡片上的凭据操作](screenshots/upstream-credentials-desktop.png)
- [桌面：授权登录与回调](screenshots/upstream-credentials-oauth-desktop.png)
- [删除确认](screenshots/upstream-credentials-delete.png)
- [再次验证身份](screenshots/upstream-credentials-reauth-desktop.png)
- [手机](screenshots/upstream-credentials-mobile.png)
- Antigravity 页面：[桌面](screenshots/antigravity-accounts-desktop.png) / [手机（添加区折叠）](screenshots/antigravity-accounts-mobile.png)
