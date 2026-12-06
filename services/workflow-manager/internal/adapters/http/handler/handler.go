// Package handler is workflow-manager's HTTP API. Its only caller is
// kubeopera-api, which authenticates with API_KEY and asserts who the
// request acts for in X-Kubeopera-* headers it derives from the caller's
// JWT (never forwarded from the browser).
package handler

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/ports"
	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/services"
)

const (
	HeaderTenantID    = "X-Kubeopera-Tenant-Id"
	HeaderAdmin       = "X-Kubeopera-Admin"
	HeaderPermissions = "X-Kubeopera-Permissions" // comma-separated resource:action
	HeaderUserID      = "X-Kubeopera-User-Id"
	HeaderUserEmail   = "X-Kubeopera-User-Email"
	// HeaderActingTenant: a super_admin acting for one tenant (creating its
	// pipelines, managing its models). Ignored for anyone else.
	HeaderActingTenant = "X-Kubeopera-Acting-Tenant"
)

// Deps are the services the routes call.
type Deps struct {
	Query     *services.QueryService
	Actions   *services.ActionService
	Logs      *services.LogService
	Pipelines *services.DataPipelineService
	// ML pipelines, model registry, tracking and serving auth; nil when
	// ML pipelines aren't enabled (their routes answer 503).
	MLPipelines *services.DataPipelineService
	Models      *services.ModelRegistryService
	Tracking    *services.TrackingService
	Serving     *services.ServingService
	Hub         *services.Hub
	Grants      ports.GrantRepository
	Registry    ports.ClusterRegistry
	Log         *slog.Logger
	// RequestRefresh asks the watcher to re-read the cluster registry now.
	RequestRefresh func(ctx context.Context) error
}

type ErrorResponse struct {
	Error  string   `json:"error"`
	Errors []string `json:"errors,omitempty"`
}

func RegisterRoutes(r chi.Router, d Deps) {
	h := &handler{Deps: d}
	r.Get("/health", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})

	// kubeopera-api calls this after the host is registered or a cluster
	// is connected/removed. No caller scope: it changes nothing visible.
	r.With(RequireAPIKey).Post("/internal/v1/clusters/refresh", func(w http.ResponseWriter, r *http.Request) {
		if d.RequestRefresh == nil {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if err := d.RequestRefresh(r.Context()); err != nil {
			h.writeError(w, err)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	})

	// ingress-nginx's auth subrequest for model endpoints (auth-url): a
	// public hostname plus a bearer token. Answers 200 or 401 only; the
	// NetworkPolicy lets only ingress-nginx reach it.
	r.Get("/internal/v1/inference-auth", h.inferenceAuth)

	r.Route("/api/v1", func(r chi.Router) {
		r.Use(RequireAPIKey, withScope)

		r.Get("/workflows", h.listRuns)
		r.Get("/workflows/summary", h.summary)
		r.Get("/workflows/stream", h.stream)
		r.Route("/workflows/{cluster}/{ns}/{name}", func(r chi.Router) {
			r.Get("/", h.getRun)
			r.Get("/logs/{node}", h.logs)
			r.Get("/artifacts/{node}/{artifact}", h.artifact)
			r.Post("/retry", h.retry)
			r.Post("/stop", h.stop)
			r.Post("/terminate", h.terminate)
		})
		r.Post("/workflow-templates/{cluster}/{ns}/{template}/submit", h.submit)
		r.Get("/workflow-clusters", h.clusters)

		r.Route("/access-grants", func(r chi.Router) {
			r.Use(requireAdmin)
			r.Get("/", h.listGrants)
			r.Post("/", h.createGrant)
			r.Delete("/{id}", h.deleteGrant)
		})

		data := &pipelineHandler{handler: h, Pipelines: d.Pipelines}
		r.Route("/data-pipelines", data.routes)
		r.Route("/data-secrets", func(r chi.Router) {
			r.Get("/", data.listSecrets)
			r.Put("/{name}", data.putSecret)
			r.Delete("/{name}", data.deleteSecret)
		})

		r.Group(func(r chi.Router) {
			r.Use(h.requireML)
			ml := &pipelineHandler{handler: h, Pipelines: d.MLPipelines}
			r.Route("/ml-pipelines", ml.routes)
			r.Route("/models", func(r chi.Router) {
				r.Get("/", h.listModels)
				r.Route("/{id}", func(r chi.Router) {
					r.Get("/", h.getModel)
					r.Get("/versions/{version}/files/{file}", h.modelFile)
					r.Post("/versions/{version}/promote", h.promoteVersion)
					r.Post("/versions/{version}/archive", h.archiveVersion)
					r.Post("/rollback", h.rollbackModel)
					r.Get("/deployments/{env}/endpoint", h.endpoint)
					r.Post("/approvals/{run}/approve", h.approve)
					r.Post("/approvals/{run}/reject", h.reject)
				})
			})
			r.Get("/ml-tracking/{pipeline}/runs", h.trackingRuns)
			r.Get("/ml-tracking/{pipeline}/runs/{run}/metrics/{key}", h.trackingMetric)
		})
	})
}

type handler struct{ Deps }

// RequireAPIKey checks X-Api-Key (or a Bearer token) against API_KEY and
// fails closed: with no key configured every request is refused.
func RequireAPIKey(next http.Handler) http.Handler {
	key := strings.TrimSpace(os.Getenv("API_KEY"))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		provided := r.Header.Get("X-Api-Key")
		if provided == "" {
			provided = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		}
		if key == "" || subtle.ConstantTimeCompare([]byte(provided), []byte(key)) != 1 {
			writeJSON(w, http.StatusUnauthorized, ErrorResponse{Error: "unauthorized"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

type scopeKey struct{}

// withScope builds the request's domain.Scope from kubeopera-api's
// headers. A non-admin request without a tenant is refused here -- there
// is no implicit "all tenants".
func withScope(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var permissions []string
		for _, p := range strings.Split(r.Header.Get(HeaderPermissions), ",") {
			if p = strings.TrimSpace(p); p != "" {
				permissions = append(permissions, p)
			}
		}
		scope, err := domain.NewScope(
			r.Header.Get(HeaderTenantID),
			strings.EqualFold(r.Header.Get(HeaderAdmin), "true"),
			permissions, r.Header.Get(HeaderUserID), r.Header.Get(HeaderUserEmail),
		)
		if err != nil {
			writeJSON(w, http.StatusForbidden, ErrorResponse{Error: "a tenant is required"})
			return
		}
		scope = scope.ActingFor(r.Header.Get(HeaderActingTenant))
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), scopeKey{}, scope)))
	})
}

func scopeOf(r *http.Request) domain.Scope {
	s, _ := r.Context().Value(scopeKey{}).(domain.Scope)
	return s
}

func requireAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !scopeOf(r).Admin {
			writeJSON(w, http.StatusForbidden, ErrorResponse{Error: "super_admin only"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeError maps the domain's sentinel errors to status codes.
func (h *handler) writeError(w http.ResponseWriter, err error) {
	var verr *services.ValidationError
	switch {
	case errors.As(err, &verr):
		writeJSON(w, http.StatusUnprocessableEntity, ErrorResponse{Error: "the pipeline isn't valid", Errors: verr.Errors})
	case errors.Is(err, domain.ErrNotFound):
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: err.Error()})
	case errors.Is(err, domain.ErrForbidden):
		writeJSON(w, http.StatusForbidden, ErrorResponse{Error: err.Error()})
	case errors.Is(err, domain.ErrInvalid):
		writeJSON(w, http.StatusUnprocessableEntity, ErrorResponse{Error: err.Error()})
	case errors.Is(err, domain.ErrConflict):
		writeJSON(w, http.StatusConflict, ErrorResponse{Error: err.Error()})
	case errors.Is(err, domain.ErrNotConfigured):
		writeJSON(w, http.StatusServiceUnavailable, ErrorResponse{Error: err.Error()})
	case errors.Is(err, domain.ErrUnavailable):
		writeJSON(w, http.StatusBadGateway, ErrorResponse{Error: err.Error()})
	default:
		h.Log.Error("request failed", "error", err)
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "internal error"})
	}
}

func decode(r *http.Request, v interface{}) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	if err := dec.Decode(v); err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: invalid JSON body", domain.ErrInvalid)
	}
	return nil
}

func queryInt(r *http.Request, key string, def int) int {
	if v, err := strconv.Atoi(r.URL.Query().Get(key)); err == nil {
		return v
	}
	return def
}

// ---- SSE ----------------------------------------------------------------------

type sse struct {
	w  http.ResponseWriter
	rc *http.ResponseController
}

// startSSE switches the response to an event stream and lifts the
// server's write timeout for this response only.
func startSSE(w http.ResponseWriter) *sse {
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	_ = rc.Flush()
	return &sse{w: w, rc: rc}
}

func (s *sse) event(name string, data interface{}) error {
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(s.w, "event: %s\ndata: %s\n\n", name, b); err != nil {
		return err
	}
	return s.rc.Flush()
}

func (s *sse) ping() error {
	if _, err := io.WriteString(s.w, ": ping\n\n"); err != nil {
		return err
	}
	return s.rc.Flush()
}
