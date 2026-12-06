package handler

import (
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"
	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/adapters/http/authmiddleware"
	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/adapters/http/httpmetrics"
	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/ports"
	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/services"
)

// Handler wires services to HTTP routes.
type Handler struct {
	incidentSvc *services.IncidentService
	runbookSvc  *services.RunbookService
	repo        ports.Repository
	apps        ports.AppIncidentRepository    // nil: no app_id filter
	reports     ports.IncidentReportRepository // nil: no /incidents/report
	fixes       *services.RemediationService   // nil: no incident fixes
	jwtCfg      *authmiddleware.JWTConfig
}

func New(incidentSvc *services.IncidentService, runbookSvc *services.RunbookService, repo ports.Repository, jwtCfg *authmiddleware.JWTConfig) *Handler {
	return &Handler{incidentSvc: incidentSvc, runbookSvc: runbookSvc, repo: repo, jwtCfg: jwtCfg}
}

// WithAppIncidents enables the app_id filter on GET /incidents.
// WithIncidentReports serves GET /incidents/report.
func (h *Handler) WithIncidentReports(reports ports.IncidentReportRepository) *Handler {
	h.reports = reports
	return h
}

func (h *Handler) WithAppIncidents(apps ports.AppIncidentRepository) *Handler {
	h.apps = apps
	return h
}

// WithRemediations enables the /incidents/{id}/remediations routes.
func (h *Handler) WithRemediations(fixes *services.RemediationService) *Handler {
	h.fixes = fixes
	return h
}

func (h *Handler) Router() http.Handler {
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(clientIP)
	r.Use(middleware.Logger)
	r.Use(middleware.Recoverer)
	r.Use(cors.Handler(cors.Options{
		AllowedOrigins: []string{"*"},
		AllowedMethods: []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"},
		AllowedHeaders: []string{"Accept", "Authorization", "Content-Type"},
		MaxAge:         300,
	}))

	metrics := httpmetrics.New()
	r.Use(httpmetrics.Middleware(metrics))

	r.Get("/health", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	r.Handle("/metrics", httpmetrics.Handler())

	r.Route("/api/v1", func(r chi.Router) {
		r.Use(authmiddleware.JWTMiddleware(h.jwtCfg))

		// Incidents
		r.Get("/incidents", h.listIncidents)
		r.Post("/incidents", h.createIncident)
		r.Get("/incidents/metrics", h.getMetrics)
		if h.reports != nil {
			r.Get("/incidents/report", h.getIncidentReport)
		}
		r.Group(func(r chi.Router) {
			r.Use(h.ownIncident)
			r.Get("/incidents/{id}", h.getIncident)
			r.Post("/incidents/{id}/acknowledge", h.acknowledgeIncident)
			r.Post("/incidents/{id}/resolve", h.resolveIncident)
			r.Get("/incidents/{id}/timeline", h.getTimeline)
			r.Post("/incidents/{id}/runbooks/{rbId}/execute", h.executeRunbook)
			r.Get("/incidents/{id}/executions", h.listExecutions)
			r.Post("/incidents/{id}/pir", h.generatePIR)
			r.Get("/incidents/{id}/pir", h.getPIR)
			if h.fixes != nil {
				r.Get("/incidents/{id}/remediations", h.listRemediations)
				r.Post("/incidents/{id}/remediations/{rid}/approve", h.approveRemediation)
				r.Post("/incidents/{id}/remediations/{rid}/reject", h.rejectRemediation)
				r.Post("/incidents/{id}/remediations/{rid}/undo", h.undoRemediation)
			}
		})

		// Runbooks
		r.Get("/runbooks", h.listRunbooks)
		r.Post("/runbooks", h.createRunbook)
		r.Get("/runbooks/{id}", h.getRunbook)
		r.Put("/runbooks/{id}", h.updateRunbook)
		r.Delete("/runbooks/{id}", h.deleteRunbook)

		// Runbook executions
		r.Get("/executions/{execId}", h.getExecution)
	})

	return r
}

// ─── Incidents ────────────────────────────────────────────────────────────────

// ownIncident hides another tenant's app incident from a customer caller.
// Only incidents that record a tenant (those about one tenant app) can be
// checked here; any other incident is left to the caller's proxy, as
// before.
func (h *Handler) ownIncident(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if authmiddleware.GetUserType(r.Context()) != "customer" {
			next.ServeHTTP(w, r)
			return
		}
		inc, err := h.incidentSvc.Get(r.Context(), chi.URLParam(r, "id"))
		if err != nil || (inc.TenantID != "" && inc.TenantID != authmiddleware.GetTenantID(r.Context())) {
			writeError(w, http.StatusNotFound, "incident not found")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (h *Handler) listIncidents(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	clusterID := q.Get("cluster_id")
	// namespace is the tenant-scoping dimension -- the caller (the Next.js
	// proxy, which resolves and enforces a customer's own vCluster
	// namespace(s) before ever reaching this service, see
	// app/api/_lib/tenant-namespaces.ts) is trusted to pass the right value;
	// a super_admin caller omits it for the unscoped platform-wide view.
	namespace := q.Get("namespace")
	status := domain.IncidentStatus(q.Get("status"))
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 {
		limit = 50
	}
	var incidents []domain.Incident
	var err error
	if appID := q.Get("app_id"); appID != "" && h.apps != nil {
		incidents, err = h.apps.ListAppIncidents(r.Context(), appID, namespace, status, limit)
	} else {
		incidents, err = h.incidentSvc.List(r.Context(), clusterID, namespace, status, limit)
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"incidents": incidents, "count": len(incidents)})
}

func (h *Handler) createIncident(w http.ResponseWriter, r *http.Request) {
	var inc domain.Incident
	if err := json.NewDecoder(r.Body).Decode(&inc); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := h.incidentSvc.Create(r.Context(), &inc); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, inc)
}

func (h *Handler) getIncident(w http.ResponseWriter, r *http.Request) {
	inc, err := h.incidentSvc.Get(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusNotFound, "incident not found")
		return
	}
	writeJSON(w, http.StatusOK, inc)
}

func (h *Handler) acknowledgeIncident(w http.ResponseWriter, r *http.Request) {
	var body struct {
		By string `json:"by"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if err := h.incidentSvc.Acknowledge(r.Context(), chi.URLParam(r, "id"), body.By); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "acknowledged"})
}

func (h *Handler) resolveIncident(w http.ResponseWriter, r *http.Request) {
	var body struct {
		By string `json:"by"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if err := h.incidentSvc.Resolve(r.Context(), chi.URLParam(r, "id"), body.By); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "resolved"})
}

func (h *Handler) getTimeline(w http.ResponseWriter, r *http.Request) {
	events, err := h.incidentSvc.Timeline(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"events": events})
}

func (h *Handler) getMetrics(w http.ResponseWriter, r *http.Request) {
	m, err := h.incidentSvc.Metrics(r.Context(), r.URL.Query().Get("cluster_id"), r.URL.Query().Get("namespace"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, m)
}

// ─── Runbooks ─────────────────────────────────────────────────────────────────

func (h *Handler) listRunbooks(w http.ResponseWriter, r *http.Request) {
	runbooks, err := h.repo.ListRunbooks(r.Context(), r.URL.Query().Get("cluster_id"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"runbooks": runbooks})
}

func (h *Handler) createRunbook(w http.ResponseWriter, r *http.Request) {
	var rb domain.Runbook
	if err := json.NewDecoder(r.Body).Decode(&rb); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := h.repo.SaveRunbook(r.Context(), &rb); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, rb)
}

func (h *Handler) getRunbook(w http.ResponseWriter, r *http.Request) {
	rb, err := h.repo.GetRunbook(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusNotFound, "runbook not found")
		return
	}
	writeJSON(w, http.StatusOK, rb)
}

func (h *Handler) updateRunbook(w http.ResponseWriter, r *http.Request) {
	var rb domain.Runbook
	if err := json.NewDecoder(r.Body).Decode(&rb); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	rb.ID = chi.URLParam(r, "id")
	if err := h.repo.UpdateRunbook(r.Context(), &rb); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, rb)
}

func (h *Handler) deleteRunbook(w http.ResponseWriter, r *http.Request) {
	if err := h.repo.DeleteRunbook(r.Context(), chi.URLParam(r, "id")); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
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

// ─── Runbook Execution handlers ───────────────────────────────────────────────

func (h *Handler) executeRunbook(w http.ResponseWriter, r *http.Request) {
	incidentID := chi.URLParam(r, "id")
	runbookID := chi.URLParam(r, "rbId")

	var body struct {
		StartedBy string `json:"started_by"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if body.StartedBy == "" {
		body.StartedBy = "system"
	}

	exec, err := h.runbookSvc.ExecuteRunbook(r.Context(), incidentID, runbookID, body.StartedBy)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusAccepted, exec)
}

func (h *Handler) listExecutions(w http.ResponseWriter, r *http.Request) {
	incidentID := chi.URLParam(r, "id")
	execs, err := h.repo.ListExecutions(r.Context(), incidentID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, execs)
}

func (h *Handler) getExecution(w http.ResponseWriter, r *http.Request) {
	execID := chi.URLParam(r, "execId")
	exec, err := h.repo.GetExecution(r.Context(), execID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "execution not found"})
		return
	}
	writeJSON(w, http.StatusOK, exec)
}

// ─── Post-Incident Report handlers ───────────────────────────────────────────

func (h *Handler) generatePIR(w http.ResponseWriter, r *http.Request) {
	incidentID := chi.URLParam(r, "id")
	pir, err := h.runbookSvc.GeneratePIR(r.Context(), incidentID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusCreated, pir)
}

func (h *Handler) getPIR(w http.ResponseWriter, r *http.Request) {
	incidentID := chi.URLParam(r, "id")
	pir, err := h.repo.GetPIR(r.Context(), incidentID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "PIR not found"})
		return
	}
	writeJSON(w, http.StatusOK, pir)
}
