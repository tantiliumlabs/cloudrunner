-- +goose Up
-- Seed the identity-free Super Admin role only. The actual super-admin
-- ACCOUNT used to be seeded here too, hardcoded to one specific
-- tantiliumlabs engineer's real email and a fixed bcrypt hash -- every
-- fresh install of this migration, anywhere, got that exact same account
-- (Phase 16, Tier 4: this is what a self-hosting customer's own umbrella
-- Helm chart install would otherwise seed into THEIR database). The
-- account itself is now created/updated via the internal
-- POST /internal/bootstrap/super-admin endpoint (see
-- internal/application/auth/services.go's BootstrapSuperAdmin), called
-- once by the chart's post-install hook Job with the operator's own
-- email/username/password -- a real API-driven account creation, not a
-- one-time-only schema-apply step, so it can also be used later to reset
-- a lost super-admin password.
INSERT INTO roles (name, description)
VALUES ('Super Admin', 'Default super administrator role')
ON CONFLICT (name) DO UPDATE
SET description = EXCLUDED.description;

-- +goose Down
DELETE FROM roles WHERE name = 'Super Admin';
