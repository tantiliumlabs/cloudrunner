-- +goose Up
-- Join table for cloudspaces and users -- lets an owner share a CloudSpace
-- (and its vClusters) with teammates. Flat membership only for v1: owner_id
-- on cloudspaces stays the sole privileged identity (rename/quota changes),
-- membership just grants read/operate access. Direct copy-adapt of
-- app_users (010_create_app_users.sql).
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

-- +goose Down
DROP TABLE IF EXISTS cloudspace_users;
