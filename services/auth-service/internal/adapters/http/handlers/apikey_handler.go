package handlers

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/application/apikey"
)

type APIKeyHandler struct {
	service *apikey.Service
}

func NewAPIKeyHandler(service *apikey.Service) *APIKeyHandler {
	return &APIKeyHandler{service: service}
}

// CreateAPIKeyRequest represents the API key creation payload
type CreateAPIKeyRequest struct {
	Name      string   `json:"name" example:"Production API Key" validate:"required"`
	Scopes    []string `json:"scopes" example:"read:users,write:users"`
	ExpiresIn *int     `json:"expires_in,omitempty" example:"365"` // days
}

// CreateAPIKeyResponse represents the API key creation response
type CreateAPIKeyResponse struct {
	Key    string    `json:"key" example:"kop_example_0000000000000000"`
	Prefix string    `json:"prefix" example:"kop_example_"`
	ID     uuid.UUID `json:"id" example:"123e4567-e89b-12d3-a456-426614174000"`
}

// APIKeyDTO represents an API key data transfer object
type APIKeyDTO struct {
	ID         uuid.UUID  `json:"id" example:"123e4567-e89b-12d3-a456-426614174000"`
	Name       string     `json:"name" example:"Production API Key"`
	Prefix     string     `json:"prefix" example:"kop_example_"`
	Scopes     []string   `json:"scopes" example:"read:users,write:users"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
}

// CreateAPIKey godoc
// @Summary Create API Key
// @Description Create a new API key for the authenticated user
// @Tags API Keys
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param request body CreateAPIKeyRequest true "API key details"
// @Success 201 {object} SuccessResponse{data=CreateAPIKeyResponse} "API key created successfully"
// @Failure 400 {object} ErrorResponse "Invalid request"
// @Failure 401 {object} ErrorResponse "Unauthorized"
// @Router /apikeys [post]
func (handler *APIKeyHandler) CreateAPIKey(httpResponseWriter http.ResponseWriter, httpRequest *http.Request) {
	userIDStr := httpRequest.Context().Value(middleware.ContextKeyUserID).(string)
	userUUID, _ := uuid.Parse(userIDStr)

	var req struct {
		Name      string   `json:"name"`
		Scopes    []string `json:"scopes"`
		ExpiresIn *int     `json:"expires_in"` // days
	}

	if err := json.NewDecoder(httpRequest.Body).Decode(&req); err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid request body")
		return
	}

	createReq := apikey.CreateAPIKeyRequest{
		UserID: userUUID,
		Name:   req.Name,
		Scopes: req.Scopes,
	}

	if req.ExpiresIn != nil {
		expiresDuration := time.Duration(*req.ExpiresIn) * 24 * time.Hour
		createReq.ExpiresIn = &expiresDuration
	}

	result, err := handler.service.CreateAPIKey(httpRequest.Context(), createReq)
	if err != nil {
		respondError(httpResponseWriter, http.StatusInternalServerError, err.Error())
		return
	}

	respondJSON(httpResponseWriter, http.StatusCreated, SuccessResponse{
		Data:    result,
		Message: "API key created successfully. Save this key, it won't be shown again.",
	})
}

// ListAPIKeys godoc
// @Summary List API Keys
// @Description Get all API keys for the authenticated user
// @Tags API Keys
// @Accept json
// @Produce json
// @Security BearerAuth
// @Success 200 {array} APIKeyDTO "List of API keys"
// @Failure 401 {object} ErrorResponse "Unauthorized"
// @Router /apikeys [get]
func (handler *APIKeyHandler) ListAPIKeys(httpResponseWriter http.ResponseWriter, httpRequest *http.Request) {
	userIDStr := httpRequest.Context().Value(middleware.ContextKeyUserID).(string)
	userUUID, _ := uuid.Parse(userIDStr)

	keys, err := handler.service.ListAPIKeys(httpRequest.Context(), userUUID)
	if err != nil {
		respondError(httpResponseWriter, http.StatusInternalServerError, err.Error())
		return
	}

	// Never return the entity itself: it carries the key hash.
	out := make([]APIKeyDTO, 0, len(keys))
	for _, k := range keys {
		out = append(out, APIKeyDTO{ID: k.ID, Name: k.Name, Prefix: k.Prefix, Scopes: k.Scopes,
			LastUsedAt: k.LastUsedAt, ExpiresAt: k.ExpiresAt, CreatedAt: k.CreatedAt})
	}
	respondJSON(httpResponseWriter, http.StatusOK, out)
}

// RevokeAPIKey godoc
// @Summary Revoke API Key
// @Description Revoke an API key by ID
// @Tags API Keys
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param id path string true "API Key ID"
// @Success 200 {object} SuccessResponse "API key revoked successfully"
// @Failure 400 {object} ErrorResponse "Invalid key ID"
// @Failure 401 {object} ErrorResponse "Unauthorized"
// @Router /apikeys/{id} [delete]
func (handler *APIKeyHandler) RevokeAPIKey(httpResponseWriter http.ResponseWriter, httpRequest *http.Request) {
	keyID := chi.URLParam(httpRequest, "id")
	apiKeyUUID, err := uuid.Parse(keyID)
	if err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid key id")
		return
	}

	callerID, _ := uuid.Parse(httpRequest.Context().Value(middleware.ContextKeyUserID).(string))
	if err := handler.service.RevokeAPIKey(httpRequest.Context(), apiKeyUUID, callerID); err != nil {
		if errors.Is(err, apikey.ErrKeyNotOwned) {
			respondError(httpResponseWriter, http.StatusNotFound, "API key not found")
			return
		}
		respondError(httpResponseWriter, http.StatusInternalServerError, err.Error())
		return
	}

	respondJSON(httpResponseWriter, http.StatusOK, SuccessResponse{Message: "API key revoked successfully"})
}
