package handlers

import (
	"encoding/json"
	"log"
	"net/http"

	"github.com/google/uuid"

	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/adapters/http/middleware"
	aicredentialapp "github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/application/aicredential"
	domainai "github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/aicredential"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
)

type AICredentialHandler struct {
	service  *aicredentialapp.Service
	userRepo ports.UserRepository
}

func NewAICredentialHandler(service *aicredentialapp.Service, userRepo ports.UserRepository) *AICredentialHandler {
	return &AICredentialHandler{service: service, userRepo: userRepo}
}

// callerTenantID resolves the JWT-authenticated caller's own tenant_id --
// mirrors UserHandler.GetMe's pattern (ContextKeyUserID -> user lookup),
// since tenant_id isn't carried directly in the JWT claims context. A
// Super Admin user (TenantID nil) has no tenant context for these
// self-service endpoints -- they use the admin host-key endpoints
// instead.
func (handler *AICredentialHandler) callerTenantID(httpRequest *http.Request) (uuid.UUID, bool) {
	callerUserIDStr, _ := httpRequest.Context().Value(middleware.ContextKeyUserID).(string)
	uid, err := uuid.Parse(callerUserIDStr)
	if err != nil {
		return uuid.Nil, false
	}
	user, err := handler.userRepo.GetByID(httpRequest.Context(), uid)
	if err != nil || user.TenantID == nil {
		return uuid.Nil, false
	}
	return *user.TenantID, true
}

func providerParam(httpRequest *http.Request) string {
	if p := httpRequest.URL.Query().Get("provider"); p != "" {
		return p
	}
	return domainai.ProviderAnthropic
}

func statusResponse(status *aicredentialapp.Status) map[string]interface{} {
	resp := map[string]interface{}{
		"configured": status.Configured,
		"key_last4":  status.KeyLast4,
	}
	if status.SharingEnabled || status.QuotaRequestsPerDay != nil || status.QuotaTokensPerMonth != nil {
		resp["sharing_enabled"] = status.SharingEnabled
		resp["quota_requests_per_day"] = status.QuotaRequestsPerDay
		resp["quota_tokens_per_month"] = status.QuotaTokensPerMonth
	}
	return resp
}

// ─── Internal (API-key authenticated -- called by every AI-consuming service) ──

// Resolve godoc
// @Summary Resolve which AI-provider key a tenant's next call should use
// @Description Internal, API-key-authenticated. Implements the tenant-key-wins,
// else-host-key-if-shared-and-under-quota resolution policy.
// @Tags AICredentials
// @Produce json
// @Param tenant_id query string true "Tenant ID"
// @Param provider query string false "Provider (default anthropic)"
// @Success 200 {object} object{api_key=string,source=string,not_configured=bool,quota_exceeded=bool}
// @Failure 400 {object} ErrorResponse
// @Router /internal/ai-credentials/resolve [get]
func (handler *AICredentialHandler) Resolve(httpResponseWriter http.ResponseWriter, httpRequest *http.Request) {
	// tenant_id is optional: platform-scoped callers (a super_admin-
	// triggered run, kubeopera-ai's cluster-wide monitoring cycle, or any
	// other caller with no real tenant to scope to) omit it entirely,
	// which resolves straight against the platform/host key -- uuid.Nil
	// never matches a real tenant row (Service.Resolve falls through to
	// GetPlatform exactly as if the tenant lookup had 404'd).
	tenantIDParam := httpRequest.URL.Query().Get("tenant_id")
	tenantID := uuid.Nil
	if tenantIDParam != "" {
		var err error
		tenantID, err = uuid.Parse(tenantIDParam)
		if err != nil {
			respondError(httpResponseWriter, http.StatusBadRequest, "invalid tenant_id")
			return
		}
	}

	result, err := handler.service.Resolve(httpRequest.Context(), tenantID, providerParam(httpRequest))
	if err != nil {
		log.Printf("ai-credentials: resolve failed for tenant %s: %v", tenantID, err)
		respondError(httpResponseWriter, http.StatusInternalServerError, "failed to resolve ai credential")
		return
	}

	respondJSON(httpResponseWriter, http.StatusOK, map[string]interface{}{
		"api_key":        result.APIKey,
		"source":         result.Source,
		"not_configured": result.NotConfigured,
		"quota_exceeded": result.QuotaExceeded,
	})
}

// RecordUsage godoc
// @Summary Record token usage against a tenant's host-key quota
// @Description Internal, API-key-authenticated. Only meaningful when the
// prior Resolve's source was "host" -- fire-and-forget from the caller.
// @Tags AICredentials
// @Accept json
// @Success 204
// @Failure 400 {object} ErrorResponse
// @Router /internal/ai-credentials/usage [post]
func (handler *AICredentialHandler) RecordUsage(httpResponseWriter http.ResponseWriter, httpRequest *http.Request) {
	var body struct {
		TenantID     string `json:"tenant_id"`
		Provider     string `json:"provider"`
		InputTokens  int    `json:"input_tokens"`
		OutputTokens int    `json:"output_tokens"`
	}
	if err := json.NewDecoder(httpRequest.Body).Decode(&body); err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid request body")
		return
	}
	tenantID, err := uuid.Parse(body.TenantID)
	if err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid tenant_id")
		return
	}
	provider := body.Provider
	if provider == "" {
		provider = domainai.ProviderAnthropic
	}
	if err := handler.service.RecordUsage(httpRequest.Context(), tenantID, provider, body.InputTokens, body.OutputTokens); err != nil {
		log.Printf("ai-credentials: record usage failed for tenant %s: %v", tenantID, err)
		respondError(httpResponseWriter, http.StatusInternalServerError, "failed to record usage")
		return
	}
	httpResponseWriter.WriteHeader(http.StatusNoContent)
}

// ─── Tenant self-service ─────────────────────────────────────────────────────

// GetMyAICredential godoc
// @Summary Get the caller's own AI credential configuration status
// @Tags AICredentials
// @Security BearerAuth
// @Produce json
// @Success 200 {object} object{configured=bool,key_last4=string}
// @Router /ai-credentials [get]
func (handler *AICredentialHandler) GetMyAICredential(httpResponseWriter http.ResponseWriter, httpRequest *http.Request) {
	tenantID, ok := handler.callerTenantID(httpRequest)
	if !ok {
		respondError(httpResponseWriter, http.StatusBadRequest, "no tenant context for this account")
		return
	}
	status, err := handler.service.GetTenantStatus(httpRequest.Context(), tenantID, providerParam(httpRequest))
	if err != nil {
		log.Printf("ai-credentials: get tenant status failed for tenant %s: %v", tenantID, err)
		respondError(httpResponseWriter, http.StatusInternalServerError, "failed to load ai credential status")
		return
	}
	respondJSON(httpResponseWriter, http.StatusOK, statusResponse(status))
}

// SetMyAICredential godoc
// @Summary Set or rotate the caller's own AI provider key
// @Tags AICredentials
// @Security BearerAuth
// @Accept json
// @Success 204
// @Failure 400 {object} ErrorResponse
// @Router /ai-credentials [put]
func (handler *AICredentialHandler) SetMyAICredential(httpResponseWriter http.ResponseWriter, httpRequest *http.Request) {
	tenantID, ok := handler.callerTenantID(httpRequest)
	if !ok {
		respondError(httpResponseWriter, http.StatusBadRequest, "no tenant context for this account")
		return
	}
	var body struct {
		APIKey   string `json:"api_key"`
		Provider string `json:"provider"`
	}
	if err := json.NewDecoder(httpRequest.Body).Decode(&body); err != nil || body.APIKey == "" {
		respondError(httpResponseWriter, http.StatusBadRequest, "api_key is required")
		return
	}
	provider := body.Provider
	if provider == "" {
		provider = domainai.ProviderAnthropic
	}
	if err := handler.service.SetTenantKey(httpRequest.Context(), tenantID, provider, body.APIKey); err != nil {
		log.Printf("ai-credentials: set tenant key failed for tenant %s: %v", tenantID, err)
		respondError(httpResponseWriter, http.StatusInternalServerError, "failed to save ai credential")
		return
	}
	httpResponseWriter.WriteHeader(http.StatusNoContent)
}

// DeleteMyAICredential godoc
// @Summary Remove the caller's own AI provider key
// @Tags AICredentials
// @Security BearerAuth
// @Success 204
// @Router /ai-credentials [delete]
func (handler *AICredentialHandler) DeleteMyAICredential(httpResponseWriter http.ResponseWriter, httpRequest *http.Request) {
	tenantID, ok := handler.callerTenantID(httpRequest)
	if !ok {
		respondError(httpResponseWriter, http.StatusBadRequest, "no tenant context for this account")
		return
	}
	if err := handler.service.DeleteTenantKey(httpRequest.Context(), tenantID, providerParam(httpRequest)); err != nil {
		log.Printf("ai-credentials: delete tenant key failed for tenant %s: %v", tenantID, err)
		respondError(httpResponseWriter, http.StatusInternalServerError, "failed to remove ai credential")
		return
	}
	httpResponseWriter.WriteHeader(http.StatusNoContent)
}

// ─── Platform admin (host key) ───────────────────────────────────────────────

// GetHostAICredential godoc
// @Summary Get the platform/host AI credential configuration status
// @Tags AICredentials
// @Security BearerAuth
// @Produce json
// @Success 200 {object} object{configured=bool,key_last4=string,sharing_enabled=bool}
// @Router /admin/ai-credentials/host [get]
func (handler *AICredentialHandler) GetHostAICredential(httpResponseWriter http.ResponseWriter, httpRequest *http.Request) {
	status, err := handler.service.GetHostStatus(httpRequest.Context(), providerParam(httpRequest))
	if err != nil {
		log.Printf("ai-credentials: get host status failed: %v", err)
		respondError(httpResponseWriter, http.StatusInternalServerError, "failed to load host ai credential status")
		return
	}
	respondJSON(httpResponseWriter, http.StatusOK, statusResponse(status))
}

// SetHostAICredential godoc
// @Summary Set or rotate the platform/host AI provider key and sharing policy
// @Tags AICredentials
// @Security BearerAuth
// @Accept json
// @Success 204
// @Failure 400 {object} ErrorResponse
// @Router /admin/ai-credentials/host [put]
func (handler *AICredentialHandler) SetHostAICredential(httpResponseWriter http.ResponseWriter, httpRequest *http.Request) {
	var body struct {
		APIKey              string `json:"api_key"`
		Provider            string `json:"provider"`
		SharingEnabled      bool   `json:"sharing_enabled"`
		QuotaRequestsPerDay *int   `json:"quota_requests_per_day"`
		QuotaTokensPerMonth *int64 `json:"quota_tokens_per_month"`
	}
	if err := json.NewDecoder(httpRequest.Body).Decode(&body); err != nil || body.APIKey == "" {
		respondError(httpResponseWriter, http.StatusBadRequest, "api_key is required")
		return
	}
	provider := body.Provider
	if provider == "" {
		provider = domainai.ProviderAnthropic
	}
	if err := handler.service.SetHostKey(httpRequest.Context(), provider, body.APIKey, body.SharingEnabled, body.QuotaRequestsPerDay, body.QuotaTokensPerMonth); err != nil {
		log.Printf("ai-credentials: set host key failed: %v", err)
		respondError(httpResponseWriter, http.StatusInternalServerError, "failed to save host ai credential")
		return
	}
	httpResponseWriter.WriteHeader(http.StatusNoContent)
}
