-- Fixed-price plans retain their catalog price and allowance. A custom plan's
-- sale and entitlement snapshots record the effective values for that purchase.
ALTER TABLE billing_plans
    ADD COLUMN amount_tiers JSONB,
    ALTER COLUMN price_usd DROP NOT NULL,
    ALTER COLUMN allowance_usd DROP NOT NULL,
    ADD CONSTRAINT billing_plans_pricing_valid CHECK (
        (amount_tiers IS NULL AND price_usd IS NOT NULL AND allowance_usd IS NOT NULL)
        OR (amount_tiers IS NOT NULL AND jsonb_typeof(amount_tiers) = 'array'
            AND jsonb_array_length(amount_tiers) > 0 AND seller_user_id IS NULL
            AND price_usd IS NULL AND allowance_usd IS NULL)
    );

ALTER TABLE marketplace_sales
    ADD COLUMN quantity INTEGER NOT NULL DEFAULT 1 CHECK (quantity BETWEEN 1 AND 99);

-- One forwarding candidate may cover several independently chargeable
-- subscription periods. Keep every period's position in the reservation.
ALTER TABLE billing_reservation_layers
    DROP CONSTRAINT billing_reservation_layers_position_check,
    ADD CONSTRAINT billing_reservation_layers_position_check CHECK (position > 0);
