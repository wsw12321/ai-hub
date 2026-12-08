-- Existing sellers must opt in before their funds can back a buyer's requests.
ALTER TABLE billing_plans ADD COLUMN use_own_quota boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT seller_quota_requires_seller CHECK (NOT use_own_quota OR seller_user_id IS NOT NULL);

ALTER TABLE upstream_accounts DROP CONSTRAINT upstream_accounts_credential_kind_check,
    ADD CONSTRAINT upstream_accounts_credential_kind_check CHECK (credential_kind IN ('oauth', 'supplier', 'plan_quota')),
    ADD CONSTRAINT seller_quota_owner CHECK (credential_kind <> 'plan_quota' OR owner_user_id IS NOT NULL OR owner_deleted_at IS NOT NULL);
CREATE UNIQUE INDEX seller_quota_account ON upstream_accounts(owner_user_id, provider)
    WHERE credential_kind = 'plan_quota';

-- History gives the in-process hop a stable identity for quota and billing.
-- No corresponding api_keys row or bearer secret is issued.
CREATE UNIQUE INDEX seller_quota_identity ON api_key_history(user_id) WHERE key_prefix = 'plan-quota';

-- A full seller pool still has room for its Gateway-only fallback. CPA
-- receives only the actual account selected for an official dispatch.
ALTER TABLE billing_reservation_layers DROP CONSTRAINT billing_reservation_layers_check2,
    ADD CONSTRAINT billing_reservation_layers_accounts_valid CHECK (
        (all_accounts AND cardinality(account_ids) = 0) OR
        (NOT all_accounts AND cardinality(account_ids) BETWEEN 1 AND
            (CASE WHEN kind='subscription' THEN 257 ELSE 256 END)
         AND array_to_string(account_ids, ',') ~ '^[a-f0-9]{16}(,[a-f0-9]{16})*$'));
