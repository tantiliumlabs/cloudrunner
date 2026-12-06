package handlers

import (
	"encoding/json"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
)

type UserHandler struct {
	userRepo ports.UserRepository
}

func NewUserHandler(userRepo ports.UserRepository) *UserHandler {
	return &UserHandler{userRepo: userRepo}
}

// GetProfile godoc
// @Summary Get user profile
// @Description Get the current authenticated user's profile information
// @Tags Users
// @Security BearerAuth
// @Produce json
// @Param id path string true "User ID"
// @Success 200 {object} object{data=object{id=string,email=string,username=string,first_name=string,last_name=string,is_verified=bool,mfa_enabled=bool,is_active=bool,created_at=string,updated_at=string}} "User profile"
// @Failure 400 {object} ErrorResponse "Invalid user ID"
// @Failure 404 {object} ErrorResponse "User not found"
// @Router /users/{id} [get]
func (handler *UserHandler) GetProfile(httpResponseWriter http.ResponseWriter, httpRequestReader *http.Request) {
	userID := chi.URLParam(httpRequestReader, "id")
	uid, err := uuid.Parse(userID)
	if err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid user ID")
		return
	}
	handler.respondWithProfile(httpResponseWriter, httpRequestReader, uid)
}

// GetMe godoc
// @Summary Get the caller's own profile
// @Description Self-service equivalent of GET /users/{id}, scoped to the caller's own account via the JWT -- no id in the URL to tamper with, so any authenticated user (not just Super Admin) may call it.
// @Tags Users
// @Security BearerAuth
// @Produce json
// @Success 200 {object} object{data=object{id=string,email=string,username=string,first_name=string,last_name=string,is_verified=bool,mfa_enabled=bool,is_active=bool,created_at=string,updated_at=string}} "User profile"
// @Router /users/me [get]
func (handler *UserHandler) GetMe(httpResponseWriter http.ResponseWriter, httpRequestReader *http.Request) {
	callerUserIDStr, _ := httpRequestReader.Context().Value(middleware.ContextKeyUserID).(string)
	uid, err := uuid.Parse(callerUserIDStr)
	if err != nil {
		respondError(httpResponseWriter, http.StatusUnauthorized, "invalid caller identity")
		return
	}
	handler.respondWithProfile(httpResponseWriter, httpRequestReader, uid)
}

func (handler *UserHandler) respondWithProfile(httpResponseWriter http.ResponseWriter, httpRequestReader *http.Request, uid uuid.UUID) {
	user, err := handler.userRepo.GetByID(httpRequestReader.Context(), uid)
	if err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}

	respondJSON(httpResponseWriter, http.StatusOK, SuccessResponse{
		Data: map[string]interface{}{
			"id":          user.ID,
			"email":       user.Email,
			"username":    user.Username,
			"first_name":  user.FirstName,
			"last_name":   user.LastName,
			"is_verified": user.IsVerified,
			"mfa_enabled": user.MFAEnabled,
			"is_active":   user.IsActive,
			"created_at":  user.CreatedAt,
			"updated_at":  user.UpdatedAt,
		},
	})
}

// UpdateProfile godoc
// @Summary Update user profile
// @Description Update the current authenticated user's profile information
// @Tags Users
// @Security BearerAuth
// @Accept json
// @Produce json
// @Param id path string true "User ID"
// @Param request body object{first_name=string,last_name=string,username=string} true "Profile update request"
// @Success 200 {object} object{data=object{id=string,email=string,username=string,first_name=string,last_name=string,is_verified=bool},message=string} "Profile updated successfully"
// @Failure 400 {object} ErrorResponse "Invalid request"
// @Failure 404 {object} ErrorResponse "User not found"
// @Router /users/{id} [put]
func (handler *UserHandler) UpdateProfile(httpResponseWriter http.ResponseWriter, httpRequestReader *http.Request) {
	userID := chi.URLParam(httpRequestReader, "id")
	uid, err := uuid.Parse(userID)
	if err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid user ID")
		return
	}
	handler.updateProfileByID(httpResponseWriter, httpRequestReader, uid)
}

// UpdateMe godoc
// @Summary Update the caller's own profile
// @Description Self-service equivalent of PUT /users/{id}, scoped to the caller's own account via the JWT.
// @Tags Users
// @Security BearerAuth
// @Accept json
// @Produce json
// @Param request body object{first_name=string,last_name=string,username=string} true "Profile update request"
// @Success 200 {object} object{data=object{id=string,email=string,username=string,first_name=string,last_name=string,is_verified=bool},message=string} "Profile updated successfully"
// @Router /users/me [put]
func (handler *UserHandler) UpdateMe(httpResponseWriter http.ResponseWriter, httpRequestReader *http.Request) {
	callerUserIDStr, _ := httpRequestReader.Context().Value(middleware.ContextKeyUserID).(string)
	uid, err := uuid.Parse(callerUserIDStr)
	if err != nil {
		respondError(httpResponseWriter, http.StatusUnauthorized, "invalid caller identity")
		return
	}
	handler.updateProfileByID(httpResponseWriter, httpRequestReader, uid)
}

func (handler *UserHandler) updateProfileByID(httpResponseWriter http.ResponseWriter, httpRequestReader *http.Request, uid uuid.UUID) {
	var req struct {
		FirstName string `json:"first_name"`
		LastName  string `json:"last_name"`
		Username  string `json:"username"`
	}
	if err := json.NewDecoder(httpRequestReader.Body).Decode(&req); err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid request body")
		return
	}

	user, err := handler.userRepo.GetByID(httpRequestReader.Context(), uid)
	if err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}

	// Update only provided fields
	if req.FirstName != "" {
		user.FirstName = req.FirstName
	}
	if req.LastName != "" {
		user.LastName = req.LastName
	}
	if req.Username != "" {
		user.Username = req.Username
	}

	if err := handler.userRepo.Update(httpRequestReader.Context(), user); err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}

	respondJSON(httpResponseWriter, http.StatusOK, SuccessResponse{
		Message: "profile updated successfully",
		Data: map[string]interface{}{
			"id":          user.ID,
			"email":       user.Email,
			"username":    user.Username,
			"first_name":  user.FirstName,
			"last_name":   user.LastName,
			"is_verified": user.IsVerified,
		},
	})
}

// ChangePassword changes the user's password
func (handler *UserHandler) ChangePassword(httpResponseWriter http.ResponseWriter, httpRequestReader *http.Request) {
	userID := httpRequestReader.Context().Value(middleware.ContextKeyUserID).(string)
	userUUID, err := uuid.Parse(userID)
	if err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid user ID")
		return
	}

	var req struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}
	if err := json.NewDecoder(httpRequestReader.Body).Decode(&req); err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid request body")
		return
	}

	user, err := handler.userRepo.GetByID(httpRequestReader.Context(), userUUID)
	if err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}

	// Verify current password
	if !user.CheckPassword(req.CurrentPassword) {
		respondError(httpResponseWriter, http.StatusUnauthorized, "current password is incorrect")
		return
	}

	// Set new password
	if err := user.SetPassword(req.NewPassword); err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "failed to set new password")
		return
	}

	if err := handler.userRepo.Update(httpRequestReader.Context(), user); err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}

	respondJSON(httpResponseWriter, http.StatusOK, SuccessResponse{
		Message: "password changed successfully",
	})
}

// ListUsers godoc
// @Summary List all users
// @Description Get a list of all users (admin only)
// @Tags Users
// @Security BearerAuth
// @Produce json
// @Success 200 {object} object{data=array} "List of users"
// @Failure 401 {object} ErrorResponse "Unauthorized"
// @Failure 403 {object} ErrorResponse "Forbidden - Admin only"
// @Router /users [get]
func (handler *UserHandler) ListUsers(httpResponseWriter http.ResponseWriter, httpRequestReader *http.Request) {
	// TODO: Add pagination query params
	users, err := handler.userRepo.List(httpRequestReader.Context(), 100, 0)
	if err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}

	respondJSON(httpResponseWriter, http.StatusOK, SuccessResponse{
		Data: users,
	})
}

// DeleteUser godoc
// @Summary Delete user
// @Description Delete a user by ID (admin only)
// @Tags Users
// @Security BearerAuth
// @Produce json
// @Param id path string true "User ID"
// @Success 200 {object} SuccessResponse "User deleted successfully"
// @Failure 400 {object} ErrorResponse "Invalid user ID, or the caller's own account"
// @Failure 401 {object} ErrorResponse "Unauthorized"
// @Failure 403 {object} ErrorResponse "Forbidden - Admin only"
// @Failure 404 {object} ErrorResponse "User not found"
// @Router /users/{id} [delete]
func (handler *UserHandler) DeleteUser(httpResponseWriter http.ResponseWriter, httpRequestReader *http.Request) {
	userID := chi.URLParam(httpRequestReader, "id")
	userUUID, err := uuid.Parse(userID)
	if err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid user ID")
		return
	}
	// Deletes are permanent, so an admin deleting their own account would
	// lock themselves out with no way back.
	if callerID, _ := httpRequestReader.Context().Value(middleware.ContextKeyUserID).(string); callerID == userUUID.String() {
		respondError(httpResponseWriter, http.StatusBadRequest, "you cannot delete your own account")
		return
	}

	if err := handler.userRepo.Delete(httpRequestReader.Context(), userUUID); err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}

	respondJSON(httpResponseWriter, http.StatusOK, SuccessResponse{
		Message: "user deleted successfully",
	})
}

// ListUserRoles lists roles assigned to a user (admin only)
func (handler *UserHandler) ListUserRoles(httpResponseWriter http.ResponseWriter, httpRequestReader *http.Request) {
	userID := chi.URLParam(httpRequestReader, "id")
	userUUID, err := uuid.Parse(userID)
	if err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid user ID")
		return
	}

	user, err := handler.userRepo.GetByID(httpRequestReader.Context(), userUUID)
	if err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}

	respondJSON(httpResponseWriter, http.StatusOK, SuccessResponse{Data: user.Roles})
}

// AssignRole assigns a role to a user via URL params (admin only)
func (handler *UserHandler) AssignRole(httpResponseWriter http.ResponseWriter, httpRequestReader *http.Request) {
	userID := chi.URLParam(httpRequestReader, "id")
	roleID := chi.URLParam(httpRequestReader, "roleId")
	userUUID, err := uuid.Parse(userID)
	if err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid user ID")
		return
	}
	roleUUID, err := uuid.Parse(roleID)
	if err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid role ID")
		return
	}

	if err := handler.userRepo.AssignRole(httpRequestReader.Context(), userUUID, roleUUID); err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}

	respondJSON(httpResponseWriter, http.StatusOK, SuccessResponse{Message: "role assigned"})
}

// RemoveRole removes a role from a user via URL params (admin only)
func (handler *UserHandler) RemoveRole(httpResponseWriter http.ResponseWriter, httpRequestReader *http.Request) {
	userID := chi.URLParam(httpRequestReader, "id")
	roleID := chi.URLParam(httpRequestReader, "roleId")
	userUUID, err := uuid.Parse(userID)
	if err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid user ID")
		return
	}
	roleUUID, err := uuid.Parse(roleID)
	if err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid role ID")
		return
	}

	if err := handler.userRepo.RemoveRole(httpRequestReader.Context(), userUUID, roleUUID); err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}

	respondJSON(httpResponseWriter, http.StatusOK, SuccessResponse{Message: "role removed"})
}
