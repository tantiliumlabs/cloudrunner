-- +goose Up

CREATE TABLE IF NOT EXISTS security_posture_reports (
  id VARCHAR(255) PRIMARY KEY,
  cluster_id VARCHAR(255) NOT NULL,
  "timestamp" TIMESTAMP NOT NULL,
  overall_score DECIMAL(5,2) NOT NULL,
  report_data JSONB NOT NULL,
  created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
  updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_cluster_timestamp
  ON security_posture_reports(cluster_id, "timestamp" DESC);

CREATE INDEX IF NOT EXISTS idx_timestamp
  ON security_posture_reports("timestamp" DESC);

CREATE INDEX IF NOT EXISTS idx_cluster_id
  ON security_posture_reports(cluster_id);

-- +goose Down

DROP INDEX IF EXISTS idx_cluster_id;
DROP INDEX IF EXISTS idx_timestamp;
DROP INDEX IF EXISTS idx_cluster_timestamp;
DROP TABLE IF EXISTS security_posture_reports;