package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/tantiliumlabs/cloudrunner/agents/recommendation-agent-srv/internal/adapters/aicredential"
	"github.com/tantiliumlabs/cloudrunner/agents/recommendation-agent-srv/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/recommendation-agent-srv/internal/llm"
)

// ClaudeAdvisor generates recommendations through the model gateway
// (LLM_TIER_STANDARD picks the model; Claude by default, any provider by
// config).
type ClaudeAdvisor struct {
	gateway llm.Model
	aiCred  *aicredential.Client
}

// NewClaudeAdvisor needs no default API key -- every real call resolves its
// own key per request via aiCred (see GenerateRecommendations).
func NewClaudeAdvisor(gateway llm.Model, aiCred *aicredential.Client) *ClaudeAdvisor {
	return &ClaudeAdvisor{gateway: gateway, aiCred: aiCred}
}

type recommendationJSON struct {
	Category    string `json:"category"`
	Priority    string `json:"priority"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Impact      string `json:"impact"`
	Action      string `json:"action"`
}

const recommendationSystem = "You are a Kubernetes SRE expert. Respond only with a valid JSON array of recommendation objects. Each object must have: category (security|cost|performance|reliability), priority (low|medium|high|critical), title, description, impact, action. No markdown, no extra text."

func (a *ClaudeAdvisor) GenerateRecommendations(ctx context.Context, insight *domain.InsightMessage) ([]*domain.Recommendation, error) {
	req := &llm.Request{
		Tier:      llm.TierStandard,
		System:    recommendationSystem,
		Messages:  []llm.Message{llm.UserText(buildPrompt(insight))},
		MaxTokens: 8000,
	}
	if p, ok := a.gateway.(interface{ Providers(*llm.Request) []string }); !ok || slices.Contains(p.Providers(req), "anthropic") {
		resolved, err := a.aiCred.Resolve(ctx)
		if err != nil {
			return nil, fmt.Errorf("resolve ai credential: %w", err)
		}
		if resolved.NotConfigured {
			return nil, fmt.Errorf("no Anthropic API key is configured on the platform host -- an admin needs to set one")
		}
		if resolved.QuotaExceeded {
			return nil, fmt.Errorf("platform AI usage quota exceeded")
		}
		req.Keys = map[string]string{"anthropic": resolved.APIKey}
	}

	resp, err := a.gateway.Generate(ctx, req, nil)
	if err != nil {
		return nil, fmt.Errorf("llm: %w", err)
	}
	if resp.Stop == llm.StopRefusal {
		return nil, llm.ErrRefused
	}
	text := resp.Message.Text()
	if text == "" {
		return nil, fmt.Errorf("empty response from model")
	}

	raw := strings.TrimSpace(text)
	if idx := strings.Index(raw, "["); idx > 0 {
		raw = raw[idx:]
	}
	// Models sometimes wrap the array in a ```json ... ``` fence despite the
	// system prompt saying not to -- the leading-junk trim above only strips
	// what comes before the "[", so a trailing "```" after the closing "]"
	// was left in place and broke json.Unmarshal ("invalid character '`'
	// after top-level value"). Trim trailing junk symmetrically.
	if idx := strings.LastIndex(raw, "]"); idx >= 0 {
		raw = raw[:idx+1]
	}

	var recs []recommendationJSON
	if err := json.Unmarshal([]byte(raw), &recs); err != nil {
		return nil, fmt.Errorf("parse recommendations: %w", err)
	}

	now := time.Now().UTC()
	result := make([]*domain.Recommendation, 0, len(recs))
	for _, r := range recs {
		result = append(result, &domain.Recommendation{
			ID:          uuid.New().String(),
			ClusterID:   insight.ClusterID,
			Category:    domain.RecommendationCategory(r.Category),
			Priority:    domain.RecommendationPriority(r.Priority),
			Title:       r.Title,
			Description: r.Description,
			Impact:      r.Impact,
			Action:      r.Action,
			RiskScore:   insight.RiskScore,
			GeneratedAt: now,
			CreatedAt:   now,
		})
	}
	return result, nil
}

func buildPrompt(insight *domain.InsightMessage) string {
	anomalyLines := make([]string, 0, len(insight.Anomalies))
	for _, a := range insight.Anomalies {
		anomalyLines = append(anomalyLines, fmt.Sprintf("- %s: value=%.2f baseline=%.2f z=%.2f severity=%s", a.Metric, a.Value, a.Baseline, a.ZScore, a.Severity))
	}
	return fmt.Sprintf(`Cluster %s analysis:
Risk score: %.0f/100
Summary: %s
Anomalies detected:
%s

Generate 3-5 actionable recommendations to improve this cluster's health, security, cost-efficiency, and performance. Focus on the most impactful changes.`,
		insight.ClusterID,
		insight.RiskScore,
		insight.Summary,
		strings.Join(anomalyLines, "\n"),
	)
}
