package handler

import (
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/services"
)

func runFilter(r *http.Request) domain.RunFilter {
	q := r.URL.Query()
	f := domain.RunFilter{
		ClusterID: q.Get("cluster"), Region: q.Get("region"), Provider: q.Get("provider"),
		Namespace: q.Get("namespace"), Source: domain.Source(q.Get("source")), TemplateRef: q.Get("template"),
		DataPipelineID: q.Get("pipeline_id"), Query: q.Get("q"),
		Page: queryInt(r, "page", 1), Limit: queryInt(r, "limit", 50),
	}
	for _, p := range strings.Split(q.Get("phase"), ",") {
		if p = strings.TrimSpace(p); p != "" {
			f.Phases = append(f.Phases, p)
		}
	}
	if since := q.Get("since"); since != "" {
		if d, err := time.ParseDuration(since); err == nil && d > 0 {
			t := time.Now().Add(-d)
			f.Since = &t
		} else if t, err := time.Parse(time.RFC3339, since); err == nil {
			f.Since = &t
		}
	}
	return f
}

func (h *handler) listRuns(w http.ResponseWriter, r *http.Request) {
	f := runFilter(r)
	rows, total, err := h.Query.List(r.Context(), scopeOf(r), f)
	if err != nil {
		h.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"workflows": rows, "total": total, "page": f.Page, "limit": f.Limit})
}

func (h *handler) summary(w http.ResponseWriter, r *http.Request) {
	s, err := h.Query.Summary(r.Context(), scopeOf(r), runFilter(r))
	if err != nil {
		h.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s)
}

func (h *handler) getRun(w http.ResponseWriter, r *http.Request) {
	d, err := h.Query.Detail(r.Context(), scopeOf(r), chi.URLParam(r, "cluster"), chi.URLParam(r, "ns"), chi.URLParam(r, "name"))
	if err != nil {
		h.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

// stream pushes run changes the caller may see as SSE `run` events,
// optionally narrowed to one cluster/namespace/workflow.
func (h *handler) stream(w http.ResponseWriter, r *http.Request) {
	scope, err := h.Query.ResolveScope(r.Context(), scopeOf(r))
	if err != nil {
		h.writeError(w, err)
		return
	}
	q := r.URL.Query()
	events, cancel := h.Hub.Subscribe(services.EventFilter(scope, services.StreamFilter{
		ClusterID: q.Get("cluster"), Namespace: q.Get("namespace"), Name: q.Get("name"),
	}))
	defer cancel()

	s := startSSE(w)
	if err := s.event("ready", map[string]bool{"ok": true}); err != nil {
		return
	}
	ping := time.NewTicker(20 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case ev, ok := <-events:
			if !ok {
				return
			}
			if err := s.event("run", ev); err != nil {
				return
			}
		case <-ping.C:
			if err := s.ping(); err != nil {
				return
			}
		}
	}
}

// logs returns a step's logs as JSON, or with follow=true streams them as
// SSE `line` events until the step's container exits.
func (h *handler) logs(w http.ResponseWriter, r *http.Request) {
	cluster, ns, name, node := chi.URLParam(r, "cluster"), chi.URLParam(r, "ns"), chi.URLParam(r, "name"), chi.URLParam(r, "node")
	if r.URL.Query().Get("follow") != "true" {
		res, err := h.Logs.Logs(r.Context(), scopeOf(r), cluster, ns, name, node, queryInt(r, "tail", 0))
		if err != nil {
			h.writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, res)
		return
	}

	var s *sse
	err := h.Logs.Follow(r.Context(), scopeOf(r), cluster, ns, name, node, func(line string) error {
		if s == nil {
			s = startSSE(w)
		}
		return s.event("line", map[string]string{"line": line})
	})
	if s == nil {
		// Nothing streamed yet: a normal error response is still possible.
		if err != nil {
			h.writeError(w, err)
			return
		}
		s = startSSE(w)
	}
	if err != nil && r.Context().Err() == nil {
		_ = s.event("error", map[string]string{"error": err.Error()})
	}
	_ = s.event("end", map[string]bool{"done": true})
}

func (h *handler) artifact(w http.ResponseWriter, r *http.Request) {
	body, size, filename, err := h.Logs.Artifact(r.Context(), scopeOf(r), chi.URLParam(r, "cluster"), chi.URLParam(r, "ns"),
		chi.URLParam(r, "name"), chi.URLParam(r, "node"), chi.URLParam(r, "artifact"))
	if err != nil {
		h.writeError(w, err)
		return
	}
	defer body.Close()
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Now().Add(10 * time.Minute))
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
	if size > 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, body)
}

func (h *handler) retry(w http.ResponseWriter, r *http.Request) {
	res, err := h.Actions.Retry(r.Context(), scopeOf(r), chi.URLParam(r, "cluster"), chi.URLParam(r, "ns"), chi.URLParam(r, "name"))
	h.actionResult(w, res, err)
}

func (h *handler) stop(w http.ResponseWriter, r *http.Request) {
	res, err := h.Actions.Stop(r.Context(), scopeOf(r), chi.URLParam(r, "cluster"), chi.URLParam(r, "ns"), chi.URLParam(r, "name"))
	h.actionResult(w, res, err)
}

func (h *handler) terminate(w http.ResponseWriter, r *http.Request) {
	res, err := h.Actions.Terminate(r.Context(), scopeOf(r), chi.URLParam(r, "cluster"), chi.URLParam(r, "ns"), chi.URLParam(r, "name"))
	h.actionResult(w, res, err)
}

func (h *handler) submit(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Parameters map[string]string `json:"parameters"`
	}
	if err := decode(r, &body); err != nil {
		h.writeError(w, err)
		return
	}
	res, err := h.Actions.Submit(r.Context(), scopeOf(r), chi.URLParam(r, "cluster"), chi.URLParam(r, "ns"), chi.URLParam(r, "template"), body.Parameters)
	h.actionResult(w, res, err)
}

func (h *handler) actionResult(w http.ResponseWriter, res *services.ActionResult, err error) {
	if err != nil {
		h.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, res)
}

func (h *handler) clusters(w http.ResponseWriter, r *http.Request) {
	list, err := h.Query.Clusters(r.Context(), scopeOf(r))
	if err != nil {
		h.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"clusters": list, "host_cluster_id": h.Registry.HostID()})
}

// ---- access grants (admin) ---------------------------------------------------

func (h *handler) listGrants(w http.ResponseWriter, r *http.Request) {
	list, err := h.Grants.ListGrants(r.Context(), r.URL.Query().Get("tenant_id"))
	if err != nil {
		h.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"grants": list})
}

func (h *handler) createGrant(w http.ResponseWriter, r *http.Request) {
	var g domain.AccessGrant
	if err := decode(r, &g); err != nil {
		h.writeError(w, err)
		return
	}
	g.TenantID, g.ClusterID, g.Namespace = strings.TrimSpace(g.TenantID), strings.TrimSpace(g.ClusterID), strings.TrimSpace(g.Namespace)
	if g.TenantID == "" || g.ClusterID == "" || g.Namespace == "" {
		h.writeError(w, fmt.Errorf("%w: tenant_id, cluster_id and namespace are required", domain.ErrInvalid))
		return
	}
	if g.Namespace == domain.CINamespace || strings.HasPrefix(g.Namespace, domain.DataNamespacePrefix) {
		h.writeError(w, fmt.Errorf("%w: Tantilium-managed namespaces can't be granted", domain.ErrInvalid))
		return
	}
	g.ID, g.GrantedBy = "", scopeOf(r).Email
	if err := h.Grants.CreateGrant(r.Context(), &g); err != nil {
		h.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, g)
}

func (h *handler) deleteGrant(w http.ResponseWriter, r *http.Request) {
	if err := h.Grants.DeleteGrant(r.Context(), chi.URLParam(r, "id")); err != nil {
		h.writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
