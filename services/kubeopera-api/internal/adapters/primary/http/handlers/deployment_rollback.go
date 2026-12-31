package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"sort"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/services"
)

// DeploymentRollbackHandler is agent-runtime's way (InternalAPIKey) to put a
// tenant's app back to an earlier version:
//
//	GET  /internal/v1/deployments/revisions?namespace=&deployment_name=
//	GET  /internal/v1/deployments/memory-trend?namespace=&deployment_name=
//	POST /internal/v1/deployments/rollback {namespace, deployment_name, revision, reason, dry_run}
//
// namespace is the app's vCluster namespace on the host cluster, which is
// how agents see it. The rollback takes the dashboard's path: the app's
// record and Git change, and Flux applies it. A dry run changes nothing and
// says what would change; agent-runtime shows it to the approver.
//
// The caller names the revision, so what runs is what was approved. The
// platform's own services are refused: Flux owns them, and would undo
// anything done here.
//
//	400 missing or invalid field
//	404 no such app or revision
//	409 nothing to change, a platform service, or an app that follows another
type DeploymentRollbackHandler struct {
	finder      appFinder
	apps        *services.AppService
	deployments *services.DeploymentService
	logger      *zap.Logger
	memory      memoryTrender // nil without Prometheus
}

// memoryTrender measures how an app's memory use is changing.
type memoryTrender interface {
	Trend(ctx context.Context, app *models.App) (*services.AppMemoryTrend, error)
}

// WithMemoryTrend turns on the memory-trend route.
func (h *DeploymentRollbackHandler) WithMemoryTrend(m memoryTrender) *DeploymentRollbackHandler {
	h.memory = m
	return h
}

func NewDeploymentRollbackHandler(finder appFinder, apps *services.AppService, deployments *services.DeploymentService, logger *zap.Logger) *DeploymentRollbackHandler {
	return &DeploymentRollbackHandler{finder: finder, apps: apps, deployments: deployments, logger: logger}
}

type rollbackRequest struct {
	Namespace string `json:"namespace"`
	Name      string `json:"deployment_name"`
	Revision  int    `json:"revision"`
	Reason    string `json:"reason"`
	DryRun    bool   `json:"dry_run"`
}

type rollbackRevision struct {
	Revision  int       `json:"revision"`
	Image     string    `json:"image"`
	CreatedAt time.Time `json:"created_at"`
	Current   bool      `json:"current"`
	// SameAsCurrent is a revision with the current image and settings (one
	// left by a restart): going back to it would change nothing.
	SameAsCurrent bool `json:"same_as_current,omitempty"`
}

type rollbackResult struct {
	Namespace    string `json:"namespace"`
	Name         string `json:"deployment_name"`
	DryRun       bool   `json:"dry_run"`
	FromRevision int    `json:"from_revision"`
	ToRevision   int    `json:"to_revision"`
	FromImage    string `json:"from_image"`
	ToImage      string `json:"to_image"`
	Plan         string `json:"plan"`
}

// rollbackRefusal is an answer for the caller, as opposed to a failure.
type rollbackRefusal struct {
	code int
	msg  string
}

func (e *rollbackRefusal) Error() string { return e.msg }

func refuse(code int, format string, args ...any) error {
	return &rollbackRefusal{code: code, msg: fmt.Sprintf(format, args...)}
}

// find returns the app and its revisions, newest first.
func (h *DeploymentRollbackHandler) find(ctx context.Context, namespace, name string) (*models.App, []ports.DeploymentRevision, error) {
	crName, isVCluster := strings.CutPrefix(namespace, vClusterNamespacePrefix)
	if !isVCluster || crName == "" {
		return nil, nil, refuse(http.StatusConflict,
			"%s/%s isn't a customer app. The platform's own services are deployed from Git and Flux would undo a rollback made here: revert the change in the gitops repository instead", namespace, name)
	}
	apps, _, err := h.finder.FindAll(ctx, ports.AppFilter{TenantCRName: crName, PerPage: 1000})
	if err != nil {
		return nil, nil, fmt.Errorf("find app: %w", err)
	}
	for _, a := range apps {
		if a.Name != name || a.TenantCRName != crName || a.TenantID == "" {
			continue
		}
		app, err := h.apps.GetApp(ctx, a.ID, a.TenantID)
		if err != nil {
			return nil, nil, fmt.Errorf("read app: %w", err)
		}
		revs, err := h.deployments.ListRevisions(ctx, app)
		if err != nil {
			return nil, nil, fmt.Errorf("list revisions: %w", err)
		}
		return app, revs, nil
	}
	return nil, nil, refuse(http.StatusNotFound, "no app called %s in %s", name, namespace)
}

// sameVersion reports whether two revisions run the same thing.
func sameVersion(a, b ports.DeploymentRevision) bool {
	return a.Image == b.Image && a.Port == b.Port && a.Resources == b.Resources && len(changedEnv(a, b)) == 0
}

// changedEnv names the environment variables that differ. Names only: the
// values can be secret.
func changedEnv(a, b ports.DeploymentRevision) []string {
	index := func(vars []models.EnvVar) map[string]models.EnvVar {
		m := make(map[string]models.EnvVar, len(vars))
		for _, v := range vars {
			m[v.Key] = v
		}
		return m
	}
	am, bm := index(a.EnvVars), index(b.EnvVars)
	var names []string
	for k, v := range am {
		if w, ok := bm[k]; !ok || !reflect.DeepEqual(v, w) {
			names = append(names, k)
		}
	}
	for k := range bm {
		if _, ok := am[k]; !ok {
			names = append(names, k)
		}
	}
	sort.Strings(names)
	return names
}

// Revisions lists what an app can be put back to, newest first.
func (h *DeploymentRollbackHandler) Revisions(w http.ResponseWriter, r *http.Request) {
	ns, name := strings.TrimSpace(r.URL.Query().Get("namespace")), strings.TrimSpace(r.URL.Query().Get("deployment_name"))
	if ns == "" || name == "" {
		http.Error(w, "namespace and deployment_name are required", http.StatusBadRequest)
		return
	}
	_, revs, err := h.find(r.Context(), ns, name)
	if err != nil {
		h.fail(w, ns, name, err)
		return
	}
	out := make([]rollbackRevision, 0, len(revs))
	for i, rv := range revs {
		// The newest revision is the one the app is meant to run. During a
		// stuck rollout an older one has pods too, so IsCurrent can't tell.
		out = append(out, rollbackRevision{Revision: rv.Revision, Image: rv.Image, CreatedAt: rv.CreatedAt,
			Current: i == 0, SameAsCurrent: i > 0 && sameVersion(revs[0], rv)})
	}
	writeRollback(w, map[string]any{"namespace": ns, "deployment_name": name, "revisions": out})
}

// MemoryTrend is each copy's memory use lately, how fast it grows and when it
// would reach its limit.
func (h *DeploymentRollbackHandler) MemoryTrend(w http.ResponseWriter, r *http.Request) {
	ns, name := strings.TrimSpace(r.URL.Query().Get("namespace")), strings.TrimSpace(r.URL.Query().Get("deployment_name"))
	if ns == "" || name == "" {
		http.Error(w, "namespace and deployment_name are required", http.StatusBadRequest)
		return
	}
	if h.memory == nil {
		http.Error(w, "memory measurements aren't available here", http.StatusServiceUnavailable)
		return
	}
	app, _, err := h.find(r.Context(), ns, name)
	if err != nil {
		h.fail(w, ns, name, err)
		return
	}
	trend, err := h.memory.Trend(r.Context(), app)
	if err != nil {
		h.logger.Error("memory trend failed", zap.String("app_id", app.ID), zap.Error(err))
		http.Error(w, "memory use couldn't be read just now", http.StatusBadGateway)
		return
	}
	writeRollback(w, trend)
}

// Rollback puts an app back to one of its earlier revisions.
func (h *DeploymentRollbackHandler) Rollback(w http.ResponseWriter, r *http.Request) {
	var req rollbackRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<14)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	req.Namespace, req.Name = strings.TrimSpace(req.Namespace), strings.TrimSpace(req.Name)
	if req.Namespace == "" || req.Name == "" || req.Revision <= 0 {
		http.Error(w, "namespace, deployment_name and revision are required", http.StatusBadRequest)
		return
	}
	out, err := h.rollback(r.Context(), req)
	if err != nil {
		h.fail(w, req.Namespace, req.Name, err)
		return
	}
	writeRollback(w, out)
}

func (h *DeploymentRollbackHandler) rollback(ctx context.Context, req rollbackRequest) (*rollbackResult, error) {
	app, revs, err := h.find(ctx, req.Namespace, req.Name)
	if err != nil {
		return nil, err
	}
	var target *ports.DeploymentRevision
	for i := range revs {
		if revs[i].Revision == req.Revision {
			target = &revs[i]
		}
	}
	if target == nil {
		return nil, refuse(http.StatusNotFound, "%s has no revision %d", req.Name, req.Revision)
	}
	current := revs[0]
	if sameVersion(current, *target) {
		return nil, refuse(http.StatusConflict, "revision %d of %s is the version it already runs: there is nothing to roll back", req.Revision, req.Name)
	}
	if app.FollowsImage() {
		return nil, refuse(http.StatusConflict, "%s keeps in step with another app's image: roll back that app instead", req.Name)
	}

	out := &rollbackResult{
		Namespace: req.Namespace, Name: req.Name, DryRun: req.DryRun,
		FromRevision: current.Revision, ToRevision: target.Revision,
		FromImage: current.Image, ToImage: target.Image,
	}
	if req.DryRun {
		out.Plan = fmt.Sprintf("Puts %s back from revision %d to revision %d (deployed %s). %s The change is committed to Git, and the app's pods are replaced once Flux applies it.",
			req.Name, current.Revision, target.Revision, target.CreatedAt.UTC().Format("2 Jan 2006 15:04 UTC"), describeRollback(current, *target))
		return out, nil
	}

	ctx = models.WithActor(ctx, models.Actor{Kind: models.ActorSystem, ID: "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime"})
	if _, err := rollbackApp(ctx, h.apps, h.deployments, app, target.Revision, map[string]any{"reason": req.Reason}); err != nil {
		return nil, err
	}
	h.logger.Info("app rolled back for agent-runtime", zap.String("app_id", app.ID), zap.String("namespace", req.Namespace),
		zap.Int("from_revision", current.Revision), zap.Int("to_revision", target.Revision), zap.String("reason", req.Reason))
	out.Plan = fmt.Sprintf("Rollback of %s to revision %d started. Flux applies it within a few minutes.", req.Name, target.Revision)
	return out, nil
}

// describeRollback says in plain words what differs between two revisions.
func describeRollback(from, to ports.DeploymentRevision) string {
	var parts []string
	add := func(what, a, b string) {
		if a != b {
			parts = append(parts, fmt.Sprintf("%s: %s becomes %s.", what, a, b))
		}
	}
	add("Image", from.Image, to.Image)
	add("Port", fmt.Sprint(from.Port), fmt.Sprint(to.Port))
	add("CPU request", from.Resources.Requests.CPU, to.Resources.Requests.CPU)
	add("CPU limit", from.Resources.Limits.CPU, to.Resources.Limits.CPU)
	add("Memory request", from.Resources.Requests.Memory, to.Resources.Requests.Memory)
	add("Memory limit", from.Resources.Limits.Memory, to.Resources.Limits.Memory)
	if names := changedEnv(from, to); len(names) > 0 {
		parts = append(parts, "Environment variables that change: "+strings.Join(names, ", ")+".")
	}
	if from.Image == to.Image {
		parts = append([]string{"The image stays the same."}, parts...)
	}
	return strings.Join(parts, " ")
}

func (h *DeploymentRollbackHandler) fail(w http.ResponseWriter, namespace, name string, err error) {
	var refused *rollbackRefusal
	if errors.As(err, &refused) {
		http.Error(w, refused.msg, refused.code)
		return
	}
	h.logger.Error("deployment rollback failed", zap.String("namespace", namespace), zap.String("name", name), zap.Error(err))
	http.Error(w, "deployment rollback failed", http.StatusBadGateway)
}

func writeRollback(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
