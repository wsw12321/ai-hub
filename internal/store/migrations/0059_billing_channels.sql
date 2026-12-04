CREATE TABLE billing_channels (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name TEXT NOT NULL UNIQUE CHECK (char_length(name) BETWEEN 1 AND 100),
    is_default BOOLEAN NOT NULL DEFAULT false,
    gpt_enabled BOOLEAN NOT NULL,
    gpt_multiplier NUMERIC(30,12) NOT NULL CHECK (gpt_multiplier > 0),
    gemini_enabled BOOLEAN NOT NULL,
    gemini_multiplier NUMERIC(30,12) NOT NULL CHECK (gemini_multiplier > 0),
    claude_enabled BOOLEAN NOT NULL,
    claude_multiplier NUMERIC(30,12) NOT NULL CHECK (claude_multiplier > 0),
    revision BIGINT NOT NULL DEFAULT 1 CHECK (revision > 0),
    CHECK (NOT is_default OR (name = '默认渠道' AND gpt_enabled AND gemini_enabled AND claude_enabled))
);
CREATE UNIQUE INDEX billing_channels_one_default ON billing_channels (is_default) WHERE is_default;

INSERT INTO billing_channels (name, is_default, gpt_enabled, gpt_multiplier,
    gemini_enabled, gemini_multiplier, claude_enabled, claude_multiplier)
VALUES ('默认渠道', true, true, 1, true, 1, true, 1);

ALTER TABLE billing_plans ADD COLUMN channel_id UUID REFERENCES billing_channels(id) ON DELETE RESTRICT;
UPDATE billing_plans SET channel_id = (SELECT id FROM billing_channels WHERE is_default)
WHERE seller_user_id IS NULL;
ALTER TABLE billing_plans ADD CONSTRAINT billing_plans_channel_matches_owner
    CHECK ((seller_user_id IS NULL) = (channel_id IS NOT NULL));
CREATE INDEX billing_plans_channel_idx ON billing_plans (channel_id) WHERE channel_id IS NOT NULL;

ALTER TABLE billing_reservations ADD COLUMN channel_snapshot JSONB NOT NULL DEFAULT '{}'::jsonb
    CHECK (jsonb_typeof(channel_snapshot) = 'object');

ALTER TABLE billing_operations DROP CONSTRAINT billing_operations_type_valid,
    DROP CONSTRAINT billing_operations_target_consistent,
    ADD CONSTRAINT billing_operations_type_valid CHECK (operation_type IN (
        'recharge_rate','recharge','adjustment','subscription_set','subscription_disable',
        'model_multiplier','plan_create','plan_update','plan_delete','plan_purchase',
        'plan_renewal','model_price','subscription_preferences','cash_preferences',
        'cash_models','channel_write')),
    ADD CONSTRAINT billing_operations_target_consistent CHECK (
        (operation_type IN ('recharge_rate','model_multiplier','plan_create','plan_update',
          'plan_delete','model_price','cash_models','channel_write')) = (target_user_id IS NULL));

ALTER TABLE billing_ledger_entries DROP CONSTRAINT billing_ledger_entry_type_valid,
    ADD CONSTRAINT billing_ledger_entry_type_valid CHECK (entry_type IN (
        'recharge_rate','recharge','adjustment','subscription_set','subscription_disable',
        'subscription_renewal','usage_charge','model_multiplier','plan_create','plan_update',
        'plan_delete','plan_purchase','plan_renewal','model_price','subscription_preferences',
        'cash_preferences','cash_models','plan_sale_income','channel_write'));
