# 混合池账号发现与并行分流验证

2026-12-03，Go 1.26.11。

## 问题与修改

原网关为每个混合池请求单独列出 OAuth 账号，1 秒超时与成功但无账号都被转换为空候选。
插件的每次列表请求又在 Inventory 锁内独立刷新目录，之后读取 CPA 当前状态；重叠请求
因此可能重复排队。若 OAuth 查询超时，加权选择只看见 API Key 供应商，导致低权重、高
24 小时费用的账号被选中。代码和合成测试可复现此路径，不代表已核对某次生产请求。

- Gateway 以 CPA 客户端实例和 provider 合并正在执行的发现查询，独立总预算 2 秒；每个
  调用者可以独立取消等待，结果 ID 列表独立复制，查询结束立即移除共享项。
- 插件按 provider 合并整次目录与 CPA 原生状态刷新。原生状态读取仍使用原来的
  `CallbackTimeout`（默认 2 秒），不退回历史状态。管理写入的确认独立重新查询。
- 权重、已结算费用口径、权限、并发资格、临时回退和成功后的会话绑定行为保持原样。
  不共享分配决定，不增加持久缓存、数据库表或 CPA 残余补丁。
- 一次实际发现输出一条结构化日志，回退日志以 `request_id`、`query_id` 关联；区分空
  候选、超时、HTTP 错误、无效响应，以及发现失败和 OAuth 派发失败。
  上游原始错误、任意供应商错误码、凭据及请求内容不写日志。

## 回归覆盖

所有延迟均为合成输入，`testing/synctest` 使用虚拟时间；SQL 驱动返回测试数据，执行
真实 `forwardMixed` 和 Store 加权选择函数，不依赖真实供应商或生产数据库。

| 场景 | 断言 |
| --- | --- |
| API 权重 1、费用 100；OAuth 权重 1,000,000、费用 1；旧绑定已过 6 小时 | 选择 OAuth |
| 同条件下 8 / 32 并行请求，两边限额均为 100 | 所有请求选择 OAuth，共用一次发现；全部派发保持在途，期间不结算、不更新绑定 |
| 账号列表 1.2 秒后成功 | 在旧 1 秒阈值后仍选择 OAuth |
| 插件目录每次耗时 200 毫秒，8 / 32 个重叠请求 | 一次目录刷新、一次 CPA 状态读取，总耗时 200 毫秒，无 N 倍排队；状态读取期间进入的请求也共享 |
| 查询发起者断开、其他调用者仍等待 | 已取消调用者返回，其他调用者取得 OAuth；已取消请求不派发 |
| 实际达到 2 秒预算、503、无效响应、空候选 | 可回退 API Key，安全日志可关联；下一次发现独立查询 |
| OAuth 派发返回并发错误 | 按原行为回退 API Key，区分派发失败阶段 |
| 回退成功，下一次 OAuth 查询已恢复 | 保留新绑定，不重新按权重抢回会话 |
| 完成查询后修改权重或 CPA 状态 | 下一次新会话/列表立即读取新值 |
| 启用账号时有旧状态查询在途 | 写入确认单独读取新状态，不加入旧查询 |
| 不同 provider、不同 CPA 实例、调用者修改返回列表 | 相互隔离，无共享可变结果 |

## 验证命令与范围

```sh
# 本地环境默认 umask=0077；已有权限测试需要创建精确的 0640 文件。
umask 0022
go test -count=1 ./...
go test -race -count=1 ./...
go vet ./...
go build -o /tmp/ai-hub-gateway-discovery ./cmd/gateway

(cd deploy/codex-compat/plugin && go test -count=1 ./... && go test -race -count=1 ./... && go vet ./... && go build ./...)
python3 -m unittest scripts.tests.test_cpa_plugin_deploy
git diff --check
```

首次全量竞态测试只有既有 `TestControlCredentialRejectsSymlinksPermissionsAndOversizedInput`
因环境 `umask=0077` 失败；改用 `0022` 后通过。没有修改该测试或生产文件权限规则。
未运行 PostgreSQL 集成测试、CPA 二进制 e2e、容器镜像扫描或真实供应商调用。

后续将发现预算调整为 2 秒后，重新运行发现、取消、回退及 8/32 并行选号回归测试
（`go test -race -count=1 ./internal/server -run 'TestOfficialDiscovery|TestOfficialDispatchDiagnostic|TestMixedDiscovery|TestParallelMixedDiscovery'`），全部通过。

更新 Gateway 与 CPA 插件后生效，无数据库迁移。管理接口持续故障时，发现等待的上限由
1 秒增加到 2 秒；达到预算后保留原回退策略。
