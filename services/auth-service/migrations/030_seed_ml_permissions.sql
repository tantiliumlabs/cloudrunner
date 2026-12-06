-- +goose Up
-- Seed the permissions workflow-manager checks for ML / LLM pipelines and
-- the model registry for "Tenant Admin" (same approach as 029: grants are
-- data a super admin can change per role in Settings -> Permissions).
-- Reading needs no permission.
--
--   ml-pipelines:write    create and edit ML pipelines, schedules,
--                         triggers, notifications; rollback; Git sync
--   ml-pipelines:execute  run an ML pipeline now
--   ml-pipelines:delete   delete an ML pipeline
--   models:promote        promote, roll back and archive model versions,
--                         approve production deployments, reveal endpoint
--                         tokens
INSERT INTO permissions (role_id, resource, action)
SELECT r.id, p.resource, p.action
FROM roles r
CROSS JOIN (VALUES
    ('ml-pipelines', 'write'),
    ('ml-pipelines', 'execute'),
    ('ml-pipelines', 'delete'),
    ('models', 'promote')
) AS p(resource, action)
WHERE r.name = 'Tenant Admin'
ON CONFLICT (role_id, resource, action) DO NOTHING;

-- +goose Down
DELETE FROM permissions
WHERE role_id = (SELECT id FROM roles WHERE name = 'Tenant Admin')
  AND (resource, action) IN (
    ('ml-pipelines', 'write'),
    ('ml-pipelines', 'execute'),
    ('ml-pipelines', 'delete'),
    ('models', 'promote')
  );
