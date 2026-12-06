# CPA v8.1.17 升级验证记录

2026-12-06 将 CLIProxyAPI 从 `v8.1.1` 升级至 `v8.1.17`，锁定提交
`b2e9927fc1f8be7e4c801f1bec58a8fe6c2a3f00`。现有选择器残余补丁通过 `git apply --check`，
摘要仍为 `8f3381084e4e10557aebcc089e171bfb833e88a041f6c1972774dfc4b2ec7b1a`。
上游许可证和 `go.mod` 字节相同，构建沿用 Go 1.26.11 和现有安全依赖下限。
[上游发布说明](https://github.com/router-for-me/CLIProxyAPI/releases/tag/v8.1.17) ·
[两版源码差异](https://github.com/router-for-me/CLIProxyAPI/compare/v8.1.1...v8.1.17)

## 模型目录与定价

- 上游内置模型目录摘要为 `144866f37fe78987d25683e755d084c3f9b49f8506527257b888802cbddc00a7`。
  Gateway 采用的内置目录中，Codex Free 移除了 `gpt-6.1-terra`，Team、Plus、Pro 仍提供该 ID。
- 本次支持 CPA 按 Antigravity 账号发现的五个额外模型。价格单位为美元／百万 tokens，依次为输入、
  缓存读取、输出。两个 Pro ID 的价格按整次请求的总输入选档。[当前完整价格](cpa-native-models.md#v8117-antigravity-目录与价格)

| Antigravity ID | 定价依据 | Standard 价格 |
| --- | --- | ---: |
| `gemini-3.1-pro-low`、`gemini-pro-agent` | Gemini 3.1 Pro Preview。沿用 Gateway 历史映射，CPA 配置示例也给出 Pro Agent 对应的 Pro Preview 名称 | 输入 ≤200,000 为 2 / 0.20 / 12，输入 >200,000 为 4 / 0.40 / 18 |
| `gemini-3.6-flash-high` | Gemini 3.6 Flash，沿用 Gateway 历史映射 | 0.75 / 0.075 / 3.75 |
| `gemini-3.7-flash` | Google 将该 Gemini Developer API ID 重定向至 Gemini 3.8 Flash | 0.75 / 0.075 / 3.75 |
| `gemini-4-argon` | Gemini 4 Argon 当前价格 | 4 / 0.20 / 20 |

[CPA Pro Agent 配置示例](https://github.com/router-for-me/CLIProxyAPI/blob/v8.1.17/config.example.yaml#L1164-L1170) ·
[Gemini 3.1 Pro Preview 定价](https://ai.google.dev/gemini-api/docs/pricing#gemini-3.1-pro-preview) ·
[Gemini 3.6 Flash 定价](https://ai.google.dev/gemini-api/docs/pricing#gemini-3.6-flash) ·
[Gemini 3.7 Flash 模型说明](https://aistudio.google.com/docs/models/gemini-3.7-flash) ·
[Gemini 3.8 Flash 定价](https://ai.google.dev/gemini-api/docs/pricing#gemini-3.8-flash) ·
[Gemini 4 Argon 定价](https://ai.google.dev/gemini-api/docs/pricing#gemini-4-argon)

Google 公布自 2026-12-15 起将 Gemini Developer API 的 Argon 请求送往 Carbon，Gemini 3.6 和 3.8 Flash
的优惠价持续至 2026-12-31。Gateway 通过内置目录更新价格。Antigravity OAuth 账号实际可用的模型由
CPA 发现，`ANTIGRAVITY_MODEL_ROUTES_JSON` 有显式配置时还需符合该部署的路由范围。
[Gemini 4 Argon 变更日期](https://aistudio.google.com/docs/models/gemini-4-argon) ·
[Gemini 3.6 Flash 定价期限](https://ai.google.dev/gemini-api/docs/pricing#gemini-3.6-flash) ·
[Gemini 3.8 Flash 定价期限](https://ai.google.dev/gemini-api/docs/pricing#gemini-3.8-flash)

## 缓存与会话

- CPA 的 `DeriveID` 仍将调用方作用域纳入会话身份。显式会话 ID 和 Gemini 输入的解析有调整。
  [会话身份源码](https://github.com/router-for-me/CLIProxyAPI/blob/v8.1.17/sdk/cliproxy/session/identity.go#L521)
- Antigravity 推理重放保留调用方作用域，并在可用时加入上游凭证作用域。换号可能影响重放的延续。
  [重放缓存作用域](https://github.com/router-for-me/CLIProxyAPI/blob/v8.1.17/internal/runtime/executor/antigravity_reasoning_replay.go#L203)
- Antigravity 增加了按调用方与令牌查找的续传凭证绑定和按上游凭证作用域的签名恢复。待写入的续传重放
  以凭证和上游续传令牌查找，真实账号验收需覆盖续接与换号。
  [续传凭证绑定](https://github.com/router-for-me/CLIProxyAPI/blob/v8.1.17/sdk/cliproxy/session/antigravity_continuation.go#L78) ·
  [签名作用域](https://github.com/router-for-me/CLIProxyAPI/blob/v8.1.17/internal/cache/signature_cache.go#L48)
- Gemini Responses 文本签名、Claude OAuth 工具别名和 Codex 的 Claude 格式重放维持原有缓存键。
  [既有缓存核对](cpa-provider-cache-audit.md)

## 验证状态

- 只读演练 `python3 scripts/cpa-upgrade.py --dry-run --tag v8.1.17` 通过，核对了上游标签、
  模型目录、许可证和残余补丁。
- Go 1.26.11 下的 Gateway 单测、竞态检测、`go vet`、格式检查和临时 PostgreSQL 17 集成测试均通过。
  脚本测试运行 119 项，118 项通过，1 项可选 Caddy Docker 测试跳过。逐项比对确认 24 条既有价格规则
  和 USD/CNY 汇率与升级前相同。
- 使用非生产配置运行 `./scripts/validate-compose.sh` 与 `./scripts/compose.sh config --quiet`，均通过。
- `./scripts/compose.sh --progress plain build codex-compat` 通过残余补丁测试、CPA 插件宿主测试、
  插件竞态测试及完整 E2E。Antigravity 端到端用例确认十个已审模型注册成功，以及 Codex、Claude
  和 Antigravity 的模型归属。随后 `./scripts/test-cpa-plugin-image.sh` 的镜像运行探针通过。
- 真实 OAuth 账号尚未验证。账号发现、普通与流式调用、续传、换号、强制刷新和重启后的账号身份
  须在部署环境验收。
