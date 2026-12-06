package handlers

import (
	"context"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/render"
	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/primary/http/dto"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/primary/http/middleware"
)

// WorkflowHandler is the tenant-aware gateway in front of workflow-manager
// (cross-cluster Argo workflows + data pipelines). Like PipelineHandler, it
// is the only holder of workflow-manager's API key; unlike it, the caller's
// identity travels as X-Kubeopera-* headers built here from the JWT -- the
// browser's own headers are never forwarded, so they can't be spoofed.
//
// workflow-manager mirrors this service's /api/v1 paths, so every route is
// a straight pass-through of method, path, query and body. Event streams,
// followed logs and artifact downloads are streamed, never buffered.
type WorkflowHandler struct {
	baseURL string
	apiKey  string
	client  *http.Client
	logger  *zap.Logger
}

func NewWorkflowHandler(baseURL, apiKey string, logger *zap.Logger) *WorkflowHandler {
	return &WorkflowHandler{
		baseURL: strings.TrimRight(baseURL, "/"),
		apiKey:  apiKey,
		// No client timeout: streams are long-lived. Regular calls get a
		// context deadline instead (see Proxy).
		client: &http.Client{},
		logger: logger,
	}
}

func isStreaming(r *http.Request) bool {
	p := r.URL.Path
	return strings.HasSuffix(p, "/workflows/stream") ||
		r.URL.Query().Get("follow") == "true" ||
		strings.Contains(p, "/artifacts/") ||
		strings.Contains(p, "/models/") && strings.Contains(p, "/files/")
}

// Proxy forwards the request to workflow-manager as the caller.
func (h *WorkflowHandler) Proxy(w http.ResponseWriter, r *http.Request) {
	if h.apiKey == "" {
		h.fail(w, r, http.StatusServiceUnavailable, "Service Unavailable", "workflow management isn't configured")
		return
	}
	ctx := r.Context()
	tenantID := middleware.GetTenantID(ctx)
	admin := middleware.GetUserType(ctx) == "super_admin"
	// A customer token without a tenant must never reach an upstream that
	// could read a missing tenant as "every tenant".
	if !admin && strings.TrimSpace(tenantID) == "" {
		h.fail(w, r, http.StatusForbidden, "Forbidden", "your account isn't attached to a tenant")
		return
	}

	streaming := isStreaming(r)
	if !streaming {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
	}

	var body io.Reader
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		body = io.LimitReader(r.Body, 1<<20)
	}
	target := h.baseURL + r.URL.EscapedPath()
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	req, err := http.NewRequestWithContext(ctx, r.Method, target, body)
	if err != nil {
		h.fail(w, r, http.StatusInternalServerError, "Internal Server Error", "failed to build upstream request")
		return
	}
	req.Header.Set("X-Api-Key", h.apiKey)
	req.Header.Set("X-Kubeopera-Tenant-Id", tenantID)
	if admin {
		req.Header.Set("X-Kubeopera-Admin", "true")
	}
	// Every "resource:action" permission, comma-joined: workflow-manager
	// decides what the caller may change from these (super_admins: all).
	req.Header.Set("X-Kubeopera-Permissions", strings.Join(middleware.GetPermissions(ctx), ","))
	req.Header.Set("X-Kubeopera-User-Id", middleware.GetUserID(ctx))
	req.Header.Set("X-Kubeopera-User-Email", middleware.GetUserEmail(ctx))
	// A super_admin may act for one tenant (?acting_tenant=<id>): create
	// its pipelines, manage its models. Anyone else's request never
	// carries it -- their tenant is the JWT's.
	if acting := strings.TrimSpace(r.URL.Query().Get("acting_tenant")); admin && acting != "" {
		req.Header.Set("X-Kubeopera-Acting-Tenant", acting)
	}
	if ct := r.Header.Get("Content-Type"); ct != "" && body != nil {
		req.Header.Set("Content-Type", ct)
	}
	if a := r.Header.Get("Accept"); a != "" {
		req.Header.Set("Accept", a)
	}

	resp, err := h.client.Do(req)
	if err != nil {
		if r.Context().Err() != nil {
			return // client went away
		}
		h.logger.Error("workflow-manager request failed", zap.String("path", r.URL.Path), zap.Error(err))
		h.fail(w, r, http.StatusBadGateway, "Bad Gateway", "workflow-manager is unreachable")
		return
	}
	defer resp.Body.Close()

	for _, k := range []string{"Content-Type", "Content-Disposition", "Content-Length", "Cache-Control"} {
		if v := resp.Header.Get(k); v != "" {
			w.Header().Set(k, v)
		}
	}
	if !streaming {
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
		return
	}

	// Lift this server's WriteTimeout for this response, and flush as
	// bytes arrive so SSE events aren't held in a buffer.
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(resp.StatusCode)
	_ = rc.Flush()
	buf := make([]byte, 32*1024)
	for {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			_ = rc.Flush()
		}
		if err != nil {
			return
		}
	}
}

func (h *WorkflowHandler) fail(w http.ResponseWriter, r *http.Request, status int, title, msg string) {
	render.Status(r, status)
	render.JSON(w, r, dto.ErrorResponse{Error: title, Message: msg, Code: status})
}

// NotifyClustersChanged asks workflow-manager to re-read the cluster
// registry now (best effort; it also refreshes every few minutes).
func (h *WorkflowHandler) NotifyClustersChanged() {
	if h.apiKey == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.baseURL+"/internal/v1/clusters/refresh", nil)
	if err != nil {
		return
	}
	req.Header.Set("X-Api-Key", h.apiKey)
	resp, err := h.client.Do(req)
	if err != nil {
		h.logger.Warn("notifying workflow-manager of a cluster change failed", zap.Error(err))
		return
	}
	resp.Body.Close()
}
