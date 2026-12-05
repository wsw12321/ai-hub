-- Per-plan purchase limits. purchased_count counts the subscriptions bought
-- from a plan since counted_since: the plan's creation, this upgrade, or the
-- merchant's last reset. Renewals do not count. A purchase_limit of 0 means
-- no limit; a limit at or below purchased_count stops new purchases until the
-- merchant resets the count or raises the limit.
--
-- The counter lives apart from billing_plans: a purchase holds its plan row
-- FOR SHARE, and counting on that row would need a stronger lock.
CREATE TABLE billing_plan_purchase_limits (
    plan_id UUID PRIMARY KEY REFERENCES billing_plans(id) ON DELETE CASCADE,
    purchase_limit INTEGER NOT NULL DEFAULT 0 CHECK (purchase_limit BETWEEN 0 AND 1000000),
    purchased_count BIGINT NOT NULL DEFAULT 0 CHECK (purchased_count >= 0),
    counted_since TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
COMMENT ON TABLE billing_plan_purchase_limits IS
    'Purchase limit and purchased count of a plan. A missing row means no limit and nothing counted yet.';
COMMENT ON COLUMN billing_plan_purchase_limits.purchased_count IS
    'Subscriptions bought from the plan since counted_since; the merchant may reset it to 0.';
