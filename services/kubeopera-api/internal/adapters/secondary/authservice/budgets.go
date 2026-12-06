// Package authservice reads from auth-service's internal API.
package authservice

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

// BudgetClient lists cloudspace budgets.
type BudgetClient struct {
	baseURL string
	apiKey  string
	client  *http.Client
}

func NewBudgetClient(baseURL, apiKey string) *BudgetClient {
	return &BudgetClient{baseURL: strings.TrimRight(baseURL, "/"), apiKey: apiKey, client: &http.Client{Timeout: 30 * time.Second}}
}

func (c *BudgetClient) ListBudgets(ctx context.Context) ([]ports.CloudSpaceBudget, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/internal/cloudspace-budgets/", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Api-Key", c.apiKey)
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("list budgets: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("list budgets: auth-service returned %d", resp.StatusCode)
	}
	var out struct {
		Budgets []ports.CloudSpaceBudget `json:"budgets"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("list budgets: %w", err)
	}
	return out.Budgets, nil
}
