package handler

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"

	"github.com/tantiliumlabs/cloudrunner/services/rca-engine/internal/adapters/http/httpmetrics"
	authMiddleware "github.com/tantiliumlabs/cloudrunner/services/rca-engine/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/services/rca-engine/internal/core/services"
)

type Handler struct {
	svc *services.RCAService
}

func NewRouter(svc *services.RCAService, jwtAuth *authMiddleware.JWTAuth) http.Handler {
	h := &Handler{svc: svc}
	metrics := httpmetrics.New()
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.Recoverer)
	r.Use(cors.Handler(cors.Options{
		AllowedOrigins: []string{"*"},
		AllowedMethods: []string{"GET", "POST", "OPTIONS"},
		AllowedHeaders: []string{"Accept", "Content-Type"},
	}))
	r.Use(httpmetrics.Middleware(metrics))

	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	r.Handle("/metrics", httpmetrics.Handler())
	r.Route("/api/v1", func(r chi.Router) {
		r.Use(authMiddleware.RequireAuth(jwtAuth))
		r.Post("/rca", h.runRCA)
		r.Get("/rca/by-incident/{id}", h.reportByIncident)
		r.Get("/rca/{id}", h.getReport)
		r.Get("/changes", h.listChanges)
	})
	return r
}

func (h *Handler) runRCA(w http.ResponseWriter, r *http.Request) {
	var body struct {
		IncidentID string `json:"incident_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.IncidentID == "" {
		writeError(w, http.StatusBadRequest, "incident_id required")
		return
	}
	report, err := h.svc.RunRCA(r.Context(), body.IncidentID, callerFrom(r))
	if errors.Is(err, services.ErrIncidentNotFound) {
		writeError(w, http.StatusNotFound, "incident not found")
		return
	}
	if err != nil {
		// The error can name upstream services or the AI provider's response.
		log.Printf("run rca for incident %s: %v", body.IncidentID, err)
		writeError(w, http.StatusInternalServerError, "The analysis couldn't be completed. Try again in a moment.")
		return
	}
	writeJSON(w, http.StatusCreated, report)
}

func (h *Handler) getReport(w http.ResponseWriter, r *http.Request) {
	report, err := h.svc.GetReport(r.Context(), chi.URLParam(r, "id"), callerFrom(r))
	if err != nil {
		writeError(w, http.StatusNotFound, "report not found")
		return
	}
	writeJSON(w, http.StatusOK, report)
}

// reportByIncident returns the latest report for an incident; 404 when the
// incident has none yet or the caller can't see the incident.
func (h *Handler) reportByIncident(w http.ResponseWriter, r *http.Request) {
	report, err := h.svc.ReportByIncident(r.Context(), chi.URLParam(r, "id"), callerFrom(r))
	switch {
	case errors.Is(err, services.ErrIncidentNotFound):
		writeError(w, http.StatusNotFound, "incident not found")
	case errors.Is(err, services.ErrReportNotFound):
		writeError(w, http.StatusNotFound, "report not found")
	case err != nil:
		writeError(w, http.StatusInternalServerError, err.Error())
	default:
		writeJSON(w, http.StatusOK, report)
	}
}

// callerFrom identifies the caller for upstream reads made on their behalf.
// RequireAuth also accepts ?token=, so rebuild the header from that.
func callerFrom(r *http.Request) services.Caller {
	c := services.Caller{Authorization: r.Header.Get("Authorization")}
	if c.Authorization == "" {
		if t := r.URL.Query().Get("token"); t != "" {
			c.Authorization = "Bearer " + t
		}
	}
	if claims, ok := authMiddleware.ClaimsFromContext(r.Context()); ok {
		c.Customer = claims.UserType == "customer"
	}
	return c
}

func (h *Handler) listChanges(w http.ResponseWriter, r *http.Request) {
	clusterID := r.URL.Query().Get("cluster_id")
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 {
		limit = 50
	}
	changes, err := h.svc.ListChanges(r.Context(), clusterID, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"changes": changes})
}

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
