CREATE TABLE official_discount_settings (
    singleton BOOLEAN PRIMARY KEY DEFAULT true CHECK (singleton),
    enabled BOOLEAN NOT NULL DEFAULT false,
    ratio NUMERIC(30,12) NOT NULL DEFAULT 1
        CHECK (ratio > 0 AND ratio <= 1 AND ratio = round(ratio, 6)),
    revision BIGINT NOT NULL DEFAULT 1 CHECK (revision > 0),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
INSERT INTO official_discount_settings (singleton) VALUES (true);

ALTER TABLE billing_operations DROP CONSTRAINT billing_operations_type_valid,
    DROP CONSTRAINT billing_operations_target_consistent,
    ADD CONSTRAINT billing_operations_type_valid CHECK (operation_type IN (
        'recharge_rate','recharge','adjustment','subscription_set','subscription_disable',
        'model_multiplier','plan_create','plan_update','plan_delete','plan_purchase',
        'plan_renewal','model_price','subscription_preferences','cash_preferences',
        'cash_models','channel_write','official_discount')),
    ADD CONSTRAINT billing_operations_target_consistent CHECK (
        (operation_type IN ('recharge_rate','model_multiplier','plan_create','plan_update',
          'plan_delete','model_price','cash_models','channel_write','official_discount')) = (target_user_id IS NULL));

ALTER TABLE billing_ledger_entries DROP CONSTRAINT billing_ledger_entry_type_valid,
    ADD CONSTRAINT billing_ledger_entry_type_valid CHECK (entry_type IN (
        'recharge_rate','recharge','adjustment','subscription_set','subscription_disable',
        'subscription_renewal','usage_charge','model_multiplier','plan_create','plan_update',
        'plan_delete','plan_purchase','plan_renewal','model_price','subscription_preferences',
        'cash_preferences','cash_models','plan_sale_income','channel_write','official_discount'));
