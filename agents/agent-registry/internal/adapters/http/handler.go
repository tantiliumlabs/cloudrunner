// Package http serves the registry's API: reads for signed-in people and
// services, and publishing for allowed workloads.
package http

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	chimw "github.com/go-chi/chi/v5/middleware"
	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-registry/internal/adapters/http/httpmetrics"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-registry/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-registry/internal/application"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-registry/internal/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-registry/internal/ports"
)

// Deps are what the API uses.
type Deps struct {
	Service    *application.Service
	Auth       *middleware.JWTAuth
	Publishers ports.Publishers
	Ready      func(context.Context) error
	Log        *zap.Logger
}

const maxBody = 1 << 20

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
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "not ready"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	r.Handle("/metrics", httpmetrics.Handler())

	h := &api{d}
	r.Route("/api/v1", func(r chi.Router) {
		r.Use(middleware.RequireAuth(d.Auth))
		r.Get("/agents", h.agents)
		r.Get("/agents/{id}", h.agent)
		r.Get("/agents/{id}/versions/{version}", h.agentVersion)
		r.Get("/agents/{id}/card", h.card)
		// A2A discovery path, per agent.
		r.Get("/agents/{id}/.well-known/agent-card.json", h.card)
		r.Group(func(r chi.Router) {
			r.Use(requireStaff)
			r.Get("/mcp-servers", h.mcpServers)
			r.Get("/mcp-servers/{name}", h.mcpServer)
			r.Get("/models", h.models)
		})
	})
	r.Route("/internal/v1", func(r chi.Router) {
		r.Use(h.requirePublisher)
		r.Put("/agents/{id}/versions/{version}", h.publishAgent)
		r.Put("/mcp-servers/{name}", h.publishMCPServer)
		r.Put("/models", h.publishModels)
	})
	return r
}

type api struct{ Deps }

func isStaff(ctx context.Context) bool {
	c, ok := middleware.ClaimsFromContext(ctx)
	return ok && c.UserType == "super_admin"
}

func viewer(r *http.Request) application.Viewer {
	return application.Viewer{Staff: isStaff(r.Context())}
}

func requireStaff(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isStaff(r.Context()) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "platform staff only"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

type publisherKey struct{}

func (a *api) requirePublisher(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bearer, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		who, err := a.Publishers.Authenticate(r.Context(), strings.TrimSpace(bearer))
		if err != nil {
			a.Log.Warn("publish refused", zap.Error(err))
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "not an allowed publisher"})
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), publisherKey{}, who)))
	})
}

func publisher(r *http.Request) string {
	s, _ := r.Context().Value(publisherKey{}).(string)
	return s
}

// agentSummary is an agent as lists show it.
type agentSummary struct {
	domain.Definition
	Identity string             `json:"identity"`
	Eval     domain.EvalSummary `json:"eval"`
	Versions []string           `json:"versions"`
}

func summary(a domain.Agent) agentSummary {
	return agentSummary{Definition: a.Definition, Identity: a.Definition.Identity(), Eval: a.Eval, Versions: a.Versions}
}

func (a *api) agents(w http.ResponseWriter, r *http.Request) {
	all, err := a.Service.Agents(r.Context(), viewer(r))
	if err != nil {
		a.fail(w, err)
		return
	}
	out := make([]agentSummary, 0, len(all))
	for _, ag := range all {
		out = append(out, summary(ag))
	}
	writeJSON(w, http.StatusOK, map[string]any{"agents": out})
}

func (a *api) agent(w http.ResponseWriter, r *http.Request) {
	ag, err := a.Service.Agent(r.Context(), viewer(r), chi.URLParam(r, "id"))
	if err != nil {
		a.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, summary(*ag))
}

func (a *api) agentVersion(w http.ResponseWriter, r *http.Request) {
	v, err := a.Service.AgentVersion(r.Context(), viewer(r), chi.URLParam(r, "id"), chi.URLParam(r, "version"))
	if err != nil {
		a.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (a *api) card(w http.ResponseWriter, r *http.Request) {
	ag, err := a.Service.Agent(r.Context(), viewer(r), chi.URLParam(r, "id"))
	if err != nil {
		a.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ag.Card)
}

func (a *api) mcpServers(w http.ResponseWriter, r *http.Request) {
	all, err := a.Service.MCPServers(r.Context())
	if err != nil {
		a.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"mcp_servers": all})
}

func (a *api) mcpServer(w http.ResponseWriter, r *http.Request) {
	m, err := a.Service.MCPServer(r.Context(), chi.URLParam(r, "name"))
	if err != nil {
		a.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

func (a *api) models(w http.ResponseWriter, r *http.Request) {
	all, err := a.Service.Models(r.Context())
	if err != nil {
		a.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"models": all})
}

// PublishAgentRequest is the body of PUT /internal/v1/agents/{id}/versions/{version}.
type PublishAgentRequest struct {
	Definition domain.Definition  `json:"definition"`
	Endpoint   string             `json:"endpoint"`
	Eval       domain.EvalSummary `json:"eval"`
}

func (a *api) publishAgent(w http.ResponseWriter, r *http.Request) {
	var req PublishAgentRequest
	if !decode(w, r, &req) {
		return
	}
	if req.Definition.ID != chi.URLParam(r, "id") || req.Definition.Version != chi.URLParam(r, "version") {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "id and version must match the path"})
		return
	}
	res, err := a.Service.PublishAgent(r.Context(), publisher(r), req.Definition, req.Endpoint, req.Eval)
	if err != nil {
		a.fail(w, err)
		return
	}
	if res.Created {
		a.Log.Info("agent published", zap.String("agent", req.Definition.ID), zap.String("version", req.Definition.Version),
			zap.Bool("current", res.Current), zap.String("by", publisher(r)))
	}
	writeJSON(w, http.StatusOK, res)
}

func (a *api) publishMCPServer(w http.ResponseWriter, r *http.Request) {
	var m domain.MCPServer
	if !decode(w, r, &m) {
		return
	}
	if m.Name != chi.URLParam(r, "name") {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name must match the path"})
		return
	}
	if err := a.Service.PublishMCPServer(r.Context(), publisher(r), m); err != nil {
		a.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (a *api) publishModels(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Models []domain.ModelEntry `json:"models"`
	}
	if !decode(w, r, &body) {
		return
	}
	if err := a.Service.PublishModels(r.Context(), publisher(r), body.Models); err != nil {
		a.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(v); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid body"})
		return false
	}
	return true
}

func (a *api) fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, domain.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
	case errors.Is(err, domain.ErrVersionTaken):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	case errors.Is(err, domain.ErrInvalid):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	default:
		a.Log.Error("request failed", zap.Error(err))
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
