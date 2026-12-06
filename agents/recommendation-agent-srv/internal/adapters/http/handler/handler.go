package handler

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	authMiddleware "github.com/tantiliumlabs/cloudrunner/agents/recommendation-agent-srv/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/agents/recommendation-agent-srv/internal/core/services"
)

type Handler struct {
	svc *services.RecommendationService
}

func RegisterRoutes(r chi.Router, svc *services.RecommendationService, jwtAuth *authMiddleware.JWTAuth) {
	h := &Handler{svc: svc}
	r.Get("/healthz", h.health)
	r.Route("/api/v1", func(r chi.Router) {
		r.Use(authMiddleware.RequireAuth(jwtAuth))
		r.Get("/recommendations", h.list)
		r.Post("/recommendations/{id}/dismiss", h.dismiss)
	})
}

func (h *Handler) health(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok", "service": "recommendation-agent"})
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	clusterID := r.URL.Query().Get("cluster_id")
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	recs, err := h.svc.ListRecommendations(r.Context(), clusterID, limit)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(recs)
}

func (h *Handler) dismiss(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	clusterID := r.URL.Query().Get("cluster_id")
	if err := h.svc.DismissRecommendation(r.Context(), id, clusterID); err != nil {
		if err == sql.ErrNoRows {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
