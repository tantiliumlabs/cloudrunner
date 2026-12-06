-- +goose Up
-- Removes the CloudSpace Members feature, superseded by tenant-wide user
-- management (see internal/adapters/http/handlers/tenant_handler.go).
-- Brand new this session, no external consumers, no data worth preserving
-- beyond what migration 021 already folded into the Tenant model.
DROP TABLE IF EXISTS cloudspace_users;

-- +goose Down
CREATE TABLE IF NOT EXISTS cloudspace_users (
    cloudspace_id UUID NOT NULL,
    user_id UUID NOT NULL,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,

    PRIMARY KEY (cloudspace_id, user_id),

    CONSTRAINT fk_cloudspace_users_cloudspace_id
        FOREIGN KEY (cloudspace_id)
        REFERENCES cloudspaces(id)
        ON DELETE CASCADE,

    CONSTRAINT fk_cloudspace_users_user_id
        FOREIGN KEY (user_id)
        REFERENCES users(id)
        ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_cloudspace_users_user_id ON cloudspace_users(user_id);
CREATE INDEX IF NOT EXISTS idx_cloudspace_users_cloudspace_id ON cloudspace_users(cloudspace_id);
