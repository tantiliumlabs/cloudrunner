package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"

	"github.com/tantiliumlabs/cloudrunner/agents/app-advisor-srv/internal/adapters/http/httpmetrics"
	authMiddleware "github.com/tantiliumlabs/cloudrunner/agents/app-advisor-srv/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/agents/app-advisor-srv/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/app-advisor-srv/internal/core/services"
)

type Handler struct {
	advisor   *services.AdvisorService
	discovery *services.DiscoveryService
}

func NewRouter(advisor *services.AdvisorService, discovery *services.DiscoveryService, jwtAuth *authMiddleware.JWTAuth) http.Handler {
	h := &Handler{advisor: advisor, discovery: discovery}
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.Recoverer)
	r.Use(cors.Handler(cors.Options{
		AllowedOrigins: []string{"*"},
		AllowedMethods: []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"},
		AllowedHeaders: []string{"Accept", "Content-Type", "Authorization"},
	}))

	metrics := httpmetrics.New()
	r.Use(httpmetrics.Middleware(metrics))
	r.Handle("/metrics", httpmetrics.Handler())

	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "service": "app-advisor-srv"})
	})

	r.Route("/api/v1", func(r chi.Router) {
		r.Use(authMiddleware.RequireAuth(jwtAuth))
		// This service has no tenant-scoping of its own yet -- the single
		// shared instance deployed today profiles the HOST cluster's own
		// (platform-internal) workloads via rest.InClusterConfig(), never a
		// real tenant's app (that requires Phase 12 Stage C's per-tenant
		// AdvisorAgent deployment, not yet built). Customer-role callers
		// have no legitimate reason to see platform-internal service
		// classification/advice data, so keep every route below
		// staff-only until Stage C ships a real tenant-scoped path.
		r.Use(authMiddleware.RequireNonCustomer)

		r.Get("/discovered-apps", h.listDiscoveredApps)
		r.Post("/discover", h.triggerDiscovery)
		r.Get("/profiles", h.listProfiles)

		r.Route("/apps/{app_id}", func(r chi.Router) {
			r.Get("/profile", h.getProfile)
			r.Put("/profile", h.upsertProfile)

			r.Get("/advice", h.listAdvice)
			r.Post("/advice/generate", h.generateAdvice)
			r.Post("/advice/{advice_id}/dismiss", h.dismissAdvice)
			r.Post("/advice/{advice_id}/implement", h.implementAdvice)

			r.Post("/sessions", h.startSession)
			r.Get("/sessions", h.listSessions)
			r.Post("/sessions/{session_id}/query", h.streamQuery)

			r.Post("/validate", h.validateChange)
			r.Get("/live", h.getLiveData)
		})
	})

	return r
}

// ─── Profile handlers ─────────────────────────────────────────────────────────

func (h *Handler) getProfile(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "app_id")
	p, err := h.advisor.GetProfile(r.Context(), appID)
	if err != nil {
		writeError(w, http.StatusNotFound, "profile not found")
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (h *Handler) upsertProfile(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "app_id")
	var p domain.AppProfile
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	p.AppID = appID
	p.ClassifiedBy = "user"
	result, err := h.advisor.UpsertProfile(r.Context(), &p)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (h *Handler) listProfiles(w http.ResponseWriter, r *http.Request) {
	profiles, err := h.advisor.ListProfiles(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"profiles": profiles})
}

// ─── Advice handlers ──────────────────────────────────────────────────────────

func (h *Handler) listAdvice(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "app_id")
	status := domain.AdviceStatus(r.URL.Query().Get("status"))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	items, err := h.advisor.ListAdvice(r.Context(), appID, status, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"advice": items})
}

func (h *Handler) generateAdvice(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "app_id")
	items, err := h.advisor.GenerateProactiveAdvice(r.Context(), appID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]interface{}{"advice": items, "count": len(items)})
}

func (h *Handler) dismissAdvice(w http.ResponseWriter, r *http.Request) {
	if err := h.advisor.DismissAdvice(r.Context(), chi.URLParam(r, "advice_id")); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) implementAdvice(w http.ResponseWriter, r *http.Request) {
	if err := h.advisor.ImplementAdvice(r.Context(), chi.URLParam(r, "advice_id")); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ─── Session handlers ─────────────────────────────────────────────────────────

func (h *Handler) startSession(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "app_id")
	var body struct {
		Mode domain.AdviceMode `json:"mode"`
	}
	body.Mode = domain.AdviceModeQuery
	_ = json.NewDecoder(r.Body).Decode(&body)

	sess, err := h.advisor.StartSession(r.Context(), appID, body.Mode)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, sess)
}

func (h *Handler) listSessions(w http.ResponseWriter, r *http.Request) {
	// Sessions list not implemented yet — returning empty for now.
	writeJSON(w, http.StatusOK, map[string]interface{}{"sessions": []interface{}{}})
}

func (h *Handler) streamQuery(w http.ResponseWriter, r *http.Request) {
	sessionID := chi.URLParam(r, "session_id")
	var body struct {
		Query string `json:"query"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Query == "" {
		writeError(w, http.StatusBadRequest, "query required")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming not supported")
		return
	}

	sink := make(chan string, 64)
	errCh := make(chan error, 1)

	go func() {
		errCh <- h.advisor.StreamQuery(r.Context(), sessionID, body.Query, sink)
		close(sink)
	}()

	for chunk := range sink {
		fmt.Fprintf(w, "data: %s\n\n", chunk)
		flusher.Flush()
	}

	if err := <-errCh; err != nil {
		fmt.Fprintf(w, "data: [ERROR] %s\n\n", err.Error())
		flusher.Flush()
	}
	fmt.Fprintf(w, "data: [DONE]\n\n")
	flusher.Flush()
}

// ─── Validate + Live handlers ─────────────────────────────────────────────────

func (h *Handler) validateChange(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "app_id")
	var body struct {
		ProposedChange string `json:"proposed_change"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.ProposedChange == "" {
		writeError(w, http.StatusBadRequest, "proposed_change required")
		return
	}
	advice, err := h.advisor.ValidateChange(r.Context(), appID, body.ProposedChange)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, advice)
}

func (h *Handler) getLiveData(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"message": "live data endpoint — returns K8s metrics for this app"})
}

// ─── Discovery handlers ───────────────────────────────────────────────────────

func (h *Handler) listDiscoveredApps(w http.ResponseWriter, r *http.Request) {
	profiles, err := h.advisor.ListProfiles(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"apps": profiles, "count": len(profiles)})
}

func (h *Handler) triggerDiscovery(w http.ResponseWriter, r *http.Request) {
	if h.discovery == nil {
		writeError(w, http.StatusServiceUnavailable, "discovery service not available")
		return
	}
	go func() { _ = h.discovery.RunOnce(r.Context()) }()
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "discovery cycle triggered"})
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
