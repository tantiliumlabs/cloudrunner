package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
)

type StrategyRepository struct {
	db *sql.DB
}

func NewStrategyRepository(db *sql.DB) *StrategyRepository {
	return &StrategyRepository{db: db}
}

func (r *StrategyRepository) FindByAppID(ctx context.Context, appID string) (*models.DeploymentStrategy, error) {
	query := `
		SELECT strategy_type, config_json
		FROM app_strategies
		WHERE app_id = $1
	`

	var strategyType string
	var configJSON []byte

	err := r.db.QueryRowContext(ctx, query, appID).Scan(&strategyType, &configJSON)
	if err == sql.ErrNoRows {
		// Default to rolling strategy when none is configured
		return &models.DeploymentStrategy{Type: models.StrategyRolling}, nil
	}
	if err != nil {
		return nil, err
	}

	strategy := &models.DeploymentStrategy{
		Type: models.StrategyType(strategyType),
	}
	if len(configJSON) > 0 {
		if err := json.Unmarshal(configJSON, &strategy.Config); err != nil {
			return nil, fmt.Errorf("failed to unmarshal strategy config: %w", err)
		}
	}

	return strategy, nil
}

func (r *StrategyRepository) Update(ctx context.Context, appID string, strategy *models.DeploymentStrategy) error {
	configJSON, err := json.Marshal(strategy.Config)
	if err != nil {
		return fmt.Errorf("failed to marshal strategy config: %w", err)
	}

	query := `
		INSERT INTO app_strategies (app_id, strategy_type, config_json)
		VALUES ($1, $2, $3)
		ON CONFLICT (app_id)
		DO UPDATE SET strategy_type = EXCLUDED.strategy_type,
		              config_json   = EXCLUDED.config_json
	`

	_, err = r.db.ExecContext(ctx, query, appID, strategy.Type, configJSON)
	return err
}
