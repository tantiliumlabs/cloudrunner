// Package http serves the gateway's API: the Anthropic Messages format, the
// OpenAI Chat Completions and Embeddings formats, the rerank format, and the
// alias list.
package http

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	chimw "github.com/go-chi/chi/v5/middleware"
	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/adapters/http/httpmetrics"
	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/adapters/provider"
	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/application"
	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/llm"
	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/ports"
)

// Deps wires the router.
type Deps struct {
	Gateway  *application.Gateway
	Upstream *provider.Upstream
	Auth     ports.Authenticator
	// Trace, if set, wraps every model attempt in a span.
	Trace func(ctx context.Context, call domain.Call, alias, ref string) (context.Context, func(llm.Usage, error))
	// Middleware runs on every /v1 request before authentication (trace
	// context extraction).
	Middleware   []func(http.Handler) http.Handler
	Ready        func(context.Context) error
	Log          *zap.Logger
	MaxBodyBytes int64
}

type handler struct{ d Deps }

// Router builds the HTTP handler.
func Router(d Deps) http.Handler {
	if d.MaxBodyBytes <= 0 {
		d.MaxBodyBytes = 32 << 20
	}
	if d.Log == nil {
		d.Log = zap.NewNop()
	}
	h := &handler{d: d}
	m := httpmetrics.New()
	r := chi.NewRouter()
	r.Use(chimw.RequestID, chimw.Recoverer, httpmetrics.Middleware(m))
	r.Get("/health", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	r.Get("/ready", func(w http.ResponseWriter, r *http.Request) {
		if d.Ready != nil {
			ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
			defer cancel()
			if err := d.Ready(ctx); err != nil {
				http.Error(w, "not ready", http.StatusServiceUnavailable)
				return
			}
		}
		_, _ = w.Write([]byte("ok"))
	})
	r.Handle("/metrics", httpmetrics.Handler())
	r.Route("/v1", func(r chi.Router) {
		for _, mw := range d.Middleware {
			r.Use(mw)
		}
		r.Use(h.authenticate)
		r.Post("/messages", h.messages)
		r.Post("/chat/completions", h.chatCompletions)
		r.Post("/embeddings", h.embeddings)
		r.Post("/rerank", h.rerank)
		r.Get("/models", h.models)
	})
	return r
}

// authenticate accepts only the workloads allowed to call models, by their
// Kubernetes service-account token.
func (h *handler) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f := fmtOpenAI
		if r.URL.Path == "/v1/messages" {
			f = fmtAnthropic
		}
		caller, err := h.d.Auth.Authenticate(r.Context(), bearer(r))
		if err != nil {
			h.d.Log.Info("caller refused", zap.String("path", r.URL.Path), zap.Error(err))
			writeError(w, f, &domain.UserError{Status: http.StatusUnauthorized, Type: "authentication_error",
				Msg: "Present a service-account token for the llm-gateway audience from an allowed workload."})
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), callerKey{}, caller)))
	})
}

// readBody reads the request body within the size limit.
func (h *handler) readBody(w http.ResponseWriter, r *http.Request, f format) ([]byte, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, h.d.MaxBodyBytes)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeError(w, f, &domain.UserError{Status: http.StatusRequestEntityTooLarge, Type: "request_too_large", Msg: "Request body is too large."})
			return nil, false
		}
		badRequest(w, f, "could not read the request body")
		return nil, false
	}
	return body, true
}
