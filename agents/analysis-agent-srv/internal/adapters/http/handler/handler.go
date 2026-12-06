package handler

import (
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	authMiddleware "github.com/tantiliumlabs/cloudrunner/agents/analysis-agent-srv/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/agents/analysis-agent-srv/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/analysis-agent-srv/internal/core/services"
)

type Handler struct {
	svc *services.AnalysisService
}

func New(svc *services.AnalysisService) *Handler {
	return &Handler{svc: svc}
}

func RegisterRoutes(r chi.Router, svc *services.AnalysisService, jwtAuth *authMiddleware.JWTAuth) {
	h := New(svc)
	r.Get("/healthz", h.health)
	r.Route("/api/v1", func(r chi.Router) {
		r.Use(authMiddleware.RequireAuth(jwtAuth))
		r.Get("/results", h.listResults)
		r.Get("/results/latest", h.latestResult)
		r.Post("/feedback", h.applyFeedback)
	})
}

func (h *Handler) health(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok", "service": "analysis-agent"})
}

func (h *Handler) listResults(w http.ResponseWriter, r *http.Request) {
	clusterID := r.URL.Query().Get("cluster_id")
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	results, err := h.svc.GetResults(r.Context(), clusterID, limit)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, results)
}

func (h *Handler) latestResult(w http.ResponseWriter, r *http.Request) {
	clusterID := r.URL.Query().Get("cluster_id")
	result, err := h.svc.GetLatestResult(r.Context(), clusterID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if result == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	writeJSON(w, result)
}

func (h *Handler) applyFeedback(w http.ResponseWriter, r *http.Request) {
	var sig domain.FeedbackSignal
	if err := json.NewDecoder(r.Body).Decode(&sig); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if err := h.svc.ApplyFeedback(r.Context(), &sig); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
