package handlers

import (
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/render"
	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/primary/http/dto"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/services"
	pkgerrors "github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/pkg/errors"
)

// InternalCIHandler serves /internal/v1/tenants/{tenantId}/apps/{appId}/*,
// the service-to-service half of CI/CD deployment: build-service's deploy
// step (one per pipeline environment) sets an app's image and then polls
// its rollout. tenant_id comes from the path -- the caller is trusted via
// middleware.InternalAPIKey, never a tenant's JWT -- but every lookup is
// still tenant-scoped, so a wrong tenant/app pairing is just a 404.
type InternalCIHandler struct {
	appService *services.AppService
	logger     *zap.Logger

	// Incident fixes (internal_remediation.go); nil until WithRemediation.
	deployments *services.DeploymentService
	pods        ports.AppPodSource
}

func NewInternalCIHandler(appService *services.AppService, logger *zap.Logger) *InternalCIHandler {
	return &InternalCIHandler{appService: appService, logger: logger}
}

type setAppImageRequest struct {
	Image string `json:"image"`
	RunID string `json:"run_id"`
}

type setAppImageResponse struct {
	Generation int64  `json:"generation"`
	Image      string `json:"image"`
}

// SetAppImage: PUT /internal/v1/tenants/{tenantId}/apps/{appId}/image
// 202 {generation} once the change is handed to GitOps; 409 while the app
// is still being created (the caller retries).
func (h *InternalCIHandler) SetAppImage(w http.ResponseWriter, r *http.Request) {
	tenantID := chi.URLParam(r, "tenantId")
	appID := chi.URLParam(r, "appId")

	var req setAppImageRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.sendError(w, r, "invalid request body", http.StatusBadRequest)
		return
	}

	ctx := models.WithActor(r.Context(), models.Actor{Kind: models.ActorCI, ID: req.RunID})
	generation, err := h.appService.SetAppImage(ctx, appID, tenantID, req.Image)
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	h.logger.Info("CI/CD set app image",
		zap.String("tenant_id", tenantID), zap.String("app_id", appID),
		zap.String("image", req.Image), zap.String("run_id", req.RunID), zap.Int64("generation", generation))

	render.Status(r, http.StatusAccepted)
	render.JSON(w, r, setAppImageResponse{Generation: generation, Image: req.Image})
}

// GetRollout: GET /internal/v1/tenants/{tenantId}/apps/{appId}/rollout?image=&generation=
func (h *InternalCIHandler) GetRollout(w http.ResponseWriter, r *http.Request) {
	tenantID := chi.URLParam(r, "tenantId")
	appID := chi.URLParam(r, "appId")
	image := r.URL.Query().Get("image")
	generation, _ := strconv.ParseInt(r.URL.Query().Get("generation"), 10, 64)
	if image == "" {
		h.sendError(w, r, "image is required", http.StatusBadRequest)
		return
	}

	status, err := h.appService.ImageRolloutStatus(r.Context(), appID, tenantID, image, generation)
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	render.JSON(w, r, status)
}

func (h *InternalCIHandler) handleError(w http.ResponseWriter, r *http.Request, err error) {
	if appErr, ok := err.(*pkgerrors.AppError); ok {
		switch appErr.Code {
		case "NOT_FOUND":
			h.sendError(w, r, appErr.Message, http.StatusNotFound)
			return
		case "VALIDATION_ERROR":
			h.sendError(w, r, appErr.Message, http.StatusBadRequest)
			return
		case "CONFLICT":
			h.sendError(w, r, appErr.Message, http.StatusConflict)
			return
		}
	}
	h.logger.Error("internal CI handler error", zap.Error(err))
	h.sendError(w, r, "internal error", http.StatusInternalServerError)
}

func (h *InternalCIHandler) sendError(w http.ResponseWriter, r *http.Request, msg string, code int) {
	render.Status(r, code)
	render.JSON(w, r, dto.ErrorResponse{Error: http.StatusText(code), Message: msg, Code: code})
}
