package domain

import (
	"time"

	"github.com/uptrace/bun"
)

type RecommendationCategory string

const (
	CategorySecurity    RecommendationCategory = "security"
	CategoryCost        RecommendationCategory = "cost"
	CategoryPerformance RecommendationCategory = "performance"
	CategoryReliability RecommendationCategory = "reliability"
)

type RecommendationPriority string

const (
	PriorityLow      RecommendationPriority = "low"
	PriorityMedium   RecommendationPriority = "medium"
	PriorityHigh     RecommendationPriority = "high"
	PriorityCritical RecommendationPriority = "critical"
)

// Recommendation is an AI-generated advisory for a cluster.
type Recommendation struct {
	bun.BaseModel `bun:"table:recommendations,alias:rec"`

	ID          string                 `bun:"id,pk"              json:"id"`
	ClusterID   string                 `bun:"cluster_id,notnull" json:"cluster_id"`
	Category    RecommendationCategory `bun:"category,notnull"   json:"category"`
	Priority    RecommendationPriority `bun:"priority,notnull"   json:"priority"`
	Title       string                 `bun:"title,notnull"      json:"title"`
	Description string                 `bun:"description"        json:"description"`
	Impact      string                 `bun:"impact"             json:"impact"`
	Action      string                 `bun:"action"             json:"action"`
	RiskScore   float64                `bun:"risk_score"         json:"risk_score"`
	Dismissed   bool                   `bun:"dismissed"          json:"dismissed"`
	GeneratedAt time.Time              `bun:"generated_at,notnull" json:"generated_at"`
	CreatedAt   time.Time              `bun:"created_at,notnull" json:"created_at"`
}

// InsightMessage mirrors the analysis-agent insight publish payload.
type InsightMessage struct {
	ResultID  string    `json:"result_id"`
	ClusterID string    `json:"cluster_id"`
	Timestamp time.Time `json:"timestamp"`
	RiskScore float64   `json:"risk_score"`
	Anomalies []Anomaly `json:"anomalies"`
	Summary   string    `json:"summary"`
}

type Anomaly struct {
	Metric   string  `json:"metric"`
	Value    float64 `json:"value"`
	Baseline float64 `json:"baseline"`
	ZScore   float64 `json:"z_score"`
	Severity string  `json:"severity"`
	Message  string  `json:"message"`
}
