package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/primary/http/middleware"
)

// CloudSpaceOwners says which tenant owns a cloudspace: "" for one that
// belongs to the platform itself.
type CloudSpaceOwners interface {
	Owner(ctx context.Context, authHeader, cloudSpaceID string) (string, error)
}

var errCloudSpaceNotFound = errors.New("cloudspace not found")

// AuthServiceCloudSpaces reads the owner from auth-service's
// GET /cloudspaces/{id}, as the caller (a super admin may read any).
type AuthServiceCloudSpaces struct {
	baseURL string
	client  *http.Client
}

func NewAuthServiceCloudSpaces(baseURL string) *AuthServiceCloudSpaces {
	return &AuthServiceCloudSpaces{baseURL: strings.TrimRight(baseURL, "/"), client: &http.Client{Timeout: 10 * time.Second}}
}

func (a *AuthServiceCloudSpaces) Owner(ctx context.Context, authHeader, cloudSpaceID string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.baseURL+"/api/v1/cloudspaces/"+url.PathEscape(cloudSpaceID), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", authHeader)
	resp, err := a.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return "", errCloudSpaceNotFound
	}
	if resp.StatusCode >= 300 {
		return "", fmt.Errorf("auth-service returned %d", resp.StatusCode)
	}
	var body struct {
		Data struct {
			TenantID *string `json:"tenant_id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return "", fmt.Errorf("decoding auth-service response: %w", err)
	}
	if body.Data.TenantID == nil {
		return "", nil
	}
	return *body.Data.TenantID, nil
}

// createTenant is the tenant a new app belongs to. For a tenant's own users
// it's their tenant. A super admin belongs to no tenant: their app goes to
// the tenant that owns its cloudspace, so it's never saved without one, and
// a tenant they name (?acting_tenant=) must be that owner. A cloudspace with
// no owner belongs to the platform, and its apps have no tenant.
func (h *AppHandler) createTenant(w http.ResponseWriter, r *http.Request, cloudSpaceID string) (string, bool) {
	tenant := middleware.ActingTenantID(r)
	if middleware.GetUserType(r.Context()) != "super_admin" || h.cloudSpaces == nil {
		return tenant, true
	}
	owner, err := h.cloudSpaces.Owner(r.Context(), r.Header.Get("Authorization"), cloudSpaceID)
	switch {
	case errors.Is(err, errCloudSpaceNotFound):
		h.sendError(w, r, "That cloudspace wasn't found", http.StatusBadRequest)
		return "", false
	case err != nil:
		h.logger.Error("checking a cloudspace's tenant failed", zap.String("cloud_space_id", cloudSpaceID), zap.Error(err))
		h.sendError(w, r, "Couldn't check which tenant owns this cloudspace: try again", http.StatusBadGateway)
		return "", false
	case owner == "" && tenant != "":
		h.sendError(w, r, "That cloudspace belongs to the platform, not a tenant: choose no tenant for it", http.StatusBadRequest)
		return "", false
	case owner != "" && tenant != "" && owner != tenant:
		h.sendError(w, r, "That cloudspace belongs to another tenant", http.StatusBadRequest)
		return "", false
	}
	return owner, true
}
