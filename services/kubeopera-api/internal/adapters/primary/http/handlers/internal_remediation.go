package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/render"
	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/services"
	pkgerrors "github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/pkg/errors"
)

// The /internal/v1/tenants/{tenantId}/apps/{appId}/{revisions,rollback,
// memory,health} routes are incident-manager's half of incident fixes: it
// proposes a fix, the tenant approves it there, and incident-manager applies
// it here on the tenant's behalf (actor = the approving user) and then
// watches health until the fix is verified. Same trust model as the CI
// routes: shared key, tenant from the path, every lookup tenant-scoped.

// WithRemediation enables those routes. pods may be nil (no cluster
// access), in which case health answers 503.
func (h *InternalCIHandler) WithRemediation(deployments *services.DeploymentService, pods ports.AppPodSource) *InternalCIHandler {
	h.deployments = deployments
	h.pods = pods
	return h
}

// remediationActor is who approved the change in incident-manager.
type remediationActor struct {
	ActorID       string `json:"actor_id"`
	ActorEmail    string `json:"actor_email"`
	IncidentID    string `json:"incident_id"`
	RemediationID string `json:"remediation_id"`
}

func (a remediationActor) context(ctx context.Context) context.Context {
	return models.WithActor(ctx, models.Actor{Kind: models.ActorUser, ID: a.ActorID, Email: a.ActorEmail})
}

// revisionView is a DeploymentRevision without its env vars, which can hold
// secret values and aren't needed to choose a rollback target.
type revisionView struct {
	Revision  int              `json:"revision"`
	Image     string           `json:"image"`
	Resources models.Resources `json:"resources"`
	Replicas  int32            `json:"replicas"`
	CreatedAt time.Time        `json:"created_at"`
	IsCurrent bool             `json:"is_current"`
}

func (h *InternalCIHandler) remediationApp(w http.ResponseWriter, r *http.Request) *models.App {
	if h.deployments == nil {
		h.sendError(w, r, "incident fixes are not enabled", http.StatusServiceUnavailable)
		return nil
	}
	app, err := h.appService.GetApp(r.Context(), chi.URLParam(r, "appId"), chi.URLParam(r, "tenantId"))
	if err != nil {
		h.handleError(w, r, err)
		return nil
	}
	return app
}

// ListRevisions: GET /internal/v1/tenants/{tenantId}/apps/{appId}/revisions
// Newest first, as Kubernetes keeps them.
func (h *InternalCIHandler) ListRevisions(w http.ResponseWriter, r *http.Request) {
	app := h.remediationApp(w, r)
	if app == nil {
		return
	}
	revs, err := h.deployments.ListRevisions(r.Context(), app)
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	out := make([]revisionView, 0, len(revs))
	for _, rv := range revs {
		out = append(out, revisionView{Revision: rv.Revision, Image: rv.Image, Resources: rv.Resources, Replicas: rv.Replicas, CreatedAt: rv.CreatedAt, IsCurrent: rv.IsCurrent})
	}
	render.JSON(w, r, map[string]any{"revisions": out, "resources": app.Configuration.Resources, "replicas": app.Replicas.Desired})
}

type internalRollbackRequest struct {
	Revision int `json:"revision"`
	remediationActor
}

// Rollback: POST /internal/v1/tenants/{tenantId}/apps/{appId}/rollback
// The same rollback as POST /api/v1/apps/{id}/rollback, made as the user
// who approved it.
func (h *InternalCIHandler) Rollback(w http.ResponseWriter, r *http.Request) {
	var req internalRollbackRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Revision <= 0 {
		h.sendError(w, r, "revision is required", http.StatusBadRequest)
		return
	}
	app := h.remediationApp(w, r)
	if app == nil {
		return
	}
	ctx := req.context(r.Context())
	target, err := rollbackApp(ctx, h.appService, h.deployments, app, req.Revision, map[string]any{
		"incident_id": req.IncidentID, "remediation_id": req.RemediationID,
	})
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	h.logger.Info("incident fix: rolled back",
		zap.String("app_id", app.ID), zap.Int("revision", target.Revision),
		zap.String("incident_id", req.IncidentID), zap.String("actor", req.ActorEmail))
	render.JSON(w, r, map[string]any{"rolled_back_to_revision": target.Revision, "image": target.Image})
}

type internalMemoryRequest struct {
	Limit   string `json:"limit"`
	Request string `json:"request"` // optional; kept as it is when empty
	remediationActor
}

// SetMemory: PUT /internal/v1/tenants/{tenantId}/apps/{appId}/memory
// Changes only the memory limit (and optionally request); answers with the
// previous values so the change can be undone.
func (h *InternalCIHandler) SetMemory(w http.ResponseWriter, r *http.Request) {
	var req internalMemoryRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Limit) == "" {
		h.sendError(w, r, "limit is required", http.StatusBadRequest)
		return
	}
	app := h.remediationApp(w, r)
	if app == nil {
		return
	}
	prev := app.Configuration.Resources
	app.Configuration.Resources.Limits.Memory = req.Limit
	if req.Request != "" {
		app.Configuration.Resources.Requests.Memory = req.Request
	}
	ctx := models.WithDeployKind(req.context(r.Context()), models.DeployKindScale, map[string]any{
		"memory_limit": req.Limit, "incident_id": req.IncidentID, "remediation_id": req.RemediationID,
	})
	if err := h.appService.UpdateApp(ctx, app, app.TenantID); err != nil {
		h.handleError(w, r, err)
		return
	}
	render.JSON(w, r, map[string]any{
		"previous_limit": prev.Limits.Memory, "previous_request": prev.Requests.Memory,
		"limit": app.Configuration.Resources.Limits.Memory, "request": app.Configuration.Resources.Requests.Memory,
	})
}

type appHealthView struct {
	Healthy  bool                    `json:"healthy"`
	Kind     models.SignalKind       `json:"kind,omitempty"`
	Severity string                  `json:"severity,omitempty"`
	Summary  string                  `json:"summary,omitempty"`
	Evidence []models.SignalEvidence `json:"evidence,omitempty"`
	Ready    int                     `json:"ready"`
	Desired  int                     `json:"desired"`
	// Images are what the ready copies run, so a caller can tell a rollout
	// to a given image has finished.
	Images      []string `json:"images"`
	MaxRestarts int      `json:"max_restarts"`
}

// Health: GET /internal/v1/tenants/{tenantId}/apps/{appId}/health
// The same diagnosis the app health watcher makes, on demand.
func (h *InternalCIHandler) Health(w http.ResponseWriter, r *http.Request) {
	app := h.remediationApp(w, r)
	if app == nil {
		return
	}
	if h.pods == nil {
		h.sendError(w, r, "app health needs cluster access", http.StatusServiceUnavailable)
		return
	}
	snap, err := h.pods.AppPods(r.Context(), app)
	if err != nil {
		h.sendError(w, r, "app health is unavailable right now", http.StatusServiceUnavailable)
		return
	}
	d := models.DiagnosePods(app.Name, snap.Desired, snap.Pods, time.Now())
	view := appHealthView{
		Healthy: d.Kind == "", Kind: d.Kind, Severity: d.Severity, Summary: d.Summary, Evidence: d.Evidence,
		Desired: snap.Desired, Images: []string{},
	}
	seen := map[string]bool{}
	for _, p := range snap.Pods {
		if p.Ready {
			view.Ready++
		}
		for _, c := range p.Containers {
			if c.RestartCount > view.MaxRestarts {
				view.MaxRestarts = c.RestartCount
			}
			if p.Ready && !seen[c.Image] {
				seen[c.Image] = true
				view.Images = append(view.Images, c.Image)
			}
		}
	}
	render.JSON(w, r, view)
}

// rollbackApp puts app back to one of its earlier revisions through the
// normal update path (GitOps), labelled as a rollback.
func rollbackApp(ctx context.Context, apps *services.AppService, deployments *services.DeploymentService, app *models.App, revision int, detail map[string]any) (*ports.DeploymentRevision, error) {
	target, err := deployments.GetRevision(ctx, app, revision)
	if err != nil {
		return nil, err
	}
	app.Image = target.Image
	app.Configuration.Port = target.Port
	app.Configuration.EnvVars = target.EnvVars
	app.Configuration.Resources = target.Resources

	d := map[string]any{"to_revision": target.Revision}
	for k, v := range detail {
		if v != "" {
			d[k] = v
		}
	}
	if err := apps.UpdateApp(models.WithDeployKind(ctx, models.DeployKindRollback, d), app, app.TenantID); err != nil {
		return nil, pkgerrors.NewInternalError("rollback failed", err)
	}
	return target, nil
}
