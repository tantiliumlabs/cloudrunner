package handler

import (
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"

	"github.com/tantiliumlabs/cloudrunner/services/log-gateway/internal/adapters/http/httpmetrics"
	lokiclient "github.com/tantiliumlabs/cloudrunner/services/log-gateway/internal/adapters/loki"
)

type Handler struct {
	loki *lokiclient.Client
}

func NewRouter(loki *lokiclient.Client) http.Handler {
	h := &Handler{loki: loki}
	metrics := httpmetrics.New()
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.Recoverer)
	r.Use(cors.Handler(cors.Options{
		AllowedOrigins: []string{"*"},
		AllowedMethods: []string{"GET", "OPTIONS"},
		AllowedHeaders: []string{"Accept", "Content-Type"},
	}))
	r.Use(httpmetrics.Middleware(metrics))

	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	r.Handle("/metrics", httpmetrics.Handler())
	r.Route("/api/v1/logs", func(r chi.Router) {
		r.Get("/search", h.search)
		r.Get("/patterns", h.patterns)
		r.Get("/context", h.logContext)
	})
	return r
}

func (h *Handler) search(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	service := q.Get("service")
	start := q.Get("start")
	end := q.Get("end")
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 {
		limit = 100
	}

	query := `{job="kubernetes"}`
	if service != "" {
		query = `{app="` + service + `"}`
	}

	result, err := h.loki.QueryRange(r.Context(), query, start, end, limit)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (h *Handler) patterns(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	service := q.Get("service")
	window := q.Get("window")
	if window == "" {
		window = "1h"
	}

	query := `{job="kubernetes"} | pattern "<_> <level> <_> <message>"`
	if service != "" {
		query = `{app="` + service + `"} | pattern "<_> <level> <_> <message>"`
	}

	result, err := h.loki.QueryRange(r.Context(), query, "", "", 500)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"patterns": result.Lines,
		"window":   window,
	})
}

func (h *Handler) logContext(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	service := q.Get("service")
	namespace := q.Get("namespace")

	query := `{namespace="` + namespace + `"}`
	if service != "" {
		query = `{namespace="` + namespace + `", app="` + service + `"}`
	}

	result, err := h.loki.QueryRange(r.Context(), query, "", "", 50)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
