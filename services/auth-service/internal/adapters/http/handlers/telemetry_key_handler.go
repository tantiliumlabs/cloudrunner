package handlers

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/adapters/http/middleware"
	telemetrykeyapp "github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/application/telemetrykey"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/telemetrykey"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
)

// TelemetryKeyHandler manages a tenant's telemetry ingest keys. Any member
// of the tenant may list them; creating and revoking needs the tenant's
// "Tenant Admin" role. A Super Admin has no tenant of their own and names
// one with ?tenant_id=. tracing-gateway checks keys through Introspect.
type TelemetryKeyHandler struct {
	service  *telemetrykeyapp.Service
	userRepo ports.UserRepository
}

func NewTelemetryKeyHandler(service *telemetrykeyapp.Service, userRepo ports.UserRepository) *TelemetryKeyHandler {
	return &TelemetryKeyHandler{service: service, userRepo: userRepo}
}

// tenantFor resolves which tenant the caller acts on, and whether they may
// change its keys.
func (h *TelemetryKeyHandler) tenantFor(r *http.Request) (tenantID uuid.UUID, canManage bool, ok bool) {
	roles, _ := r.Context().Value(middleware.ContextKeyRoles).([]string)
	if hasRole(roles, "Super Admin") {
		id, err := uuid.Parse(r.URL.Query().Get("tenant_id"))
		if err != nil {
			return uuid.Nil, false, false
		}
		return id, true, true
	}
	callerID, err := uuid.Parse(stringFromContext(r, middleware.ContextKeyUserID))
	if err != nil {
		return uuid.Nil, false, false
	}
	u, err := h.userRepo.GetByID(r.Context(), callerID)
	if err != nil || u.TenantID == nil {
		return uuid.Nil, false, false
	}
	return *u.TenantID, hasRole(roles, "Tenant Admin"), true
}

func stringFromContext(r *http.Request, key middleware.ContextKey) string {
	v, _ := r.Context().Value(key).(string)
	return v
}

// List godoc
// @Summary List the tenant's telemetry ingest keys
// @Tags TelemetryKeys
// @Security BearerAuth
// @Param tenant_id query string false "Super Admin only: the tenant to act on"
// @Success 200 {array} telemetrykey.Key
// @Router /api/v1/telemetry/ingest-keys [get]
func (h *TelemetryKeyHandler) List(w http.ResponseWriter, r *http.Request) {
	tenantID, _, ok := h.tenantFor(r)
	if !ok {
		respondError(w, http.StatusForbidden, "no tenant context (Super Admin: pass tenant_id)")
		return
	}
	keys, err := h.service.List(r.Context(), tenantID)
	if err != nil {
		log.Printf("telemetry keys: list for tenant %s: %v", tenantID, err)
		respondError(w, http.StatusInternalServerError, "failed to list ingest keys")
		return
	}
	respondJSON(w, http.StatusOK, keys)
}

// createdIngestKey is Create's response: the key itself, shown this once,
// and the stored record.
type createdIngestKey struct {
	Key       string            `json:"key"`
	IngestKey *telemetrykey.Key `json:"ingest_key"`
}

// Create godoc
// @Summary Create a telemetry ingest key (Tenant Admin)
// @Description Returns the key once. It authenticates OTLP trace ingest at tracing-gateway and nothing else.
// @Tags TelemetryKeys
// @Security BearerAuth
// @Accept json
// @Param tenant_id query string false "Super Admin only: the tenant to act on"
// @Success 201 {object} createdIngestKey
// @Router /api/v1/telemetry/ingest-keys [post]
func (h *TelemetryKeyHandler) Create(w http.ResponseWriter, r *http.Request) {
	tenantID, canManage, ok := h.tenantFor(r)
	if !ok {
		respondError(w, http.StatusForbidden, "no tenant context (Super Admin: pass tenant_id)")
		return
	}
	if !canManage {
		respondError(w, http.StatusForbidden, "only a Tenant Admin can create ingest keys")
		return
	}
	var body struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body); err != nil {
		respondError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	var createdBy *uuid.UUID
	if id, err := uuid.Parse(stringFromContext(r, middleware.ContextKeyUserID)); err == nil {
		createdBy = &id
	}
	plaintext, key, err := h.service.Create(r.Context(), tenantID, body.Name, createdBy)
	switch {
	case errors.Is(err, telemetrykeyapp.ErrInvalidName), errors.Is(err, telemetrykeyapp.ErrTooManyKeys):
		respondError(w, http.StatusBadRequest, err.Error())
		return
	case err != nil:
		log.Printf("telemetry keys: create for tenant %s: %v", tenantID, err)
		respondError(w, http.StatusInternalServerError, "failed to create ingest key")
		return
	}
	respondJSON(w, http.StatusCreated, createdIngestKey{Key: plaintext, IngestKey: key})
}

// Revoke godoc
// @Summary Revoke a telemetry ingest key (Tenant Admin)
// @Tags TelemetryKeys
// @Security BearerAuth
// @Param id path string true "Key ID"
// @Param tenant_id query string false "Super Admin only: the tenant to act on"
// @Success 204
// @Router /api/v1/telemetry/ingest-keys/{id} [delete]
func (h *TelemetryKeyHandler) Revoke(w http.ResponseWriter, r *http.Request) {
	tenantID, canManage, ok := h.tenantFor(r)
	if !ok {
		respondError(w, http.StatusForbidden, "no tenant context (Super Admin: pass tenant_id)")
		return
	}
	if !canManage {
		respondError(w, http.StatusForbidden, "only a Tenant Admin can revoke ingest keys")
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		respondError(w, http.StatusBadRequest, "invalid key id")
		return
	}
	if err := h.service.Revoke(r.Context(), tenantID, id); err != nil {
		if errors.Is(err, ports.ErrTelemetryKeyNotFound) {
			respondError(w, http.StatusNotFound, "ingest key not found")
			return
		}
		log.Printf("telemetry keys: revoke %s for tenant %s: %v", id, tenantID, err)
		respondError(w, http.StatusInternalServerError, "failed to revoke ingest key")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Introspect godoc
// @Summary Check a telemetry ingest key (internal)
// @Description Trusted callers only (tracing-gateway). 200 with the key's tenant and signals, or 404.
// @Tags TelemetryKeys
// @Accept json
// @Success 200 {object} object{tenant_id=string,key_id=string,signals=[]string}
// @Failure 404 {object} ErrorResponse
// @Router /internal/telemetry/ingest-keys/introspect [post]
func (h *TelemetryKeyHandler) Introspect(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Key string `json:"key"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body); err != nil {
		respondError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	key, err := h.service.Introspect(r.Context(), body.Key)
	if err != nil {
		if errors.Is(err, ports.ErrTelemetryKeyNotFound) {
			respondError(w, http.StatusNotFound, "unknown or revoked key")
			return
		}
		log.Printf("telemetry keys: introspect: %v", err)
		respondError(w, http.StatusInternalServerError, "failed to check key")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"tenant_id": key.TenantID, "key_id": key.ID, "signals": key.Signals})
}
