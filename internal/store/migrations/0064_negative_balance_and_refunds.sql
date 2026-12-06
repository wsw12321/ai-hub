-- Allow personal cash debt and identify charges that are not funded by a lot.
ALTER TABLE billing_accounts DROP CONSTRAINT billing_accounts_balance_nonnegative;
ALTER TABLE billing_ledger_entries DROP CONSTRAINT billing_ledger_balance_nonnegative;
ALTER TABLE billing_charge_allocations DROP CONSTRAINT billing_allocations_source_consistent,
    ADD CONSTRAINT billing_allocations_source_consistent CHECK (
        (source_type='group' AND group_period_id IS NOT NULL AND subscription_period_id IS NULL AND cash_credit_lot_id IS NULL)
        OR (source_type='cash' AND subscription_period_id IS NULL AND group_period_id IS NULL)
        OR (source_type IN ('day','week','month','subscription') AND subscription_period_id IS NOT NULL
            AND cash_credit_lot_id IS NULL AND group_period_id IS NULL));
-- NULL denotes an admission made before this migration.
ALTER TABLE billing_reservations ADD COLUMN cash_overdraft_allowed BOOLEAN;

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

-- Purchase metadata is retained with the entitlement even when the historical
-- ledger has been cleaned. The original count and price survive truncation.
ALTER TABLE billing_subscription_entitlements
    ADD COLUMN purchase_operation_id UUID,
    ADD COLUMN purchase_sale_id BIGINT,
    ADD COLUMN purchase_seller_user_id UUID,
    ADD COLUMN purchase_period_count INTEGER,
    ADD COLUMN paid_unit_usd NUMERIC(30,12),
    ADD COLUMN seller_net_unit_usd NUMERIC(30,12),
    ADD COLUMN seller_net_extra_periods INTEGER,
    ADD CONSTRAINT billing_entitlements_purchase_valid CHECK (
        (purchase_operation_id IS NULL AND purchase_sale_id IS NULL AND purchase_seller_user_id IS NULL
         AND purchase_period_count IS NULL AND paid_unit_usd IS NULL
         AND seller_net_unit_usd IS NULL AND seller_net_extra_periods IS NULL)
        OR (purchase_operation_id IS NOT NULL AND purchase_period_count IS NOT NULL AND purchase_period_count BETWEEN 1 AND 99
            AND purchase_period_count >= period_count AND paid_unit_usd IS NOT NULL AND paid_unit_usd > 0
            AND ((purchase_sale_id IS NULL AND purchase_seller_user_id IS NULL
                  AND seller_net_unit_usd IS NULL AND seller_net_extra_periods IS NULL)
                 OR (purchase_sale_id IS NOT NULL AND purchase_seller_user_id IS NOT NULL
                     AND seller_net_unit_usd IS NOT NULL AND seller_net_unit_usd >= 0
                     AND seller_net_extra_periods IS NOT NULL AND seller_net_extra_periods BETWEEN 0 AND purchase_period_count))));
CREATE INDEX billing_entitlements_purchase_sale_idx ON billing_subscription_entitlements(purchase_sale_id)
    WHERE purchase_sale_id IS NOT NULL;

-- Match the exact entitlement IDs in immutable purchase and renewal responses.
-- Renewal snapshots include older entitlements too, so require the new segment
-- to have been created at the same time as the operation. The ledger amount
-- incorporates the actual discount and custom amount.
WITH copies AS (
    SELECT l.operation_id,l.user_id,l.created_at,l.amount_usd,
        COALESCE((l.transaction_snapshot->>'quantity')::integer,1) AS quantity,
        (l.transaction_snapshot->>'period_count')::integer AS count,
        c.subscription,c.ordinality-1 AS copy_index
    FROM billing_ledger_entries l
    CROSS JOIN LATERAL jsonb_array_elements(
        jsonb_build_array(l.transaction_snapshot->'subscription')
        || COALESCE(l.transaction_snapshot->'additional_subscriptions','[]'::jsonb)
    ) WITH ORDINALITY AS c(subscription,ordinality)
    WHERE l.entry_type IN ('plan_purchase','plan_renewal') AND l.operation_id IS NOT NULL
        AND l.transaction_snapshot->'subscription' IS NOT NULL
), candidates AS (
    SELECT e.id,c.operation_id,c.quantity,c.count,c.copy_index,
        div(c.amount_usd*1000000000000,NULLIF(c.quantity*c.count,0))*0.000000000001 AS paid_unit,
        m.id AS sale_id,m.seller_user_id,m.net_usd,
        div(m.net_usd*1000000000000,NULLIF(c.quantity*c.count,0))*0.000000000001 AS net_unit
    FROM copies c
    CROSS JOIN LATERAL jsonb_array_elements(COALESCE(c.subscription->'entitlements','[]'::jsonb)) WITH ORDINALITY AS snapshot(entitlement,ordinality)
    JOIN billing_subscription_entitlements e ON e.id=(snapshot.entitlement->>'id')::uuid
        AND e.user_id=c.user_id AND e.created_at=c.created_at
    JOIN billing_plans p ON p.id::text=e.plan_snapshot->>'id'
    LEFT JOIN marketplace_sales m ON m.operation_id=c.operation_id
    WHERE snapshot.ordinality=jsonb_array_length(c.subscription->'entitlements')
        AND c.quantity BETWEEN 1 AND 99 AND c.count BETWEEN 1 AND 99
        AND c.copy_index<c.quantity AND c.count=e.period_count
        AND c.amount_usd > 0 AND c.amount_usd = div(c.amount_usd*1000000000000,NULLIF(c.quantity*c.count,0))*0.000000000001*(c.quantity*c.count)
        AND ((p.seller_user_id IS NULL AND m.id IS NULL)
             OR (m.seller_user_id=p.seller_user_id AND m.buyer_user_id=c.user_id
                 AND m.quantity=c.quantity AND m.period_count=c.count AND m.gross_usd=c.amount_usd))
)
UPDATE billing_subscription_entitlements e SET purchase_operation_id=c.operation_id,
    purchase_sale_id=c.sale_id,purchase_seller_user_id=c.seller_user_id,
    purchase_period_count=c.count,paid_unit_usd=c.paid_unit,seller_net_unit_usd=c.net_unit,
    seller_net_extra_periods=CASE WHEN c.sale_id IS NOT NULL THEN
        greatest(0,least(c.count, ((c.net_usd-c.net_unit*c.quantity*c.count)*1000000000000)::integer
            -c.copy_index*c.count))::integer END
FROM candidates c WHERE e.id=c.id;

-- A single-copy marketplace sale may outlive its buyer ledger. Recover
-- the price if the remaining data identifies exactly one sale and segment.
WITH matches AS (
    SELECT e.id AS entitlement_id,m.*,
        count(*) OVER (PARTITION BY e.id) AS sales_per_entitlement,
        count(*) OVER (PARTITION BY m.id) AS entitlements_per_sale,
        div(m.gross_usd*1000000000000,m.period_count)*0.000000000001 AS paid_unit,
        div(m.net_usd*1000000000000,m.period_count)*0.000000000001 AS net_unit
    FROM marketplace_sales m
    JOIN billing_subscription_entitlements e ON e.subscription_id=m.subscription_id AND e.user_id=m.buyer_user_id
        AND e.created_at=m.created_at AND e.period_count=m.period_count
        AND e.plan_snapshot->>'id'=m.plan_id::text
        AND (e.first_period_number=1)=(m.kind='purchase')
    WHERE m.quantity=1
)
UPDATE billing_subscription_entitlements e SET purchase_operation_id=m.operation_id,
    purchase_sale_id=m.id,purchase_seller_user_id=m.seller_user_id,
    purchase_period_count=m.period_count,paid_unit_usd=m.paid_unit,
    seller_net_unit_usd=m.net_unit,
    seller_net_extra_periods=((m.net_usd-m.net_unit*m.period_count)*1000000000000)::integer
FROM matches m
WHERE e.purchase_operation_id IS NULL AND e.id=m.entitlement_id
    AND m.sales_per_entitlement=1 AND m.entitlements_per_sale=1
    AND m.gross_usd=m.paid_unit*m.period_count;

CREATE TABLE billing_subscription_refunds (
    operation_id UUID NOT NULL,
    entitlement_id UUID NOT NULL,
    subscription_id UUID NOT NULL,
    buyer_user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    purchase_operation_id UUID NOT NULL,
    purchase_sale_id BIGINT,
    seller_user_id UUID REFERENCES users(id) ON DELETE CASCADE,
    first_period_number INTEGER NOT NULL CHECK (first_period_number > 0),
    period_count INTEGER NOT NULL CHECK (period_count BETWEEN 1 AND 99),
    buyer_refund_usd NUMERIC(30,12) NOT NULL CHECK (buyer_refund_usd > 0),
    seller_clawback_usd NUMERIC(30,12) NOT NULL DEFAULT 0 CHECK (seller_clawback_usd >= 0),
    created_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY(operation_id,entitlement_id),
    CHECK ((purchase_sale_id IS NULL AND seller_user_id IS NULL AND seller_clawback_usd=0)
        OR (purchase_sale_id IS NOT NULL AND seller_user_id IS NOT NULL AND seller_user_id<>buyer_user_id))
);
CREATE INDEX billing_subscription_refunds_sale_idx ON billing_subscription_refunds(purchase_sale_id)
    WHERE purchase_sale_id IS NOT NULL;
CREATE INDEX billing_subscription_refunds_created_idx ON billing_subscription_refunds(created_at);
