# 请求体暂存名额验证

## 行为

- `/v1/responses`、`/v1/responses/compact` 和 `/v1/messages` 的请求体先写入 Gateway 私有的
  `/tmp` tmpfs，每个请求体占一个暂存名额。名额已满时直接返回
  `503 request_spool_busy`（`Retry-After: 1`），不排队。名额与请求体大小无关，原提示
  “网关正在处理过多大型请求”不准确，已改为与 Gemini 原生接口一致的“网关正在处理过多请求，请稍后重试”。
- 名额数由 `GATEWAY_REQUEST_SPOOL_LIMIT` 配置，默认 4，范围 1–64，超出范围时 Gateway
  拒绝启动。Compose 中 Gateway 的 `/tmp` tmpfs 大小由 `GATEWAY_TMPFS_SIZE_MB` 配置，默认
  320。`validate-compose.sh` 要求它不小于 `(GATEWAY_REQUEST_SPOOL_LIMIT + 1) × 64`，
  并继续固定 tmpfs 的其余挂载选项。默认值渲染出的 Compose 配置与修改前相同。
- 混合路由（`SUPPLIERS_ENABLED=true`，且有直连供应商配置了该模型）以前用
  `io.NopCloser` 包装每次尝试的重放请求体。传输层关闭请求体不会关闭暂存文件，名额要到
  处理函数返回才归还，流式响应期间一直占用。现在每次尝试拿到独立计数的读取器
  （`internal/server/mixed_replay.go`）。同时满足以下两个条件时，关闭暂存文件并归还名额：
  - 没有尝试还在读取请求体：读取器读到结尾、出错或被关闭，尝试返回时也会关闭它。
  - 路由已确定：已开始向客户端返回响应（最终状态码、正文写入或 flush），或路由已结束。
- 开始向客户端返回响应后，混合路由不再换号重试。原先只看首字节和已写字节数，现在
  已写响应头但尚未写正文的情况也算开始返回。
- 普通路径不变：传输层发完请求体后关闭它，名额随之归还，流式响应期间不占名额。
  Gemini 原生接口不变：请求体最多 1 MiB，留在内存中，名额保持到请求结束。

## 测试覆盖

- `TestRequestSpoolLimitConfiguration`：默认值、合法值、0、负数、65 和非数字。
- `TestRequestBodySpoolConcurrencyFollowsConfiguration`：配置为 2 时第 3 个并发请求体返回忙。
- `TestMixedReplay*`：
  - 请求体发出后、响应开始前保留名额，供重试使用。
  - 1xx 信息头不算开始响应。
  - 正文写入或通过 `http.ResponseController` flush 后，归还名额并删除暂存文件。
  - 仍在发送请求体的尝试会推迟归还。
  - 未发送就被放弃的尝试不会阻止归还。
  - 重复关闭不会多还名额。
  - 经真实 HTTP 传输时，上游仍在流式响应就已归还名额。
- `TestLocalSupplierGatewayIntegration`：官方上游改为 SSE，发出第一个事件后断言所有名额
  已归还，再发送 `response.completed`。覆盖单跳和两跳的进程内供应商链。用修改前的
  `supplier_routing.go` 运行时失败，报告 `2 request spool permits held while the response streamed`。
- Compose 渲染：
  - 默认值通过。
  - 上限 8 但 tmpfs 仍为默认值时被拒绝。
  - 8/576 通过，8/575 被拒绝。
  - 64/4160 通过。
  - 上限为 65、0 或 `four` 时被拒绝。
  - tmpfs 大小为 `320m,exec` 时被拒绝。

## 已运行检查

2026-12-04 使用 Go 1.26.11、Node.js 22.23.5、PostgreSQL 16.15（CI 使用 17.6）和
Docker Compose 5.7.1 验证。

```sh
gofmt -l .
go vet ./...
go vet -tags=integration ./internal/server ./internal/store
go test -count=1 ./...
go test -race -count=1 ./internal/server ./internal/config ./internal/proxy
TEST_DATABASE_URL='postgres://gateway@127.0.0.1:54329/gateway_test?sslmode=disable' \
  go test -count=1 -tags=integration ./internal/store ./internal/server
scripts/ci-go-tool.sh github.com/securego/gosec/v2/cmd/gosec@v2.22.8 -- ./internal/server/... ./internal/config/...
python3 -m unittest discover -s scripts/tests -p 'test_*.py'
./scripts/validate-compose.sh
sh -n scripts/validate-compose.sh
git diff --check
```

以上检查均通过，以下三处例外均来自验证环境：

- `TestClientConfigurator` 在设置了 `ANTHROPIC_BASE_URL` 和 `CLAUDE_CODE_PROVIDER_MANAGED_BY_HOST`
  的 shell 中失败：客户端配置器会把它们识别为冲突的 Claude 设置。去掉这些变量后通过。
- `test_lock_images` 的 28 个失败在未修改的代码上同样出现，与本改动无关。
- 验证环境没有 Docker 守护进程，`validate-compose.sh` 停在需要守护进程的步骤。新增的
  两项检查在该步骤之前运行：默认配置和 8/576 均通过，8 配默认 tmpfs 时按预期报错。
