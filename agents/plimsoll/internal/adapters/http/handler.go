// Package http serves Plimsoll's API: what it sees and decides, and what
// people do to it: answer reviews, pause a cluster and set its limits. Super admins
// work on every cluster, a tenant's users on that tenant's own.
package http

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	chimw "github.com/go-chi/chi/v5/middleware"
	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/adapters/http/httpmetrics"
	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/ports"
)

// Deps are what the API reads. All of it is shared state (the database,
// nodes-manager, the settings resources), so every replica answers alike.
type Deps struct {
	NodesManager ports.NodesManager
	History      ports.History
	Settings     ports.SettingsSource
	Reviews      ports.Reviews
	Pauses       ports.Pauses
	Limits       ports.Limits
	Explanations ports.Explanations
	Reviewer     ports.Reviewer // nil: decisions can't be explained by the agent
	Auth         *middleware.JWTAuth
	// Ready reports whether the service can serve (the database is up).
	Ready func(context.Context) error
	Log   *zap.Logger
}

// Router builds the routes.
func Router(d Deps) http.Handler {
	r := chi.NewRouter()
	r.Use(chimw.RequestID, chimw.Recoverer)
	r.Use(httpmetrics.Middleware(httpmetrics.New()))

	r.Get("/health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	r.Get("/ready", func(w http.ResponseWriter, r *http.Request) {
		if err := d.Ready(r.Context()); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "not ready", "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	r.Handle("/metrics", httpmetrics.Handler())

	h := &api{d}
	r.Route("/api/v1", func(r chi.Router) {
		r.Use(middleware.RequireAuth(d.Auth), requirePerson)
		r.Get("/clusters", h.clusters)
		r.Get("/decisions", h.decisions)
		r.Get("/reviews", h.reviews)
		r.Post("/reviews/{id}/approve", h.answer(true))
		r.Post("/reviews/{id}/reject", h.answer(false))
		r.Group(func(r chi.Router) {
			r.Use(h.ownCluster)
			r.Get("/clusters/{cluster}/pools/{pool}", h.pool)
			r.Put("/clusters/{cluster}/pause", h.pause)
			r.Delete("/clusters/{cluster}/pause", h.resume)
			r.Get("/clusters/{cluster}/limits", h.limits)
			r.Put("/clusters/{cluster}/limits", h.setLimits)
			r.Get("/clusters/{cluster}/limits/history", h.limitHistory)
			r.Put("/clusters/{cluster}/pools/{pool}/limits", h.setLimits)
		})
		r.Group(func(r chi.Router) {
			r.Use(requireSuperAdmin)
			r.Get("/settings", h.settings)
			r.Put("/pause", h.pause) // every cluster
			r.Delete("/pause", h.resume)
			r.Post("/decisions/{id}/explain", h.explain)
			r.Get("/decisions/{id}/explanation", h.explanation)
		})
	})
	return r
}

// requireSuperAdmin guards what covers every cluster.
func requireSuperAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := middleware.ClaimsFromContext(r.Context())
		if !ok || c.UserType != "super_admin" {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "super_admin only"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

type api struct{ Deps }

type clusterView struct {
	domain.Cluster
	// Mode is what the cluster asks for; Acting is what it gets: Observe
	// while paused or while any setting doesn't parse.
	Mode     domain.Mode `json:"mode"`
	ModeNote string      `json:"mode_note,omitempty"`
	Acting   domain.Mode `json:"acting"`
	Excluded bool        `json:"excluded"`
	// Pause is set while someone has paused the cluster, or all of them.
	Pause      *domain.Pause     `json:"pause,omitempty"`
	Pools      []string          `json:"pools"`
	LatestPlan []domain.Decision `json:"latest_decisions"`
}

func (a *api) clusters(w http.ResponseWriter, r *http.Request) {
	who := caller(r)
	cs, err := a.ownClusters(r.Context(), who)
	if err != nil {
		a.fail(w, http.StatusBadGateway, "nodes-manager", err)
		return
	}
	settings := a.currentSettings(r.Context())
	pools, err := a.History.Pools(r.Context())
	if err != nil {
		a.fail(w, http.StatusInternalServerError, "history", err)
		return
	}
	out := make([]clusterView, 0, len(cs))
	for _, c := range cs {
		mode, note := settings.ModeFor(c)
		v := clusterView{Cluster: c, Mode: mode, ModeNote: note, Acting: mode,
			Excluded: settings.Excluded(c.ID), Pools: []string{}}
		for _, p := range settings.Pauses {
			if p.Cluster == c.ID || p.Cluster == domain.AllClusters {
				v.Pause = who.showPause(p)
			}
		}
		if _, paused := settings.PausedFor(c.ID); paused {
			v.Acting, v.ModeNote = domain.ModeObserve, "paused"
		} else if len(settings.Invalid) > 0 {
			v.Acting, v.ModeNote = domain.ModeObserve, "some settings don't parse"
		}
		for _, k := range pools {
			if k.Cluster == c.ID {
				v.Pools = append(v.Pools, k.Pool)
			}
		}
		ds, err := a.History.Decisions(r.Context(), c.ID, 50)
		if err == nil {
			seen := map[string]bool{}
			for _, d := range ds {
				if !seen[d.Plan.Pool] {
					seen[d.Plan.Pool] = true
					v.LatestPlan = append(v.LatestPlan, d)
				}
			}
		}
		out = append(out, v)
	}
	writeJSON(w, http.StatusOK, map[string]any{"clusters": out, "settings_available": settings.Available})
}

func (a *api) pool(w http.ResponseWriter, r *http.Request) {
	k := domain.PoolKey{Cluster: chi.URLParam(r, "cluster"), Pool: chi.URLParam(r, "pool")}
	hours := 24
	if v, err := strconv.Atoi(r.URL.Query().Get("hours")); err == nil && v > 0 && v <= 24*90 {
		hours = v
	}
	now := time.Now()
	since := now.Add(-time.Duration(hours) * time.Hour)
	samples, err := a.History.Samples(r.Context(), k, since, now)
	if err != nil {
		a.fail(w, http.StatusInternalServerError, "history", err)
		return
	}
	forecasts, err := a.History.Forecasts(r.Context(), k, since)
	if err != nil {
		a.fail(w, http.StatusInternalServerError, "history", err)
		return
	}
	cov, err := a.History.Coverage(r.Context(), k, now.Add(-7*24*time.Hour))
	if err != nil {
		a.fail(w, http.StatusInternalServerError, "history", err)
		return
	}
	coverage := []map[string]any{}
	for _, c := range cov {
		coverage = append(coverage, map[string]any{"resource": c.Resource, "covered": c.Covered, "total": c.Total, "ratio": num(c.Ratio())})
	}
	rows := make([]map[string]any, len(samples))
	for i, s := range samples {
		rows[i] = sampleJSON(s)
	}
	writeJSON(w, http.StatusOK, map[string]any{"cluster": k.Cluster, "pool": k.Pool, "step_seconds": domain.SampleStep.Seconds(),
		"samples": rows, "forecasts": forecasts, "coverage_7d": coverage})
}

func (a *api) decisions(w http.ResponseWriter, r *http.Request) {
	cluster, ok := a.queryCluster(w, r)
	if !ok {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	ds, err := a.History.Decisions(r.Context(), cluster, limit)
	if err != nil {
		a.fail(w, http.StatusInternalServerError, "history", err)
		return
	}
	if ds == nil {
		ds = []domain.Decision{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"decisions": ds})
}

func (a *api) settings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, a.currentSettings(r.Context()))
}

func (a *api) currentSettings(ctx context.Context) domain.Settings {
	s, err := a.Settings.Settings(ctx)
	if err != nil {
		a.Log.Warn("reading settings", zap.Error(err))
	}
	if s.ReadAt.IsZero() {
		return domain.DefaultSettings()
	}
	return s
}

func (a *api) fail(w http.ResponseWriter, code int, what string, err error) {
	a.Log.Warn("api: "+what, zap.Error(err))
	writeJSON(w, code, map[string]string{"error": what + " unavailable"})
}

// num makes a float JSON-safe: NaN (unknown) becomes null.
func num(v float64) any {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	return v
}

func sampleJSON(s domain.Sample) map[string]any {
	return map[string]any{
		"at":          s.At,
		"demand":      map[string]any{"cpu_millis": num(s.DemandCPU), "memory_bytes": num(s.DemandMemory), "pods": num(s.DemandPods)},
		"allocatable": map[string]any{"cpu_millis": num(s.AllocatableCPU), "memory_bytes": num(s.AllocatableMemory)},
		"system":      map[string]any{"cpu_millis": num(s.SystemCPU), "memory_bytes": num(s.SystemMemory)},
		"headroom":    map[string]any{"cpu_millis": num(s.HeadroomCPU), "memory_bytes": num(s.HeadroomMemory)},
		"pending":     map[string]any{"cpu_millis": num(s.PendingCPU), "memory_bytes": num(s.PendingMemory)},
		"used":        map[string]any{"cpu_millis": num(s.UsedCPU), "memory_bytes": num(s.UsedMemory)},
		"nodes":       num(s.Nodes),
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
