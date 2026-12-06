-- +goose Up
-- Seed the permissions workflow-manager checks (Workflows and Data
-- Pipelines) for "Tenant Admin", so tenant admins keep the access they had
-- when that service checked the role by name. From here on the grants are
-- data: a super admin can add them to other roles (e.g. Customer) or take
-- them away in Settings -> Permissions. Reading needs no permission.
--
--   workflows:execute       retry / stop / terminate / submit workflow runs
--   data-pipelines:write    create and edit pipelines, schedules, triggers,
--                           notifications, secrets; rollback; Git sync
--   data-pipelines:execute  run a pipeline now
--   data-pipelines:delete   delete a pipeline
--
-- Users get changes on their next sign-in or token refresh (permissions
-- travel in the access token).
INSERT INTO permissions (role_id, resource, action)
SELECT r.id, p.resource, p.action
FROM roles r
CROSS JOIN (VALUES
    ('workflows', 'execute'),
    ('data-pipelines', 'write'),
    ('data-pipelines', 'execute'),
    ('data-pipelines', 'delete')
) AS p(resource, action)
WHERE r.name = 'Tenant Admin'
ON CONFLICT (role_id, resource, action) DO NOTHING;

-- +goose Down
DELETE FROM permissions
WHERE role_id = (SELECT id FROM roles WHERE name = 'Tenant Admin')
  AND (resource, action) IN (
    ('workflows', 'execute'),
    ('data-pipelines', 'write'),
    ('data-pipelines', 'execute'),
    ('data-pipelines', 'delete')
  );
