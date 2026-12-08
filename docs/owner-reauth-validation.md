# 身份验证范围：仅 Owner 需要近期验证

> 2026-12-08 更新：独立的 CPA 授权管理面板（`/admin/cpa/`）已删除，凭据操作并入“上游账号”页面，
> 再次验证改用控制台自身的验证窗口。下文提到的面板源码、Bun 测试、浏览器脚本和截图随之删除，
> 现行行为见[上游账号授权与凭据维护](cpa-management.md)和[验证记录](upstream-credentials-validation.md)。

敏感写操作（API Key 创建、查看、启停和删除，个人资料改名，SSO 绑定与解绑，添加登录方式，设备与浏览器授权，供应商、出口、套餐、购买和续费等）原先对所有用户都要求五分钟内再次验证身份。现在只有 Owner 仍需要：成员（普通用户）只要会话有效即可完成这些操作，不再弹出验证窗口。Owner 的所有写操作行为不变。

## 行为

- 判定集中在 `recentVerificationRequired`（`internal/server/middleware.go`）：角色为 `member` 时不要求近期验证，其他角色一律要求（失败即拒绝）。`requireRecentVerification` 对成员只检查会话（仍在 `requireSession` 之后），对 Owner 检查 `recently_verified_at` 在五分钟内且不在未来。
- 绕开中间件、自行检查近期验证的路径一并改为同一判定：个人资料改名（`internal/server/profile.go` 与 `internal/store/profile.go` 事务内复核）、浏览器授权交接（`internal/server/browser_handoffs.go`）、SSO 绑定开始与回调确认（`internal/server/oidc.go`）以及绑定/解绑的存储事务（`internal/store/external_identities.go`，按事务内读到的用户角色判定）。成员绑定 SSO 的确认窗口仍为五分钟，从开始绑定时起算。
- `GET /admin/state` 新增 `recent_verification_required`。控制台据此决定是否在敏感操作前弹出验证；字段缺失时按需要验证处理。服务端因 `recent_identity_verification_required` 拒绝时，控制台把本地状态改回“需要验证”，下一次操作会重新验证。
- Owner 的 CPA 授权页（`/admin/cpa/`）在写操作被以 `recent_identity_verification_required` 拒绝时，主动弹出“再次验证身份”窗口（Passkey、密码或吾水阁账号，按账号已有的方式列出），验证成功后自动重做刚才那一次操作；取消则放弃，不重试。并发被拒绝的操作共用一次验证；读取请求和其他错误码不触发验证，重做后仍被拒绝时直接报错，不会循环。选择吾水阁账号会离开页面，SSO 回调页带 `?verified=water5` 回到 `/admin/cpa/` 并提示重新执行操作；会话存储只记录 `{"page":"cpa"}`，回调页只接受这个固定值，其他值回到控制台。

## 安全影响

成员会话被窃取时，攻击者在会话有效期内（12 小时空闲、7 天绝对过期）可以不经二次验证创建或查看该成员的 API Key、修改资料、绑定 SSO、发起购买等。成员不能触及平台配置或他人数据，且 Cookie 仍为 `Secure`、`HttpOnly`、`SameSite=Strict`，写操作仍校验 Origin。这是按需求做的取舍，已写入[威胁模型](threat-model.md)。Owner 的保护不变。

## 验证方式

- `go test -count=1 ./...`：中间件对成员放行、对 Owner（未验证、过期、未来时间）拒绝；`/admin/state` 字段白名单与取值；个人资料、账务写路由的成员/Owner 矩阵；CPA 面板构建产物包含验证所需的接口和文案，且只有一处会话存储。
- 在一次性 PostgreSQL 上运行 `TEST_DATABASE_URL=… go test -count=1 -tags=integration ./internal/store ./internal/server`：成员在未验证的会话上改名、绑定和解绑 SSO、创建浏览器授权、修改账号出口、导入凭据、购买套餐都成功；Owner 在未验证或过期时同样的操作返回 403，验证后成功；SSO 注册保留授权交换时间。
- `node --test internal/server/testdata/oidc_ui_test.cjs` 覆盖回调页回到 CPA 页面，以及拒绝伪造的返回地址。
- `cd deploy/cpa-panel && bun test`（Bun 1.3.14）覆盖拒绝后验证并只重做一次、取消不重做、并发共用一次验证、其他错误码与读取请求不触发、第二次拒绝直接报错，以及 base64url 往返。
- `PLAYWRIGHT_MODULE=… node internal/server/testdata/cpa_reauth_browser.cjs` 在 CSP `script-src 'self'` 下操作真实页面：SSO 返回标记被读取并从地址栏移除；取消验证不重做操作；写操作被拒绝后弹窗，密码错误显示提示，正确密码后自动重做同一请求（请求体相同），页面和会话存储中不留下密码。

CPA 验证窗口的截图已随面板删除；控制台验证窗口见 [upstream-credentials-reauth-desktop.png](screenshots/upstream-credentials-reauth-desktop.png)。
