# 套餐限购

每个套餐（官方套餐和成员套餐）可以设置限购数量，`0` 表示不限购，上限 1,000,000。每购买一份订阅计 1 份（一次买 3 份计 3 份），续费不计入。“已购”达到限购后停止新购，已购订阅照常续费。商家随时可以“重置已购”，把已购数量重设为 0，限购数量不变：官方套餐由 Owner 重置，成员套餐只能由卖家本人重置。

## 行为

- 迁移 `0062_plan_purchase_limits.sql` 新增 `billing_plan_purchase_limits`（`purchase_limit`、`purchased_count`、`counted_since`）。升级时不写数据：没有记录的套餐视为不限购、已购 0，升级前的购买不计入。
- 创建和修改套餐（`POST/PUT /admin/billing/plans`、`POST/PUT /admin/me/plans`）接受可选的 `purchase_limit`；省略表示保持原值（新套餐为不限购），所以旧页面或“上架/下架”不会清掉限购。限购不进入套餐版本：只改限购不会让用户已确认的报价失效，审核通过的成员套餐也不会重新审核。操作幂等指纹包含限购值。
- 购买在原事务内、扣款之前计数：套餐行保持 `FOR SHARE`，计数行用 `INSERT … ON CONFLICT DO UPDATE … WHERE` 一次完成“检查并累加”，剩余不足时不更新任何行并返回 `409 plan_sold_out`，整笔回滚，不扣款、不建订阅。计数放在独立的行上，避免同一套餐的并发购买在套餐行上从共享锁升级为排他锁而死锁。锁顺序与套餐编辑、重置一致（账户 → 套餐 → 计数行）。同一 `operation_id` 重放返回原结果，不重复计数。
- `POST /admin/billing/plans/{id}/purchases/reset`（Owner、近期验证）和 `POST /admin/me/plans/{id}/purchases/reset`（卖家、商城开启）只接受 `{}`。他人的套餐、已删除的套餐、在错误路由上的套餐一律 404；重置写入审计 `billing.plan_purchases_reset`，记录重置前的数量和限购。
- 可见性：Owner 和卖家看到“已购 X / 限购 N 份”及起算时间；买家（套餐目录中的成员、商城列表、购买结果）只看到 `purchase_limit` 和 `purchases_remaining`，服务端去掉 `purchased_count` 和 `purchases_counted_since`。
- 控制台：编辑器新增“限购数量（份）”，校验 0–1000000 的整数；套餐卡片显示限购与剩余，售罄时显示“已售罄”且不提供购买按钮（续费不受影响）；购买窗口把份数上限设为剩余份数，超过时在报价区提示并拒绝提交；商家的卡片提供“重置已购”，确认后调用重置接口并刷新。

## 验证方式

- `go test -count=1 ./...`：`purchase_limit` 的可选与边界（-1、1000001、字符串、`null`、小数被拒绝），编辑省略时保持原值；两条重置路由的权限矩阵（Owner/成员、商城开关、空正文、多余字段、非 UUID）；成员目录与购买结果不含已购数量；`plan_sold_out` 映射为 409；迁移数量与新表名。
- 在一次性 PostgreSQL 上运行 `TEST_DATABASE_URL=… go test -count=1 -tags=integration ./internal/store ./internal/server`：多份购买按份计数、重放不重复计数、超额整笔拒绝且余额和订阅不变、售罄后续费成功且不计数、只改限购不改版本、调高后可继续购买、越界限购被拒绝、重置的归属与审计、调为 0 解除限购；12 个用户并发抢购限购 5 份的套餐时恰好成交 5 笔，其余 7 笔得到 `ErrPlanSoldOut`，没有死锁；成员套餐只改限购不重新审核、上下架保留限购、商城视图隐藏已购数量、其他卖家和 Owner 不能重置、商城关闭时卖家不能重置。
- `node --test internal/server/testdata/billing_plans.cjs internal/server/testdata/marketplace_ui_test.cjs`：买家卡片的剩余份数与售罄、份数超过剩余时拒绝提交、售罄套餐仍可续费、无效的剩余值按售罄处理、Owner 的已购显示与重置请求、编辑器的限购校验，以及卖家页的已购显示与重置。
- `PLAYWRIGHT_MODULE=… node internal/server/testdata/plan_purchase_limits_browser.cjs` 在真实页面上验证 Owner 的已购显示、重置（请求体 `{}`）与编辑限购，以及成员在桌面和手机上看到剩余份数、售罄套餐没有购买按钮、购买窗口份数上限和超额提示。

[Owner 套餐页](screenshots/plan-purchase-limits/owner-plans-desktop.png) · [编辑限购](screenshots/plan-purchase-limits/owner-editor-desktop.png) · [成员套餐页（桌面）](screenshots/plan-purchase-limits/member-plans-desktop.png) · [成员套餐页（手机）](screenshots/plan-purchase-limits/member-plans-mobile.png) · [购买超出剩余（桌面）](screenshots/plan-purchase-limits/member-purchase-desktop.png) · [购买超出剩余（手机）](screenshots/plan-purchase-limits/member-purchase-mobile.png)
