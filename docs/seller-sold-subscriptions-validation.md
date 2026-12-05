# 卖家已售订阅与买家名称权限：验证记录

日期：2026-12-05。分支 `feature/seller-sold-subscriptions`，基于上游 `340144a`。

## 行为

- 新迁移 `0062_seller_buyer_names.sql`：`marketplace_settings.sellers_see_buyer_names`，默认 `false`。
- `PUT /admin/market/settings` 必须带 `sellers_see_buyer_names`（布尔），缺失或类型错误返回 400；审计元数据记录新旧值。
- `GET /admin/me/sales`：开关关闭时 `buyer_name` 为空，开启时为买家显示名称；`buyer_user_id` 始终不返回；响应带 `buyer_names_visible`。
- 新接口 `GET /admin/me/sold-subscriptions`（成员，商城关闭时 404，Owner 403，带查询参数 400）：列出由卖家套餐售出的订阅，含当前周期剩余额度、累计消耗、按模型和按账号的用量，以及 `status`（`active`、`period_exhausted`、`exhausted`、`expired`、`disabled`）和 `archived`。最多 500 个，超出时 `truncated: true`。
- `/admin/state` 的 `marketplace.sellers_see_buyer_names` 让买家在成员套餐卡片上看到相应提示。
- 前端：“我的套餐”新增“已售订阅”面板（卡片与买家的订阅卡片一致）和“归档”折叠区；商城设置新增开关。

## 安全影响

- 买家的用户 ID 不发给卖家；名称只在 Owner 开启时发送。开关默认关闭，升级后行为不变。
- 即使开关关闭，卖家也能按买家编号看到每个订阅的模型、账号和消耗，买家购买前会看到这条说明。
- 不记录或返回请求内容。

## 已运行的检查

```sh
gofmt -l .                     # 无输出
go vet ./... && go vet -tags=integration ./internal/...
go test -count=1 ./...         # 仅 TestClientConfigurator 失败：上游 main（340144a）上同样失败，与本改动无关
for f in internal/server/testdata/*_test.cjs; do node --test "$f"; done   # 仅 configure_client_test.cjs 失败，同上
TEST_DATABASE_URL=postgres://gateway@127.0.0.1:55432/gateway_test?sslmode=disable \
  go test -count=1 -tags=integration ./internal/store ./internal/server   # 通过（同样只有 TestClientConfigurator 失败）
```

新增或更新的测试：

- `internal/store/funding_rule5_integration_test.go`：真实结算一次请求后，已售订阅的消耗、按模型/账号用量、`exhausted` 归档；开关开启后订阅与销售记录带买家名称且不含用户 ID；买家作为卖家看不到别人的订阅。
- `internal/server/marketplace_integration_test.go`：开关为必填布尔值，可开可关。
- `internal/server/marketplace_plans_integration_test.go`：新接口的 404/403/400、匿名与具名两种响应、`/admin/state` 标志。
- `internal/server/testdata/marketplace_ui_test.cjs`：卡片、归档、名称显示、空状态、设置表单载荷、买家提示。

## 截图

`internal/server/testdata/marketplace_browser.cjs`（Playwright，Chromium headless shell）在桌面 1440×1080 与手机 390×844 下全部通过，包括“页面宽度不超过视口”的断言。首次运行时手机端展开的用量表把卡片撑出屏幕，已为 `.sold-subscription` 加上 `grid-template-columns: minmax(0, 1fr)`，表格改为在卡片内横向滚动。

更新或新增：

- `docs/screenshots/marketplace-sold-subscriptions-{desktop,mobile}.png`：已售订阅（Owner 已允许显示名称）、展开的按模型用量、归档。
- `docs/screenshots/marketplace-my-plans-{desktop,mobile}.png`：我的套餐整页，含新面板。
- `docs/screenshots/marketplace-owner-{desktop,mobile}.png`：商城设置中的新开关。

```sh
PLAYWRIGHT_MODULE=/path/to/node_modules/playwright SCREENSHOT_DIR=docs/screenshots \
  node internal/server/testdata/marketplace_browser.cjs
```
