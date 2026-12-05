-- The Owner may let sellers see who bought their plans. Off by default:
-- sellers then see only the per-seller buyer number, as before.
ALTER TABLE marketplace_settings
    ADD COLUMN sellers_see_buyer_names BOOLEAN NOT NULL DEFAULT false;
COMMENT ON COLUMN marketplace_settings.sellers_see_buyer_names IS
    'When true, sellers see the display name of the buyers of their own plans.';
