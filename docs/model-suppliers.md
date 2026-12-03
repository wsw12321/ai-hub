# API Key 模型供应商

在 A 的 `.env` 里设置 `SUPPLIERS_ENABLED=true`，按现有流程更新 Gateway 和 `account-egress`。全局出口是 Shadowsocks 时也要更新 `ss-egress`。数据库迁移自动新增供应商表，不迁移官方账号或 OAuth 凭据。

Owner 完成近期身份验证后，在 `/admin/cpa/` 选择协议并添加 API Key 供应商。输入公网 HTTPS Base URL 和 API Key，可选出口节点；不选则继承全局出口。Gateway 会用该出口查询模型列表，只接纳当前网关配置的已定价模型。模型列表接口不支持或没有匹配项时，可手动选择已定价的模型；网络、鉴权、重定向错误不能以手动选择绕过。未提供列表的供应商需发起一次小额调用，确认所选模型和 Key 可用。

| 账号池 | 供应商接口 |
|---|---|
| Codex | `/v1/models`、`/v1/responses` |
| Claude | `/v1/models`、`/v1/messages`、`/v1/messages/count_tokens` |
| Gemini | `/v1beta/models`、`/v1beta/models/{model}:generateContent` 或 `:streamGenerateContent` |

Base URL 可包含供应商的路径前缀，例如 `https://api.example.com/compatible/v1`。同一供应商仅用于相应原生协议，不参与跨协议转换、WebSocket 或 Compact。`/v1/models` 只从 Codex 供应商追加响应接口可用的模型；仍按用户和 API Key 权限过滤。

供应商与官方账号共用账单、权限、分组、权重、并发限制和出口绑定。Key 加密保存，换 Key 保留账号索引；删除先停用、等待进行中的请求，然后删除凭据和出口绑定，保留历史账单和权限记录。API Key 供应商没有官方订阅额度查询。并发、短期会话与冷却状态由单个 Gateway 实例维护；不要以多副本部署此功能。

Gateway 核验并转发供应商请求，不向 CPA 传送供应商 URL 或凭据。官方账号仍使用原有 CPA 路径。混合池使用 CPA 现有账号列表和权限接口，官方账号的实时模型可用性仍由 CPA 在每次派发时确认；CPA 管理接口不可用时不会阻断已配置的供应商。已开始输出的请求不会切换账号。

同一 CPA 客户端、同一协议正在执行的账号发现查询由并行请求共享，最多等待 2 秒；插件也合并同一协议重叠的账号目录和 CPA 当前状态刷新。查询完成后不缓存结果，权限、权重、费用和并发资格仍逐请求判断。调用者断开只取消自己的等待。真正的查询故障仍可回退到 API Key 供应商，成功后正常更换会话绑定；CPA 管理接口故障时，回退前的发现等待可能从原来的 1 秒增加到 2 秒。

日志 `mixed routing official discovery` 每次实际查询记录一次耗时、结果和候选数；`mixed routing supplier fallback` 记录请求 ID、查询 ID、阶段、安全错误码和选中账号。`stage=discovery` 表示发现阶段未得到可用 OAuth 候选，`stage=official_dispatch` 表示已选中 OAuth 后派发失败。后者还会记录 `mixed routing official dispatch failed`。日志不包含请求内容、凭据或原始上游错误。验证场景见[查询与分流验证](supplier-discovery-validation.md)。

## 本站入口

当供应商的 HTTPS Base URL 与部署配置 `GATEWAY_PUBLIC_URL` 下该协议的 API 地址相符时，Gateway 在进程内验证模型列表并转发请求。匹配包括域名、端口和路径前缀，兼容显式的 443 端口和末尾斜杠。其他域名和同域名下的其他前缀使用原有出口。

每一跳使用该供应商保存的 Key 重新鉴权，有独立的请求 ID、模型权限、并发与额度检查、用量和结算。路由会跳过当前调用链已经经过的本站供应商，继续选择这把 Key 有权使用的其他账号。没有可用上游时按现有错误流程结束。下一笔独立请求可以再次选择这些供应商。本站入口节省了外部网络往返，每一跳仍会占用网关并发名额。

## 出口

- `direct`：Gateway 通过隔离的 `account-egress` 直连公网。仅允许 HTTPS 443，解析结果必须全部是公网地址，建立连接时使用已核验的 IP，TLS 仍以原域名核验，不跟随重定向。
- `shadowsocks` 或绑定账号节点：请求仍按现有出口走代理。Gateway 的出口服务先核验域名及解析结果，再将固定的目标 IP 交给代理；代理不可用时不回退到直连。
- `relay`：已有 B Squid 继续服务官方账号，API Key 供应商另走 `10.77.0.2:3130` 的认证 CONNECT 服务。这只支持部署文档中的 WireGuard 地址 `10.77.0.1`（A）和 `10.77.0.2`（B）。B 必须先加载 `deploy/relay/supplier.override.yml`，配合原 `deploy/relay/docker-compose.yml` 启动；使用同版本已构建的 `account-egress` 镜像（通过 `SUPPLIER_RELAY_IMAGE` 指定），仅允许来自 A 的 WireGuard 流量访问 TCP 3130。A、B 均以 `SUPPLIER_RELAY_KEY_FILE` 指向同一份独立的随机密钥（建议 `openssl rand -hex 32`，至少 32 字节，不含空白），文件权限 `0640`，组为各自的服务组；B 的组可用 `SUPPLIER_RELAY_SECRET_GID` 指定。A 的 `scripts/compose.sh` 会自动加载供应商中转配置。

回滚时设 `SUPPLIERS_ENABLED=false` 并重启 Gateway。已有凭据和历史不会被清除，官方账号的路由恢复为原流程。
