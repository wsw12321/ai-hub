# 官方折扣

Owner 可在「套餐」页面的「官方折扣」面板开启或关闭折扣，并设置折扣比。折扣比大于 0、不超过 1，最多 6 位小数，例如 `0.85` 即 8.5 折。开启且折扣比小于 1 时折扣生效，只作用于官方套餐的购买和续费。成员套餐始终按原价，卖家收入按原价计算。保存需要近期身份验证，并携带当前 `revision` 和 `operation_id`：设置已在其他页面修改时返回 `409 official_discount_conflict`，同一操作 ID 重试返回原结果。每次修改写入一条全站 `official_discount` 账务流水和审计事件 `billing.official_discount_updated`。

迁移 `0060` 随 Gateway 启动运行，创建唯一的设置行：关闭、折扣比 `1`。套餐价格和版本不随折扣变化，折扣只在交易时计算。折后单价 = 套餐单价 × 折扣比，四舍五入至 12 位小数；总价 = 折后单价 × 期数。例如单价 `$9.99` 的官方套餐在折扣比 `0.85` 下每期 `$8.4915`，购买 3 期扣款 `$25.4745`，原价 `$29.97`，节省 `$4.4955`。折后单价舍入为 0 时拒绝交易，例如 `$0.000000000001 × 0.4`。

购买和续费请求可携带用户确认时看到的有效折扣比 `discount_ratio`，省略时按 `1` 处理。服务端在扣款事务内与当前有效折扣比比较，不一致时返回 `409 official_discount_changed`，控制台关闭确认框、刷新套餐并提示重新确认价格。确认框打开后收到的新折扣不会替换已显示的报价。折扣关闭期间修改折扣比，不影响正在购买的用户。成交响应、流水快照和审计记录带 `discount`（折扣比、版本、折后单价、原价总额），同一 `operation_id` 重放返回原快照。折扣变更不改写已完成的交易和历史流水。

控制台顶部横幅向所有登录用户展示生效中的官方折扣，以及默认渠道中倍率低于 `1.0×` 的已开放模型家族。横幅可以关闭，关闭后键盘焦点回到页面内容；内容变化后横幅重新出现。关闭状态只保存在当前页面，刷新后重新显示。官方套餐卡片和购买确认框划掉原价，显示折后价，并为读屏软件标注「原价」「折后价」；卡片还显示每期节省金额。流水中打折的购买和续费显示原价、折扣和节省金额。

## 验证方式

- `go test -count=1 ./...` 覆盖折扣比解析与舍入向量（与控制台共用）、折扣接口权限与严格解码、错误码映射、`/admin/state` 与套餐目录在读取失败时省略折扣，以及控制台回归。
- 在一次性 PostgreSQL 实例设置 `TEST_DATABASE_URL` 后运行 `go test -count=1 -tags=integration ./internal/store ./internal/server`，覆盖迁移与约束、设置写入与重放、过期版本冲突、官方套餐购买和续费的折后扣款及流水快照与审计、确认折扣不符时拒绝、折后价为 0 时拒绝、成员套餐与卖家收入不变，以及 Owner 通过 HTTP 设置折扣后成员购买的端到端流程。
- `node --test internal/server/testdata/billing_plans.cjs internal/server/testdata/model_multipliers_ui_test.cjs` 验证折扣卡片、购买与续费报价、`discount_ratio` 提交、报价冻结、横幅（含关闭后的焦点）、Owner 表单和账务流水，以及折扣数据经 `/admin/state` 的 `promotions` 和套餐目录刷新进入横幅与卡片（含 409 后刷新载入新折扣）。使用仓库 Playwright 浏览器脚本 `internal/server/testdata/official_discount_browser.cjs` 验证横幅、购买确认、折扣变更时的 409 刷新、Owner 保存（含身份验证和原操作重试）以及窄屏布局。

[桌面截图](screenshots/official-discount-desktop.png) · [移动端截图](screenshots/official-discount-mobile.png) · [购买确认截图](screenshots/official-discount-purchase.png)
