# CPA v8.1.22 升级验证记录

2026-12-12 将 CLIProxyAPI 从 `v8.1.17` 升级至 GitHub 最新稳定版
[`v8.1.22`](https://github.com/router-for-me/CLIProxyAPI/releases/tag/v8.1.22)，
锁定提交 `f54522960e1330dbc1f7431bc9c68d0f2ad31972`。
[上游差异](https://github.com/router-for-me/CLIProxyAPI/compare/v8.1.17...v8.1.22)
涉及 244 个文件，`LICENSE`、`go.mod` 和 `go.sum` 均未变。

## 兼容性与模型目录

- 镜像标签为 `codex-gateway-compat:v8.1.22-f5452296-8f3381084e4e1055-plugin`。
  保留 `plugin-only` 选择器补丁，无需重基。构建工具链与依赖的安全更新见下文。
- [插件 ABI](https://github.com/router-for-me/CLIProxyAPI/blob/v8.1.22/sdk/pluginabi/types.go)
  的 schema 从 12 升至 13，响应拦截器和流式首部拦截器可选择不接收请求体。Gateway 插件使用
  `pluginabi.SchemaVersion` 注册，未启用这两种拦截器。插件源码和间接依赖均未变。
- [内置模型目录](https://github.com/router-for-me/CLIProxyAPI/blob/v8.1.22/internal/registry/models/models.json)
  的 SHA-256 为 `be82f814333c522db58e210464a6b3cc0ec364d601446894d5e5544dfa65017e`。
  Gateway 接入的目录中只有 Codex Team、Plus 和 Pro 新增 `gpt-6.3-astra`，没有删除或修改已有模型。
  Gateway 已为新模型定价。Antigravity 排除规则和数据库迁移均未改动。
- [缓存键核对](cpa-provider-cache-audit.md#升级记录)未发现本部署新增的跨调用方共享状态。
  Antigravity 的续传凭证绑定、Gemini Responses 文本签名和 Claude 工具别名仍沿用原有缓存键。

## 新增定价

本次只为 `gpt-6.3-astra` 增加 API 等价价格，单位为美元／百万 Token。
总输入超过 272,000 Token 时整次请求按长档计价。模型上下文窗口为 1,050,000 Token，
最大输入 922,000，最大输出 128,000。Gateway 的 `max_input_tokens` 使用输入上限。

| 服务层 | 输入 Token | 普通输入 | 缓存读取 | 缓存写入（30 分钟） | 输出 |
| --- | ---: | ---: | ---: | ---: | ---: |
| Standard | ≤272,000 | 8 | 0.40 | 10 | 40 |
| Standard | >272,000 | 16 | 0.80 | 20 | 60 |
| Fast | ≤272,000 | 16 | 0.80 | 20 | 80 |
| Fast | >272,000 | 32 | 1.60 | 40 | 120 |

Fast 对应 `priority` 或 `fast`。官方半价仅适用于 Batch API，模型不支持 Flex。
沿用 Codex 的 `cache_write_mode=separate`，Gateway 从用量中读取合计写入量，
按默认 30 分钟费率结算。现行计费未单独区分 12 小时缓存写入和音频，也不计入后台任务折扣。

上游依据为 [OpenAI API 价目表](https://developers.openai.com/api/docs/pricing/) 和
[GPT-6.3 Astra 模型页](https://developers.openai.com/api/docs/models/gpt-6.3-astra)。
验证环境无法直连官方文档站，本次交叉核对了
[价目表文本快照](https://github.com/JonathanRReed/ai-news/blob/73cd09ee88fad382440867936a277659c7375d66/data/page-watch/pending/openai-pricing.txt)、
[models.dev 计价记录](https://github.com/anomalyco/models.dev/blob/fb49b6429f3f1fbf2dd4945c589d73752f1f310c/providers/openai/models/gpt-6.3-astra.toml)、
[模型上限](https://github.com/anomalyco/models.dev/blob/fb49b6429f3f1fbf2dd4945c589d73752f1f310c/models/openai/gpt-6.3-astra.toml)
和 [2026-12-11 官方报价核对表](https://github.com/rcarmo/piclaw/blob/1c88055bba067f3eeb3e73bd22cf6c859ad7a292/docs/finops/2026-12-11/README.md)。

从新版价格 JSON 中移除新增条目，将 `catalog_as_of` 从 `2026-12-12` 还原至 `2026-12-06` 后，
与升级前解析得到的 JSON 完全相同。原有 29 条规则、兜底策略及汇率（USD/CNY 7.20，
`fx_as_of` 为 `2026-08-20`）均保留。

## CI 安全检查与修复

[首次 CI](https://github.com/wsw12321/ai-hub/actions/runs/48939712892) 的镜像构建和插件测试通过，
但 `govulncheck` 与 Trivy 发现以下漏洞。修复保留了原有扫描范围和失败条件。

- 统一使用 Go 1.26.12，修复 `net/http` 的 GO-2026-7049、GO-2026-7051 和 GO-2026-7052。
  本地使用 [Go 官方漏洞库快照](https://github.com/golang/vulndb/tree/e5e51932a629b0ea910fdd81d775600e770aa4dc/data/osv)
  运行 `govulncheck v1.1.4`，Gateway 和插件模块均未检出可达漏洞。
- CPA 和两种出口镜像使用的 Mihomo 均将 `github.com/klauspost/compress` 升至
  `v1.20.2`，修复 CVE-2026-116591。Mihomo 的依赖补丁仅更新该模块及其校验和。
- CPA 的 Debian 运行时显式升级 `libc6` 和 `libc-bin`，修复 CVE-2026-136270。
  本地构建 `runtime-base` 后，`dpkg-query` 确认两个包的版本均为 `2.36-9+deb12u15`。
  `scripts/lock-images.sh --check` 已核验全部镜像摘要。

## 升级时的本地验证

- 运行 `scripts/cpa-upgrade.py --dry-run`，核对了新旧标签指向、许可证、模型增删及补丁适用性。
  Compose 非生产配置通过 `scripts/validate-compose.sh` 和 `scripts/compose.sh config --quiet`。
- Gateway 与独立插件模块在 Go 1.26.11 下的单元测试、竞态检测和 `go vet` 均通过。
  编译 Gateway 后执行 `gateway pricing check` 和 `gateway pricing show -builtin`，
  导出的 30 条规则与仓库目录一致。测试覆盖 272,000、272,001 和 922,000 Token 的费率、
  未配置服务层的拒绝以及模型选择器排序。
- 使用仓库锁定的 PostgreSQL 17 镜像运行 Gateway 集成测试。`internal/server` 通过。
  `internal/store` 首次运行触及 10 分钟超时，改用临时 Unix 套接字并延长测试超时后，
  完整重跑通过，覆盖价格快照恢复、价格覆盖与用量结算。
- 按 Git 常规目录权限运行脚本测试，124 项通过，1 项可选 Caddy 容器测试单独运行。
  云端代理影响了容器内的回环请求，在临时副本中让 `wget` 直连 `127.0.0.1` 后原断言通过。
- 本地构建 CPA 镜像时，在临时 Dockerfile 中以 BuildKit secret 只读挂载云环境的 CA 证书包，
  加入 Go 缓存挂载，允许 Go 模块代理失败时从源码仓库获取并校验依赖。上游提交、补丁与模型目录
  摘要验证通过。选择器、CPA 插件宿主、插件 API、ABI、账号管理和插件竞态测试通过，
  20 组端到端测试全部执行并通过。两种临时目录挂载模式均通过 `scripts/test-cpa-plugin-image.sh`。
- 从构建出的镜像提取 CPA 程序和插件，用临时扩展的端到端测试模拟 Codex Plus 账号。
  账号模型列表和 `/v1/models` 都列出 `gpt-6.3-astra`。Standard 和 Fast 各自的普通与流式
  `/v1/responses` 均返回 200，四次请求的账号归因均正确。

未发布镜像或切换生产服务。真实 OAuth 账号的模型可用性、生成、换号和刷新仍需在部署环境验收，
见[真实账号验收清单](cpa-plugin-roadmap.md#3-维护窗口内的真实账号验收)。
