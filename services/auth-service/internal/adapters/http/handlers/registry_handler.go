package handlers

import (
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	registryapp "github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/application/registry"
)

type RegistryHandler struct {
	service *registryapp.Service
}

func NewRegistryHandler(service *registryapp.Service) *RegistryHandler {
	return &RegistryHandler{service: service}
}

// Token godoc
// @Summary Docker Registry v2 token-auth realm
// @Description Issues a short-lived RS256 JWT scoped to exactly one
// tenant's own repository prefix in KubeOpera's self-hosted OCI registry,
// per the Docker Registry v2 token-auth spec. Never called directly by a
// browser -- a container runtime's docker/containerd client calls this
// automatically after the registry itself issues a WWW-Authenticate
// challenge.
// @Tags Registry
// @Produce json
// @Param service query string true "Registry service name"
// @Param scope query string false "repository:<name>:<actions>"
// @Success 200 {object} object{token=string,access_token=string,expires_in=int,issued_at=string}
// @Failure 401 {object} ErrorResponse
// @Router /v2/registry-token [get]
func (handler *RegistryHandler) Token(httpResponseWriter http.ResponseWriter, httpRequest *http.Request) {
	username, password, ok := httpRequest.BasicAuth()
	if !ok {
		httpResponseWriter.Header().Set("WWW-Authenticate", `Basic realm="kubeopera-registry"`)
		respondError(httpResponseWriter, http.StatusUnauthorized, "basic auth required")
		return
	}

	service := httpRequest.URL.Query().Get("service")
	// A request can legally carry multiple "scope" query parameters (see
	// application/registry.Service.IssueToken's own doc comment) --
	// Query()["scope"] returns every occurrence, not just the first.
	scopes := httpRequest.URL.Query()["scope"]

	token, expiresAt, err := handler.service.IssueToken(httpRequest.Context(), username, password, service, scopes)
	if err != nil {
		httpResponseWriter.Header().Set("WWW-Authenticate", `Basic realm="kubeopera-registry"`)
		respondDomainError(httpResponseWriter, err)
		return
	}

	respondJSON(httpResponseWriter, http.StatusOK, map[string]interface{}{
		"token":        token,
		"access_token": token,
		"expires_in":   int(time.Until(expiresAt).Seconds()),
		"issued_at":    time.Now().UTC().Format("2006-01-02T15:04:05.000000Z"),
	})
}

// ProvisionCredentials godoc
// @Summary Provision a tenant's self-hosted-registry credentials
// @Description Idempotent: generates push+pull Basic-auth credential pairs
// for a tenant on first call; a second call for an already-provisioned
// tenant returns already_existed=true and no plaintext (the secret is
// only ever returned once, at creation). Internal, API-key-authenticated
// -- called by kubeopera-api only, never a browser.
// @Tags Registry
// @Produce json
// @Param tenantID path string true "Tenant ID"
// @Success 200 {object} object{already_existed=bool,push_username=string,push_password=string,pull_username=string,pull_password=string}
// @Failure 400 {object} ErrorResponse
// @Router /internal/registry-credentials/{tenantID} [post]
func (handler *RegistryHandler) ProvisionCredentials(httpResponseWriter http.ResponseWriter, httpRequest *http.Request) {
	tenantIDParam := chi.URLParam(httpRequest, "tenantID")
	tenantID, err := uuid.Parse(tenantIDParam)
	if err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid tenant id")
		return
	}

	result, err := handler.service.ProvisionCredentials(httpRequest.Context(), tenantID)
	if err != nil {
		respondError(httpResponseWriter, http.StatusInternalServerError, "failed to provision registry credentials")
		return
	}

	respondJSON(httpResponseWriter, http.StatusOK, map[string]interface{}{
		"already_existed": result.AlreadyExisted,
		"push_username":   result.PushUsername,
		"push_password":   result.PushPassword,
		"pull_username":   result.PullUsername,
		"pull_password":   result.PullPassword,
	})
}
