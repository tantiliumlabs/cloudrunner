package domain

import (
	"time"

	"github.com/uptrace/bun"
)

// MetricSeries is a single time-series data point stored for forecasting.
type MetricSeries struct {
	bun.BaseModel `bun:"table:predictor.metric_series,alias:ms"`

	ID        string    `bun:"id,pk"        json:"id"`
	ClusterID string    `bun:"cluster_id"   json:"cluster_id"`
	Namespace string    `bun:"namespace"    json:"namespace"`
	Workload  string    `bun:"workload"     json:"workload"`
	Metric    string    `bun:"metric"       json:"metric"` // cpu_usage_pct | memory_usage_pct | request_rate
	Value     float64   `bun:"value"        json:"value"`
	Timestamp time.Time `bun:"timestamp"    json:"timestamp"`
}

// ForecastPoint is a single predicted value with a confidence interval.
type ForecastPoint struct {
	Timestamp  time.Time `json:"timestamp"`
	Value      float64   `json:"value"`
	LowerBound float64   `json:"lower_bound"`
	UpperBound float64   `json:"upper_bound"`
}

// Forecast holds a complete prediction for a workload metric.
type Forecast struct {
	bun.BaseModel `bun:"table:predictor.forecasts,alias:f"`

	ID          string          `bun:"id,pk"          json:"id"`
	ClusterID   string          `bun:"cluster_id"     json:"cluster_id"`
	Namespace   string          `bun:"namespace"      json:"namespace"`
	Workload    string          `bun:"workload"       json:"workload"`
	Metric      string          `bun:"metric"         json:"metric"`
	Algorithm   string          `bun:"algorithm"      json:"algorithm"` // holt_winters | moving_avg
	Points      []ForecastPoint `bun:"points,json"    json:"points"`
	Confidence  float64         `bun:"confidence"     json:"confidence"`  // 0-1
	HorizonMins int             `bun:"horizon_mins"   json:"horizon_mins"`
	GeneratedAt time.Time       `bun:"generated_at"   json:"generated_at"`
}

// DecisionStatus tracks the lifecycle of a scaling recommendation.
type DecisionStatus string

const (
	DecisionPending  DecisionStatus = "pending"
	DecisionApproved DecisionStatus = "approved"
	DecisionApplied  DecisionStatus = "applied"
	DecisionRejected DecisionStatus = "rejected"
)

// ScalingDecision is an auto-generated recommendation to scale a workload.
type ScalingDecision struct {
	bun.BaseModel `bun:"table:predictor.scaling_decisions,alias:sd"`

	ID                string         `bun:"id,pk"               json:"id"`
	ForecastID        string         `bun:"forecast_id"         json:"forecast_id"`
	ClusterID         string         `bun:"cluster_id"          json:"cluster_id"`
	Namespace         string         `bun:"namespace"           json:"namespace"`
	Workload          string         `bun:"workload"            json:"workload"`
	CurrentReplicas   int32          `bun:"current_replicas"    json:"current_replicas"`
	RecommendReplicas int32          `bun:"recommend_replicas"  json:"recommend_replicas"`
	Reason            string         `bun:"reason"              json:"reason"`
	Confidence        float64        `bun:"confidence"          json:"confidence"`
	Status            DecisionStatus `bun:"status"              json:"status"`
	CreatedAt         time.Time      `bun:"created_at"          json:"created_at"`
	ExecutedAt        *time.Time     `bun:"executed_at"         json:"executed_at,omitempty"`
}
