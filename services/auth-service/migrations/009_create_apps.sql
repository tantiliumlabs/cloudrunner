-- +goose Up
-- Create apps table
CREATE TABLE IF NOT EXISTS apps (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    space_id UUID NOT NULL,
    app_name VARCHAR(255) NOT NULL,
    app_desc TEXT,
    api_key VARCHAR(255) NOT NULL UNIQUE,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    deleted_at TIMESTAMP,

    CONSTRAINT fk_apps_space_id
        FOREIGN KEY (space_id)
        REFERENCES cloudspaces(id)
        ON DELETE RESTRICT
);

-- Unique app name per cloudspace
CREATE UNIQUE INDEX IF NOT EXISTS idx_apps_space_name_unique ON apps(space_id, app_name);

CREATE INDEX IF NOT EXISTS idx_apps_space_id ON apps(space_id);
CREATE INDEX IF NOT EXISTS idx_apps_deleted_at ON apps(deleted_at);

-- +goose Down
DROP TABLE IF EXISTS apps;
