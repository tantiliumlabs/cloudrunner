package handler

import (
	"context"
	"net/http"
	"os"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/core/services"
)

type contextKey string

const pipelineContextKey contextKey = "pipeline"

// pipelineFromContext retrieves the *domain.Pipeline resolved by
// PipelineTokenAuthByPipelineID/PipelineTokenAuthByRunID, sparing the
// handler a second database round-trip.
func pipelineFromContext(ctx context.Context) *domain.Pipeline {
	p, _ := ctx.Value(pipelineContextKey).(*domain.Pipeline)
	return p
}

// hasValidAPIKey mirrors APIKeyAuth's own credential check (X-Api-Key
// first, Authorization: Bearer as fallback) without rejecting the request
// itself -- used by PipelineTokenAuthByRunID, which accepts either the
// platform's trusted API key OR a pipeline-scoped report token.
func hasValidAPIKey(r *http.Request) bool {
	key := strings.TrimSpace(os.Getenv("API_KEY"))
	if key == "" {
		return false
	}
	var provided string
	if v := r.Header.Get("X-Api-Key"); v != "" {
		provided = v
	} else if v := r.Header.Get("Authorization"); strings.HasPrefix(v, "Bearer ") {
		provided = strings.TrimPrefix(v, "Bearer ")
	}
	return provided == key
}

// PipelineTokenAuthByPipelineID protects routes shaped .../pipelines/{id}/...
// A tenant's own external CI authenticates here with the per-pipeline
// report token handed back once at CreatePipeline -- there is no KubeOpera
// session/tenant identity involved at all, only proof of holding that
// pipeline's own secret.
func PipelineTokenAuthByPipelineID(pipelineSvc *services.PipelineService) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id := chi.URLParam(r, "id")
			if hasValidAPIKey(r) {
				p, err := pipelineSvc.GetPipelineUnscoped(r.Context(), id)
				if err != nil {
					writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "pipeline not found"})
					return
				}
				ctx := context.WithValue(r.Context(), pipelineContextKey, p)
				next.ServeHTTP(w, r.WithContext(ctx))
				return
			}
			token := r.Header.Get("X-Pipeline-Token")
			if token == "" {
				writeJSON(w, http.StatusUnauthorized, ErrorResponse{Error: "missing X-Pipeline-Token"})
				return
			}
			p, err := pipelineSvc.VerifyPipelineToken(r.Context(), id, token)
			if err != nil {
				writeJSON(w, http.StatusUnauthorized, ErrorResponse{Error: "invalid pipeline token"})
				return
			}
			ctx := context.WithValue(r.Context(), pipelineContextKey, p)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// PipelineTokenAuthByRunID protects PATCH /runs/{runId}, which is called
// both by the platform's own trusted server (X-Api-Key, e.g. a future
// internal caller) and by a tenant's own external CI reporting its run's
// final status (X-Pipeline-Token, scoped to whichever pipeline that run
// belongs to -- resolved here since the run, not the pipeline, is in the
// URL).
func PipelineTokenAuthByRunID(pipelineSvc *services.PipelineService) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if hasValidAPIKey(r) {
				next.ServeHTTP(w, r)
				return
			}
			token := r.Header.Get("X-Pipeline-Token")
			if token == "" {
				writeJSON(w, http.StatusUnauthorized, ErrorResponse{Error: "missing X-Pipeline-Token"})
				return
			}
			runID := chi.URLParam(r, "runId")
			run, err := pipelineSvc.GetRun(r.Context(), runID)
			if err != nil {
				writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "run not found"})
				return
			}
			p, err := pipelineSvc.VerifyPipelineToken(r.Context(), run.PipelineID, token)
			if err != nil {
				writeJSON(w, http.StatusUnauthorized, ErrorResponse{Error: "invalid pipeline token"})
				return
			}
			ctx := context.WithValue(r.Context(), pipelineContextKey, p)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}
