-- +goose Up
-- cloudspaces.space_name's plain UNIQUE constraint doesn't know about
-- soft-delete: a deleted CloudSpace still occupies its name forever, so
-- anything that deterministically regenerates the same name (e.g.
-- onboarding's Provision, which always tries "space-<first 8 of userID>")
-- gets permanently stuck on a 409 the moment a user deletes their default
-- CloudSpace and tries to auto-provision a new one. Confirmed live: a real
-- customer hit exactly this after testing CloudSpace delete.
ALTER TABLE cloudspaces DROP CONSTRAINT IF EXISTS cloudspaces_space_name_key;

CREATE UNIQUE INDEX IF NOT EXISTS idx_cloudspaces_space_name_active
    ON cloudspaces(space_name) WHERE deleted_at IS NULL;

-- +goose Down
DROP INDEX IF EXISTS idx_cloudspaces_space_name_active;
ALTER TABLE cloudspaces ADD CONSTRAINT cloudspaces_space_name_key UNIQUE (space_name);
