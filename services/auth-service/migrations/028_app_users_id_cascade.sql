-- +goose Up
-- app_users is the only table referencing apps(id). Let app ID changes
-- cascade to it, so an app can be moved to a fixed ID (as the seeds in
-- migrations/private do) without breaking its user assignments.
ALTER TABLE app_users DROP CONSTRAINT IF EXISTS fk_app_users_app_id;
ALTER TABLE app_users
    ADD CONSTRAINT fk_app_users_app_id
        FOREIGN KEY (app_id)
        REFERENCES apps(id)
        ON DELETE CASCADE
        ON UPDATE CASCADE;

-- +goose Down
ALTER TABLE app_users DROP CONSTRAINT IF EXISTS fk_app_users_app_id;
ALTER TABLE app_users
    ADD CONSTRAINT fk_app_users_app_id
        FOREIGN KEY (app_id)
        REFERENCES apps(id)
        ON DELETE CASCADE;
