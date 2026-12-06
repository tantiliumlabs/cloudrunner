package handler

import (
	"encoding/json"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"

	"github.com/tantiliumlabs/cloudrunner/services/predictive-scaler/internal/adapters/http/httpmetrics"
	authMiddleware "github.com/tantiliumlabs/cloudrunner/services/predictive-scaler/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/services/predictive-scaler/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/predictive-scaler/internal/core/services"
)

// Handler wires services to HTTP routes.
type Handler struct {
	forecastSvc *services.ForecastingService
	scalingSvc  *services.ScalingService
}

func New(forecastSvc *services.ForecastingService, scalingSvc *services.ScalingService) *Handler {
	return &Handler{forecastSvc: forecastSvc, scalingSvc: scalingSvc}
}

func (h *Handler) Router(jwtAuth *authMiddleware.JWTAuth) http.Handler {
	metrics := httpmetrics.New()

	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(clientIP)
	r.Use(middleware.Logger)
	r.Use(middleware.Recoverer)
	r.Use(cors.Handler(cors.Options{
		AllowedOrigins: []string{"*"},
		AllowedMethods: []string{"GET", "POST", "PUT", "DELETE", "OPTIONS"},
		AllowedHeaders: []string{"Accept", "Authorization", "Content-Type"},
		MaxAge:         300,
	}))
	r.Use(httpmetrics.Middleware(metrics))

	r.Get("/health", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	r.Handle("/metrics", httpmetrics.Handler())

	r.Route("/api/v1", func(r chi.Router) {
		r.Use(authMiddleware.RequireAuth(jwtAuth))

		// Metric ingestion
		r.Post("/metrics", h.ingestMetrics)

		// Forecasts
		r.Get("/forecasts", h.listForecasts)
		r.Post("/forecasts/generate", h.generateForecast)

		// Scaling decisions
		r.Get("/scaling-decisions", h.listDecisions)
		r.Post("/scaling-decisions/{id}/approve", h.approveDecision)
		r.Post("/scaling-decisions/{id}/reject", h.rejectDecision)
	})

	return r
}

// ─── Metrics ──────────────────────────────────────────────────────────────────

func (h *Handler) ingestMetrics(w http.ResponseWriter, r *http.Request) {
	var pts []domain.MetricSeries
	if err := json.NewDecoder(r.Body).Decode(&pts); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := h.forecastSvc.IngestMetrics(r.Context(), pts); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]int{"ingested": len(pts)})
}

// ─── Forecasts ────────────────────────────────────────────────────────────────

func (h *Handler) listForecasts(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	forecasts, err := h.forecastSvc.ListForecasts(r.Context(), q.Get("cluster_id"), q.Get("namespace"), q.Get("workload"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"forecasts": forecasts})
}

func (h *Handler) generateForecast(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ClusterID string `json:"cluster_id"`
		Namespace string `json:"namespace"`
		Workload  string `json:"workload"`
		Metric    string `json:"metric"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Metric == "" {
		req.Metric = "cpu_usage_pct"
	}
	f, err := h.forecastSvc.GenerateForecast(r.Context(), req.ClusterID, req.Namespace, req.Workload, req.Metric)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, f)
}

// ─── Scaling Decisions ────────────────────────────────────────────────────────

func (h *Handler) listDecisions(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	clusterID := q.Get("cluster_id")
	status := domain.DecisionStatus(q.Get("status"))
	decisions, err := h.scalingSvc.ListDecisions(r.Context(), clusterID, status)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"decisions": decisions})
}

func (h *Handler) approveDecision(w http.ResponseWriter, r *http.Request) {
	d, err := h.scalingSvc.ApproveDecision(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, d)
}

func (h *Handler) rejectDecision(w http.ResponseWriter, r *http.Request) {
	if err := h.scalingSvc.RejectDecision(r.Context(), chi.URLParam(r, "id")); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "rejected"})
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
