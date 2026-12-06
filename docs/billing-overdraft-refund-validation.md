# 余额透支与订阅退款验证

2026-12-06 更新余额扣费与套餐退款行为。

## 已验证行为

- 现金透支仅适用于受理时余额为正、余额扣费已开启且模型范围允许的请求；结算按资金来源顺序扣费，余额可变为负数。
- 余额小于等于零时，现金不能支持新请求；订阅和群组额度仍可单独支付。充值、调整、销售收入和退款先抵消欠款。
- 退款按每个周期计算 10% 全额退款窗口；超过窗口后退款比例向下取整到 0.1。当前额度已减少时保留当前周期，未开始周期可退全额。
- 退款周期数满足涉及订单中的最高最低购买期数后，立即退回站内余额。成员套餐退款按周期扣回卖家收入，买卖双方账务在一个事务内提交。
- 买家确认页面截图：[桌面端](screenshots/multi-subscriptions/subscription-refund-desktop.png)、[移动端](screenshots/multi-subscriptions/subscription-refund-mobile.png)。

## 验证命令

以下检查于 2026-12-06 通过：

```sh
go test -count=1 ./...
go vet ./...
node --test internal/server/testdata/billing_plans.cjs
PLAYWRIGHT_MODULE=/path/to/node_modules/playwright PLAYWRIGHT_CHROMIUM_EXECUTABLE=/path/to/chrome node internal/server/testdata/billing_plans_browser.cjs
TEST_DATABASE_URL='postgres://gateway:password@127.0.0.1:5432/gateway_test?sslmode=disable' \
  go test -count=1 -tags=integration -run '^(TestBillingPostgresIntegration|TestBillingModelScopesPostgresIntegration|TestGroupPriorityBillingPostgresIntegration|Test.*SubscriptionRefund)$' ./internal/store
```

PostgreSQL 集成覆盖退款时间边界、报价重放、最低购买期数、待结算请求、续费与周期缩短、商家负余额，以及负余额准入、模型权限和订阅超额结算。
