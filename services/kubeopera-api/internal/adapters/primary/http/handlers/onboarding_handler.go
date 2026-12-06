package handlers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/render"
	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/primary/http/middleware"
)

type OnboardingHandler struct {
	authServiceURL string
	httpClient     *http.Client
	logger         *zap.Logger
}

func NewOnboardingHandler(authServiceURL string, logger *zap.Logger) *OnboardingHandler {
	return &OnboardingHandler{
		authServiceURL: strings.TrimRight(authServiceURL, "/"),
		httpClient:     &http.Client{Timeout: 15 * time.Second},
		logger:         logger,
	}
}

type ProvisionResponse struct {
	CloudSpaceID string `json:"cloud_space_id"`
	SpaceName    string `json:"space_name"`
	Status       string `json:"status"`
	Message      string `json:"message"`
}

// Provision godoc
// @Summary Provision a default CloudSpace for a new customer
// @Description Called after email verification to set up the tenant's isolated workspace.
// Provision only ever creates/returns the caller's tenant's single DEFAULT CloudSpace (idempotent
// bootstrap on first login). It is NOT a general "create a CloudSpace" API — additional
// CloudSpaces are created via POST /api/v1/cloudspaces (see cloudspace_handler.go in
// auth-service), which the frontend's "New Space" button calls directly.
// @Tags Onboarding
// @Security BearerAuth
// @Produce json
// @Success 200 {object} ProvisionResponse
// @Router /onboarding/provision [post]
func (h *OnboardingHandler) Provision(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	userType := middleware.GetUserType(r.Context())

	if userID == "" {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}

	// SuperAdmin doesn't get a CloudSpace
	if userType == "super_admin" {
		http.Error(w, "SuperAdmin users do not require CloudSpace provisioning", http.StatusBadRequest)
		return
	}

	// Idempotency: every Customer's JWT tenant_id claim is non-empty from
	// the moment they sign up (it's their real Tenant ID now, not a
	// borrowed CloudSpace ID), so "claim present" can no longer stand in
	// for "already provisioned" the way it used to. Ask auth-service
	// directly whether the caller's tenant already has a default
	// CloudSpace instead.
	existingID, err := h.findDefaultCloudSpace(r.Header.Get("Authorization"))
	if err != nil {
		h.logger.Error("failed to check for an existing default cloudspace", zap.Error(err))
		http.Error(w, "Failed to provision workspace", http.StatusInternalServerError)
		return
	}
	if existingID != "" {
		render.JSON(w, r, ProvisionResponse{
			CloudSpaceID: existingID,
			Status:       "active",
			Message:      "cloudspace already provisioned",
		})
		return
	}

	// Derive a space name from the user ID (auth-service will use full profile)
	spaceName := fmt.Sprintf("space-%s", userID[:8])

	// 1. Create CloudSpace in auth-service -- unchanged: it already never
	// sends an owner/tenant ID, auth-service derives the parent tenant
	// from the caller's own JWT/User row server-side.
	csID, err := h.createCloudSpace(r.Header.Get("Authorization"), spaceName)
	if err != nil {
		h.logger.Error("failed to create cloudspace in auth-service", zap.Error(err))
		http.Error(w, "Failed to provision workspace", http.StatusInternalServerError)
		return
	}

	// 2. Mark it as the tenant's default
	if err := h.setDefaultCloudSpace(r.Header.Get("Authorization"), csID); err != nil {
		h.logger.Error("failed to set cloudspace as tenant default", zap.Error(err))
		// Non-fatal: space was created, default-flagging failed — user can retry
	}

	render.JSON(w, r, ProvisionResponse{
		CloudSpaceID: csID,
		SpaceName:    spaceName,
		Status:       "provisioning",
		Message:      "cloudspace provisioned successfully",
	})
}

// findDefaultCloudSpace lists the caller's own tenant's CloudSpaces
// (auth-service's List filters this server-side from the JWT) and returns
// the one flagged is_default, or "" if none exists yet.
func (h *OnboardingHandler) findDefaultCloudSpace(authHeader string) (string, error) {
	req, err := http.NewRequest(http.MethodGet, h.authServiceURL+"/api/v1/cloudspaces", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", authHeader)

	resp, err := h.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		return "", fmt.Errorf("auth-service returned %d", resp.StatusCode)
	}

	var result struct {
		Data []struct {
			SpaceID   string `json:"space_id"`
			IsDefault bool   `json:"is_default"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return "", err
	}
	for _, cs := range result.Data {
		if cs.IsDefault {
			return cs.SpaceID, nil
		}
	}
	return "", nil
}

func (h *OnboardingHandler) createCloudSpace(authHeader, spaceName string) (string, error) {
	body, _ := json.Marshal(map[string]interface{}{
		"space_name": spaceName,
		"cpu":        4,
		"memory":     8192,
	})

	req, err := http.NewRequest(http.MethodPost, h.authServiceURL+"/api/v1/cloudspaces", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", authHeader)

	resp, err := h.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		return "", fmt.Errorf("auth-service returned %d", resp.StatusCode)
	}

	var result struct {
		Data struct {
			SpaceID string `json:"space_id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return "", err
	}
	return result.Data.SpaceID, nil
}

// setDefaultCloudSpace marks cloudSpaceID as its tenant's default via
// auth-service's POST /cloudspaces/{id}/default -- "default" is a
// tenant-shared concept now, not per-user, so this no longer needs a
// userID at all (unlike the retired POST /users/{id}/cloudspace).
func (h *OnboardingHandler) setDefaultCloudSpace(authHeader, cloudSpaceID string) error {
	req, err := http.NewRequest(http.MethodPost,
		fmt.Sprintf("%s/api/v1/cloudspaces/%s/default", h.authServiceURL, cloudSpaceID), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", authHeader)

	resp, err := h.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		return fmt.Errorf("auth-service set-default returned %d", resp.StatusCode)
	}
	return nil
}
