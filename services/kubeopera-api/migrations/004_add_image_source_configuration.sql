-- +goose Up
-- apps.image/source/configuration were referenced by the domain model and
-- handlers from the start but never actually had backing columns --
-- AppRepository's INSERT/UPDATE/SELECT never touched them, silently
-- dropping every app's image, source, and configuration on write and
-- returning nothing on read. Confirmed live during Deploy Application
-- Wizard Phase 1 work: even after fixing the handler to populate these
-- fields, the repository was throwing them away.
ALTER TABLE apps
    ADD COLUMN IF NOT EXISTS image TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS source JSONB NOT NULL DEFAULT '{}'::jsonb,
    ADD COLUMN IF NOT EXISTS configuration JSONB NOT NULL DEFAULT '{}'::jsonb;

-- +goose Down
ALTER TABLE apps
    DROP COLUMN IF EXISTS image,
    DROP COLUMN IF EXISTS source,
    DROP COLUMN IF EXISTS configuration;
