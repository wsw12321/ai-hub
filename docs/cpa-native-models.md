# CPA 原生模型与定价迁移

Gateway 使用 CLIProxyAPI **v8.1.22**（commit `f54522960e1330dbc1f7431bc9c68d0f2ad31972`）
的内置目录和账号模型发现结果。目录同步由 Gateway 启动时执行，`/v1/models` 仅返回同时满足价格、
用户权限、API Key 白名单和上游账号能力的模型。Antigravity 默认使用 `gemini-3.8-flash-high`，
请求使用账号实际提供的精确模型 ID。`ANTIGRAVITY_MODEL_ROUTES_JSON` 留空或为 `{}` 时启用全部已审模型，
显式配置时仅启用列出的 ID。

## v8.1.22 目录变更

相较 v8.1.17，Codex Team、Plus 和 Pro 目录新增 `gpt-6.3-astra`，Free、Claude 和 Antigravity
目录不变。Gateway 为新模型配置了 [Standard 和 Fast 价格](gpt-5.6-server-configuration.md#计价口径)。
原有 29 条模型价格、已有授权和 Antigravity 排除规则不变。Gateway 启动时按现有目录同步规则
默认启用新模型，并为已有用户补齐缺失的权限记录。受限 API Key 仍须满足白名单，实际可用性
还取决于上游账号。详见 [v8.1.22 验证记录](cpa-v8.1.22-validation.md)。

## v8.1.17 Antigravity 目录与价格

| Antigravity 模型 ID | 计费参照的 Gemini Developer API 模型 | Standard 输入 / 缓存读取 / 输出（美元／百万 tokens） |
| --- | --- | ---: |
| `gemini-3-flash` | `gemini-3-flash-preview` | 0.50 / 0.05 / 3 |
| `gemini-3.1-flash-lite` | `gemini-3.1-flash-lite-preview` | 0.25 / 0.025 / 1.50 |
| `gemini-3.5-flash-lite` | `gemini-3.5-flash-lite` | 0.30 / 0.03 / 2.50 |
| `gemini-3.8-flash-high` | `gemini-3.8-flash` | 0.75 / 0.075 / 3.75 |
| `gemini-4-argon-high` | `gemini-4-argon` | 2 / 0.10 / 10 |
| `gemini-3.1-pro-low`、`gemini-pro-agent` | `gemini-3.1-pro-preview` | 输入 ≤200,000 为 2 / 0.20 / 12，输入 >200,000 为 4 / 0.40 / 18 |
| `gemini-3.6-flash-high` | `gemini-3.6-flash` | 0.75 / 0.075 / 3.75 |
| `gemini-3.7-flash` | `gemini-3.8-flash` | 0.75 / 0.075 / 3.75 |
| `gemini-4-argon` | `gemini-4-argon` | 4 / 0.20 / 20 |

本次为表中后五个 ID 增加 Antigravity 路由和等价用量价格，前五个沿用原价。CPA 根据 Antigravity
OAuth 账号的发现结果注册这些 ID。Google 的按量价格用于 Gateway 本地计费，Antigravity 订阅
按自身条款收费。来源见 [v8.1.17 验证记录](cpa-v8.1.17-validation.md#模型目录与定价)。

Google 将 Gemini Developer API 的 `gemini-3.7-flash` 请求送往 `gemini-3.8-flash`，并公布自
2026-12-15 起将 `gemini-4-argon` 请求送往 `gemini-4-carbon`。Gemini 3.6 Flash 和 3.8 Flash
的当前 Standard 价格持续至 2026-12-31，2027-01-01 起为 `1.50 / 0.15 / 7.50`。这些日期由 Google
规定，Gateway 价格随内置目录更新。Antigravity 端的可用性以账号发现为准。
[Gemini 3.7 Flash](https://aistudio.google.com/docs/models/gemini-3.7-flash) ·
[Gemini 4 Argon](https://aistudio.google.com/docs/models/gemini-4-argon) ·
[Gemini 3.6 Flash 定价](https://ai.google.dev/gemini-api/docs/pricing#gemini-3.6-flash) ·
[Gemini 3.8 Flash 定价](https://ai.google.dev/gemini-api/docs/pricing#gemini-3.8-flash)

启动时，目录同步会把重新纳入的 ID 标为活动并保留已有默认权限、用户权限和计费倍率。
受限 API Key 仍依其白名单校验。`gemini-3.7-flash-high` 继续保留为退役 ID。

## v8.0.59 目录变更

v8.0.59 未修改上游 `internal/registry/models/models.json`，SHA-256 仍为
`99037d47cc67751a02847f8a5ed3463c694de88319ee458e527844821b9a9bd0`。公开模型、价格和权限均不变。

## v8.0.58 目录变更

v8.0.58 在既有目录基础上新增 `gpt-6-chat-thinking`。模型只有在 Gateway 价格目录和用户权限策略中完成审核后才会公开。

## v8.0.48 基线目录变更

上游 v8.0.48 从全部四个 Codex 目录（free/team/plus/pro）移除 `gpt-5.5`，并新增 `gpt-6.1-terra`、
Kimi 与 xAI 模型。Gateway 只退役 `gpt-5.5`；`gpt-6.1-terra` 已在后续价格目录中加入，
Kimi 与 xAI 没有 Gateway 路由和计费策略，仍保持不可用。完整差异见
[目录审计](cpa-v8.0.48-model-catalog-audit.md)。

- 价格：当时由离线工具 `cpa-pricing-migrate` 移除 `gpt-5.5`；现在价格内置，内置目录不含 `gpt-5.5`。Gateway 启动时若价格目录仍包含
  `gpt-5.5` 会拒绝启动，避免旧配置在下次目录同步时把退役模型重新标记为活动。
- 数据库：`0038_cpa_v8_0_48_model_catalog.sql` 只执行一次，将 `gpt-5.5` 标为非活动目录，并保存默认
  权限、用户权限和倍率的 before/applied 快照；历史 usage、账单、余额、API Key allowlist 和订阅
  模型范围不变，历史记录仍可读取，新请求会被拒绝。
- 回滚：条件恢复脚本只应用最新的快照表；存在 `0038` 快照时只恢复本次退役，不叠加 `0035` 或 `0025`。

## v8.0.30 目录变更

v8.0.30 新增以下两个模型（v8.0.48 保持不变）：

| 模型 ID | 最大输入上下文 | 最大完成 | Standard 输入 / 缓存读取 / 输出（美元／百万 tokens） |
| --- | ---: | ---: | ---: |
| `claude-haiku-5-5` | 1,000,000 | 128,000 | 输入 ≤100,000：0.10 / 0.01 / 0.50；输入 >100,000：0.50 / 0.05 / 2.50 |
| `gemini-4-argon-high` | 1,048,576 | 1,048,576 | 2 / 0.10 / 10 |

当时的 Antigravity 公开目录共五个 ID，为`gemini-3-flash`、`gemini-3.8-flash-high`、
`gemini-3.1-flash-lite`、`gemini-3.5-flash-lite` 和 `gemini-4-argon-high`。
Haiku 5.5 走 Anthropic Messages。上游目录将 Haiku 5.5 标记为支持文本、图片、thinking 和原生 web search，
Argon-high 标记为支持文本、图片、音频、视频和 web search；Gateway 的 Antigravity 请求校验仍只开放
文本与客户端函数工具，上游能力描述不代表这些媒体或内置工具已开放。

在 v8.0.30，基础 `gemini-4-argon` 列于上游 `gemini` provider，四个 Muse Wonder ID
列于 `meta` provider，当时未接入。v8.1.17 对同名 `gemini-4-argon` 的支持来自 Antigravity
OAuth 账号发现。

以上价格于 2026-10-17 核对 [Anthropic 官方定价](https://platform.claude.com/docs/en/about-claude/pricing)
和 [Google 官方定价](https://ai.google.dev/gemini-api/docs/pricing)。Haiku 5.5 使用 TTL 缓存模式，
5 分钟／1 小时写入价在短档为 `0.125 / 0.20`，长档为 `0.625 / 1`。总输入包含普通输入、缓存读取
和缓存写入；超过 100,000 后整个请求按长档五价结算。Argon-high 对应 `gemini-4-argon` API 家族，
使用 `included_in_input` 缓存模式，现价持续至 2026-11-30；2026-12-01 起官方已公布的输入／缓存读取／输出为
`4 / 0.20 / 20`，需届时复核并更新。实际 CPA 账号上下文能力仍须通过真实账号验收。

v8.0.30 从活动目录移除以下上游删除的 ID：

- `gemini-pro-agent`
- `gemini-3.1-pro-low`
- `gemini-3.6-flash-high`
- `gemini-3.7-flash-high`
- `gemini-3.7-flash`

当时删除只将 `model_access_defaults.catalog_active` 设为 `false`。旧名称保留在历史 usage、
账单快照和受限 API Key allowlist 中。四个重新纳入的 ID 见上文 v8.1.17 记录。

> 价格已改为内置目录（[用量价格目录](operations.md#用量价格目录)），`cpa-pricing-migrate` 与
> `GATEWAY_USAGE_PRICING_JSON` 已移除。以下为当时的历史步骤；回滚这次切换需检出包含该工具的旧 revision。

完整示例当时在 `deploy/pricing-v2.example.json`。现有部署不要直接以示例覆盖整个
`GATEWAY_USAGE_PRICING_JSON`，应先保存当前纯 JSON，再使用离线工具合并：

```sh
umask 077
go build -o /tmp/cpa-pricing-migrate ./cmd/cpa-pricing-migrate
/tmp/cpa-pricing-migrate < pricing.before.json > pricing.applied.json
```

工具保留其它 Codex/Claude 模型、汇率和 fallback 策略，只替换其七个目标模型价格（五款 Gemini、
Haiku 5.5 和 GPT-6.1 Sol），并移除上述退役 Gemini ID 和 v8.0.48 退役的 `gpt-5.5`。它不覆盖 GPT-6 Sol/Luna 和 GPT-5.6 Sol，
同步全部现价还须执行[官方价格同步流程](operations.md#同步当前官方-api-价格)。
v1 配置必须先人工转换到 v2；工具不会隐式改变旧计费语义。审核后将完整 `pricing.applied.json` 写回
部署配置，并保存 before/applied 文件供回滚比较。

数据库迁移 `0035_cpa_v8_0_30_model_catalog.sql` 只执行一次。它会：

- 将五个删除模型标记为非活动目录，保留历史权限和数据；
- 初始化 Haiku 5.5 和 Argon-high 两个新模型的活动目录和现有用户授权，新用户通过默认目录继承；
- 保存默认权限、用户权限和倍率的 before/applied 快照；缺失倍率行继续按 `1` 计费，不伪造管理员归属；
- 不修改 API Key allowlist、历史 usage、余额、账单、已结算记录或 admission pricing snapshot。

## 条件恢复快照

迁移具有 forward-only 语义。旧 Gateway 二进制会因未知迁移保护而拒绝启动，回滚时必须使用包含已应用迁移
（含 `0038`）的兼容构建。数据库配置回滚使用 [rollback-cpa-model-config.sql](../scripts/rollback-cpa-model-config.sql)：
脚本只恢复仍等于切换 applied 快照的行，保留切换后 Owner 修改、新用户记录和业务数据。
脚本只选择最新的快照表：存在 `0038` 时只恢复 v8.0.48 退役，否则存在 `0035` 时只恢复 v8.0.30
切换，均不叠加更早的回滚。价格回滚则比较
`pricing.before.json` 与 `pricing.applied.json`：

```sh
/tmp/cpa-pricing-migrate -rollback-before pricing.before.json \
  -rollback-applied pricing.applied.json < pricing.current.json > pricing.rollback.json
```

`pricing.rollback.json` 是完整的条件恢复快照，须保留用于审计和后续比较，**不要直接加载为运行配置**。
它可能恢复 v8.0.20 的 `gemini-pro-agent` 等历史价格。普通 CPA 模式按运行版本审核的
模型集合校验路由与价格，快照只用于核对历史配置。

旧 Antigravity 桥接与 legacy 路由已于 2026-11-13 删除（[路线图第 8 步](cpa-plugin-roadmap.md#8-改为默认并清理)），
不再能用恢复快照为它生成 `pricing.legacy.json`；Gateway 在 Antigravity 价格目录中出现未审 ID 时拒绝启动。
普通 CPA 传输使用当前运行版本审核过的模型集合。

## 当前 CPA 请求示例

CPA 原生请求使用精确模型名，例如：

```json
{"model":"gemini-4-argon-high","input":"Reply with OK","store":false}
```

原生 Gemini 入口为 `/v1beta/models/gemini-4-argon-high:generateContent` 或
`:streamGenerateContent?alt=sse`。Claude Messages 使用 `/v1/messages` 并携带 `claude-haiku-5-5`。
上线前必须使用真实账号验收普通/流式请求、工具调用、失败冷却、强制刷新和重启后的身份保持。
