package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
)

type ClusterRepository struct {
	db *sql.DB
}

func NewClusterRepository(db *sql.DB) *ClusterRepository {
	return &ClusterRepository{db: db}
}

const clusterColumns = `id, name, provider, region, source, is_host, status,
	kubernetes_version, node_count, ready_node_count, kubeconfig_secret,
	host_cluster_ref, cluster_uid, message, created_by, created_at, updated_at,
	tenant_id, purpose, is_tks`

// scanner is satisfied by both *sql.Row and *sql.Rows.
type scanner interface {
	Scan(dest ...interface{}) error
}

func scanCluster(row scanner) (*models.Cluster, error) {
	c := &models.Cluster{}
	err := row.Scan(
		&c.ID, &c.Name, &c.Provider, &c.Region, &c.Source, &c.IsHost, &c.Status,
		&c.KubernetesVersion, &c.NodeCount, &c.ReadyNodeCount, &c.KubeconfigSecret,
		&c.HostClusterRef, &c.ClusterUID, &c.Message, &c.CreatedBy, &c.CreatedAt, &c.UpdatedAt,
		&c.TenantID, &c.Purpose, &c.IsTKS,
	)
	return c, err
}

func (r *ClusterRepository) Create(ctx context.Context, c *models.Cluster) error {
	c.ID = uuid.New().String()
	c.CreatedAt = time.Now()
	c.UpdatedAt = time.Now()
	if c.Purpose == "" {
		c.Purpose = models.ClusterPurposePlatform
	}

	query := fmt.Sprintf(`
		INSERT INTO clusters (%s)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20)
	`, clusterColumns)
	_, err := r.db.ExecContext(ctx, query,
		c.ID, c.Name, c.Provider, c.Region, c.Source, c.IsHost, c.Status,
		c.KubernetesVersion, c.NodeCount, c.ReadyNodeCount, c.KubeconfigSecret,
		c.HostClusterRef, c.ClusterUID, c.Message, c.CreatedBy, c.CreatedAt, c.UpdatedAt,
		c.TenantID, c.Purpose, c.IsTKS,
	)
	return err
}

func (r *ClusterRepository) FindAll(ctx context.Context) ([]*models.Cluster, error) {
	query := fmt.Sprintf(`SELECT %s FROM clusters ORDER BY is_host DESC, created_at DESC`, clusterColumns)
	rows, err := r.db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var clusters []*models.Cluster
	for rows.Next() {
		c, err := scanCluster(rows)
		if err != nil {
			return nil, err
		}
		clusters = append(clusters, c)
	}
	return clusters, rows.Err()
}

func (r *ClusterRepository) FindByID(ctx context.Context, id string) (*models.Cluster, error) {
	query := fmt.Sprintf(`SELECT %s FROM clusters WHERE id = $1`, clusterColumns)
	c, err := scanCluster(r.db.QueryRowContext(ctx, query, id))
	if err == sql.ErrNoRows {
		return nil, fmt.Errorf("cluster not found")
	}
	if err != nil {
		return nil, err
	}
	return c, nil
}

func (r *ClusterRepository) FindByClusterUID(ctx context.Context, clusterUID string) (*models.Cluster, error) {
	query := fmt.Sprintf(`SELECT %s FROM clusters WHERE cluster_uid = $1`, clusterColumns)
	c, err := scanCluster(r.db.QueryRowContext(ctx, query, clusterUID))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return c, nil
}

func (r *ClusterRepository) Delete(ctx context.Context, id string) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM clusters WHERE id = $1`, id)
	return err
}

func (r *ClusterRepository) UpdateStatus(ctx context.Context, id, status, message string) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE clusters SET status = $1, message = $2, updated_at = $3 WHERE id = $4`,
		status, message, time.Now(), id,
	)
	return err
}
