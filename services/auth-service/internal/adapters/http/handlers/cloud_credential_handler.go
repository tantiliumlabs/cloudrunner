package handlers

import (
	"encoding/json"
	"log"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	cloudcredentialapp "github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/application/cloudcredential"
	domaincloud "github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/cloudcredential"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
)

type CloudCredentialHandler struct {
	service *cloudcredentialapp.Service
}

func NewCloudCredentialHandler(service *cloudcredentialapp.Service) *CloudCredentialHandler {
	return &CloudCredentialHandler{service: service}
}

func statusToResponse(status *cloudcredentialapp.Status) map[string]interface{} {
	return map[string]interface{}{
		"id":              status.ID,
		"provider":        status.Provider,
		"credential_type": status.CredentialType,
		"label":           status.Label,
		"key_last4":       status.KeyLast4,
	}
}

// ─── Platform admin (super_admin only) ───────────────────────────────────────

// ListCloudCredentials godoc
// @Summary List platform cloud-provider credentials
// @Tags CloudCredentials
// @Security BearerAuth
// @Produce json
// @Param provider query string false "Filter by provider"
// @Success 200 {array} object{id=string,provider=string,credential_type=string,label=string,key_last4=string}
// @Router /admin/cloud-credentials [get]
func (handler *CloudCredentialHandler) ListCloudCredentials(httpResponseWriter http.ResponseWriter, httpRequest *http.Request) {
	statuses, err := handler.service.List(httpRequest.Context(), httpRequest.URL.Query().Get("provider"))
	if err != nil {
		log.Printf("cloud-credentials: list failed: %v", err)
		respondError(httpResponseWriter, http.StatusInternalServerError, "failed to list cloud credentials")
		return
	}
	responses := make([]map[string]interface{}, 0, len(statuses))
	for _, status := range statuses {
		responses = append(responses, statusToResponse(status))
	}
	respondJSON(httpResponseWriter, http.StatusOK, responses)
}

// CreateCloudCredential godoc
// @Summary Store a new platform cloud-provider credential
// @Tags CloudCredentials
// @Security BearerAuth
// @Accept json
// @Produce json
// @Success 201 {object} object{id=string,provider=string,credential_type=string,label=string,key_last4=string}
// @Failure 400 {object} ErrorResponse
// @Router /admin/cloud-credentials [post]
func (handler *CloudCredentialHandler) CreateCloudCredential(httpResponseWriter http.ResponseWriter, httpRequest *http.Request) {
	var body struct {
		Provider        string `json:"provider"`
		CredentialType  string `json:"credential_type"`
		Label           string `json:"label"`
		AccessKeyID     string `json:"access_key_id"`
		SecretAccessKey string `json:"secret_access_key"`
		RoleARN         string `json:"role_arn"`
		ExternalID      string `json:"external_id"`
	}
	if err := json.NewDecoder(httpRequest.Body).Decode(&body); err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid request body")
		return
	}
	if body.Provider == "" || body.Label == "" {
		respondError(httpResponseWriter, http.StatusBadRequest, "provider and label are required")
		return
	}
	switch body.CredentialType {
	case domaincloud.CredentialTypeAccessKey:
		if body.AccessKeyID == "" || body.SecretAccessKey == "" {
			respondError(httpResponseWriter, http.StatusBadRequest, "access_key_id and secret_access_key are required for credential_type=access_key")
			return
		}
	case domaincloud.CredentialTypeAssumeRole:
		if body.RoleARN == "" {
			respondError(httpResponseWriter, http.StatusBadRequest, "role_arn is required for credential_type=assume_role")
			return
		}
	default:
		respondError(httpResponseWriter, http.StatusBadRequest, "credential_type must be access_key or assume_role")
		return
	}

	status, err := handler.service.Create(httpRequest.Context(), body.Provider, body.CredentialType, body.Label, cloudcredentialapp.Payload{
		AccessKeyID:     body.AccessKeyID,
		SecretAccessKey: body.SecretAccessKey,
		RoleARN:         body.RoleARN,
		ExternalID:      body.ExternalID,
	})
	if err != nil {
		log.Printf("cloud-credentials: create failed: %v", err)
		respondError(httpResponseWriter, http.StatusInternalServerError, "failed to save cloud credential")
		return
	}
	respondJSON(httpResponseWriter, http.StatusCreated, statusToResponse(status))
}

// DeleteCloudCredential godoc
// @Summary Remove a platform cloud-provider credential
// @Tags CloudCredentials
// @Security BearerAuth
// @Success 204
// @Failure 400 {object} ErrorResponse
// @Router /admin/cloud-credentials/{id} [delete]
func (handler *CloudCredentialHandler) DeleteCloudCredential(httpResponseWriter http.ResponseWriter, httpRequest *http.Request) {
	id, err := uuid.Parse(chi.URLParam(httpRequest, "id"))
	if err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid credential id")
		return
	}
	if err := handler.service.Delete(httpRequest.Context(), id); err != nil {
		log.Printf("cloud-credentials: delete failed for %s: %v", id, err)
		respondError(httpResponseWriter, http.StatusInternalServerError, "failed to remove cloud credential")
		return
	}
	httpResponseWriter.WriteHeader(http.StatusNoContent)
}

// ─── Internal (API-key authenticated -- called by cluster-provisioner only) ────

// ResolveCloudCredential godoc
// @Summary Resolve the decrypted payload for a stored cloud credential
// @Description Internal, API-key-authenticated. Called by cluster-provisioner
// @Description immediately before starting a Terraform Job for a given cluster.
// @Tags CloudCredentials
// @Produce json
// @Success 200 {object} object{access_key_id=string,secret_access_key=string,role_arn=string,external_id=string}
// @Failure 404 {object} ErrorResponse
// @Router /internal/cloud-credentials/{id}/resolve [get]
func (handler *CloudCredentialHandler) ResolveCloudCredential(httpResponseWriter http.ResponseWriter, httpRequest *http.Request) {
	id, err := uuid.Parse(chi.URLParam(httpRequest, "id"))
	if err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid credential id")
		return
	}
	payload, err := handler.service.Resolve(httpRequest.Context(), id)
	if err != nil {
		if err == ports.ErrCloudCredentialNotFound {
			respondError(httpResponseWriter, http.StatusNotFound, "cloud credential not found")
			return
		}
		log.Printf("cloud-credentials: resolve failed for %s: %v", id, err)
		respondError(httpResponseWriter, http.StatusInternalServerError, "failed to resolve cloud credential")
		return
	}
	respondJSON(httpResponseWriter, http.StatusOK, map[string]interface{}{
		"access_key_id":     payload.AccessKeyID,
		"secret_access_key": payload.SecretAccessKey,
		"role_arn":          payload.RoleARN,
		"external_id":       payload.ExternalID,
	})
}
