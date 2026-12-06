package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/adapters/http/entitlements"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/cloudspace"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
)

type CloudSpaceHandler struct {
	cloudRepo       ports.CloudSpaceRepository
	appRepo         ports.AppRepository
	userRepo        ports.UserRepository
	kubeoperaAPIURL string
	httpClient      *http.Client
	entitlements    *entitlements.Client
}

func NewCloudSpaceHandler(cloudRepo ports.CloudSpaceRepository, appRepo ports.AppRepository, userRepo ports.UserRepository, kubeoperaAPIURL string) *CloudSpaceHandler {
	return &CloudSpaceHandler{
		cloudRepo:       cloudRepo,
		appRepo:         appRepo,
		userRepo:        userRepo,
		kubeoperaAPIURL: strings.TrimRight(kubeoperaAPIURL, "/"),
		httpClient:      &http.Client{Timeout: 10 * time.Second},
	}
}

// callerTenantID looks up the caller's own tenant_id directly from their
// User row (not a JWT claim -- a fresh DB read is the more robust source
// of truth, and doesn't depend on the claim's provenance). Returns nil if
// the caller has no tenant (e.g. Super Admin) or can't be resolved.
// WithEntitlements enables plan-limit enforcement on Create.
func (handler *CloudSpaceHandler) WithEntitlements(client *entitlements.Client) *CloudSpaceHandler {
	handler.entitlements = client
	return handler
}

func (handler *CloudSpaceHandler) callerTenantID(r *http.Request) *uuid.UUID {
	callerUserIDStr, _ := r.Context().Value(middleware.ContextKeyUserID).(string)
	callerUUID, err := uuid.Parse(callerUserIDStr)
	if err != nil {
		return nil
	}
	callerUser, err := handler.userRepo.GetByID(r.Context(), callerUUID)
	if err != nil {
		return nil
	}
	return callerUser.TenantID
}

// isSameTenantOrSuperAdmin checks whether the caller may read this
// CloudSpace: Super Admin, or any user in the same tenant. kubeopera-api's
// verifyCloudSpaceOwnership gates every vCluster operation behind Get, so
// Get is the one place tenant membership -- not just admin status -- must
// be enough.
func (handler *CloudSpaceHandler) isSameTenantOrSuperAdmin(r *http.Request, space *cloudspace.CloudSpace) bool {
	callerRoles, _ := r.Context().Value(middleware.ContextKeyRoles).([]string)
	if hasRole(callerRoles, "Super Admin") {
		return true
	}
	callerTenant := handler.callerTenantID(r)
	return callerTenant != nil && space.TenantID != nil && *callerTenant == *space.TenantID
}

// isTenantAdminOrSuperAdmin checks whether the caller may manage this
// CloudSpace (rename, quota, delete) -- Super Admin, or a "Tenant Admin"
// of the same tenant this CloudSpace belongs to.
func (handler *CloudSpaceHandler) isTenantAdminOrSuperAdmin(r *http.Request, space *cloudspace.CloudSpace) bool {
	callerRoles, _ := r.Context().Value(middleware.ContextKeyRoles).([]string)
	if hasRole(callerRoles, "Super Admin") {
		return true
	}
	if !hasRole(callerRoles, "Tenant Admin") {
		return false
	}
	callerTenant := handler.callerTenantID(r)
	return callerTenant != nil && space.TenantID != nil && *callerTenant == *space.TenantID
}

// SetDefault godoc
// @Summary Mark a CloudSpace as the caller's tenant's default
// @Description "Default" is a shared, tenant-wide concept now (not per-user) -- setting one CloudSpace default within a tenant unsets any other. Low-stakes UX toggle, open to any same-tenant member (or Super Admin), not just a Tenant Admin.
// @Tags Cloudspaces
// @Security BearerAuth
// @Produce json
// @Param id path string true "Cloudspace ID"
// @Success 200 {object} SuccessResponse "Default set"
// @Failure 400 {object} ErrorResponse "Cloudspace has no tenant"
// @Failure 403 {object} ErrorResponse "Not a member of this cloudspace's tenant"
// @Router /cloudspaces/{id}/default [post]
func (handler *CloudSpaceHandler) SetDefault(w http.ResponseWriter, r *http.Request) {
	cloudSpaceUUID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		respondError(w, http.StatusBadRequest, "invalid cloudspace ID")
		return
	}

	space, err := handler.cloudRepo.GetByID(r.Context(), cloudSpaceUUID)
	if err != nil {
		respondDomainError(w, err)
		return
	}
	if space.TenantID == nil {
		respondError(w, http.StatusBadRequest, "this cloudspace has no tenant to be the default within")
		return
	}

	callerRoles, _ := r.Context().Value(middleware.ContextKeyRoles).([]string)
	if !hasRole(callerRoles, "Super Admin") {
		callerUserIDStr, _ := r.Context().Value(middleware.ContextKeyUserID).(string)
		callerUUID, err := uuid.Parse(callerUserIDStr)
		if err != nil {
			respondError(w, http.StatusUnauthorized, "invalid caller identity")
			return
		}
		callerUser, err := handler.userRepo.GetByID(r.Context(), callerUUID)
		if err != nil || callerUser.TenantID == nil || *callerUser.TenantID != *space.TenantID {
			respondError(w, http.StatusForbidden, "insufficient permissions")
			return
		}
	}

	if err := handler.cloudRepo.SetDefault(r.Context(), cloudSpaceUUID, *space.TenantID); err != nil {
		respondDomainError(w, err)
		return
	}

	respondJSON(w, http.StatusOK, SuccessResponse{Message: "default cloudspace set successfully"})
}

// Create godoc
// @Summary Create cloudspace
// @Description Create a new cloudspace
// @Tags Cloudspaces
// @Security BearerAuth
// @Accept json
// @Produce json
// @Param request body object{space_name=string,cpu=int,memory=int,provider=string,region=string,budget_cap_cents=int,budget_currency=string,budget_mode=string,budget_alert_pcts=[]int} true "Cloudspace create payload; every settings field is optional"
// @Success 201 {object} SuccessResponse{data=cloudspace.CloudSpace} "Cloudspace created successfully"
// @Failure 400 {object} ErrorResponse "Invalid request"
// @Failure 401 {object} ErrorResponse "Unauthorized"
// @Failure 409 {object} ErrorResponse "Resource already exists"
// @Router /cloudspaces [post]
func (handler *CloudSpaceHandler) Create(httpResponseWriter http.ResponseWriter, httpRequestReader *http.Request) {
	var req struct {
		SpaceName string `json:"space_name"`
		CPU       int    `json:"cpu"`
		Memory    int    `json:"memory"`
		cloudspace.SettingsPatch
	}
	if err := json.NewDecoder(httpRequestReader.Body).Decode(&req); err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.SpaceName == "" {
		respondError(httpResponseWriter, http.StatusBadRequest, "space_name is required")
		return
	}
	// Validate settings before the plan check so a bad request never counts
	// against the tenant's usage.
	if req.CPU < 0 || req.Memory < 0 {
		respondError(httpResponseWriter, http.StatusBadRequest, "cpu and memory can't be negative")
		return
	}
	settings := &cloudspace.CloudSpace{}
	settings.ApplyDefaults()
	if err := req.SettingsPatch.Apply(settings); err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, err.Error())
		return
	}

	callerUserIDStr, _ := httpRequestReader.Context().Value(middleware.ContextKeyUserID).(string)
	callerUUID, err := uuid.Parse(callerUserIDStr)
	if err != nil {
		respondError(httpResponseWriter, http.StatusUnauthorized, "invalid caller identity")
		return
	}

	callerTenant := handler.callerTenantID(httpRequestReader)
	if callerTenant == nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "caller has no tenant to create a cloudspace under")
		return
	}

	allowed, reportUsage := allowedByPlan(httpResponseWriter, httpRequestReader, handler.entitlements, *callerTenant, entitlements.ResourceCloudSpaces,
		func() (int, error) {
			return handler.cloudRepo.CountByTenantID(httpRequestReader.Context(), *callerTenant)
		})
	if !allowed {
		return
	}

	cloudSpace := settings
	cloudSpace.SpaceName = req.SpaceName
	cloudSpace.CPU = req.CPU
	cloudSpace.Memory = req.Memory
	cloudSpace.CreatedByUserID = &callerUUID
	cloudSpace.TenantID = callerTenant

	if err := handler.cloudRepo.Create(httpRequestReader.Context(), cloudSpace); err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}
	reportUsage()

	respondJSON(httpResponseWriter, http.StatusCreated, SuccessResponse{Message: "cloudspace created successfully", Data: cloudSpace})
}

// Get godoc
// @Summary Get cloudspace
// @Description Get a cloudspace by ID
// @Tags Cloudspaces
// @Security BearerAuth
// @Produce json
// @Param id path string true "Cloudspace ID"
// @Success 200 {object} SuccessResponse{data=cloudspace.CloudSpace} "Cloudspace"
// @Failure 400 {object} ErrorResponse "Invalid cloudspace ID"
// @Failure 401 {object} ErrorResponse "Unauthorized"
// @Failure 404 {object} ErrorResponse "Cloudspace not found"
// @Router /cloudspaces/{id} [get]
func (handler *CloudSpaceHandler) Get(httpResponseWriter http.ResponseWriter, httpRequestReader *http.Request) {
	cloudSpaceIDParam := chi.URLParam(httpRequestReader, "id")
	cloudSpaceUUID, err := uuid.Parse(cloudSpaceIDParam)
	if err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid cloudspace ID")
		return
	}

	cloudSpace, err := handler.cloudRepo.GetByID(httpRequestReader.Context(), cloudSpaceUUID)
	if err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}

	if !handler.isSameTenantOrSuperAdmin(httpRequestReader, cloudSpace) {
		respondError(httpResponseWriter, http.StatusForbidden, "insufficient permissions")
		return
	}

	respondJSON(httpResponseWriter, http.StatusOK, SuccessResponse{Data: cloudSpace})
}

// List godoc
// @Summary List cloudspaces
// @Description List cloudspaces with pagination
// @Tags Cloudspaces
// @Security BearerAuth
// @Produce json
// @Param limit query int false "Limit" default(100)
// @Param offset query int false "Offset" default(0)
// @Success 200 {object} SuccessResponse{data=[]cloudspace.CloudSpace} "Cloudspaces"
// @Failure 401 {object} ErrorResponse "Unauthorized"
// @Router /cloudspaces [get]
func (handler *CloudSpaceHandler) List(httpResponseWriter http.ResponseWriter, httpRequestReader *http.Request) {
	limit := 100
	offset := 0
	if limitQueryValue := httpRequestReader.URL.Query().Get("limit"); limitQueryValue != "" {
		if parsedLimit, err := strconv.Atoi(limitQueryValue); err == nil && parsedLimit > 0 {
			limit = parsedLimit
		}
	}
	if offsetQueryValue := httpRequestReader.URL.Query().Get("offset"); offsetQueryValue != "" {
		if parsedOffset, err := strconv.Atoi(offsetQueryValue); err == nil && parsedOffset >= 0 {
			offset = parsedOffset
		}
	}

	callerRoles, _ := httpRequestReader.Context().Value(middleware.ContextKeyRoles).([]string)

	var spaces []*cloudspace.CloudSpace
	var err error
	if hasRole(callerRoles, "Super Admin") {
		spaces, err = handler.cloudRepo.List(httpRequestReader.Context(), limit, offset)
	} else {
		callerTenant := handler.callerTenantID(httpRequestReader)
		if callerTenant == nil {
			respondError(httpResponseWriter, http.StatusUnauthorized, "invalid caller identity")
			return
		}
		spaces, err = handler.cloudRepo.ListByTenantID(httpRequestReader.Context(), *callerTenant, limit, offset)
	}
	if err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}

	respondJSON(httpResponseWriter, http.StatusOK, SuccessResponse{Data: spaces})
}

// Update godoc
// @Summary Update cloudspace
// @Description Update a cloudspace by ID
// @Tags Cloudspaces
// @Security BearerAuth
// @Accept json
// @Produce json
// @Param id path string true "Cloudspace ID"
// @Param request body object{space_name=string,cpu=int,memory=int,provider=string,region=string,budget_cap_cents=int,clear_budget_cap=bool,budget_currency=string,budget_mode=string,budget_alert_pcts=[]int,report_hourly_rate_cents=int,report_manual_incident_minutes=int,report_manual_deploy_minutes=int} true "Cloudspace update payload; omitted fields are left unchanged"
// @Success 200 {object} SuccessResponse{data=cloudspace.CloudSpace,message=string} "Cloudspace updated successfully"
// @Failure 400 {object} ErrorResponse "Invalid request"
// @Failure 401 {object} ErrorResponse "Unauthorized"
// @Failure 404 {object} ErrorResponse "Cloudspace not found"
// @Router /cloudspaces/{id} [put]
func (handler *CloudSpaceHandler) Update(httpResponseWriter http.ResponseWriter, httpRequestReader *http.Request) {
	cloudSpaceIDParam := chi.URLParam(httpRequestReader, "id")
	cloudSpaceUUID, err := uuid.Parse(cloudSpaceIDParam)
	if err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid cloudspace ID")
		return
	}

	var req struct {
		SpaceName *string `json:"space_name"`
		CPU       *int    `json:"cpu"`
		Memory    *int    `json:"memory"`
		cloudspace.SettingsPatch
	}
	if err := json.NewDecoder(httpRequestReader.Body).Decode(&req); err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid request body")
		return
	}

	cloudSpace, err := handler.cloudRepo.GetByID(httpRequestReader.Context(), cloudSpaceUUID)
	if err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}

	if !handler.isTenantAdminOrSuperAdmin(httpRequestReader, cloudSpace) {
		respondError(httpResponseWriter, http.StatusForbidden, "insufficient permissions")
		return
	}

	if req.SpaceName != nil {
		cloudSpace.SpaceName = *req.SpaceName
	}
	// CPU/Memory: 0 means "unset" -- the CloudSpace's environments aren't
	// bounded by anything here. A non-zero value caps all its environments
	// together, which kubeopera-api enforces when one is created or resized
	// (see checkCloudSpaceCapacity).
	if (req.CPU != nil && *req.CPU < 0) || (req.Memory != nil && *req.Memory < 0) {
		respondError(httpResponseWriter, http.StatusBadRequest, "cpu and memory can't be negative")
		return
	}
	if req.CPU != nil {
		cloudSpace.CPU = *req.CPU
	}
	if req.Memory != nil {
		cloudSpace.Memory = *req.Memory
	}
	if err := req.SettingsPatch.Apply(cloudSpace); err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, err.Error())
		return
	}

	if err := handler.cloudRepo.Update(httpRequestReader.Context(), cloudSpace); err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}

	respondJSON(httpResponseWriter, http.StatusOK, SuccessResponse{Message: "cloudspace updated successfully", Data: cloudSpace})
}

// Delete godoc
// @Summary Delete cloudspace
// @Description Delete a cloudspace by ID. Rejected (409) if the cloudspace still has any vClusters -- delete those first.
// @Tags Cloudspaces
// @Security BearerAuth
// @Produce json
// @Param id path string true "Cloudspace ID"
// @Success 200 {object} SuccessResponse "Cloudspace deleted successfully"
// @Failure 400 {object} ErrorResponse "Invalid cloudspace ID"
// @Failure 401 {object} ErrorResponse "Unauthorized"
// @Failure 403 {object} ErrorResponse "Not the CloudSpace owner"
// @Failure 404 {object} ErrorResponse "Cloudspace not found"
// @Failure 409 {object} ErrorResponse "Cloudspace still has vClusters"
// @Router /cloudspaces/{id} [delete]
func (handler *CloudSpaceHandler) Delete(httpResponseWriter http.ResponseWriter, httpRequestReader *http.Request) {
	cloudSpaceIDParam := chi.URLParam(httpRequestReader, "id")
	cloudSpaceUUID, err := uuid.Parse(cloudSpaceIDParam)
	if err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid cloudspace ID")
		return
	}

	cloudSpace, err := handler.cloudRepo.GetByID(httpRequestReader.Context(), cloudSpaceUUID)
	if err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}
	if !handler.isTenantAdminOrSuperAdmin(httpRequestReader, cloudSpace) {
		respondError(httpResponseWriter, http.StatusForbidden, "insufficient permissions")
		return
	}

	hasVClusters, err := handler.cloudSpaceHasVClusters(httpRequestReader, cloudSpaceIDParam)
	if err != nil {
		respondError(httpResponseWriter, http.StatusBadGateway, "could not verify this cloudspace is empty -- try again")
		return
	}
	if hasVClusters {
		respondError(httpResponseWriter, http.StatusConflict, "this cloudspace still has vClusters -- delete them first")
		return
	}

	if err := handler.cloudRepo.Delete(httpRequestReader.Context(), cloudSpaceUUID); err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}

	respondJSON(httpResponseWriter, http.StatusOK, SuccessResponse{Message: "cloudspace deleted successfully"})
}

// cloudSpaceHasVClusters asks kubeopera-api whether any vClusters exist
// under this CloudSpace, forwarding the caller's own Authorization header
// (kubeopera-api's List already re-verifies ownership/membership against
// this same auth-service, so no separate service-to-service auth is
// needed). If kubeoperaAPIURL isn't configured, treated as "unknown" (an
// error) rather than "empty" -- we'd rather block a delete than silently
// orphan vClusters that exist but couldn't be checked.
func (handler *CloudSpaceHandler) cloudSpaceHasVClusters(httpRequestReader *http.Request, cloudSpaceID string) (bool, error) {
	if handler.kubeoperaAPIURL == "" {
		return false, fmt.Errorf("kubeopera API URL not configured")
	}

	req, err := http.NewRequestWithContext(httpRequestReader.Context(), http.MethodGet,
		fmt.Sprintf("%s/api/v1/cloudspaces/%s/vclusters", handler.kubeoperaAPIURL, cloudSpaceID), nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Authorization", httpRequestReader.Header.Get("Authorization"))

	resp, err := handler.httpClient.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		return false, fmt.Errorf("kubeopera-api returned %d", resp.StatusCode)
	}

	var vclusters []json.RawMessage
	if err := json.NewDecoder(resp.Body).Decode(&vclusters); err != nil {
		return false, err
	}
	return len(vclusters) > 0, nil
}

// ListApps godoc
// @Summary List apps in cloudspace
// @Description List apps belonging to a specific cloudspace
// @Tags Cloudspaces
// @Security BearerAuth
// @Produce json
// @Param id path string true "Cloudspace ID"
// @Param limit query int false "Limit" default(100)
// @Param offset query int false "Offset" default(0)
// @Success 200 {object} SuccessResponse{data=[]object{app_id=string,space_id=string,app_name=string,app_desc=string,api_key=string,created_at=string,updated_at=string,deleted_at=string}} "Apps"
// @Failure 400 {object} ErrorResponse "Invalid cloudspace ID"
// @Failure 401 {object} ErrorResponse "Unauthorized"
// @Failure 404 {object} ErrorResponse "Cloudspace not found"
// @Router /cloudspaces/{id}/apps [get]
func (handler *CloudSpaceHandler) ListApps(httpResponseWriter http.ResponseWriter, httpRequestReader *http.Request) {
	cloudSpaceIDParam := chi.URLParam(httpRequestReader, "id")
	cloudSpaceUUID, err := uuid.Parse(cloudSpaceIDParam)
	if err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid cloudspace ID")
		return
	}

	limit := 100
	offset := 0
	if limitQueryValue := httpRequestReader.URL.Query().Get("limit"); limitQueryValue != "" {
		if parsedLimit, err := strconv.Atoi(limitQueryValue); err == nil && parsedLimit > 0 {
			limit = parsedLimit
		}
	}
	if offsetQueryValue := httpRequestReader.URL.Query().Get("offset"); offsetQueryValue != "" {
		if parsedOffset, err := strconv.Atoi(offsetQueryValue); err == nil && parsedOffset >= 0 {
			offset = parsedOffset
		}
	}

	apps, err := handler.appRepo.ListByCloudSpace(httpRequestReader.Context(), cloudSpaceUUID, limit, offset)
	if err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}

	respondJSON(httpResponseWriter, http.StatusOK, SuccessResponse{Data: apps})
}

type cloudSpaceBudget struct {
	CloudSpaceID string `json:"cloud_space_id"`
	Name         string `json:"name"`
	TenantID     string `json:"tenant_id"`
	Region       string `json:"region"`
	CapCents     int64  `json:"cap_cents"`
	Currency     string `json:"currency"`
	AlertPcts    []int  `json:"alert_pcts"`
	Recipient    string `json:"recipient"`
}

// ListBudgets godoc
// @Summary Every cloudspace with a budget cap, and who to tell about it
// @Description Internal, trusted-caller-only (X-Api-Key). A cloudspace with no active person to email is left out.
// @Tags Internal
// @Produce json
// @Success 200 {object} object{budgets=[]cloudSpaceBudget}
// @Router /internal/cloudspace-budgets [get]
func (handler *CloudSpaceHandler) ListBudgets(w http.ResponseWriter, r *http.Request) {
	const pageSize = 500
	budgets := []cloudSpaceBudget{}
	fallback := map[uuid.UUID]string{} // tenant -> first active user, per request
	for offset := 0; ; offset += pageSize {
		spaces, err := handler.cloudRepo.ListWithBudget(r.Context(), pageSize, offset)
		if err != nil {
			respondJSON(w, http.StatusInternalServerError, map[string]string{"error": "Couldn't read budgets"})
			return
		}
		for _, space := range spaces {
			recipient, err := handler.budgetRecipient(r.Context(), space, fallback)
			if err != nil {
				respondJSON(w, http.StatusInternalServerError, map[string]string{"error": "Couldn't read budgets"})
				return
			}
			if recipient == "" || space.BudgetCapCents == nil {
				continue
			}
			budgets = append(budgets, cloudSpaceBudget{
				CloudSpaceID: space.ID.String(),
				Name:         space.SpaceName,
				TenantID:     space.TenantID.String(),
				Region:       space.Region,
				CapCents:     *space.BudgetCapCents,
				Currency:     space.BudgetCurrency,
				AlertPcts:    space.BudgetAlertPcts,
				Recipient:    recipient,
			})
		}
		if len(spaces) < pageSize {
			respondJSON(w, http.StatusOK, map[string]any{"budgets": budgets})
			return
		}
	}
}

// budgetRecipient is whoever created the cloudspace, if they're still an
// active member of its tenant, or else the tenant's longest-standing active
// user.
func (handler *CloudSpaceHandler) budgetRecipient(ctx context.Context, space *cloudspace.CloudSpace, fallback map[uuid.UUID]string) (string, error) {
	if space.CreatedByUserID != nil {
		creator, err := handler.userRepo.GetByID(ctx, *space.CreatedByUserID)
		if err != nil && !errors.Is(err, ports.ErrUserNotFound) {
			return "", err
		}
		if err == nil && creator.IsActive && creator.TenantID != nil && *creator.TenantID == *space.TenantID {
			return creator.Email, nil
		}
	}
	if email, ok := fallback[*space.TenantID]; ok {
		return email, nil
	}
	users, err := handler.userRepo.ListByTenant(ctx, *space.TenantID, 500, 0)
	if err != nil {
		return "", err
	}
	email := ""
	var oldest time.Time
	for _, member := range users {
		if member.IsActive && (email == "" || member.CreatedAt.Before(oldest)) {
			email, oldest = member.Email, member.CreatedAt
		}
	}
	fallback[*space.TenantID] = email
	return email, nil
}
