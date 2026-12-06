package postgres

import (
	"context"
	"database/sql"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
)

type GitHubInstallationRepository struct {
	db *sql.DB
}

func NewGitHubInstallationRepository(db *sql.DB) *GitHubInstallationRepository {
	return &GitHubInstallationRepository{db: db}
}

func (r *GitHubInstallationRepository) Save(ctx context.Context, i *models.GitHubInstallation) error {
	_, err := r.db.ExecContext(ctx, `INSERT INTO github_installations
		(tenant_id, installation_id, account_login, account_type, connected_by, connected_by_email, connected_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7)
		ON CONFLICT (tenant_id, installation_id) DO UPDATE SET
			account_login = EXCLUDED.account_login,
			account_type = EXCLUDED.account_type`,
		i.TenantID, i.InstallationID, i.AccountLogin, i.AccountType, i.ConnectedBy, i.ConnectedByEmail, i.ConnectedAt)
	return err
}

func (r *GitHubInstallationRepository) ListByTenant(ctx context.Context, tenantID string) ([]*models.GitHubInstallation, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT tenant_id, installation_id, account_login, account_type,
			connected_by, connected_by_email, connected_at
		FROM github_installations WHERE tenant_id = $1 ORDER BY connected_at`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*models.GitHubInstallation{}
	for rows.Next() {
		i := &models.GitHubInstallation{}
		if err := rows.Scan(&i.TenantID, &i.InstallationID, &i.AccountLogin, &i.AccountType,
			&i.ConnectedBy, &i.ConnectedByEmail, &i.ConnectedAt); err != nil {
			return nil, err
		}
		out = append(out, i)
	}
	return out, rows.Err()
}

func (r *GitHubInstallationRepository) Exists(ctx context.Context, tenantID string, installationID int64) (bool, error) {
	var ok bool
	err := r.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM github_installations
		WHERE tenant_id = $1 AND installation_id = $2)`, tenantID, installationID).Scan(&ok)
	return ok, err
}

func (r *GitHubInstallationRepository) Delete(ctx context.Context, tenantID string, installationID int64) error {
	res, err := r.db.ExecContext(ctx, `DELETE FROM github_installations
		WHERE tenant_id = $1 AND installation_id = $2`, tenantID, installationID)
	if err != nil {
		return err
	}
	return checkRowsAffected(res)
}
