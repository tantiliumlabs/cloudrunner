-- +goose Up

-- UpsertReport's ON CONFLICT (cluster_id, timestamp) has never had a matching
-- unique constraint to target -- 00002 only created a plain (non-unique)
-- index, so every upsert failed outright with "no unique or exclusion
-- constraint matching the ON CONFLICT specification" (KUB-103). This adds
-- the missing constraint so the same (cluster_id, timestamp) pair can be
-- updated in place instead of erroring on every write.
ALTER TABLE security_posture_reports
  ADD CONSTRAINT uq_security_posture_reports_cluster_timestamp UNIQUE (cluster_id, "timestamp");

-- +goose Down

ALTER TABLE security_posture_reports
  DROP CONSTRAINT IF EXISTS uq_security_posture_reports_cluster_timestamp;
