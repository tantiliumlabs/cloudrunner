-- +goose Up
-- +goose StatementBegin
ALTER TABLE provision_jobs ADD COLUMN IF NOT EXISTS control_plane_count INTEGER NOT NULL DEFAULT 1;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE provision_jobs DROP COLUMN IF EXISTS control_plane_count;
-- +goose StatementEnd
