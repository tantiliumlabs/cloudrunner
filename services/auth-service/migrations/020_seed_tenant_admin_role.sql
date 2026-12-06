-- +goose Up
-- Seed Tenant Admin role -- grants management of a tenant's CloudSpaces and
-- creation/removal of tenant-scoped users. Additive to "Customer" (a Tenant
-- Admin is also a Customer), not a replacement.
INSERT INTO roles (name, description)
VALUES ('Tenant Admin', 'Grants management of a tenant''s CloudSpaces and creation/removal of tenant-scoped users')
ON CONFLICT (name) DO UPDATE
SET description = EXCLUDED.description;

-- +goose Down
DELETE FROM roles WHERE name = 'Tenant Admin';
