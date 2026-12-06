package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/adapters/http/entitlements"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/tenant"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/user"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
)

// TenantHandler manages Tenants -- the real customer/user boundary -- and
// tenant-scoped user creation/removal. Super Admin manages any tenant;
// within a tenant, only a caller holding the "Tenant Admin" role for that
// same tenant may create/remove its users (see isTenantAdminOrSuperAdmin).
type TenantHandler struct {
	tenantRepo   ports.TenantRepository
	userRepo     ports.UserRepository
	roleRepo     ports.RoleRepository
	entitlements *entitlements.Client
}

// WithEntitlements enables team-seat limit enforcement on CreateTenantUser.
func (handler *TenantHandler) WithEntitlements(client *entitlements.Client) *TenantHandler {
	handler.entitlements = client
	return handler
}

func NewTenantHandler(tenantRepo ports.TenantRepository, userRepo ports.UserRepository, roleRepo ports.RoleRepository) *TenantHandler {
	return &TenantHandler{tenantRepo: tenantRepo, userRepo: userRepo, roleRepo: roleRepo}
}

// callerTenantID looks up the caller's own tenant_id directly from their
// User row (not a JWT claim -- the claim isn't sourced from a real Tenant
// ID everywhere yet, and a fresh DB read is the more robust source of
// truth regardless). Returns nil if the caller has no tenant (e.g. Super
// Admin) or can't be resolved.
func (handler *TenantHandler) callerTenantID(r *http.Request) *uuid.UUID {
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

// isTenantAdminOrSuperAdmin reports whether the caller may manage
// tenantID's CloudSpaces/users: Super Admin, or a "Tenant Admin" whose own
// tenant_id matches.
func (handler *TenantHandler) isTenantAdminOrSuperAdmin(r *http.Request, tenantID uuid.UUID) bool {
	callerRoles, _ := r.Context().Value(middleware.ContextKeyRoles).([]string)
	if hasRole(callerRoles, "Super Admin") {
		return true
	}
	if !hasRole(callerRoles, "Tenant Admin") {
		return false
	}
	callerTenant := handler.callerTenantID(r)
	return callerTenant != nil && *callerTenant == tenantID
}

// isTenantMemberOrSuperAdmin reports whether the caller may read tenantID
// (its own "about my org" view): Super Admin, or any user whose own
// tenant_id matches -- no admin privilege required to read.
func (handler *TenantHandler) isTenantMemberOrSuperAdmin(r *http.Request, tenantID uuid.UUID) bool {
	callerRoles, _ := r.Context().Value(middleware.ContextKeyRoles).([]string)
	if hasRole(callerRoles, "Super Admin") {
		return true
	}
	callerTenant := handler.callerTenantID(r)
	return callerTenant != nil && *callerTenant == tenantID
}

// Get godoc
// @Summary Get a tenant
// @Tags Tenants
// @Security BearerAuth
// @Produce json
// @Param id path string true "Tenant ID"
// @Success 200 {object} SuccessResponse{data=tenant.Tenant} "Tenant"
// @Failure 400 {object} ErrorResponse "Invalid tenant ID"
// @Failure 403 {object} ErrorResponse "Not a member of this tenant"
// @Failure 404 {object} ErrorResponse "Tenant not found"
// @Router /tenants/{id} [get]
func (handler *TenantHandler) Get(w http.ResponseWriter, r *http.Request) {
	tenantID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		respondError(w, http.StatusBadRequest, "invalid tenant ID")
		return
	}

	var t *tenant.Tenant
	t, err = handler.tenantRepo.GetByID(r.Context(), tenantID)
	if err != nil {
		respondDomainError(w, err)
		return
	}

	if !handler.isTenantMemberOrSuperAdmin(r, tenantID) {
		respondError(w, http.StatusForbidden, "insufficient permissions")
		return
	}

	respondJSON(w, http.StatusOK, SuccessResponse{Data: t})
}

// List godoc
// @Summary List all tenants (Super Admin)
// @Tags Tenants
// @Security BearerAuth
// @Produce json
// @Param limit query int false "Limit" default(100)
// @Param offset query int false "Offset" default(0)
// @Success 200 {object} SuccessResponse{data=[]tenant.Tenant} "Tenants"
// @Router /tenants [get]
func (handler *TenantHandler) List(w http.ResponseWriter, r *http.Request) {
	limit, offset := parseLimitOffset(r)

	tenants, err := handler.tenantRepo.List(r.Context(), limit, offset)
	if err != nil {
		respondDomainError(w, err)
		return
	}

	respondJSON(w, http.StatusOK, SuccessResponse{Data: tenants})
}

// Update godoc
// @Summary Rename a tenant (Super Admin)
// @Tags Tenants
// @Security BearerAuth
// @Accept json
// @Produce json
// @Param id path string true "Tenant ID"
// @Param request body object{tenant_name=string} true "Rename payload"
// @Success 200 {object} SuccessResponse{data=tenant.Tenant} "Tenant updated"
// @Router /tenants/{id} [put]
func (handler *TenantHandler) Update(w http.ResponseWriter, r *http.Request) {
	tenantID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		respondError(w, http.StatusBadRequest, "invalid tenant ID")
		return
	}

	var req struct {
		TenantName *string `json:"tenant_name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	t, err := handler.tenantRepo.GetByID(r.Context(), tenantID)
	if err != nil {
		respondDomainError(w, err)
		return
	}

	if req.TenantName != nil {
		t.TenantName = *req.TenantName
	}

	if err := handler.tenantRepo.Update(r.Context(), t); err != nil {
		respondDomainError(w, err)
		return
	}

	respondJSON(w, http.StatusOK, SuccessResponse{Message: "tenant updated successfully", Data: t})
}

// Delete godoc
// @Summary Delete a tenant (Super Admin)
// @Description Rejected (409) if the tenant still has any users.
// @Tags Tenants
// @Security BearerAuth
// @Produce json
// @Param id path string true "Tenant ID"
// @Success 200 {object} SuccessResponse "Tenant deleted successfully"
// @Failure 409 {object} ErrorResponse "Tenant still has users"
// @Router /tenants/{id} [delete]
func (handler *TenantHandler) Delete(w http.ResponseWriter, r *http.Request) {
	tenantID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		respondError(w, http.StatusBadRequest, "invalid tenant ID")
		return
	}

	users, err := handler.userRepo.ListByTenant(r.Context(), tenantID, 1, 0)
	if err != nil {
		respondDomainError(w, err)
		return
	}
	if len(users) > 0 {
		respondError(w, http.StatusConflict, "this tenant still has users -- remove them first")
		return
	}

	if err := handler.tenantRepo.Delete(r.Context(), tenantID); err != nil {
		respondDomainError(w, err)
		return
	}

	respondJSON(w, http.StatusOK, SuccessResponse{Message: "tenant deleted successfully"})
}

// --- Tenant-scoped user management ---

// CreateTenantUser godoc
// @Summary Create a new user directly within a tenant
// @Description Tenant Admin (or Super Admin) only. Creates a brand-new account (not an invite of an existing user) scoped to this tenant, with the "Customer" role.
// @Tags Tenants
// @Security BearerAuth
// @Accept json
// @Produce json
// @Param id path string true "Tenant ID"
// @Param request body object{email=string,username=string,first_name=string,last_name=string,password=string} true "New user payload"
// @Success 201 {object} SuccessResponse{data=user.User} "User created"
// @Failure 403 {object} ErrorResponse "Not this tenant's admin"
// @Router /tenants/{id}/users [post]
func (handler *TenantHandler) CreateTenantUser(w http.ResponseWriter, r *http.Request) {
	tenantID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		respondError(w, http.StatusBadRequest, "invalid tenant ID")
		return
	}
	if !handler.isTenantAdminOrSuperAdmin(r, tenantID) {
		respondError(w, http.StatusForbidden, "insufficient permissions")
		return
	}

	var req struct {
		Email     string `json:"email"`
		Username  string `json:"username"`
		FirstName string `json:"first_name"`
		LastName  string `json:"last_name"`
		Password  string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Email == "" || req.Username == "" || req.Password == "" {
		respondError(w, http.StatusBadRequest, "email, username, and password are required")
		return
	}

	allowed, reportUsage := allowedByPlan(w, r, handler.entitlements, tenantID, entitlements.ResourceTeamSeats,
		func() (int, error) { return handler.userRepo.CountByTenant(r.Context(), tenantID) })
	if !allowed {
		return
	}

	newUser := &user.User{
		Email:     req.Email,
		Username:  req.Username,
		FirstName: req.FirstName,
		LastName:  req.LastName,
		IsActive:  true,
		TenantID:  &tenantID,
	}
	if err := newUser.SetPassword(req.Password); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to hash password")
		return
	}

	createdUser, err := handler.userRepo.Create(r.Context(), newUser)
	if err != nil {
		respondDomainError(w, err)
		return
	}
	reportUsage()

	customerRole, err := handler.roleRepo.GetByName(r.Context(), "Customer")
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to assign default role")
		return
	}
	if err := handler.userRepo.AssignRole(r.Context(), createdUser.ID, customerRole.ID); err != nil && !errors.Is(err, ports.ErrAlreadyExists) {
		respondError(w, http.StatusInternalServerError, "failed to assign default role")
		return
	}

	respondJSON(w, http.StatusCreated, SuccessResponse{Message: "user created successfully", Data: createdUser})
}

// ListTenantUsers godoc
// @Summary List a tenant's users
// @Description Tenant Admin (or Super Admin) only.
// @Tags Tenants
// @Security BearerAuth
// @Produce json
// @Param id path string true "Tenant ID"
// @Param limit query int false "Limit" default(100)
// @Param offset query int false "Offset" default(0)
// @Success 200 {object} SuccessResponse{data=[]user.User} "Users"
// @Router /tenants/{id}/users [get]
func (handler *TenantHandler) ListTenantUsers(w http.ResponseWriter, r *http.Request) {
	tenantID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		respondError(w, http.StatusBadRequest, "invalid tenant ID")
		return
	}
	if !handler.isTenantAdminOrSuperAdmin(r, tenantID) {
		respondError(w, http.StatusForbidden, "insufficient permissions")
		return
	}

	limit, offset := parseLimitOffset(r)
	users, err := handler.userRepo.ListByTenant(r.Context(), tenantID, limit, offset)
	if err != nil {
		respondDomainError(w, err)
		return
	}

	respondJSON(w, http.StatusOK, SuccessResponse{Data: users})
}

// RemoveTenantUser godoc
// @Summary Remove a user from a tenant
// @Description Tenant Admin (or Super Admin) only. Blocked (409) if removing the sole remaining Tenant Admin -- a Super Admin can force it by removing the role first.
// @Tags Tenants
// @Security BearerAuth
// @Produce json
// @Param id path string true "Tenant ID"
// @Param userId path string true "User ID"
// @Success 200 {object} SuccessResponse "User removed"
// @Failure 409 {object} ErrorResponse "Would remove the tenant's sole admin"
// @Router /tenants/{id}/users/{userId} [delete]
func (handler *TenantHandler) RemoveTenantUser(w http.ResponseWriter, r *http.Request) {
	tenantID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		respondError(w, http.StatusBadRequest, "invalid tenant ID")
		return
	}
	targetUserID, err := uuid.Parse(chi.URLParam(r, "userId"))
	if err != nil {
		respondError(w, http.StatusBadRequest, "invalid user ID")
		return
	}

	callerRoles, _ := r.Context().Value(middleware.ContextKeyRoles).([]string)
	isSuperAdmin := hasRole(callerRoles, "Super Admin")
	if !isSuperAdmin && !handler.isTenantAdminOrSuperAdmin(r, tenantID) {
		respondError(w, http.StatusForbidden, "insufficient permissions")
		return
	}

	if !isSuperAdmin {
		targetUser, err := handler.userRepo.GetByID(r.Context(), targetUserID)
		if err != nil {
			respondDomainError(w, err)
			return
		}
		if isTenantAdmin(targetUser) {
			remainingAdmins, err := handler.countTenantAdmins(r.Context(), tenantID)
			if err != nil {
				respondError(w, http.StatusInternalServerError, "failed to verify remaining admins")
				return
			}
			if remainingAdmins <= 1 {
				respondError(w, http.StatusConflict, "cannot remove this tenant's sole remaining admin")
				return
			}
		}
	}

	if err := handler.userRepo.Delete(r.Context(), targetUserID); err != nil {
		respondDomainError(w, err)
		return
	}

	respondJSON(w, http.StatusOK, SuccessResponse{Message: "user removed successfully"})
}

func isTenantAdmin(u *user.User) bool {
	for _, r := range u.Roles {
		if r.Name == "Tenant Admin" {
			return true
		}
	}
	return false
}

func (handler *TenantHandler) countTenantAdmins(ctx context.Context, tenantID uuid.UUID) (int, error) {
	users, err := handler.userRepo.ListByTenant(ctx, tenantID, 1000, 0)
	if err != nil {
		return 0, err
	}
	count := 0
	for _, u := range users {
		if isTenantAdmin(u) {
			count++
		}
	}
	return count, nil
}

func parseLimitOffset(r *http.Request) (int, int) {
	limit := 100
	offset := 0
	if v := r.URL.Query().Get("limit"); v != "" {
		if parsed, err := strconv.Atoi(v); err == nil && parsed > 0 {
			limit = parsed
		}
	}
	if v := r.URL.Query().Get("offset"); v != "" {
		if parsed, err := strconv.Atoi(v); err == nil && parsed >= 0 {
			offset = parsed
		}
	}
	return limit, offset
}
