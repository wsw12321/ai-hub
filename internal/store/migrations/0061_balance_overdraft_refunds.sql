-- Cash balances may go negative after an admitted cash-funded request or an
-- Owner adjustment. A negative balance has no spendable cash lots.
ALTER TABLE billing_accounts DROP CONSTRAINT billing_accounts_balance_nonnegative;
ALTER TABLE billing_ledger_entries DROP CONSTRAINT billing_ledger_balance_nonnegative;

-- Cash overdraft allocations have no credit lot. The account still records
-- the full cash charge, while lot rows remain bounded by max(balance, 0).
ALTER TABLE billing_charge_allocations DROP CONSTRAINT billing_allocations_source_consistent,
    ADD CONSTRAINT billing_allocations_source_consistent CHECK (
        (source_type='group' AND group_period_id IS NOT NULL AND subscription_period_id IS NULL AND cash_credit_lot_id IS NULL)
        OR (source_type='cash' AND subscription_period_id IS NULL AND group_period_id IS NULL)
        OR (source_type IN ('day','week','month','subscription') AND subscription_period_id IS NOT NULL AND cash_credit_lot_id IS NULL AND group_period_id IS NULL));

-- Preserve purchase terms with the entitlement so refunds remain calculable
-- after the original ledger entry and marketplace row are cleaned up.
ALTER TABLE billing_subscription_entitlements
    ADD COLUMN purchase_ledger_entry_id BIGINT REFERENCES billing_ledger_entries(id) ON DELETE SET NULL,
    ADD COLUMN purchased_usd NUMERIC(30,12) CHECK (purchased_usd IS NULL OR purchased_usd > 0),
    ADD COLUMN min_period_count INTEGER CHECK (min_period_count IS NULL OR min_period_count BETWEEN 1 AND 99),
    ADD COLUMN seller_user_id UUID REFERENCES users(id) ON DELETE RESTRICT,
    ADD COLUMN seller_net_usd NUMERIC(30,12) CHECK (seller_net_usd IS NULL OR seller_net_usd >= 0),
    ADD COLUMN refunded_periods INTEGER NOT NULL DEFAULT 0 CHECK (refunded_periods >= 0),
    ADD COLUMN refunded_usd NUMERIC(30,12) NOT NULL DEFAULT 0 CHECK (refunded_usd >= 0),
    ADD COLUMN seller_refunded_usd NUMERIC(30,12) NOT NULL DEFAULT 0 CHECK (seller_refunded_usd >= 0),
    ADD CONSTRAINT billing_entitlement_refund_periods_valid CHECK (refunded_periods <= period_count OR period_count = 0);
CREATE UNIQUE INDEX billing_entitlement_purchase_ledger_idx
    ON billing_subscription_entitlements(purchase_ledger_entry_id)
    WHERE purchase_ledger_entry_id IS NOT NULL;

-- Backfill only when the immutable ledger snapshot identifies one exact
-- entitlement segment. Missing or cleaned purchase evidence stays ineligible.
WITH candidates AS (
    SELECT e.id AS entitlement_id, l.id AS ledger_id,
        l.amount_usd AS purchased_usd,
        NULLIF(l.transaction_snapshot->'plan'->>'min_period_count','')::integer AS min_period_count,
        p.seller_user_id, m.net_usd AS seller_net_usd,
        count(*) OVER (PARTITION BY e.id) AS match_count
    FROM billing_subscription_entitlements e
    JOIN billing_ledger_entries l
      ON l.user_id=e.user_id
     AND l.entry_type IN ('plan_purchase','plan_renewal')
     AND l.created_at=e.created_at
     AND l.transaction_snapshot->'subscription'->>'id'=e.subscription_id::text
     AND (l.transaction_snapshot->'subscription'->>'period_count')::integer=e.first_period_number+e.period_count-1
     AND (l.transaction_snapshot->>'period_count')::integer=e.period_count
     AND (l.transaction_snapshot->'plan'->>'id')::uuid=(e.plan_snapshot->>'id')::uuid
    JOIN billing_plans p ON p.id=(e.plan_snapshot->>'id')::uuid
    LEFT JOIN marketplace_sales m ON m.buyer_ledger_entry_id=l.id
    WHERE e.plan_snapshot IS NOT NULL AND e.period_count > 0
      AND ((p.seller_user_id IS NULL AND m.id IS NULL) OR m.seller_user_id=p.seller_user_id)
), unique_matches AS (
    SELECT * FROM candidates WHERE match_count=1
)
UPDATE billing_subscription_entitlements e SET
    purchase_ledger_entry_id=u.ledger_id,
    purchased_usd=u.purchased_usd,
    min_period_count=COALESCE(u.min_period_count,1),
    seller_user_id=u.seller_user_id,
    seller_net_usd=u.seller_net_usd
FROM unique_matches u WHERE e.id=u.entitlement_id;

ALTER TABLE billing_operations DROP CONSTRAINT billing_operations_type_valid,
    ADD CONSTRAINT billing_operations_type_valid CHECK (operation_type IN (
        'recharge_rate','recharge','adjustment','subscription_set','subscription_disable',
        'model_multiplier','plan_create','plan_update','plan_delete','plan_purchase',
        'plan_renewal','model_price','subscription_preferences','cash_preferences',
        'cash_models','channel_write','official_discount','plan_refund'));

ALTER TABLE billing_ledger_entries DROP CONSTRAINT billing_ledger_entry_type_valid,
    ADD CONSTRAINT billing_ledger_entry_type_valid CHECK (entry_type IN (
        'recharge_rate','recharge','adjustment','subscription_set','subscription_disable',
        'subscription_renewal','usage_charge','model_multiplier','plan_create','plan_update',
        'plan_delete','plan_purchase','plan_renewal','model_price','subscription_preferences',
        'cash_preferences','cash_models','plan_sale_income','channel_write','official_discount',
        'plan_refund','plan_sale_refund'));
