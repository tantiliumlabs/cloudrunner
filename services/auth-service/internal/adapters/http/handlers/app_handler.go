package handlers

import (
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/app"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
)

type AppHandler struct {
	appRepo  ports.AppRepository
	userRepo ports.UserRepository
}

func NewAppHandler(appRepo ports.AppRepository, userRepo ports.UserRepository) *AppHandler {
	return &AppHandler{appRepo: appRepo, userRepo: userRepo}
}

// Create godoc
// @Summary Create app
// @Description Create a new app within a cloudspace
// @Tags Apps
// @Security BearerAuth
// @Accept json
// @Produce json
// @Param request body object{space_id=string,app_name=string,app_desc=string,api_key=string} true "App create payload"
// @Success 201 {object} SuccessResponse{data=app.App} "App created successfully"
// @Failure 400 {object} ErrorResponse "Invalid request"
// @Failure 401 {object} ErrorResponse "Unauthorized"
// @Failure 409 {object} ErrorResponse "Resource already exists"
// @Router /apps [post]
func (handler *AppHandler) Create(httpResponseWriter http.ResponseWriter, httpRequestReader *http.Request) {
	var req struct {
		SpaceID uuid.UUID `json:"space_id"`
		AppName string    `json:"app_name"`
		AppDesc string    `json:"app_desc"`
		APIKey  string    `json:"api_key"`
	}
	if err := json.NewDecoder(httpRequestReader.Body).Decode(&req); err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.SpaceID == uuid.Nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "space_id is required")
		return
	}
	if req.AppName == "" {
		respondError(httpResponseWriter, http.StatusBadRequest, "app_name is required")
		return
	}
	if req.APIKey == "" {
		respondError(httpResponseWriter, http.StatusBadRequest, "api_key is required")
		return
	}

	newApp := &app.App{SpaceID: req.SpaceID, AppName: req.AppName, AppDesc: req.AppDesc, APIKey: req.APIKey}
	if err := handler.appRepo.Create(httpRequestReader.Context(), newApp); err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}

	respondJSON(httpResponseWriter, http.StatusCreated, SuccessResponse{Message: "app created successfully", Data: newApp})
}

// Get godoc
// @Summary Get app
// @Description Get an app by ID
// @Tags Apps
// @Security BearerAuth
// @Produce json
// @Param id path string true "App ID"
// @Success 200 {object} SuccessResponse{data=app.App} "App"
// @Failure 400 {object} ErrorResponse "Invalid app ID"
// @Failure 401 {object} ErrorResponse "Unauthorized"
// @Failure 404 {object} ErrorResponse "App not found"
// @Router /apps/{id} [get]
func (handler *AppHandler) Get(httpResponseWriter http.ResponseWriter, httpRequestReader *http.Request) {
	appIDParam := chi.URLParam(httpRequestReader, "id")
	appUUID, err := uuid.Parse(appIDParam)
	if err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid app ID")
		return
	}

	application, err := handler.appRepo.GetByID(httpRequestReader.Context(), appUUID)
	if err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}

	respondJSON(httpResponseWriter, http.StatusOK, SuccessResponse{Data: application})
}

// List godoc
// @Summary List apps
// @Description List apps with optional pagination and optional cloudspace filter
// @Tags Apps
// @Security BearerAuth
// @Produce json
// @Param limit query int false "Limit" default(100)
// @Param offset query int false "Offset" default(0)
// @Param space_id query string false "Cloudspace ID (filter)"
// @Success 200 {object} SuccessResponse{data=[]app.App} "Apps"
// @Failure 400 {object} ErrorResponse "Invalid query params"
// @Failure 401 {object} ErrorResponse "Unauthorized"
// @Router /apps [get]
func (handler *AppHandler) List(httpResponseWriter http.ResponseWriter, httpRequestReader *http.Request) {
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

	if spaceIDStr := httpRequestReader.URL.Query().Get("space_id"); spaceIDStr != "" {
		spaceID, err := uuid.Parse(spaceIDStr)
		if err != nil {
			respondError(httpResponseWriter, http.StatusBadRequest, "invalid space_id")
			return
		}
		apps, err := handler.appRepo.ListByCloudSpace(httpRequestReader.Context(), spaceID, limit, offset)
		if err != nil {
			respondDomainError(httpResponseWriter, err)
			return
		}
		respondJSON(httpResponseWriter, http.StatusOK, SuccessResponse{Data: apps})
		return
	}

	apps, err := handler.appRepo.List(httpRequestReader.Context(), limit, offset)
	if err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}

	respondJSON(httpResponseWriter, http.StatusOK, SuccessResponse{Data: apps})
}

// Update godoc
// @Summary Update app
// @Description Update an app by ID
// @Tags Apps
// @Security BearerAuth
// @Accept json
// @Produce json
// @Param id path string true "App ID"
// @Param request body object{space_id=string,app_name=string,app_desc=string,api_key=string} true "App update payload"
// @Success 200 {object} SuccessResponse{data=app.App,message=string} "App updated successfully"
// @Failure 400 {object} ErrorResponse "Invalid request"
// @Failure 401 {object} ErrorResponse "Unauthorized"
// @Failure 404 {object} ErrorResponse "App not found"
// @Router /apps/{id} [put]
func (handler *AppHandler) Update(httpResponseWriter http.ResponseWriter, httpRequestReader *http.Request) {
	appIDParam := chi.URLParam(httpRequestReader, "id")
	appUUID, err := uuid.Parse(appIDParam)
	if err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid app ID")
		return
	}

	var req struct {
		SpaceID *uuid.UUID `json:"space_id"`
		AppName *string    `json:"app_name"`
		AppDesc *string    `json:"app_desc"`
		APIKey  *string    `json:"api_key"`
	}
	if err := json.NewDecoder(httpRequestReader.Body).Decode(&req); err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid request body")
		return
	}

	application, err := handler.appRepo.GetByID(httpRequestReader.Context(), appUUID)
	if err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}

	if req.SpaceID != nil {
		application.SpaceID = *req.SpaceID
	}
	if req.AppName != nil {
		application.AppName = *req.AppName
	}
	if req.AppDesc != nil {
		application.AppDesc = *req.AppDesc
	}
	if req.APIKey != nil {
		application.APIKey = *req.APIKey
	}

	if err := handler.appRepo.Update(httpRequestReader.Context(), application); err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}

	respondJSON(httpResponseWriter, http.StatusOK, SuccessResponse{Message: "app updated successfully", Data: application})
}

// Delete godoc
// @Summary Delete app
// @Description Delete an app by ID
// @Tags Apps
// @Security BearerAuth
// @Produce json
// @Param id path string true "App ID"
// @Success 200 {object} SuccessResponse "App deleted successfully"
// @Failure 400 {object} ErrorResponse "Invalid app ID"
// @Failure 401 {object} ErrorResponse "Unauthorized"
// @Failure 404 {object} ErrorResponse "App not found"
// @Router /apps/{id} [delete]
func (handler *AppHandler) Delete(httpResponseWriter http.ResponseWriter, httpRequestReader *http.Request) {
	appIDParam := chi.URLParam(httpRequestReader, "id")
	appUUID, err := uuid.Parse(appIDParam)
	if err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid app ID")
		return
	}

	if err := handler.appRepo.Delete(httpRequestReader.Context(), appUUID); err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}

	respondJSON(httpResponseWriter, http.StatusOK, SuccessResponse{Message: "app deleted successfully"})
}

// AssignUser godoc
// @Summary Assign user to app
// @Description Assign a user to an app
// @Tags Apps
// @Security BearerAuth
// @Produce json
// @Param id path string true "App ID"
// @Param userId path string true "User ID"
// @Success 200 {object} SuccessResponse "User assigned to app successfully"
// @Failure 400 {object} ErrorResponse "Invalid ID"
// @Failure 401 {object} ErrorResponse "Unauthorized"
// @Failure 404 {object} ErrorResponse "App or user not found"
// @Router /apps/{id}/users/{userId} [post]
func (handler *AppHandler) AssignUser(httpResponseWriter http.ResponseWriter, httpRequestReader *http.Request) {
	appIDStr := chi.URLParam(httpRequestReader, "id")
	userIDStr := chi.URLParam(httpRequestReader, "userId")

	appID, err := uuid.Parse(appIDStr)
	if err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid app ID")
		return
	}
	userID, err := uuid.Parse(userIDStr)
	if err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid user ID")
		return
	}

	if _, err := handler.appRepo.GetByID(httpRequestReader.Context(), appID); err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}
	if _, err := handler.userRepo.GetByID(httpRequestReader.Context(), userID); err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}

	if err := handler.appRepo.AssignUser(httpRequestReader.Context(), appID, userID); err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}

	respondJSON(httpResponseWriter, http.StatusOK, SuccessResponse{Message: "user assigned to app successfully"})
}

// RemoveUser godoc
// @Summary Remove user from app
// @Description Remove a user assignment from an app
// @Tags Apps
// @Security BearerAuth
// @Produce json
// @Param id path string true "App ID"
// @Param userId path string true "User ID"
// @Success 200 {object} SuccessResponse "User removed from app successfully"
// @Failure 400 {object} ErrorResponse "Invalid ID"
// @Failure 401 {object} ErrorResponse "Unauthorized"
// @Failure 404 {object} ErrorResponse "App or user not found"
// @Router /apps/{id}/users/{userId} [delete]
func (handler *AppHandler) RemoveUser(httpResponseWriter http.ResponseWriter, httpRequestReader *http.Request) {
	appIDStr := chi.URLParam(httpRequestReader, "id")
	userIDStr := chi.URLParam(httpRequestReader, "userId")

	appID, err := uuid.Parse(appIDStr)
	if err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid app ID")
		return
	}
	userID, err := uuid.Parse(userIDStr)
	if err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid user ID")
		return
	}

	if err := handler.appRepo.RemoveUser(httpRequestReader.Context(), appID, userID); err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}

	respondJSON(httpResponseWriter, http.StatusOK, SuccessResponse{Message: "user removed from app successfully"})
}

// ListUsers godoc
// @Summary List users for app
// @Description List users assigned to an app
// @Tags Apps
// @Security BearerAuth
// @Produce json
// @Param id path string true "App ID"
// @Param limit query int false "Limit" default(100)
// @Param offset query int false "Offset" default(0)
// @Success 200 {object} SuccessResponse{data=[]object{id=string,email=string,username=string,first_name=string,last_name=string,is_verified=bool,mfa_enabled=bool,is_active=bool,created_at=string,updated_at=string}} "Users"
// @Failure 400 {object} ErrorResponse "Invalid app ID"
// @Failure 401 {object} ErrorResponse "Unauthorized"
// @Failure 404 {object} ErrorResponse "App not found"
// @Router /apps/{id}/users [get]
func (handler *AppHandler) ListUsers(httpResponseWriter http.ResponseWriter, httpRequestReader *http.Request) {
	appIDParam := chi.URLParam(httpRequestReader, "id")
	appUUID, err := uuid.Parse(appIDParam)
	if err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid app ID")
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

	users, err := handler.appRepo.ListUsers(httpRequestReader.Context(), appUUID, limit, offset)
	if err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}

	respondJSON(httpResponseWriter, http.StatusOK, SuccessResponse{Data: users})
}

// ListAppsForUser godoc
// @Summary List apps for user
// @Description List apps assigned to a user
// @Tags Users
// @Security BearerAuth
// @Produce json
// @Param userId path string true "User ID"
// @Param limit query int false "Limit" default(100)
// @Param offset query int false "Offset" default(0)
// @Success 200 {object} SuccessResponse{data=[]app.App} "Apps"
// @Failure 400 {object} ErrorResponse "Invalid user ID"
// @Failure 401 {object} ErrorResponse "Unauthorized"
// @Router /users/{userId}/apps [get]
func (handler *AppHandler) ListAppsForUser(httpResponseWriter http.ResponseWriter, httpRequestReader *http.Request) {
	userIDStr := chi.URLParam(httpRequestReader, "userId")
	userUUID, err := uuid.Parse(userIDStr)
	if err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid user ID")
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

	apps, err := handler.appRepo.ListAppsForUser(httpRequestReader.Context(), userUUID, limit, offset)
	if err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}

	respondJSON(httpResponseWriter, http.StatusOK, SuccessResponse{Data: apps})
}
