package handler

import (
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"

	"github.com/tantiliumlabs/cloudrunner/services/tracing-gateway/internal/adapters/http/httpmetrics"
	"github.com/tantiliumlabs/cloudrunner/services/tracing-gateway/internal/adapters/jaeger"
	"github.com/tantiliumlabs/cloudrunner/services/tracing-gateway/internal/core/domain"
)

type Handler struct {
	jaeger *jaeger.Client
}

func NewRouter(j *jaeger.Client) http.Handler {
	h := &Handler{jaeger: j}
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.Recoverer)
	r.Use(cors.Handler(cors.Options{
		AllowedOrigins: []string{"*"},
		AllowedMethods: []string{"GET", "OPTIONS"},
		AllowedHeaders: []string{"Accept", "Content-Type"},
	}))

	metrics := httpmetrics.New()
	r.Use(httpmetrics.Middleware(metrics))
	r.Handle("/metrics", httpmetrics.Handler())

	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	r.Route("/api/v1", func(r chi.Router) {
		r.Get("/traces/{id}", h.getTrace)
		r.Get("/services/map", h.serviceMap)
		r.Get("/traces/slow", h.slowTraces)
		r.Get("/traces/errors", h.errorTraces)
	})
	return r
}

func (h *Handler) getTrace(w http.ResponseWriter, r *http.Request) {
	trace, err := h.jaeger.GetTrace(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, trace)
}

func (h *Handler) serviceMap(w http.ResponseWriter, r *http.Request) {
	services, err := h.jaeger.GetServices(r.Context())
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, domain.ServiceMap{Services: services})
}

func (h *Handler) slowTraces(w http.ResponseWriter, r *http.Request) {
	service := r.URL.Query().Get("service")
	minMs, _ := strconv.ParseFloat(r.URL.Query().Get("min_ms"), 64)
	if minMs == 0 {
		minMs = 1000
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit == 0 {
		limit = 20
	}
	traces, err := h.jaeger.SearchTraces(r.Context(), service, "", limit, minMs)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"traces": traces})
}

func (h *Handler) errorTraces(w http.ResponseWriter, r *http.Request) {
	service := r.URL.Query().Get("service")
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit == 0 {
		limit = 20
	}
	traces, err := h.jaeger.SearchTraces(r.Context(), service, "", limit, 0)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"traces": traces})
}

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
