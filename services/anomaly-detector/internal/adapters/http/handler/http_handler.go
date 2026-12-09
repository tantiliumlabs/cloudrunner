package handler

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"
	"github.com/tantiliumlabs/cloudrunner/services/anomaly-detector/internal/adapters/http/authmiddleware"
	"github.com/tantiliumlabs/cloudrunner/services/anomaly-detector/internal/adapters/http/httpmetrics"
	"github.com/tantiliumlabs/cloudrunner/services/anomaly-detector/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/anomaly-detector/internal/core/services"
)

// Handler holds service dependencies and wires up the chi router.
type Handler struct {
	anomalySvc *services.AnomalyService
	healingSvc *services.HealingService
	jwtCfg     *authmiddleware.JWTConfig
}

func New(anomalySvc *services.AnomalyService, healingSvc *services.HealingService, jwtCfg *authmiddleware.JWTConfig) *Handler {
	return &Handler{anomalySvc: anomalySvc, healingSvc: healingSvc, jwtCfg: jwtCfg}
}

func (h *Handler) Router() http.Handler {
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(clientIP)
	r.Use(middleware.Logger)
	r.Use(middleware.Recoverer)
	r.Use(cors.Handler(cors.Options{
		AllowedOrigins:   []string{"*"},
		AllowedMethods:   []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"},
		AllowedHeaders:   []string{"Accept", "Authorization", "Content-Type"},
		AllowCredentials: false,
		MaxAge:           300,
	}))

	metrics := httpmetrics.New()
	r.Use(httpmetrics.Middleware(metrics))
	r.Handle("/metrics", httpmetrics.Handler())

	r.Get("/health", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})

	r.Route("/api/v1", func(r chi.Router) {
		r.Use(authmiddleware.JWTMiddleware(h.jwtCfg))

		// Anomaly events
		r.Get("/anomalies", h.listAnomalies)
		r.Get("/anomalies/stats", h.getStats)
		r.Post("/anomalies/{id}/acknowledge", h.acknowledgeAnomaly)

		// Alert rules
		r.Get("/alert-rules", h.listAlertRules)
		r.Post("/alert-rules", h.createAlertRule)
		r.Get("/alert-rules/{id}", h.getAlertRule)
		r.Put("/alert-rules/{id}", h.updateAlertRule)
		r.Delete("/alert-rules/{id}", h.deleteAlertRule)

		// Remediations
		r.Get("/remediations", h.listRemediations)
		r.Post("/remediations/{id}/retry", h.retryRemediation)
	})

	return r
}

// ─── Anomaly Events ───────────────────────────────────────────────────────────

func (h *Handler) listAnomalies(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	clusterID := q.Get("cluster_id")
	namespace := q.Get("namespace")
	severity := q.Get("severity")
	limit := parseIntDefault(q.Get("limit"), 100)

	var start, end time.Time
	if s := q.Get("start"); s != "" {
		start, _ = time.Parse(time.RFC3339, s)
	}
	if e := q.Get("end"); e != "" {
		end, _ = time.Parse(time.RFC3339, e)
	}

	events, err := h.anomalySvc.ListEvents(r.Context(), clusterID, namespace, severity, start, end, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"anomalies": events, "count": len(events)})
}

func (h *Handler) getStats(w http.ResponseWriter, r *http.Request) {
	clusterID := r.URL.Query().Get("cluster_id")
	stats, err := h.anomalySvc.GetStats(r.Context(), clusterID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, stats)
}

func (h *Handler) acknowledgeAnomaly(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if err := h.anomalySvc.Acknowledge(r.Context(), id); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "acknowledged"})
}

// ─── Alert Rules ──────────────────────────────────────────────────────────────

func (h *Handler) listAlertRules(w http.ResponseWriter, r *http.Request) {
	clusterID := r.URL.Query().Get("cluster_id")
	rules, err := h.anomalySvc.ListAlertRules(r.Context(), clusterID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"rules": rules})
}

func (h *Handler) createAlertRule(w http.ResponseWriter, r *http.Request) {
	var rule domain.AlertRule
	if err := json.NewDecoder(r.Body).Decode(&rule); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := h.anomalySvc.CreateAlertRule(r.Context(), &rule); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, rule)
}

func (h *Handler) getAlertRule(w http.ResponseWriter, r *http.Request) {
	rule, err := h.anomalySvc.GetAlertRule(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusNotFound, "alert rule not found")
		return
	}
	writeJSON(w, http.StatusOK, rule)
}

func (h *Handler) updateAlertRule(w http.ResponseWriter, r *http.Request) {
	var rule domain.AlertRule
	if err := json.NewDecoder(r.Body).Decode(&rule); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	rule.ID = chi.URLParam(r, "id")
	if err := h.anomalySvc.UpdateAlertRule(r.Context(), &rule); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, rule)
}

func (h *Handler) deleteAlertRule(w http.ResponseWriter, r *http.Request) {
	if err := h.anomalySvc.DeleteAlertRule(r.Context(), chi.URLParam(r, "id")); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ─── Remediations ─────────────────────────────────────────────────────────────

func (h *Handler) listRemediations(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	clusterID := q.Get("cluster_id")
	limit := parseIntDefault(q.Get("limit"), 50)
	logs, err := h.anomalySvc.ListRemediations(r.Context(), clusterID, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"remediations": logs})
}

func (h *Handler) retryRemediation(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	rlog, err := h.healingSvc.Retry(r.Context(), id)
	if err != nil {
		switch {
		case errors.Is(err, services.ErrRemediationNotFound):
			writeError(w, http.StatusNotFound, "remediation not found")
		case errors.Is(err, services.ErrRemediationNotRetryable):
			writeError(w, http.StatusConflict, err.Error())
		case errors.Is(err, services.ErrAgentRuntimeUnavailable):
			writeError(w, http.StatusServiceUnavailable, err.Error())
		default:
			writeError(w, http.StatusInternalServerError, err.Error())
		}
		return
	}
	writeJSON(w, http.StatusAccepted, rlog)
}

// ─── Helpers ──────────────────────────────────────────────────────────────────

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func parseIntDefault(s string, def int) int {
	if n, err := strconv.Atoi(s); err == nil && n > 0 {
		return n
	}
	return def
}
