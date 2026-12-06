-- +goose Up
-- Seed the Kubeopera app under the shared default cloudspace, with the fixed
-- AppId that is baked into kubeopera-frontend's NEXT_PUBLIC_AUTH_APP_ID config.
WITH space_row AS (
    INSERT INTO cloudspaces (
        space_name,
        cpu,
        memory,
        created_at,
        updated_at
    )
    VALUES (
        'Default Space',
        0,
        0,
        CURRENT_TIMESTAMP,
        CURRENT_TIMESTAMP
    )
    ON CONFLICT (space_name) DO UPDATE
    SET updated_at = CURRENT_TIMESTAMP
    RETURNING id
)
INSERT INTO apps (
    id,
    space_id,
    app_name,
    app_desc,
    api_key,
    created_at,
    updated_at
)
SELECT
    '055b4c02-005e-4036-a4b3-7ab1eaccc840',
    space_row.id,
    'Kubeopera',
    'KubeOpera customer-facing dashboard',
    gen_random_uuid()::TEXT,
    CURRENT_TIMESTAMP,
    CURRENT_TIMESTAMP
FROM space_row
ON CONFLICT (id) DO NOTHING;

-- +goose Down
DELETE FROM apps WHERE id = '055b4c02-005e-4036-a4b3-7ab1eaccc840';
