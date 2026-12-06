package handler

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"

	"github.com/tantiliumlabs/cloudrunner/services/slo-manager/internal/adapters/http/authmiddleware"
	"github.com/tantiliumlabs/cloudrunner/services/slo-manager/internal/adapters/http/httpmetrics"
	"github.com/tantiliumlabs/cloudrunner/services/slo-manager/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/slo-manager/internal/core/ports"
	"github.com/tantiliumlabs/cloudrunner/services/slo-manager/internal/core/services"
)

type Handler struct {
	svc *services.SLOService
}

// NewRouter serves the platform's SLOs to platform staff only. allowedOrigins
// are the browser origins allowed to call it directly (the dashboard
// normally calls through its own server-side proxy).
func NewRouter(svc *services.SLOService, jwtCfg *authmiddleware.JWTConfig, allowedOrigins []string) http.Handler {
	h := &Handler{svc: svc}
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.Recoverer)
	r.Use(cors.Handler(cors.Options{
		AllowedOrigins: allowedOrigins,
		AllowedMethods: []string{"GET", "POST", "PUT", "DELETE", "OPTIONS"},
		AllowedHeaders: []string{"Accept", "Authorization", "Content-Type"},
	}))

	metrics := httpmetrics.New()
	r.Use(httpmetrics.Middleware(metrics))
	r.Handle("/metrics", httpmetrics.Handler())

	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	r.Route("/api/v1/slos", func(r chi.Router) {
		r.Use(authmiddleware.JWTMiddleware(jwtCfg))
		r.Use(superAdminOnly)

		r.Get("/", h.listSLOs)
		r.Post("/", h.createSLO)
		r.Get("/summary", h.getSummary)
		r.Get("/{id}", h.getSLO)
		r.Put("/{id}", h.updateSLO)
		r.Delete("/{id}", h.deleteSLO)
		r.Get("/{id}/status", h.getSLOStatus)
		r.Get("/{id}/history", h.getHistory)
	})
	return r
}

// superAdminOnly refuses everyone but platform staff: SLO queries are
// PromQL run as written, over every tenant's data.
func superAdminOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !authmiddleware.IsSuperAdmin(r.Context()) {
			writeError(w, http.StatusForbidden, "platform SLOs are for platform staff")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// fail maps service errors to statuses.
func fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ports.ErrNotFound):
		writeError(w, http.StatusNotFound, "slo not found")
	case errors.Is(err, services.ErrInvalid):
		writeError(w, http.StatusBadRequest, err.Error())
	default:
		writeError(w, http.StatusInternalServerError, "internal error")
	}
}

func decodeSLO(w http.ResponseWriter, r *http.Request) (*domain.SLO, bool) {
	var slo domain.SLO
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&slo); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return nil, false
	}
	return &slo, true
}

func (h *Handler) updateSLO(w http.ResponseWriter, r *http.Request) {
	in, ok := decodeSLO(w, r)
	if !ok {
		return
	}
	slo, err := h.svc.Update(r.Context(), chi.URLParam(r, "id"), in)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, slo)
}

func (h *Handler) deleteSLO(w http.ResponseWriter, r *http.Request) {
	if err := h.svc.Delete(r.Context(), chi.URLParam(r, "id")); err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) getHistory(w http.ResponseWriter, r *http.Request) {
	days, _ := strconv.Atoi(r.URL.Query().Get("days"))
	evals, err := h.svc.History(r.Context(), chi.URLParam(r, "id"), days)
	if err != nil {
		fail(w, err)
		return
	}
	if evals == nil {
		evals = []domain.Evaluation{}
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"evaluations": evals})
}

func (h *Handler) listSLOs(w http.ResponseWriter, r *http.Request) {
	namespace := r.URL.Query().Get("namespace")
	slos, err := h.svc.List(r.Context(), namespace)
	if err != nil {
		fail(w, err)
		return
	}
	if slos == nil {
		slos = []domain.SLO{}
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"slos": slos})
}

func (h *Handler) createSLO(w http.ResponseWriter, r *http.Request) {
	slo, ok := decodeSLO(w, r)
	if !ok {
		return
	}
	if err := h.svc.Create(r.Context(), slo); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, slo)
}

func (h *Handler) getSLO(w http.ResponseWriter, r *http.Request) {
	slo, err := h.svc.Get(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, slo)
}

func (h *Handler) getSLOStatus(w http.ResponseWriter, r *http.Request) {
	status, err := h.svc.GetStatus(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, status)
}

func (h *Handler) getSummary(w http.ResponseWriter, r *http.Request) {
	namespace := r.URL.Query().Get("namespace")
	summary, err := h.svc.GetSummary(r.Context(), namespace)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, summary)
}

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
