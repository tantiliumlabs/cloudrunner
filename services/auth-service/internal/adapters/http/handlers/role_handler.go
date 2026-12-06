package handlers

import (
	"encoding/json"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	roledom "github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/role"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
)

type RoleHandler struct {
	roleRepo ports.RoleRepository
	userRepo ports.UserRepository
}

func NewRoleHandler(roleRepo ports.RoleRepository, userRepo ports.UserRepository) *RoleHandler {
	return &RoleHandler{
		roleRepo: roleRepo,
		userRepo: userRepo,
	}
}

// CreateRole godoc
// @Summary Create a new role
// @Description Create a new role with permissions (admin only)
// @Tags Roles
// @Security BearerAuth
// @Accept json
// @Produce json
// @Param request body object{name=string,description=string,permissions=array} true "Role creation request"
// @Success 201 {object} object{data=object,message=string} "Role created successfully"
// @Failure 400 {object} ErrorResponse "Invalid request"
// @Failure 401 {object} ErrorResponse "Unauthorized"
// @Failure 403 {object} ErrorResponse "Forbidden - Admin only"
// @Router /roles [post]
func (handler *RoleHandler) CreateRole(httpResponseWriter http.ResponseWriter, httpRequestReader *http.Request) {
	var req struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		Permissions []struct {
			Resource string `json:"resource"`
			Action   string `json:"action"`
		} `json:"permissions"`
	}
	if err := json.NewDecoder(httpRequestReader.Body).Decode(&req); err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid request body")
		return
	}

	newRole := &roledom.Role{
		Name:        req.Name,
		Description: req.Description,
	}

	if err := handler.roleRepo.Create(httpRequestReader.Context(), newRole); err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}

	// Create permissions (if any) after role exists
	for _, permissionRequest := range req.Permissions {
		permission := &roledom.Permission{Resource: permissionRequest.Resource, Action: permissionRequest.Action}
		if err := handler.roleRepo.AddPermission(httpRequestReader.Context(), newRole.ID, permission); err != nil {
			respondDomainError(httpResponseWriter, err)
			return
		}
	}

	// Reload role with permissions
	created, err := handler.roleRepo.GetByID(httpRequestReader.Context(), newRole.ID)
	if err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}

	respondJSON(httpResponseWriter, http.StatusCreated, SuccessResponse{
		Message: "role created successfully",
		Data:    created,
	})
}

// GetRole retrieves a role by ID
func (handler *RoleHandler) GetRole(httpResponseWriter http.ResponseWriter, httpRequestReader *http.Request) {
	roleIDStr := chi.URLParam(httpRequestReader, "id")
	if roleIDStr == "" {
		roleIDStr = httpRequestReader.URL.Query().Get("id")
	}
	if roleIDStr == "" {
		respondError(httpResponseWriter, http.StatusBadRequest, "role ID is required")
		return
	}

	roleUUID, err := uuid.Parse(roleIDStr)
	if err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid role ID")
		return
	}

	role, err := handler.roleRepo.GetByID(httpRequestReader.Context(), roleUUID)
	if err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}

	respondJSON(httpResponseWriter, http.StatusOK, SuccessResponse{
		Data: role,
	})
}

// ListRoles godoc
// @Summary List all roles
// @Description Get a list of all roles (admin only)
// @Tags Roles
// @Security BearerAuth
// @Produce json
// @Success 200 {object} object{data=array} "List of roles"
// @Failure 401 {object} ErrorResponse "Unauthorized"
// @Failure 403 {object} ErrorResponse "Forbidden - Admin only"
// @Router /roles [get]
func (handler *RoleHandler) ListRoles(httpResponseWriter http.ResponseWriter, httpRequestReader *http.Request) {
	roles, err := handler.roleRepo.List(httpRequestReader.Context())
	if err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}

	respondJSON(httpResponseWriter, http.StatusOK, SuccessResponse{
		Data: roles,
	})
}

// UpdateRole godoc
// @Summary Update a role
// @Description Update an existing role's information and permissions (admin only)
// @Tags Roles
// @Security BearerAuth
// @Accept json
// @Produce json
// @Param id path string true "Role ID"
// @Param request body object{name=string,description=string,permissions=array} true "Role update request"
// @Success 200 {object} object{data=object,message=string} "Role updated successfully"
// @Failure 400 {object} ErrorResponse "Invalid request"
// @Failure 401 {object} ErrorResponse "Unauthorized"
// @Failure 403 {object} ErrorResponse "Forbidden - Admin only"
// @Failure 404 {object} ErrorResponse "Role not found"
// @Router /roles/{id} [put]
func (handler *RoleHandler) UpdateRole(httpResponseWriter http.ResponseWriter, httpRequestReader *http.Request) {
	roleIDParam := chi.URLParam(httpRequestReader, "id")
	roleUUID, err := uuid.Parse(roleIDParam)
	if err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid role ID")
		return
	}

	var req struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		Permissions []struct {
			Resource string `json:"resource"`
			Action   string `json:"action"`
		} `json:"permissions"`
	}
	if err := json.NewDecoder(httpRequestReader.Body).Decode(&req); err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid request body")
		return
	}

	role, err := handler.roleRepo.GetByID(httpRequestReader.Context(), roleUUID)
	if err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}

	// Update fields
	if req.Name != "" {
		role.Name = req.Name
	}
	if req.Description != "" {
		role.Description = req.Description
	}

	if err := handler.roleRepo.Update(httpRequestReader.Context(), role); err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}

	// If permissions are provided, replace them.
	if req.Permissions != nil {
		permissions := make([]roledom.Permission, len(req.Permissions))
		for permissionIndex, permissionRequest := range req.Permissions {
			permissions[permissionIndex] = roledom.Permission{Resource: permissionRequest.Resource, Action: permissionRequest.Action}
		}
		if err := handler.roleRepo.ReplacePermissions(httpRequestReader.Context(), roleUUID, permissions); err != nil {
			respondDomainError(httpResponseWriter, err)
			return
		}
	}

	updated, err := handler.roleRepo.GetByID(httpRequestReader.Context(), roleUUID)
	if err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}

	respondJSON(httpResponseWriter, http.StatusOK, SuccessResponse{
		Message: "role updated successfully",
		Data:    updated,
	})
}

// DeleteRole godoc
// @Summary Delete a role
// @Description Delete a role by ID (admin only)
// @Tags Roles
// @Security BearerAuth
// @Produce json
// @Param id path string true "Role ID"
// @Success 200 {object} SuccessResponse "Role deleted successfully"
// @Failure 400 {object} ErrorResponse "Invalid role ID"
// @Failure 401 {object} ErrorResponse "Unauthorized"
// @Failure 403 {object} ErrorResponse "Forbidden - Admin only"
// @Failure 404 {object} ErrorResponse "Role not found"
// @Router /roles/{id} [delete]
func (handler *RoleHandler) DeleteRole(httpResponseWriter http.ResponseWriter, httpRequestReader *http.Request) {
	roleIDParam := chi.URLParam(httpRequestReader, "id")
	roleUUID, err := uuid.Parse(roleIDParam)
	if err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid role ID")
		return
	}

	if err := handler.roleRepo.Delete(httpRequestReader.Context(), roleUUID); err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}

	respondJSON(httpResponseWriter, http.StatusOK, SuccessResponse{
		Message: "role deleted successfully",
	})
}

// AssignRoleToUser assigns a role to a user
func (handler *RoleHandler) AssignRoleToUser(httpResponseWriter http.ResponseWriter, httpRequestReader *http.Request) {
	var req struct {
		UserID uuid.UUID `json:"user_id"`
		RoleID uuid.UUID `json:"role_id"`
	}
	if err := json.NewDecoder(httpRequestReader.Body).Decode(&req); err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid request body")
		return
	}

	if err := handler.userRepo.AssignRole(httpRequestReader.Context(), req.UserID, req.RoleID); err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}

	respondJSON(httpResponseWriter, http.StatusOK, SuccessResponse{
		Message: "role assigned to user successfully",
	})
}

// RemoveRoleFromUser removes a role from a user
func (handler *RoleHandler) RemoveRoleFromUser(httpResponseWriter http.ResponseWriter, httpRequestReader *http.Request) {
	var req struct {
		UserID uuid.UUID `json:"user_id"`
		RoleID uuid.UUID `json:"role_id"`
	}
	if err := json.NewDecoder(httpRequestReader.Body).Decode(&req); err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid request body")
		return
	}

	if err := handler.userRepo.RemoveRole(httpRequestReader.Context(), req.UserID, req.RoleID); err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}

	respondJSON(httpResponseWriter, http.StatusOK, SuccessResponse{
		Message: "role removed from user successfully",
	})
}

// AddPermissionToRole adds a single permission to a role
func (handler *RoleHandler) AddPermissionToRole(httpResponseWriter http.ResponseWriter, httpRequestReader *http.Request) {
	roleIDParam := chi.URLParam(httpRequestReader, "id")
	roleUUID, err := uuid.Parse(roleIDParam)
	if err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid role ID")
		return
	}

	var req struct {
		Resource string `json:"resource"`
		Action   string `json:"action"`
	}
	if err := json.NewDecoder(httpRequestReader.Body).Decode(&req); err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Resource == "" || req.Action == "" {
		respondError(httpResponseWriter, http.StatusBadRequest, "resource and action are required")
		return
	}

	permission := &roledom.Permission{Resource: req.Resource, Action: req.Action}
	if err := handler.roleRepo.AddPermission(httpRequestReader.Context(), roleUUID, permission); err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}

	updated, err := handler.roleRepo.GetByID(httpRequestReader.Context(), roleUUID)
	if err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}

	respondJSON(httpResponseWriter, http.StatusOK, SuccessResponse{Message: "permission added", Data: updated})
}

// RemovePermissionFromRole removes a permission by ID
func (handler *RoleHandler) RemovePermissionFromRole(httpResponseWriter http.ResponseWriter, httpRequestReader *http.Request) {
	permissionIDParam := chi.URLParam(httpRequestReader, "permissionId")
	permissionUUID, err := uuid.Parse(permissionIDParam)
	if err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid permission ID")
		return
	}

	if err := handler.roleRepo.RemovePermission(httpRequestReader.Context(), permissionUUID); err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}

	respondJSON(httpResponseWriter, http.StatusOK, SuccessResponse{Message: "permission removed"})
}

// AssignRoleToUserPath assigns a role to a user via URL params
func (handler *RoleHandler) AssignRoleToUserPath(httpResponseWriter http.ResponseWriter, httpRequestReader *http.Request) {
	roleID := chi.URLParam(httpRequestReader, "roleId")
	userID := chi.URLParam(httpRequestReader, "userId")
	roleUUID, err := uuid.Parse(roleID)
	if err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid role ID")
		return
	}
	userUUID, err := uuid.Parse(userID)
	if err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid user ID")
		return
	}

	if err := handler.userRepo.AssignRole(httpRequestReader.Context(), userUUID, roleUUID); err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}
	respondJSON(httpResponseWriter, http.StatusOK, SuccessResponse{Message: "role assigned to user successfully"})
}

// RemoveRoleFromUserPath removes a role from a user via URL params
func (handler *RoleHandler) RemoveRoleFromUserPath(httpResponseWriter http.ResponseWriter, httpRequestReader *http.Request) {
	roleID := chi.URLParam(httpRequestReader, "roleId")
	userID := chi.URLParam(httpRequestReader, "userId")
	roleUUID, err := uuid.Parse(roleID)
	if err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid role ID")
		return
	}
	userUUID, err := uuid.Parse(userID)
	if err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid user ID")
		return
	}

	if err := handler.userRepo.RemoveRole(httpRequestReader.Context(), userUUID, roleUUID); err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}
	respondJSON(httpResponseWriter, http.StatusOK, SuccessResponse{Message: "role removed from user successfully"})
}

// ListUsersForRole lists users assigned to a role
func (handler *RoleHandler) ListUsersForRole(httpResponseWriter http.ResponseWriter, httpRequestReader *http.Request) {
	roleIDParam := chi.URLParam(httpRequestReader, "id")
	roleUUID, err := uuid.Parse(roleIDParam)
	if err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid role ID")
		return
	}

	users, err := handler.roleRepo.ListUsers(httpRequestReader.Context(), roleUUID, 100, 0)
	if err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}
	respondJSON(httpResponseWriter, http.StatusOK, SuccessResponse{Data: users})
}
