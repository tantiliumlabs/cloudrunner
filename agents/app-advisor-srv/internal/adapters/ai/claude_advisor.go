package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/tantiliumlabs/cloudrunner/agents/app-advisor-srv/internal/adapters/aicredential"
	"github.com/tantiliumlabs/cloudrunner/agents/app-advisor-srv/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/app-advisor-srv/internal/llm"
)

// ClaudeAdvisor does domain classification, advice generation and chat
// through the model gateway: LLM_TIER_FAST picks the classification model and
// LLM_TIER_STANDARD the rest (Claude by default; any provider by config).
type ClaudeAdvisor struct {
	gateway llm.Model
	aiCred  *aicredential.Client
}

func NewClaudeAdvisor(gateway llm.Model, aiCred *aicredential.Client) *ClaudeAdvisor {
	return &ClaudeAdvisor{gateway: gateway, aiCred: aiCred}
}

// call makes one model call and returns its text, streaming text to onText
// when set. The Anthropic key is resolved per call -- one chokepoint shared
// by all four call sites below -- and only when the tier can reach Anthropic.
func (a *ClaudeAdvisor) call(ctx context.Context, tier llm.Tier, system string, msgs []llm.Message, maxTokens int64, onText func(string)) (string, error) {
	req := &llm.Request{Tier: tier, System: system, Messages: msgs, MaxTokens: maxTokens}
	if p, ok := a.gateway.(interface{ Providers(*llm.Request) []string }); !ok || slices.Contains(p.Providers(req), "anthropic") {
		resolved, err := a.aiCred.Resolve(ctx)
		if err != nil {
			return "", fmt.Errorf("resolve ai credential: %w", err)
		}
		if resolved.NotConfigured {
			return "", fmt.Errorf("no Anthropic API key is configured -- ask your platform admin to set one, or configure your own in AI Settings")
		}
		if resolved.QuotaExceeded {
			return "", fmt.Errorf("AI usage quota exceeded -- contact your platform admin")
		}
		req.Keys = map[string]string{"anthropic": resolved.APIKey}
	}
	var onEvent func(llm.Event)
	if onText != nil {
		onEvent = func(e llm.Event) {
			if e.Kind == llm.EventText {
				onText(e.Text)
			}
		}
	}
	resp, err := a.gateway.Generate(ctx, req, onEvent)
	if err != nil {
		return "", err
	}
	if resp.Stop == llm.StopRefusal {
		return "", llm.ErrRefused
	}
	return resp.Message.Text(), nil
}

// buildSystemPrompt constructs the domain-aware system prompt for this app.
func (a *ClaudeAdvisor) buildSystemPrompt(profile *domain.AppProfile) string {
	kb, ok := domain.KnowledgeBase[profile.DomainType]
	if !ok {
		kb = domain.KnowledgeBase[domain.DomainGeneric]
	}

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("You are the Tantilium App Advisor — a domain-aware Kubernetes advisor for %s applications.\n\n",
		string(profile.DomainType)))
	sb.WriteString(fmt.Sprintf("Application: %s (namespace: %s)\n", profile.AppName, profile.Namespace))
	if profile.BusinessDescription != "" {
		sb.WriteString(fmt.Sprintf("Business context: %s\n", profile.BusinessDescription))
	}
	if profile.SLATargetMs > 0 {
		sb.WriteString(fmt.Sprintf("SLA target: %dms\n", profile.SLATargetMs))
	}
	if len(profile.Priorities) > 0 {
		sb.WriteString(fmt.Sprintf("Business priorities: %s\n", strings.Join(profile.Priorities, ", ")))
	}
	sb.WriteString("\n--- Domain Knowledge ---\n")
	sb.WriteString(kb.SystemPromptBlock())
	sb.WriteString("\nAlways tie recommendations to specific business outcomes for this domain — not just generic Kubernetes improvements.")

	return sb.String()
}

// ClassifyDomain asks Claude to classify an ambiguous workload into a domain type.
func (a *ClaudeAdvisor) ClassifyDomain(ctx context.Context, app *domain.DiscoveredApp) (domain.DomainType, float32, error) {
	prompt := fmt.Sprintf(`Given a Kubernetes workload:
- Name: %s, Kind: %s, Namespace: %s
- Container image: %s
- Service ports: %v
- Has PVC: %v
- Environment variable names (not values): %s
- Labels: %s
- Annotations: %s

Classify this workload into exactly one of:
ecommerce | ml_training | api_service | data_pipeline | auth | analytics | generic

Respond ONLY with valid JSON:
{"domain_type": "...", "reasoning": "...", "confidence": 0.0}`,
		app.Name, app.Kind, app.Namespace,
		app.Image, app.ServicePorts, app.HasPVC,
		strings.Join(app.EnvVarKeys, ", "),
		labelStr(app.Labels), annotStr(app.Annotations),
	)

	// 2048 leaves room for adaptive thinking ahead of the short JSON answer.
	raw, err := a.call(ctx, llm.TierFast, "", []llm.Message{llm.UserText(prompt)}, 2048, nil)
	if err != nil {
		return domain.DomainGeneric, 0, err
	}

	var result struct {
		DomainType string  `json:"domain_type"`
		Confidence float32 `json:"confidence"`
	}
	if err := extractJSON(raw, &result); err != nil || result.DomainType == "" {
		return domain.DomainGeneric, 0.5, nil
	}
	return domain.DomainType(result.DomainType), result.Confidence, nil
}

// GenerateAdvice produces 3-5 domain-specific advice items for the given app.
func (a *ClaudeAdvisor) GenerateAdvice(ctx context.Context, profile *domain.AppProfile, live *domain.AppLiveData) ([]*domain.AppAdvice, error) {
	system := a.buildSystemPrompt(profile)

	liveJSON, _ := json.Marshal(live)
	userMsg := fmt.Sprintf(`Current application state:
%s

Generate 3-5 specific, actionable recommendations for this %s application.
Respond ONLY with a valid JSON array:
[
  {
    "category": "scaling|reliability|performance|cost|security|domain_specific",
    "priority": "low|medium|high|critical",
    "title": "...",
    "description": "...",
    "domain_context": "why this matters specifically for a %s application",
    "impact": "...",
    "action": "kubectl command or config snippet",
    "risk_score": 0.0
  }
]`, string(liveJSON), string(profile.DomainType), string(profile.DomainType))

	raw, err := a.call(ctx, llm.TierStandard, system, []llm.Message{llm.UserText(userMsg)}, 8000, nil)
	if err != nil {
		return nil, fmt.Errorf("advice: %w", err)
	}

	var parsed []struct {
		Category      string  `json:"category"`
		Priority      string  `json:"priority"`
		Title         string  `json:"title"`
		Description   string  `json:"description"`
		DomainContext string  `json:"domain_context"`
		Impact        string  `json:"impact"`
		Action        string  `json:"action"`
		RiskScore     float64 `json:"risk_score"`
	}
	if err := extractJSONArray(raw, &parsed); err != nil {
		return nil, fmt.Errorf("parse advice response: %w", err)
	}

	now := time.Now().UTC()
	var items []*domain.AppAdvice
	for _, p := range parsed {
		items = append(items, &domain.AppAdvice{
			Category:      domain.AdviceCategory(p.Category),
			Priority:      domain.AdvicePriority(p.Priority),
			Title:         p.Title,
			Description:   p.Description,
			DomainContext: p.DomainContext,
			Impact:        p.Impact,
			Action:        p.Action,
			RiskScore:     p.RiskScore,
			GeneratedAt:   now,
		})
	}
	return items, nil
}

// StreamChat streams a conversational response to a query about the app.
func (a *ClaudeAdvisor) StreamChat(ctx context.Context, profile *domain.AppProfile, messages []*domain.SessionMessage, query string, sink chan<- string) error {
	system := a.buildSystemPrompt(profile)

	var history []llm.Message
	for _, m := range messages {
		role := llm.RoleAssistant
		if m.Role == "user" {
			role = llm.RoleUser
		}
		history = append(history, llm.Message{Role: role, Parts: []llm.Part{{Kind: llm.PartText, Text: m.Content}}})
	}
	history = append(history, llm.UserText(query))

	_, err := a.call(ctx, llm.TierStandard, system, history, 8000, func(text string) { sink <- text })
	return err
}

// ValidateChange assesses a proposed configuration change and returns a single advice item.
func (a *ClaudeAdvisor) ValidateChange(ctx context.Context, profile *domain.AppProfile, proposedChange string) (*domain.AppAdvice, error) {
	system := a.buildSystemPrompt(profile)

	userMsg := fmt.Sprintf(`Validate this proposed change for the %s application %s:

%s

Assess the risk and provide a single recommendation.
Respond ONLY with valid JSON:
{
  "category": "...",
  "priority": "low|medium|high|critical",
  "title": "...",
  "description": "...",
  "domain_context": "...",
  "impact": "...",
  "action": "...",
  "risk_score": 0.0
}`, string(profile.DomainType), profile.AppName, proposedChange)

	raw, err := a.call(ctx, llm.TierStandard, system, []llm.Message{llm.UserText(userMsg)}, 4096, nil)
	if err != nil {
		return nil, err
	}

	var p struct {
		Category      string  `json:"category"`
		Priority      string  `json:"priority"`
		Title         string  `json:"title"`
		Description   string  `json:"description"`
		DomainContext string  `json:"domain_context"`
		Impact        string  `json:"impact"`
		Action        string  `json:"action"`
		RiskScore     float64 `json:"risk_score"`
	}
	if err := extractJSON(raw, &p); err != nil {
		return &domain.AppAdvice{Title: "Validation result", Description: raw}, nil
	}
	return &domain.AppAdvice{
		Category:      domain.AdviceCategory(p.Category),
		Priority:      domain.AdvicePriority(p.Priority),
		Title:         p.Title,
		Description:   p.Description,
		DomainContext: p.DomainContext,
		Impact:        p.Impact,
		Action:        p.Action,
		RiskScore:     p.RiskScore,
	}, nil
}

// ─── Helpers ──────────────────────────────────────────────────────────────────

func extractJSON(text string, v interface{}) error {
	re := regexp.MustCompile(`(?s)\{.*\}`)
	matches := re.FindAllString(text, -1)
	for i := len(matches) - 1; i >= 0; i-- {
		if err := json.Unmarshal([]byte(matches[i]), v); err == nil {
			return nil
		}
	}
	return fmt.Errorf("no parseable JSON found")
}

func extractJSONArray(text string, v interface{}) error {
	re := regexp.MustCompile(`(?s)\[.*\]`)
	matches := re.FindAllString(text, -1)
	for i := len(matches) - 1; i >= 0; i-- {
		if err := json.Unmarshal([]byte(matches[i]), v); err == nil {
			return nil
		}
	}
	return fmt.Errorf("no parseable JSON array found")
}

func labelStr(m map[string]string) string {
	var parts []string
	for k, v := range m {
		parts = append(parts, k+"="+v)
	}
	return strings.Join(parts, ", ")
}

func annotStr(m map[string]string) string {
	var parts []string
	for k, v := range m {
		if !strings.Contains(k, "kubectl.kubernetes.io") {
			parts = append(parts, k+"="+v)
		}
	}
	return strings.Join(parts, ", ")
}
