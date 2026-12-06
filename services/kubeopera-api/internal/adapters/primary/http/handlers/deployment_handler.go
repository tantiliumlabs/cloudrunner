package handlers

import (
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/render"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/primary/http/dto"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/primary/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/services"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/infrastructure/validator"
	pkgerrors "github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/pkg/errors"
)

// DeploymentHandler serves an app's real rollout history (read from its
// tenant vCluster's ReplicaSets via DeploymentService, see that file) and
// implements Rollback. It holds appService directly -- not just
// deploymentService -- because every operation here needs the app's
// CloudSpaceID/TenantCRName/Namespace first (to resolve the right tenant
// vCluster) and Rollback needs appService.UpdateApp to push the
// reconstructed state back through the real CR-update/Flux path. Mirrors
// StrategyHandler's existing pattern of composing two services at the
// handler layer rather than having one service call another.
type DeploymentHandler struct {
	deploymentService *services.DeploymentService
	appService        *services.AppService
}

func NewDeploymentHandler(deploymentService *services.DeploymentService, appService *services.AppService) *DeploymentHandler {
	return &DeploymentHandler{deploymentService: deploymentService, appService: appService}
}

func (h *DeploymentHandler) ListDeployments(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "appId")
	tenantID := middleware.GetTenantID(r.Context())

	app, err := h.appService.GetApp(r.Context(), appID, tenantID)
	if err != nil {
		render.Status(r, http.StatusNotFound)
		render.JSON(w, r, dto.ErrorResponse{Error: "Not Found", Message: "App not found", Code: http.StatusNotFound})
		return
	}

	revisions, err := h.deploymentService.ListRevisions(r.Context(), app)
	if err != nil {
		render.Status(r, http.StatusInternalServerError)
		render.JSON(w, r, dto.ErrorResponse{Error: "Internal Server Error", Message: "Failed to list deployment history", Code: http.StatusInternalServerError})
		return
	}

	render.JSON(w, r, map[string]interface{}{"deployments": revisions, "total": len(revisions)})
}

// GetDeployment's {deploymentId} path param is a revision number (e.g.
// "3"), not a database row id -- there is no separate id space now that
// history is read live from Kubernetes.
func (h *DeploymentHandler) GetDeployment(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "appId")
	tenantID := middleware.GetTenantID(r.Context())

	revision, err := strconv.Atoi(chi.URLParam(r, "deploymentId"))
	if err != nil {
		render.Status(r, http.StatusBadRequest)
		render.JSON(w, r, dto.ErrorResponse{Error: "Bad Request", Message: "deploymentId must be a revision number", Code: http.StatusBadRequest})
		return
	}

	app, err := h.appService.GetApp(r.Context(), appID, tenantID)
	if err != nil {
		render.Status(r, http.StatusNotFound)
		render.JSON(w, r, dto.ErrorResponse{Error: "Not Found", Message: "App not found", Code: http.StatusNotFound})
		return
	}

	deployment, err := h.deploymentService.GetRevision(r.Context(), app, revision)
	if err != nil {
		if _, ok := err.(*pkgerrors.AppError); ok {
			render.Status(r, http.StatusNotFound)
			render.JSON(w, r, dto.ErrorResponse{Error: "Not Found", Message: "Deployment revision not found", Code: http.StatusNotFound})
			return
		}
		render.Status(r, http.StatusInternalServerError)
		render.JSON(w, r, dto.ErrorResponse{Error: "Internal Server Error", Message: "Failed to get deployment", Code: http.StatusInternalServerError})
		return
	}
	render.JSON(w, r, map[string]interface{}{"deployment": deployment})
}

// Rollback reconstructs a prior revision's Image/Port/EnvVars/Resources and
// pushes them through AppService.UpdateApp -- the exact same
// crClient.UpdateKubeOperaApp CR-update path used for every normal config
// edit (already live-verified to trigger a real app-controller Reconcile ->
// git commit -> Flux sync -> new rollout). This is deliberately NOT a
// direct kubectl-rollout-undo-style mutation of the live Deployment: this
// platform's Deployments are GitOps-managed, so a direct cluster write
// would just get silently overwritten the next time Flux reconciles against
// git. A rollback here is a normal forward edit whose new values happen to
// come from history instead of user input.
func (h *DeploymentHandler) Rollback(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "appId")
	tenantID := middleware.GetTenantID(r.Context())

	var req dto.RollbackRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		render.Status(r, http.StatusBadRequest)
		render.JSON(w, r, dto.ErrorResponse{Error: "Bad Request", Message: "Invalid request body", Code: http.StatusBadRequest})
		return
	}
	if err := validator.ValidateStruct(&req); err != nil {
		render.Status(r, http.StatusBadRequest)
		render.JSON(w, r, dto.ErrorResponse{Error: "Bad Request", Message: "Validation failed: " + err.Error(), Code: http.StatusBadRequest})
		return
	}

	app, err := h.appService.GetApp(r.Context(), appID, tenantID)
	if err != nil {
		render.Status(r, http.StatusNotFound)
		render.JSON(w, r, dto.ErrorResponse{Error: "Not Found", Message: "App not found", Code: http.StatusNotFound})
		return
	}

	target, err := h.deploymentService.GetRevision(r.Context(), app, req.Revision)
	if err != nil {
		if _, ok := err.(*pkgerrors.AppError); ok {
			render.Status(r, http.StatusNotFound)
			render.JSON(w, r, dto.ErrorResponse{Error: "Not Found", Message: "Target revision not found", Code: http.StatusNotFound})
			return
		}
		render.Status(r, http.StatusInternalServerError)
		render.JSON(w, r, dto.ErrorResponse{Error: "Internal Server Error", Message: "Failed to resolve target revision", Code: http.StatusInternalServerError})
		return
	}

	if app.FollowsImage() {
		render.Status(r, http.StatusConflict)
		render.JSON(w, r, dto.ErrorResponse{Error: "Conflict", Message: "This service keeps in step with another app's image: roll back that app, or turn off keep in step", Code: http.StatusConflict})
		return
	}

	app.Image = target.Image
	app.Configuration.Port = target.Port
	app.Configuration.EnvVars = target.EnvVars
	app.Configuration.Resources = target.Resources

	ctx := models.WithDeployKind(r.Context(), models.DeployKindRollback, map[string]any{"to_revision": target.Revision})
	if err := h.appService.UpdateApp(ctx, app, tenantID); err != nil {
		render.Status(r, http.StatusInternalServerError)
		render.JSON(w, r, dto.ErrorResponse{Error: "Internal Server Error", Message: "Rollback failed: " + err.Error(), Code: http.StatusInternalServerError})
		return
	}

	render.JSON(w, r, dto.SuccessResponse{Message: "Rollback initiated", Data: map[string]interface{}{"rolled_back_to_revision": target.Revision}})
}

// Clone/Promote/CompareDeployments/ExportDeployment/UpdateTags/UpdateNotes
// have no k8s-native equivalent (ReplicaSets carry no tags/notes, and
// clone/promote/compare/export were never implemented even under the old
// Postgres-backed design). Left as honest 501s rather than handlers that
// claim success and do nothing -- the frontend hides the corresponding UI
// affordances (see deployment-history-manager.tsx).

func (h *DeploymentHandler) CompareDeployments(w http.ResponseWriter, r *http.Request) {
	render.Status(r, http.StatusNotImplemented)
	render.JSON(w, r, dto.ErrorResponse{Error: "Not Implemented", Message: "Deployment comparison is not available", Code: http.StatusNotImplemented})
}

func (h *DeploymentHandler) Clone(w http.ResponseWriter, r *http.Request) {
	render.Status(r, http.StatusNotImplemented)
	render.JSON(w, r, dto.ErrorResponse{Error: "Not Implemented", Message: "Clone is not available", Code: http.StatusNotImplemented})
}

func (h *DeploymentHandler) Promote(w http.ResponseWriter, r *http.Request) {
	render.Status(r, http.StatusNotImplemented)
	render.JSON(w, r, dto.ErrorResponse{Error: "Not Implemented", Message: "Promote is not available", Code: http.StatusNotImplemented})
}

func (h *DeploymentHandler) ExportDeployment(w http.ResponseWriter, r *http.Request) {
	render.Status(r, http.StatusNotImplemented)
	render.JSON(w, r, dto.ErrorResponse{Error: "Not Implemented", Message: "Export is not available", Code: http.StatusNotImplemented})
}

func (h *DeploymentHandler) UpdateTags(w http.ResponseWriter, r *http.Request) {
	render.Status(r, http.StatusNotImplemented)
	render.JSON(w, r, dto.ErrorResponse{Error: "Not Implemented", Message: "Tags are not available for Kubernetes-sourced deployment history", Code: http.StatusNotImplemented})
}

func (h *DeploymentHandler) UpdateNotes(w http.ResponseWriter, r *http.Request) {
	render.Status(r, http.StatusNotImplemented)
	render.JSON(w, r, dto.ErrorResponse{Error: "Not Implemented", Message: "Notes are not available for Kubernetes-sourced deployment history", Code: http.StatusNotImplemented})
}
