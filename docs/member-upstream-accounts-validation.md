# 成员上游账号页验证

2026-12-04 完成。商城开关打开后，每个成员也有“上游账号”页，可以查看和操作自己的供应商。
这个页面就是 Owner 的上游账号页，只列出成员自己的账号，并取代了原来的“我的供应商”页。
使用说明见[成员供应商](tenant-providers.md#上游账号)。

不需要迁移，不改插件，也不改 CPA。Owner 的页面、接口和返回字段保持不变。

## 开发前确认的两条决定

1. **跟随商城开关**：只有 `marketplace_settings.enabled` 打开时，成员才看得到这个页面，与其他成员功能一致。
   开关关闭时一切照旧：页面不可用，成员接口返回 404。
2. **合并**：成员的“上游账号”页取代“我的供应商”。授权登录、导入凭据、添加 API Key 供应商都并入这个页面，
   旧的 `#providers` 链接会转到 `#upstream-accounts`。

## 行为

### 页面与导航

- 侧栏“我的供应商”分组改为“上游账号”“我的出口”“我的套餐”三项。
- 协议切换只显示部署运行的协议。`/admin/state` 的 `marketplace.providers` 列出这些协议：服务端配置了哪个客户端，
  就列哪个（`tenantProviderNames`），并且只在商城开关打开时返回。
- 侧栏的“上游账号”打开第一个可用的协议。成员打开未运行协议的页面会回到概览。

### 只看自己的账号

- 列表复用 Owner 的列表处理 `upstreamAccountsJSON`，用成员的账号范围调用，有四处不同：
  - 不读取平台的权限名单，也不返回 `access_mode`、`authorized_user_ids` 和 `unattributed`；
  - 出口名称只来自成员自己的节点；
  - 增加 `admin_suspended` 和 `tenant` 两个字段，`tenant` 包含 `account_count`、`max_accounts_per_user`、`member_suppliers`；
  - 只在同步 CPA 期间持有同步锁。
- 新的响应类型只用于成员，所以 Owner 的 JSON 一个字段都不变。
- **分配**：`ListUpstreamAccountAllocations` 增加了成员分支，用 `accountScopeSQL` 只统计这个成员的账号。
  被管理员停用的账号不算可用，目标占比为 0。近 24 小时费用占比和参考目标占比的分母都只含这个成员在该协议下的账号，
  与扣费层选择成员账号的依据（权重加 24 小时费用）一致。Owner 分支的 SQL 没有改动。

### 能做和不能做的操作

- **成员能改的**：启用或停用、分配系数、并发上限、别名、单个账号的额度保护开关、出口。另外还能刷新凭据和删除账号，
  删除要点两次确认。
- **不需要重新验证的**：前五项只需要登录会话，与 `manage` 路由一致，页面也不再弹出 Passkey。
- **需要最近 5 分钟内验证的**：出口、删除和添加账号。
- **只有 Owner 能做的**：全局“剩余用量保险额度”、权限名单、转移归属。成员页面上看不到这些控件，只显示当前保险额度的说明。
- **被管理员停用的账号**：卡片显示“管理员已停用这个账号，你不能自行启用。”，最终分流为不可用，“重新启用”按钮不可点。
  服务端同样拒绝重新启用。成员仍可以禁用这个账号或修改其他设置。

### 额度

- **Codex 官方即时额度**：成员原来的 `/quota` 路由经过插件，只返回剩余比例，没有 5 小时和周窗口，
  也不会写入额度读数。所以新增了 `POST .../accounts/{id}/rate-limits`。它复用 Owner 的处理函数
  （`account/rateLimits/read` RPC），额度条和额度保护可以照常更新。
- **Claude 观测额度**：继续使用成员原有的 `/quota` 路由，返回的结构与 Owner 页面读取的相同。

### 失败即拒绝

- **路径映射**：成员的页面把 Owner 的路径映射到 `/admin/me/providers/{provider}/…`。
  映射表之外的路径（权限名单、归属、全局保险额度）直接报错，不发送请求。
- **商城关闭**：没有商城的成员，`upstreamAccountAPI` 一律报错。
- **商城开关在页面打开期间被切换**：`renderState` 发现模式变化，清空列表、取消未完成的请求、停止并发轮询和授权流程。
- **服务端**：所有成员路由都限定在成员自己的账号。别人的账号、平台账号和已释放的账号都返回 404。
  协议不在 `tenantProviderNames` 中返回 404 `provider_not_found`。
  `quota-guard` 只接受 Codex 和 Claude，`rate-limits` 只接受 Codex。

## 新增的成员接口

| 接口 | 包装 | 处理函数 |
|---|---|---|
| `GET /admin/me/providers/{provider}/accounts` | `read`，每人每分钟 30 次 | `upstreamAccountsJSON` |
| `PUT /admin/me/providers/{provider}/accounts/{id}/quota-guard` | `manage`（同源、会话、审计），Codex 和 Claude | `setUpstreamAccountQuotaGuard`（检查账号归属） |
| `POST /admin/me/providers/{provider}/accounts/{id}/rate-limits` | `manage`，每人每分钟 20 次，只限 Codex | `upstreamAccountQuota`（检查账号归属；单账号限流和审计不变） |

`GET /admin/me/providers` 保留。它有文档，也有集成测试覆盖，页面不再调用它。

## 已运行检查

运行环境：Go 1.26.11、Node.js 22、Playwright（预装 Chromium），PostgreSQL 16 是一次性的本地数据库。

```sh
gofmt -l .                       # 无输出
go vet ./...
go vet -tags=integration ./internal/store ./internal/server
go build ./cmd/gateway
env -u ANTHROPIC_BASE_URL -u CLAUDE_CODE_PROVIDER_MANAGED_BY_HOST go test -count=1 ./...
TEST_DATABASE_URL='postgres://…/gateway_test?sslmode=disable' \
  env -u ANTHROPIC_BASE_URL -u CLAUDE_CODE_PROVIDER_MANAGED_BY_HOST \
  go test -count=1 -tags=integration ./internal/store ./internal/server
env -u ANTHROPIC_BASE_URL -u CLAUDE_CODE_PROVIDER_MANAGED_BY_HOST \
  node --test internal/server/testdata/*_test.cjs                # 325 项：324 通过，1 项按设计跳过
PLAYWRIGHT_MODULE=… node internal/server/testdata/tenant_providers_browser.cjs
```

以上全部通过。插件和 CPA 没有改动，所以没有运行插件 e2e 和镜像构建。

## 新增和修改的测试

### Store 集成测试

`TestTenantProviderLifecyclePostgresIntegration` 覆盖成员的分配：

- 只含自己的账号，权重 1:3 时目标占比为 1/4 和 3/4；
- 其他成员的结果为空；
- 平台的结果不含成员账号；
- 停用一个账号后，它的目标占比为 0，另一个为 1。

### Server 单元测试

`TestTenantUpstreamAccountsOmitPlatformData` 使用假数据库，验证成员列表：

- 不查询权限名单；
- 分配查询带上成员参数和停用条件；
- 没有 `unattributed`、`access_mode`、`authorized_user_ids`；
- 有 `admin_suspended`（停用时状态为不可用）、`tenant` 和 `quota_guard_safety_percent`；
- Owner 列表的结构不变。

另有两个测试：

- `TestTenantProviderCapabilityRoutes`：不支持的协议返回 404，处理函数不会执行。
- `TestTenantProviderNamesFollowConfiguredClients`：协议列表跟随已配置的客户端。

### Server 集成测试

`TestTenantProvidersHTTPPostgresIntegration` 新增以下用例：

| 情形 | 结果 |
|---|---|
| 商城关闭时访问新列表 | 404 |
| Owner 访问新路由 | 403 |
| `/admin/state` | `providers: ["codex"]` |
| 未配置 Claude 时访问 `anthropic/accounts` | 404 |
| 成员读取自己的列表 | 只含自己的账号；修改系数后读到新值 |
| 对其他成员或平台的 ID 调用 `quota-guard`、`rate-limits` | 404 |
| 会话已验证 6 分钟时切换自己账号的额度保护 | 200 |
| 读取官方即时额度 | 200，假 CPA 收到这个账号的 ID |
| Owner 停用账号后 | 列表中 `admin_suspended` 为 true，状态不可用，目标占比为 0 |
| 最后关闭商城 | 新路由回到 404，`/admin/state` 不再列出协议 |

### 界面测试

`member_upstream_accounts_ui_test.cjs`（`TestMemberUpstreamAccountsDashboardBehavior`）覆盖：

- 路径映射，以及映射表外的路径报错，不发请求；
- 页面门控和协议切换，`#providers` 别名；
- 成员卡片：没有权限名单、转移和未归因卡片，有刷新和删除；
- 添加面板的计数、供应商按钮和 Antigravity 导入，保险额度说明；
- 被停用账号的提示和按钮状态；
- 账号设置不重新验证，出口和删除要重新验证，Owner 仍要重新验证；
- Codex 额度走 `rate-limits` 并更新额度条，Claude 额度走成员的 `/quota`；
- 商城关闭时清空列表，丢弃未完成的请求；
- 帮助文字使用成员的措辞。

`tenant_providers_ui_test.cjs` 的成员部分改为新页面：

- 页面门控；
- 添加面板跟随当前协议、账号上限和供应商开关；
- 授权登录使用当前协议；
- 完成后重新加载当前协议的列表；
- 打开导入框后切换了协议，拒绝提交。

### 页面结构与其他测试

- `TestMemberUpstreamAccountsMarkup`：
  - 旧的供应商页、协议选择和列表已删除；
  - 成员导航和添加面板存在于上游账号页；
  - `/admin/cpa/` 链接和 Antigravity 的 SSH 登录说明只对 Owner 显示；
  - 旧页面的函数已删除。
- `TestSellerAndBuyerPagesCarryTheirSubSlogans`：卖家副标语从“我的供应商”页移到三个上游账号页（只对成员显示），共 5 处。
- 原有的 `upstream_account_ui_test.cjs`、`quota_visualization_ui_test.cjs`、`egress_ui_test.cjs` 不加修改照样通过，
  其中包括没有商城的成员不能操作的检查。

### 浏览器脚本

`tenant_providers_browser.cjs` 的成员部分覆盖：

- `#providers` 转到 `#upstream-accounts`；
- 两个协议的标签可见，没有 Antigravity；
- 没有 Owner 的控件，有保险额度说明、实时并发和授权登录；
- 切到 Claude 后授权流程结束，停用账号的“重新启用”不可点；
- 成员打开 `#antigravity-accounts` 时回到概览。

桌面和手机都在 Chromium 中通过，没有页面错误，也没有横向滚动。

## 截图

截图由 `internal/server/testdata/tenant_providers_browser.cjs` 生成，所有数据都是虚构的：

- `docs/screenshots/upstream-accounts-member-desktop.png`、`upstream-accounts-member-mobile.png`：成员的 Codex 页，
  显示添加面板、进行中的授权登录、额度条，以及展开后的账号设置和“凭据与删除”。
- `docs/screenshots/upstream-accounts-member-claude-desktop.png`：成员的 Claude 页，包括一个被管理员停用的账号。

阶段 2 的 `tenant-providers-member-*.png` 作为历史记录保留。

## 已知限制

- Antigravity 没有即时额度，成员页面与 Owner 页面一样不提供查询。
- 成员的 Codex 官方额度查询由 CPA 执行，与 Owner 的查询使用同一条代码路径；Gateway 不自己构造上游请求。
