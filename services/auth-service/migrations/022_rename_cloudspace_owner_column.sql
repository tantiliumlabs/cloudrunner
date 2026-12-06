-- +goose Up
-- owner_id is renamed (not dropped) to created_by_user_id -- demoted from an
-- authorization key to audit metadata ("who clicked New Space"). TenantID
-- (added in 019, backfilled in 021) is now the real parenting/authorization
-- key -- CloudSpaceHandler's Get/Update/Delete/SetDefault switch to it in
-- this same deploy.
ALTER TABLE cloudspaces RENAME COLUMN owner_id TO created_by_user_id;

DROP INDEX IF EXISTS idx_cloudspaces_owner_id;
DROP INDEX IF EXISTS idx_cloudspaces_default;

CREATE INDEX IF NOT EXISTS idx_cloudspaces_created_by_user_id ON cloudspaces(created_by_user_id);
-- deleted_at IS NULL matters here: a soft-deleted CloudSpace can still hold
-- is_default = true (bun's soft-delete filtering only applies at the ORM
-- query level, not to this raw index), and 2 of the 7 live rows are
-- exactly that case (confirmed live) -- without this clause, re-deriving a
-- new default in that tenant would collide with the deleted row's stale flag.
CREATE UNIQUE INDEX IF NOT EXISTS idx_cloudspaces_tenant_default ON cloudspaces(tenant_id, is_default) WHERE is_default = true AND deleted_at IS NULL;

-- +goose Down
ALTER TABLE cloudspaces RENAME COLUMN created_by_user_id TO owner_id;

DROP INDEX IF EXISTS idx_cloudspaces_created_by_user_id;
DROP INDEX IF EXISTS idx_cloudspaces_tenant_default;

CREATE INDEX IF NOT EXISTS idx_cloudspaces_owner_id ON cloudspaces(owner_id);
CREATE INDEX IF NOT EXISTS idx_cloudspaces_default ON cloudspaces(owner_id, is_default) WHERE is_default = true;
