-- +goose Up
-- Which installations of the Tantilium GitHub App each tenant has
-- connected. Only the installation ID and account name are kept: access
-- tokens are minted from the app's private key when needed and never
-- stored. An account can be linked to more than one tenant, as long as
-- each connecting user proved access to it on GitHub.
CREATE TABLE IF NOT EXISTS github_installations (
    tenant_id          VARCHAR(255) NOT NULL,
    installation_id    BIGINT       NOT NULL,
    account_login      VARCHAR(255) NOT NULL DEFAULT '',
    account_type       VARCHAR(32)  NOT NULL DEFAULT '',
    connected_by       VARCHAR(255) NOT NULL DEFAULT '',
    connected_by_email VARCHAR(255) NOT NULL DEFAULT '',
    connected_at       TIMESTAMPTZ  NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, installation_id)
);

-- +goose Down
DROP TABLE IF EXISTS github_installations;
