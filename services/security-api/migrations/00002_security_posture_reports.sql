-- +goose Up

CREATE TABLE IF NOT EXISTS security_posture_reports (
  id VARCHAR(255) PRIMARY KEY,
  cluster_id VARCHAR(255) NOT NULL,
  "timestamp" TIMESTAMP NOT NULL,
  payload JSONB NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_security_posture_reports_cluster_timestamp
  ON security_posture_reports(cluster_id, "timestamp" DESC);

-- +goose Down

DROP INDEX IF EXISTS idx_security_posture_reports_cluster_timestamp;
DROP TABLE IF EXISTS security_posture_reports;