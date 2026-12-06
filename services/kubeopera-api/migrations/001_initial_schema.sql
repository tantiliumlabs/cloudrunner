-- +goose Up
CREATE TABLE IF NOT EXISTS apps (
    id VARCHAR(255) PRIMARY KEY,
    name VARCHAR(255) NOT NULL,
    status VARCHAR(50) NOT NULL,
    health VARCHAR(50) NOT NULL,
    cluster VARCHAR(255) NOT NULL,
    namespace VARCHAR(255) NOT NULL,
    version VARCHAR(50),
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS deployments (
    id VARCHAR(255) PRIMARY KEY,
    app_id VARCHAR(255) NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
    revision INTEGER NOT NULL,
    version VARCHAR(50) NOT NULL,
    status VARCHAR(50) NOT NULL,
    strategy VARCHAR(50) NOT NULL,
    deployed_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    deployed_by VARCHAR(255),
    image VARCHAR(500),
    environment VARCHAR(50),
    notes TEXT,
    is_current BOOLEAN DEFAULT FALSE
);

-- Deployment strategies per app
CREATE TABLE IF NOT EXISTS app_strategies (
    app_id VARCHAR(255) PRIMARY KEY REFERENCES apps(id) ON DELETE CASCADE,
    strategy_type VARCHAR(50) NOT NULL,
    config_json JSONB NOT NULL DEFAULT '{}'::jsonb
);

CREATE INDEX IF NOT EXISTS idx_apps_status ON apps(status);
CREATE INDEX IF NOT EXISTS idx_apps_cluster ON apps(cluster);
CREATE INDEX IF NOT EXISTS idx_deployments_app_id ON deployments(app_id);
CREATE INDEX IF NOT EXISTS idx_deployments_is_current ON deployments(is_current);

-- +goose Down
DROP TABLE IF EXISTS app_strategies;
DROP TABLE IF EXISTS deployments;
DROP TABLE IF EXISTS apps;
