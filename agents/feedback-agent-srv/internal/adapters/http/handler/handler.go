package handler

import (
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/tantiliumlabs/cloudrunner/agents/feedback-agent-srv/internal/core/services"
)

type Handler struct {
	svc *services.FeedbackService
}

func RegisterRoutes(r chi.Router, svc *services.FeedbackService) {
	h := &Handler{svc: svc}
	r.Get("/healthz", h.health)
	r.Route("/api/v1", func(r chi.Router) {
		r.Get("/outcomes", h.listOutcomes)
	})
}

func (h *Handler) health(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok", "service": "feedback-agent"})
}

func (h *Handler) listOutcomes(w http.ResponseWriter, r *http.Request) {
	clusterID := r.URL.Query().Get("cluster_id")
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	outcomes, err := h.svc.ListOutcomes(r.Context(), clusterID, limit)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(outcomes)
}
