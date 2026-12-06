-- +goose Up
-- Seed default Customer role (Register()/ensureCustomerRole requires this to exist by name)
INSERT INTO roles (name, description)
VALUES ('Customer', 'Default role assigned to self-registered and app-scoped customer users')
ON CONFLICT (name) DO UPDATE
SET description = EXCLUDED.description;

-- +goose Down
DELETE FROM roles WHERE name = 'Customer';
