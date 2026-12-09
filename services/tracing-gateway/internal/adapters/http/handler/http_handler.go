package handler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	coltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"

	"github.com/tantiliumlabs/cloudrunner/services/tracing-gateway/internal/adapters/http/httpmetrics"
	authmw "github.com/tantiliumlabs/cloudrunner/services/tracing-gateway/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/services/tracing-gateway/internal/adapters/keys"
	"github.com/tantiliumlabs/cloudrunner/services/tracing-gateway/internal/adapters/otlp"
	"github.com/tantiliumlabs/cloudrunner/services/tracing-gateway/internal/core/tenancy"
	"github.com/tantiliumlabs/cloudrunner/services/tracing-gateway/internal/core/traces"
)

// KeyChecker checks an ingest key.
type KeyChecker interface {
	Check(ctx context.Context, key string) (*keys.Key, error)
}

// Deps are what the router needs. Ingest is served only when Keys and
// Forward are both set; queries need JWT.
type Deps struct {
	Traces  *traces.Service
	JWT     *authmw.JWTAuth
	Keys    KeyChecker
	Forward Forwarder
}

// Forwarder sends a stamped export on to the collector.
type Forwarder interface {
	Send(ctx context.Context, req *coltrace.ExportTraceServiceRequest) error
}

var spansReceived = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "tracing_gateway_spans_received_total",
	Help: "Spans accepted on OTLP ingest, by tenant.",
}, []string{"tenant"})

type handler struct{ Deps }

func NewRouter(d Deps) http.Handler {
	h := &handler{d}
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.Recoverer)

	metrics := httpmetrics.New()
	r.Use(httpmetrics.Middleware(metrics))
	r.Handle("/metrics", httpmetrics.Handler())
	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})

	// OTLP/HTTP ingest: SDKs append /v1/traces to the endpoint they're given.
	if d.Keys != nil && d.Forward != nil {
		r.Post("/v1/traces", h.ingest)
	}

	r.Route("/api/v1", func(r chi.Router) {
		r.Use(cors.Handler(cors.Options{
			AllowedOrigins: []string{"*"},
			AllowedMethods: []string{"GET", "OPTIONS"},
			AllowedHeaders: []string{"Accept", "Authorization", "Content-Type"},
		}))
		r.Use(authmw.RequireAuth(d.JWT))
		r.Get("/services", h.services)
		r.Get("/services/map", h.serviceMap)
		r.Get("/services/{service}/operations", h.operations)
		r.Get("/traces", h.search)
		r.Get("/traces/slow", h.slowTraces)
		r.Get("/traces/errors", h.errorTraces)
		r.Get("/traces/{id}", h.getTrace)
	})
	return r
}

// scopeOf decides whose traces the caller may see. Anyone whose token names
// a tenant sees only that tenant. A customer token without a tenant sees
// nothing. Staff (no tenant) see everything, or one tenant with ?tenant_id=.
func scopeOf(r *http.Request) (tenancy.Scope, bool) {
	claims, ok := authmw.ClaimsFromContext(r.Context())
	if !ok {
		return tenancy.Scope{}, false
	}
	if claims.TenantID != "" {
		return tenancy.Scope{TenantID: claims.TenantID}, true
	}
	if claims.UserType == "customer" {
		return tenancy.Scope{}, false
	}
	return tenancy.Scope{TenantID: strings.TrimSpace(r.URL.Query().Get("tenant_id"))}, true
}

func (h *handler) withScope(w http.ResponseWriter, r *http.Request) (tenancy.Scope, bool) {
	scope, ok := scopeOf(r)
	if !ok {
		writeError(w, http.StatusForbidden, "no tenant on this account")
	}
	return scope, ok
}

func (h *handler) services(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.withScope(w, r)
	if !ok {
		return
	}
	svcs, err := h.Traces.Services(r.Context(), scope)
	if err != nil {
		h.upstreamError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"services": svcs})
}

func (h *handler) operations(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.withScope(w, r)
	if !ok {
		return
	}
	ops, err := h.Traces.Operations(r.Context(), scope, chi.URLParam(r, "service"))
	if err != nil {
		h.upstreamError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"operations": ops})
}

func (h *handler) serviceMap(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.withScope(w, r)
	if !ok {
		return
	}
	m, err := h.Traces.Map(r.Context(), scope)
	if err != nil {
		h.upstreamError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

func queryFrom(r *http.Request) traces.Query {
	v := r.URL.Query()
	q := traces.Query{Service: v.Get("service"), Operation: v.Get("operation")}
	q.MinMs, _ = strconv.ParseFloat(v.Get("min_ms"), 64)
	q.Limit, _ = strconv.Atoi(v.Get("limit"))
	if m, err := strconv.Atoi(v.Get("lookback_minutes")); err == nil && m > 0 {
		q.Lookback = time.Duration(m) * time.Minute
	}
	q.ErrorsOnly = v.Get("errors") == "true"
	return q
}

func (h *handler) search(w http.ResponseWriter, r *http.Request) {
	h.searchWith(w, r, queryFrom(r))
}

// slowTraces and errorTraces keep the older page's routes working.
func (h *handler) slowTraces(w http.ResponseWriter, r *http.Request) {
	q := queryFrom(r)
	if q.MinMs == 0 {
		q.MinMs = 1000
	}
	h.searchWith(w, r, q)
}

func (h *handler) errorTraces(w http.ResponseWriter, r *http.Request) {
	q := queryFrom(r)
	q.ErrorsOnly = true
	h.searchWith(w, r, q)
}

func (h *handler) searchWith(w http.ResponseWriter, r *http.Request, q traces.Query) {
	scope, ok := h.withScope(w, r)
	if !ok {
		return
	}
	ts, err := h.Traces.Search(r.Context(), scope, q)
	if err != nil {
		h.upstreamError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"traces": ts})
}

func (h *handler) getTrace(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.withScope(w, r)
	if !ok {
		return
	}
	t, err := h.Traces.Get(r.Context(), scope, chi.URLParam(r, "id"))
	if errors.Is(err, traces.ErrNotFound) {
		writeError(w, http.StatusNotFound, "trace not found")
		return
	}
	if err != nil {
		h.upstreamError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

func (h *handler) upstreamError(w http.ResponseWriter, err error) {
	slog.Error("trace query failed", "err", err)
	writeError(w, http.StatusBadGateway, "trace store unavailable")
}

// ingestKey reads the key from "Authorization: Bearer <key>" (what
// OTEL_EXPORTER_OTLP_HEADERS usually carries) or X-Api-Key.
func ingestKey(r *http.Request) string {
	if v := r.Header.Get("Authorization"); v != "" {
		if scheme, key, ok := strings.Cut(v, " "); ok && strings.EqualFold(scheme, "bearer") {
			return strings.TrimSpace(key)
		}
	}
	return strings.TrimSpace(r.Header.Get("X-Api-Key"))
}

func (h *handler) ingest(w http.ResponseWriter, r *http.Request) {
	key, err := h.Keys.Check(r.Context(), ingestKey(r))
	if errors.Is(err, keys.ErrInvalidKey) {
		writeError(w, http.StatusUnauthorized, "invalid or missing ingest key")
		return
	}
	if err != nil {
		slog.Error("ingest key check failed", "err", err)
		w.Header().Set("Retry-After", "5")
		writeError(w, http.StatusServiceUnavailable, "cannot check ingest key right now")
		return
	}
	if !key.Allows("traces") {
		writeError(w, http.StatusForbidden, "this key may not send traces")
		return
	}
	enc, err := otlp.EncodingOf(r.Header.Get("Content-Type"))
	if err != nil {
		writeError(w, http.StatusUnsupportedMediaType, err.Error())
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, otlp.MaxBodyBytes))
	if err != nil {
		writeError(w, http.StatusRequestEntityTooLarge, "export too large")
		return
	}
	req, err := otlp.Decode(body, strings.EqualFold(r.Header.Get("Content-Encoding"), "gzip"), enc)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	n := otlp.Stamp(req, key.TenantID)
	if err := h.Forward.Send(r.Context(), req); err != nil {
		slog.Error("forward traces", "tenant", key.TenantID, "err", err)
		w.Header().Set("Retry-After", "5")
		writeError(w, http.StatusServiceUnavailable, "trace store unavailable")
		return
	}
	spansReceived.WithLabelValues(key.TenantID).Add(float64(n))
	w.Header().Set("Content-Type", otlp.ContentType(enc))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(otlp.Response(enc))
}

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
