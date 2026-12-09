package handler

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/usage"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/llm"
)

// UsageRecorder stores one model call (usage.Meter).
type UsageRecorder interface {
	Record(ctx context.Context, req *llm.Request, model string, u llm.Usage)
}

// BudgetChecker refuses a call over the monthly cap (usage.Budget).
type BudgetChecker interface {
	Check(ctx context.Context, req *llm.Request) error
}

// SetInternalUsage turns on /internal/v1/usage and /internal/v1/budget/check,
// which let the platform's other services (rca-engine, incident-manager,
// kubeopera-ai, recommendation-agent, app-advisor, the support chat) meter
// their model calls here, so all spend lands in agents.llm_usage and counts
// against the same caps. Callers send key in X-Internal-Key; with an empty
// key the routes are not registered.
func (h *Handler) SetInternalUsage(key string, rec UsageRecorder, budget BudgetChecker) {
	h.internalKey = strings.TrimSpace(key)
	h.recorder = rec
	h.budget = budget
}

func (h *Handler) registerInternalUsage(r chi.Router) {
	usage := h.recorder != nil && h.budget != nil
	if h.internalKey == "" || (!usage && h.anomalies == nil) {
		return
	}
	r.Route("/internal/v1", func(r chi.Router) {
		r.Use(h.requireInternalKey)
		if usage {
			r.Post("/usage", h.recordServiceUsage)
			r.Post("/budget/check", h.checkServiceBudget)
		}
		if h.anomalies != nil {
			r.Post("/anomalies", h.receiveAnomaly)
		}
	})
}

func (h *Handler) requireInternalKey(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := r.Header.Get("X-Internal-Key")
		if got == "" || subtle.ConstantTimeCompare([]byte(got), []byte(h.internalKey)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

type serviceUsageReport struct {
	Source           string `json:"source"`
	TenantID         string `json:"tenant_id"`
	Model            string `json:"model"`
	InputTokens      int64  `json:"input_tokens"`
	OutputTokens     int64  `json:"output_tokens"`
	CacheReadTokens  int64  `json:"cache_read_tokens"`
	CacheWriteTokens int64  `json:"cache_write_tokens"`
	// HostKey: the call used the platform's shared key on a tenant's
	// behalf, so it also counts against that tenant's quota in auth-service.
	HostKey bool `json:"host_key"`
}

func (h *Handler) recordServiceUsage(w http.ResponseWriter, r *http.Request) {
	var rep serviceUsageReport
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&rep); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	rep.Source = strings.TrimSpace(rep.Source)
	rep.Model = strings.TrimSpace(rep.Model)
	if rep.Source == "" || rep.Model == "" {
		http.Error(w, "source and model are required", http.StatusBadRequest)
		return
	}
	if rep.InputTokens < 0 || rep.OutputTokens < 0 || rep.CacheReadTokens < 0 || rep.CacheWriteTokens < 0 {
		http.Error(w, "token counts must not be negative", http.StatusBadRequest)
		return
	}
	// Prices and quotas are keyed by "provider/model"; a bare Anthropic
	// model ID (the support chat's SDK reports those) gets its provider.
	if !strings.Contains(rep.Model, "/") {
		rep.Model = "anthropic/" + rep.Model
	}
	ctx := usage.With(r.Context(), usage.Attribution{
		Kind: domain.UsageService, TenantID: rep.TenantID, AgentType: rep.Source, HostKey: rep.HostKey,
	})
	h.recorder.Record(ctx, &llm.Request{Tenant: rep.TenantID}, rep.Model, llm.Usage{
		InputTokens: rep.InputTokens, OutputTokens: rep.OutputTokens,
		CacheReadTokens: rep.CacheReadTokens, CacheWriteTokens: rep.CacheWriteTokens,
	})
	w.WriteHeader(http.StatusNoContent)
}

// checkServiceBudget answers 200 when tenant_id (or the platform, when it is
// empty) is under its monthly cap, and 402 when the cap is used up.
func (h *Handler) checkServiceBudget(w http.ResponseWriter, r *http.Request) {
	var body struct {
		TenantID string `json:"tenant_id"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if err := h.budget.Check(r.Context(), &llm.Request{Tenant: body.TenantID}); err != nil {
		reason := err.Error()
		var ue *domain.UserError
		if errors.As(err, &ue) {
			reason = ue.Msg
		}
		w.WriteHeader(http.StatusPaymentRequired)
		_ = json.NewEncoder(w).Encode(map[string]any{"allowed": false, "reason": reason})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"allowed": true})
}
