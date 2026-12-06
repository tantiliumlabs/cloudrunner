-- +goose Up
-- When a run's first pod actually started. started_at is when Kubernetes began
-- the Job, which can be minutes earlier if the pod had to wait for a node. A
-- run is only charged, and timed, from here.
ALTER TABLE app_runs ADD COLUMN IF NOT EXISTS running_at TIMESTAMPTZ;

-- +goose Down
ALTER TABLE app_runs DROP COLUMN IF EXISTS running_at;
