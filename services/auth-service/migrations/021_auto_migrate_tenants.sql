-- +goose Up
-- Auto-migrate existing data into the new Tenant model:
--   1) One Tenant per distinct existing CloudSpace owner (excluding Super
--      Admins, who never get a Tenant); re-parent ALL of that owner's
--      CloudSpaces (including already soft-deleted ones, for historical/
--      audit continuity) and backfill the owner's own users.tenant_id.
--   2) Former CloudSpace *members* (cloudspace_users, not owners) fold
--      into the tenant of the CloudSpace they were a member of. If a
--      member belonged to spaces under more than one former owner, this
--      is genuinely ambiguous -- resolved deterministically by earliest
--      membership (cloudspace_users.created_at).
--   3) Any remaining non-Super-Admin user with zero CloudSpace involvement
--      at all gets a personal Tenant of their own, becoming its Tenant
--      Admin -- preserves "every Customer has exactly one Tenant" without
--      needing a first-login runtime code path.
-- Left alone deliberately: CloudSpaces with no owner_id at all (tenant_id
-- stays NULL) -- these are pre-existing orphans this migration can't
-- attribute to anyone; surfaced via a manual verification query, not
-- silently dropped or guessed at.

-- Step 1: one Tenant per distinct non-Super-Admin CloudSpace owner.
CREATE TEMP TABLE tenant_owner_map AS
SELECT gen_random_uuid() AS tenant_id, owner_id
FROM (
    SELECT DISTINCT cs.owner_id
    FROM cloudspaces cs
    JOIN users u ON u.id = cs.owner_id
    WHERE cs.owner_id IS NOT NULL
      AND u.deleted_at IS NULL
      AND NOT EXISTS (
          SELECT 1 FROM user_roles ur JOIN roles r ON r.id = ur.role_id
          WHERE ur.user_id = cs.owner_id AND r.name = 'Super Admin'
      )
) distinct_owners;

INSERT INTO tenants (id, tenant_name)
SELECT m.tenant_id,
       COALESCE(NULLIF(TRIM(u.first_name || ' ' || u.last_name), ''), u.username) || '''s Tenant'
FROM tenant_owner_map m
JOIN users u ON u.id = m.owner_id;

UPDATE cloudspaces cs
SET tenant_id = m.tenant_id
FROM tenant_owner_map m
WHERE cs.owner_id = m.owner_id;

UPDATE users u
SET tenant_id = m.tenant_id
FROM tenant_owner_map m
WHERE u.id = m.owner_id;

INSERT INTO user_roles (user_id, role_id)
SELECT m.owner_id, r.id
FROM tenant_owner_map m, roles r
WHERE r.name = 'Tenant Admin'
ON CONFLICT DO NOTHING;

-- Step 2: former CloudSpace members fold into the tenant of the space
-- they were a member of (earliest membership wins if ambiguous).
UPDATE users u
SET tenant_id = sub.tenant_id
FROM (
    SELECT DISTINCT ON (cu.user_id) cu.user_id, cs.tenant_id
    FROM cloudspace_users cu
    JOIN cloudspaces cs ON cs.id = cu.cloudspace_id
    WHERE cs.tenant_id IS NOT NULL
    ORDER BY cu.user_id, cu.created_at ASC
) sub
WHERE u.id = sub.user_id
  AND u.tenant_id IS NULL
  AND u.deleted_at IS NULL;

-- Step 3: remaining non-Super-Admin users with zero CloudSpace involvement
-- get a personal Tenant, becoming its Tenant Admin.
CREATE TEMP TABLE orphan_user_tenant_map AS
SELECT gen_random_uuid() AS tenant_id, u.id AS user_id
FROM users u
WHERE u.tenant_id IS NULL
  AND u.deleted_at IS NULL
  AND NOT EXISTS (
      SELECT 1 FROM user_roles ur JOIN roles r ON r.id = ur.role_id
      WHERE ur.user_id = u.id AND r.name = 'Super Admin'
  );

INSERT INTO tenants (id, tenant_name)
SELECT m.tenant_id,
       COALESCE(NULLIF(TRIM(u.first_name || ' ' || u.last_name), ''), u.username) || '''s Tenant'
FROM orphan_user_tenant_map m
JOIN users u ON u.id = m.user_id;

UPDATE users u
SET tenant_id = m.tenant_id
FROM orphan_user_tenant_map m
WHERE u.id = m.user_id;

INSERT INTO user_roles (user_id, role_id)
SELECT m.user_id, r.id
FROM orphan_user_tenant_map m, roles r
WHERE r.name = 'Tenant Admin'
ON CONFLICT DO NOTHING;

-- +goose Down
-- Not meaningfully reversible (would require remembering exactly which
-- rows this touched); rely on a DB snapshot/backup if this needs undoing.
SELECT 1;
