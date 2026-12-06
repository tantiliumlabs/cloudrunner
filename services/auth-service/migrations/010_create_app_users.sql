-- +goose Up
-- Join table for apps and users
CREATE TABLE IF NOT EXISTS app_users (
    app_id UUID NOT NULL,
    user_id UUID NOT NULL,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,

    PRIMARY KEY (app_id, user_id),

    CONSTRAINT fk_app_users_app_id
        FOREIGN KEY (app_id)
        REFERENCES apps(id)
        ON DELETE CASCADE,

    CONSTRAINT fk_app_users_user_id
        FOREIGN KEY (user_id)
        REFERENCES users(id)
        ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_app_users_user_id ON app_users(user_id);
CREATE INDEX IF NOT EXISTS idx_app_users_app_id ON app_users(app_id);

-- +goose Down
DROP TABLE IF EXISTS app_users;
