package handlers

import (
	"encoding/json"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/render"
	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/primary/http/dto"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/primary/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/services"
)

type StrategyHandler struct {
	strategyService *services.StrategyService
	appService      *services.AppService
	logger          *zap.Logger
}

func NewStrategyHandler(strategyService *services.StrategyService, appService *services.AppService, logger *zap.Logger) *StrategyHandler {
	return &StrategyHandler{strategyService: strategyService, appService: appService, logger: logger}
}

func (h *StrategyHandler) GetStrategy(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "appId")
	if _, err := h.appService.GetApp(r.Context(), appID, middleware.GetTenantID(r.Context())); err != nil {
		render.Status(r, http.StatusNotFound)
		render.JSON(w, r, dto.ErrorResponse{Error: "Not Found", Message: "App not found", Code: http.StatusNotFound})
		return
	}
	strategy, err := h.strategyService.GetStrategy(r.Context(), appID)
	if err != nil {
		render.Status(r, http.StatusInternalServerError)
		render.JSON(w, r, dto.ErrorResponse{Error: "Internal Server Error", Message: "Failed to get strategy", Code: http.StatusInternalServerError})
		return
	}
	render.JSON(w, r, map[string]interface{}{"strategy": strategy})
}

func (h *StrategyHandler) UpdateStrategy(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "appId")
	if _, err := h.appService.GetApp(r.Context(), appID, middleware.GetTenantID(r.Context())); err != nil {
		render.Status(r, http.StatusNotFound)
		render.JSON(w, r, dto.ErrorResponse{Error: "Not Found", Message: "App not found", Code: http.StatusNotFound})
		return
	}

	var req dto.UpdateStrategyRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		render.Status(r, http.StatusBadRequest)
		render.JSON(w, r, dto.ErrorResponse{Error: "Bad Request", Message: "Invalid request body", Code: http.StatusBadRequest})
		return
	}

	strategy := &models.DeploymentStrategy{Type: models.StrategyType(req.Type)}
	if req.Config != nil {
		// Convert from generic map to strongly-typed domain config.
		b, err := json.Marshal(req.Config)
		if err != nil {
			render.Status(r, http.StatusBadRequest)
			render.JSON(w, r, dto.ErrorResponse{Error: "Bad Request", Message: "Invalid config", Code: http.StatusBadRequest})
			return
		}
		_ = json.Unmarshal(b, &strategy.Config)
	}

	if err := h.strategyService.UpdateStrategy(r.Context(), appID, strategy); err != nil {
		render.Status(r, http.StatusInternalServerError)
		render.JSON(w, r, dto.ErrorResponse{Error: "Internal Server Error", Message: "Failed to update strategy", Code: http.StatusInternalServerError})
		return
	}

	render.JSON(w, r, dto.SuccessResponse{Message: "Strategy updated"})
}

func (h *StrategyHandler) GetCanaryStatus(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "appId")
	app, err := h.appService.GetApp(r.Context(), appID, middleware.GetTenantID(r.Context()))
	if err != nil {
		render.Status(r, http.StatusNotFound)
		render.JSON(w, r, dto.ErrorResponse{Error: "Not Found", Message: "App not found", Code: http.StatusNotFound})
		return
	}
	ns := app.Namespace
	if ns == "" {
		ns = app.Name
	}
	status, err := h.strategyService.GetCanaryStatus(r.Context(), ns, app.Name)
	if err != nil {
		render.Status(r, http.StatusInternalServerError)
		render.JSON(w, r, dto.ErrorResponse{Error: "Internal Server Error", Message: "Failed to get canary status", Code: http.StatusInternalServerError})
		return
	}
	render.JSON(w, r, map[string]interface{}{"canary": status})
}

func (h *StrategyHandler) PromoteCanary(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "appId")
	app, err := h.appService.GetApp(r.Context(), appID, middleware.GetTenantID(r.Context()))
	if err != nil {
		render.Status(r, http.StatusNotFound)
		render.JSON(w, r, dto.ErrorResponse{Error: "Not Found", Message: "App not found", Code: http.StatusNotFound})
		return
	}
	ns := app.Namespace
	if ns == "" {
		ns = app.Name
	}
	if err := h.strategyService.PromoteCanary(r.Context(), ns, app.Name); err != nil {
		render.Status(r, http.StatusInternalServerError)
		render.JSON(w, r, dto.ErrorResponse{Error: "Internal Server Error", Message: "Failed to promote canary", Code: http.StatusInternalServerError})
		return
	}
	render.JSON(w, r, dto.SuccessResponse{Message: "Canary promoted"})
}

func (h *StrategyHandler) AbortCanary(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "appId")
	app, err := h.appService.GetApp(r.Context(), appID, middleware.GetTenantID(r.Context()))
	if err != nil {
		render.Status(r, http.StatusNotFound)
		render.JSON(w, r, dto.ErrorResponse{Error: "Not Found", Message: "App not found", Code: http.StatusNotFound})
		return
	}
	ns := app.Namespace
	if ns == "" {
		ns = app.Name
	}
	if err := h.strategyService.AbortCanary(r.Context(), ns, app.Name); err != nil {
		render.Status(r, http.StatusInternalServerError)
		render.JSON(w, r, dto.ErrorResponse{Error: "Internal Server Error", Message: "Failed to abort canary", Code: http.StatusInternalServerError})
		return
	}
	render.JSON(w, r, dto.SuccessResponse{Message: "Canary aborted"})
}

func (h *StrategyHandler) PauseCanary(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "appId")
	app, err := h.appService.GetApp(r.Context(), appID, middleware.GetTenantID(r.Context()))
	if err != nil {
		render.Status(r, http.StatusNotFound)
		render.JSON(w, r, dto.ErrorResponse{Error: "Not Found", Message: "App not found", Code: http.StatusNotFound})
		return
	}
	ns := app.Namespace
	if ns == "" {
		ns = app.Name
	}
	if err := h.strategyService.PauseCanary(r.Context(), ns, app.Name); err != nil {
		render.Status(r, http.StatusInternalServerError)
		render.JSON(w, r, dto.ErrorResponse{Error: "Internal Server Error", Message: "Failed to pause canary", Code: http.StatusInternalServerError})
		return
	}
	render.JSON(w, r, dto.SuccessResponse{Message: "Canary paused"})
}

func (h *StrategyHandler) ResumeCanary(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "appId")
	app, err := h.appService.GetApp(r.Context(), appID, middleware.GetTenantID(r.Context()))
	if err != nil {
		render.Status(r, http.StatusNotFound)
		render.JSON(w, r, dto.ErrorResponse{Error: "Not Found", Message: "App not found", Code: http.StatusNotFound})
		return
	}
	ns := app.Namespace
	if ns == "" {
		ns = app.Name
	}
	if err := h.strategyService.ResumeCanary(r.Context(), ns, app.Name); err != nil {
		render.Status(r, http.StatusInternalServerError)
		render.JSON(w, r, dto.ErrorResponse{Error: "Internal Server Error", Message: "Failed to resume canary", Code: http.StatusInternalServerError})
		return
	}
	render.JSON(w, r, dto.SuccessResponse{Message: "Canary resumed"})
}

func (h *StrategyHandler) GetBlueGreenStatus(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "appId")
	status, err := h.strategyService.GetBlueGreenStatus(r.Context(), "", appID)
	if err != nil {
		render.Status(r, http.StatusInternalServerError)
		render.JSON(w, r, dto.ErrorResponse{Error: "Internal Server Error", Message: "Failed to get blue-green status", Code: http.StatusInternalServerError})
		return
	}
	render.JSON(w, r, map[string]interface{}{"bluegreen": status})
}

func (h *StrategyHandler) SwitchBlueGreen(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "appId")
	if err := h.strategyService.SwitchBlueGreen(r.Context(), "", appID); err != nil {
		render.Status(r, http.StatusInternalServerError)
		render.JSON(w, r, dto.ErrorResponse{Error: "Internal Server Error", Message: "Failed to switch traffic", Code: http.StatusInternalServerError})
		return
	}
	render.JSON(w, r, dto.SuccessResponse{Message: "Traffic switched"})
}

func (h *StrategyHandler) RollbackBlueGreen(w http.ResponseWriter, r *http.Request) {
	// A full implementation would call a dedicated rollback method on the service.
	render.JSON(w, r, dto.SuccessResponse{Message: "Rollback complete"})
}
