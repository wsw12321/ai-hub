# 上游账号授权与凭据维护

Owner 在 Dashboard 的“上游账号”页面管理平台账号的凭据，Codex、Antigravity、Claude 账号各用一个标签页。页面顶部“添加账号”区负责新增，每张账号卡片负责该账号的凭据。授权登录、凭据导入、添加或更换 API Key 供应商、刷新和删除凭据都要求近期身份验证和同源请求。

原独立的 CPA 授权管理面板（`/admin/cpa/`）已删除，全部功能并入此页面，旧地址跳转到“上游账号”。面板只用于新增、导入、刷新、启停、查询额度和删除，这些操作在新页面都保留；它的派生前端源码、Bun 构建与校验脚本一并删除。成员在“我的供应商”页面使用同一套授权、导入和供应商流程，只能管理自己的账号。

Gateway 因验证过期（`recent_identity_verification_required`）拒绝某个凭据操作时，页面弹出 Dashboard 的“再次验证身份”窗口，按账号已有的方式列出 Passkey、密码和吾水阁账号。验证成功后自动重做刚才那一次操作；取消则放弃该操作，不会重试。选择吾水阁账号时页面前往 SSO 授权，回调页带 `?verified=water5` 回到原来的标签页（例如 `#anthropic-accounts`）并提示重新执行操作。返回标记只在会话存储中保存要返回的页面，不保存密码、凭据或待执行的请求。读取操作和其他错误码不会触发验证。

## 授权与导入

1. 打开“上游账号”，选择 Codex、Antigravity 或 Claude 账号标签页。“添加账号”区在手机上默认折叠，点标题展开。
2. 在“新增凭据使用的出口”中选择出口：
   - “保留已有绑定；新账号继承全局出口”：重新授权已有账号时不改其出口。
   - “继承全局出口”：把账号绑定到全局出口。
   - 具体节点：账号改用该节点。

   授权、导入和凭据校验都在服务器端经所选出口完成，成功后自动绑定；浏览器打开的供应商授权页面使用 Owner 本地的网络。切换到其他标签页时，出口选择恢复为“保留已有绑定”。
3. 点击“授权登录”，在新窗口完成登录。供应商回调使用其已注册的本地地址，网页可能显示本地连接失败；复制地址栏中的完整回调 URL，粘贴到页面上的“回调地址”并提交。每次流程有效期 5 分钟，回调只接受一次，不开放额外公网回调端口。授权只对发起它的标签页有效：切换供应商、退出登录或身份变化都会结束当前流程。Gateway 或 CPA 重启后应重新发起授权。
4. 授权完成后列表自动刷新。检查卡片上的 CPA 状态，再用 Gateway API Key 完成真实生成验收。

“导入凭据”可以粘贴 JSON，也可以选择最大 128 KiB 的 JSON 文件；选了文件时以文件为准。Codex 与 Antigravity 导入只接受 `refresh_token` 及可选的 `access_token`、`id_token`，Codex 也接受 `tokens` 嵌套格式。Claude 导入只提取刷新令牌和访问令牌，也支持 Claude Code 的 `claudeAiOauth` 格式。页面只向后端发送这些必要字段，文件内容不写入浏览器存储。无论成功或失败，提交后都清空文件选择并丢弃持有的凭据对象。

CPA 对带刷新令牌的新凭据实际执行刷新。Claude 也支持仅凭访问令牌导入并实时验证身份，但令牌到期后不能自动刷新，需要重新授权或导入有效凭据。Antigravity 还核对真实 Google 身份、项目和 Gemini 额度。不能仅因 access token 尚未过期就视为迁移成功。Owner 可以导入 Antigravity 凭据；成员的 Antigravity 账号只能授权登录。

开启 API Key 供应商后，“添加 API Key 供应商”按钮才出现。填写公网 HTTPS Base URL 和 API Key 后，Gateway 经所选出口验证再保存。供应商不提供模型列表时，页面列出可选模型，Owner 勾选后再保存。供应商账号卡片上的“更换 API Key”只替换密钥，Base URL 和出口保持不变。细节见 [API Key 供应商](model-suppliers.md)。

Codex 按授权凭据中的工作空间和成员标识登记席位。同一工作空间的不同成员可以分别设置权限、出口和并发上限。再次登录自己的席位会提示“该账号已存在，已重新授权”，重复导入会提示“该账号已存在，凭据已更新”。

升级时，插件在凭据卷中创建 `.gateway-codex-seats`。如果同一工作空间的旧凭据都对应同一成员，该席位沿用旧账号 ID、权限和历史用量。只有工作空间标识的旧凭据也沿用原 ID。如果旧凭据对应多个成员，或同时存在无法识别成员的凭据，旧 ID 只保留历史记录，能识别的各席位需分别重新授权或导入后才会启用。新席位单独登记归属和权限。备份和恢复凭据卷时请包含此映射文件。

## 账号卡片上的凭据操作

卡片标题依次显示 Gateway 别名、CPA 名称和脱敏邮箱，“账号详情与设置”里显示账号 ID。

- **刷新凭据**（OAuth 账号）：让 CPA 立即刷新该账号的令牌。
- **更换 API Key**（供应商账号）：见上文。
- **删除凭据**：第一次点击只显示说明，需点“确认删除”才执行，点“取消”放弃。删除时先持久停用账号，等活动请求结束后再移除凭据，保留稳定身份映射、控制状态和历史账单。如果排空超时或无法确认并发状态，删除失败，账号保持停用，稍后重试即可。

凭据操作与卡片上的其他操作（启停、额度、分配系数等）互斥执行，进行中的按钮显示“刷新中…”或“删除中…”。完成后列表与统计自动刷新。

启停、额度保险、权重、并发、共享/专属权限、出口和账号归属沿用页面原有控件。Codex 额度通过“查询额度”读取 CPA 的被动观测。Claude 五小时/七天额度同样来自 CPA 的被动观测快照，刷新不会主动消耗生成额度；没有观测数据或套餐未验证时显示未知。Antigravity 没有被动观测，额度显示为不支持。客户端配置与验收见 [Claude Code 接入](claude-code.md)。

## 管理边界

页面的凭据操作只使用 `/admin/cpa/api/*` 中的这些接口：

- `POST {provider}/oauth`
- `GET oauth/{id}/status`
- `POST oauth/{id}/callback`
- `POST {provider}/credentials`
- `POST {provider}/suppliers`
- `PUT {provider}/suppliers/{id}`
- `POST {provider}/accounts/{id}/refresh`
- `POST {provider}/accounts/{id}/quota`
- `DELETE {provider}/accounts/{id}`

原面板专用的账号列表、并发和启停接口已移除，页面改用 `/admin/{upstream,antigravity,anthropic}-accounts` 的同名接口。Gateway 用独立的 `CPA_MANAGEMENT_KEY_FILE` 在服务端请求 CPA 的管理接口，该密钥必须与请求转发密钥不同。浏览器拿不到 CPA 管理密钥或原始配置。

通用 CPA 管理 API 继续关闭。页面不提供 YAML、代理、模型别名、重试、插件、任意上游请求、凭据下载或批量全删功能。`/admin/cpa/` 下其他路径一律返回 404，直接访问也不能绕过后端的允许列表。

## 检查

```sh
go test -count=1 ./internal/server -run 'TestCPAManagement|TestFormerCPAPanel'
node --test internal/server/testdata/tenant_providers_ui_test.cjs
PLAYWRIGHT_MODULE=/path/to/node_modules/playwright \
  node internal/server/testdata/upstream_credentials_browser.cjs
```

浏览器回归使用合成账号并拦截全部网络请求，覆盖以下场景：

- 经指定出口授权并提交回调
- 文件导入成功与失败后的清理
- 保留出口绑定
- 添加 API Key 供应商与更换 API Key
- 刷新和删除确认
- Claude 与 Antigravity 标签页
- 再次验证身份
- 桌面与手机布局

截图见[验证记录](upstream-credentials-validation.md)。这些测试不能代替在部署服务器上用真实账号验收 OAuth、刷新后重启和生成请求。
