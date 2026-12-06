package handler

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/domain"
)

// requireML answers 503 on ML routes when ML pipelines aren't enabled.
func (h *handler) requireML(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h.MLPipelines == nil || h.Models == nil {
			h.writeError(w, fmt.Errorf("%w: ML pipelines aren't enabled on this installation", domain.ErrNotConfigured))
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (h *handler) listModels(w http.ResponseWriter, r *http.Request) {
	list, err := h.Models.List(r.Context(), scopeOf(r))
	if err != nil {
		h.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"models": list})
}

func (h *handler) getModel(w http.ResponseWriter, r *http.Request) {
	m, err := h.Models.Get(r.Context(), scopeOf(r), chi.URLParam(r, "id"))
	if err != nil {
		h.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

func versionParam(r *http.Request) (int, error) {
	v, err := strconv.Atoi(chi.URLParam(r, "version"))
	if err != nil || v <= 0 {
		return 0, fmt.Errorf("%w: invalid version", domain.ErrInvalid)
	}
	return v, nil
}

func (h *handler) modelFile(w http.ResponseWriter, r *http.Request) {
	v, err := versionParam(r)
	if err != nil {
		h.writeError(w, err)
		return
	}
	name := chi.URLParam(r, "file")
	rc, size, err := h.Models.File(r.Context(), scopeOf(r), chi.URLParam(r, "id"), v, name)
	if err != nil {
		h.writeError(w, err)
		return
	}
	defer rc.Close()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", "attachment; filename="+strconv.Quote(name))
	if size > 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, rc)
}

func (h *handler) promoteVersion(w http.ResponseWriter, r *http.Request) {
	v, err := versionParam(r)
	if err != nil {
		h.writeError(w, err)
		return
	}
	res, err := h.Models.Promote(r.Context(), scopeOf(r), chi.URLParam(r, "id"), v)
	if err != nil {
		h.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *handler) archiveVersion(w http.ResponseWriter, r *http.Request) {
	v, err := versionParam(r)
	if err != nil {
		h.writeError(w, err)
		return
	}
	res, err := h.Models.Archive(r.Context(), scopeOf(r), chi.URLParam(r, "id"), v)
	if err != nil {
		h.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *handler) rollbackModel(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Version int `json:"version"` // 0: the previous production version
	}
	if err := decode(r, &body); err != nil {
		h.writeError(w, err)
		return
	}
	res, err := h.Models.Rollback(r.Context(), scopeOf(r), chi.URLParam(r, "id"), body.Version)
	if err != nil {
		h.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *handler) endpoint(w http.ResponseWriter, r *http.Request) {
	env := chi.URLParam(r, "env")
	if env != domain.EnvProduction && env != domain.EnvStaging {
		h.writeError(w, fmt.Errorf("%w: environment must be production or staging", domain.ErrInvalid))
		return
	}
	info, err := h.Models.Endpoint(r.Context(), scopeOf(r), chi.URLParam(r, "id"), env)
	if err != nil {
		h.writeError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, info)
}

func (h *handler) approve(w http.ResponseWriter, r *http.Request) { h.decide(w, r, true) }
func (h *handler) reject(w http.ResponseWriter, r *http.Request)  { h.decide(w, r, false) }

func (h *handler) decide(w http.ResponseWriter, r *http.Request, approve bool) {
	if err := h.Models.Decide(r.Context(), scopeOf(r), chi.URLParam(r, "id"), chi.URLParam(r, "run"), approve); err != nil {
		h.writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) trackingRuns(w http.ResponseWriter, r *http.Request) {
	if h.Tracking == nil {
		h.writeError(w, fmt.Errorf("%w: experiment tracking isn't enabled on this installation", domain.ErrNotConfigured))
		return
	}
	runs, err := h.Tracking.Runs(r.Context(), scopeOf(r), chi.URLParam(r, "pipeline"))
	if err != nil {
		h.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"runs": runs})
}

func (h *handler) trackingMetric(w http.ResponseWriter, r *http.Request) {
	if h.Tracking == nil {
		h.writeError(w, fmt.Errorf("%w: experiment tracking isn't enabled on this installation", domain.ErrNotConfigured))
		return
	}
	list, err := h.Tracking.Metric(r.Context(), scopeOf(r), chi.URLParam(r, "pipeline"), chi.URLParam(r, "run"), chi.URLParam(r, "key"))
	if err != nil {
		h.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"metrics": list})
}

// inferenceAuth is ingress-nginx's auth-url: the original request's host
// comes in X-Original-URL (or X-Forwarded-Host), its token in
// Authorization.
func (h *handler) inferenceAuth(w http.ResponseWriter, r *http.Request) {
	host := r.Header.Get("X-Forwarded-Host")
	if u, err := url.Parse(r.Header.Get("X-Original-URL")); err == nil && u.Host != "" {
		host = u.Host
	}
	if h.Serving == nil || !h.Serving.Authorize(r.Context(), host, r.Header.Get("Authorization")) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="kubeopera-models"`)
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	w.WriteHeader(http.StatusOK)
}
