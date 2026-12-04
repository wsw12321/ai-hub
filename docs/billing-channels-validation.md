# 官方套餐渠道管理

Owner 可在「渠道管理」添加和修改自定义渠道，并分别设置 GPT、Gemini、Claude 的开放状态和倍率。默认渠道始终开放三家模型，初始倍率均为 `1.0×`，倍率可以修改。仍被任一套餐引用的渠道保留原绑定，Owner 可以先为可编辑的套餐改绑。渠道管理与商城开关独立。

迁移 `0059` 随 Gateway 启动运行，将已有官方套餐统一绑定到默认渠道，包括已下架和已软删除的套餐。成员套餐的渠道倍率为 `1.0×`。渠道配置变更或官方套餐改绑从下一次请求起生效，已购订阅也适用。准入时记录每个可用官方订阅的渠道倍率，已受理请求和历史流水继续使用原快照。

渠道按实际计价模型的家族判断。关闭某一家模型后，对应官方订阅不会为该模型提供额度，其他符合条件的来源仍可使用。混合扣费按来源分别计算。例如，按模型倍率计出的费用为 `$5`，先使用剩余 `$4`、渠道倍率 `2×` 的官方套餐，套餐承担 `$2` 对应的用量并扣除 `$4`，余额按 `1×` 扣除剩余 `$3`。流水显示已扣款的官方渠道、倍率和金额。

## 验证方式

- `go test -count=1 ./...` 覆盖渠道接口权限、官方套餐写入参数、金额计算及控制台回归。
- 在一次性 PostgreSQL 实例设置 `TEST_DATABASE_URL` 后运行 `go test -count=1 -tags=integration ./internal/store ./internal/server`，覆盖迁移、渠道写入与重放、官方与成员套餐绑定、混合扣费及准入快照。
- `node --test internal/server/testdata/billing_plans.cjs internal/server/testdata/model_multipliers_ui_test.cjs` 验证套餐选择器、购买确认和账务流水。使用仓库 Playwright 浏览器脚本 `internal/server/testdata/billing_channels_browser.cjs` 验证渠道管理、身份验证重试和窄屏布局。

[桌面截图](screenshots/billing-channels-desktop.png) · [移动端截图](screenshots/billing-channels-mobile.png)
