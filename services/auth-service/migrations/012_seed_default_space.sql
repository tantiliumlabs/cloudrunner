-- +goose Up
-- Seed the shared default cloudspace that the built-in apps belong to.
INSERT INTO cloudspaces (space_name, cpu, memory, created_at, updated_at)
VALUES ('Default Space', 0, 0, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)
ON CONFLICT (space_name) DO UPDATE
SET updated_at = CURRENT_TIMESTAMP;

-- +goose Down
DELETE FROM cloudspaces cs
WHERE cs.space_name = 'Default Space'
    AND NOT EXISTS (
        SELECT 1
        FROM apps a
        WHERE a.space_id = cs.id
    );
