package handler

import (
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	authMiddleware "github.com/tantiliumlabs/cloudrunner/agents/observability-agent-srv/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/agents/observability-agent-srv/internal/core/services"
)

type Handler struct {
	svc *services.ObservabilityService
}

func NewHandler(svc *services.ObservabilityService) *Handler {
	return &Handler{svc: svc}
}

func RegisterRoutes(r chi.Router, svc *services.ObservabilityService, jwtAuth *authMiddleware.JWTAuth) {
	h := NewHandler(svc)
	r.Get("/health", h.Health)
	// /healthz is the convention every sibling agent (analysis, action,
	// feedback, recommendation) actually registers, and what the frontend's
	// AI Agents overview page hardcodes for all five -- this was the one
	// odd-one-out, showing "Degraded" for a healthy service simply because
	// its healthcheck request 404'd. /health stays too (already the
	// Deployment's own liveness/readiness probe path).
	r.Get("/healthz", h.Health)
	r.Route("/api/v1", func(r chi.Router) {
		r.Use(authMiddleware.RequireAuth(jwtAuth))
		r.Get("/telemetry/latest", h.Latest)
		r.Get("/telemetry/history", h.History)
		r.Get("/telemetry/events", h.Events)
		r.Get("/telemetry/clusters", h.Clusters)
		r.Post("/telemetry/collect", h.TriggerCollection)
	})
}

func (h *Handler) Health(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, map[string]string{"status": "healthy", "service": "observability-agent"})
}

func (h *Handler) Latest(w http.ResponseWriter, r *http.Request) {
	clusterID := clusterIDParam(r)
	snap, err := h.svc.GetLatest(r.Context(), clusterID)
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	respondJSON(w, snap)
}

func (h *Handler) History(w http.ResponseWriter, r *http.Request) {
	clusterID := clusterIDParam(r)
	start, end := parseTimeRange(r)
	limit := parseLimit(r, 100)

	snaps, err := h.svc.GetHistory(r.Context(), clusterID, start, end, limit)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	respondJSON(w, snaps)
}

func (h *Handler) Events(w http.ResponseWriter, r *http.Request) {
	clusterID := clusterIDParam(r)
	limit := parseLimit(r, 50)
	events, err := h.svc.GetEvents(r.Context(), clusterID, limit)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	respondJSON(w, events)
}

func (h *Handler) Clusters(w http.ResponseWriter, r *http.Request) {
	ids, err := h.svc.ClusterIDs(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	respondJSON(w, ids)
}

func (h *Handler) TriggerCollection(w http.ResponseWriter, r *http.Request) {
	go func() {
		if err := h.svc.CollectAll(r.Context()); err != nil {
			// logged inside service
			_ = err
		}
	}()
	respondJSON(w, map[string]string{"status": "collection triggered"})
}

func respondJSON(w http.ResponseWriter, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func clusterIDParam(r *http.Request) string {
	if id := r.URL.Query().Get("cluster_id"); id != "" {
		return id
	}
	return "default"
}

func parseTimeRange(r *http.Request) (start, end time.Time) {
	if s := r.URL.Query().Get("start"); s != "" {
		start, _ = time.Parse(time.RFC3339, s)
	}
	if e := r.URL.Query().Get("end"); e != "" {
		end, _ = time.Parse(time.RFC3339, e)
	}
	return
}

func parseLimit(r *http.Request, def int) int {
	if s := r.URL.Query().Get("limit"); s != "" {
		if n, err := strconv.Atoi(s); err == nil && n > 0 {
			return n
		}
	}
	return def
}
