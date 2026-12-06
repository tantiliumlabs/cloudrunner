package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"sort"
	"sync"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"

	"github.com/tantiliumlabs/cloudrunner/services/apm-gateway/internal/adapters/http/authmiddleware"
	"github.com/tantiliumlabs/cloudrunner/services/apm-gateway/internal/adapters/http/httpmetrics"
	promclient "github.com/tantiliumlabs/cloudrunner/services/apm-gateway/internal/adapters/prometheus"
	"github.com/tantiliumlabs/cloudrunner/services/apm-gateway/internal/core/domain"
)

// Kubernetes namespace names are RFC 1123 DNS labels. Validating against
// that shape before splicing the value into a PromQL label matcher closes
// the injection risk of interpolating a caller-supplied string directly
// into a query string.
var namespaceRegexp = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// windows a caller may ask for, as PromQL ranges.
var windows = map[string]bool{"5m": true, "1h": true, "6h": true, "24h": true}

// Querier runs instant PromQL queries.
type Querier interface {
	QueryInstant(ctx context.Context, query string) ([]promclient.Sample, error)
}

type Handler struct {
	prom Querier
}

// NewRouter serves platform-wide request figures from ingress-nginx to
// platform staff only: nothing here is scoped to a tenant.
func NewRouter(prom Querier, jwtCfg *authmiddleware.JWTConfig, allowedOrigins []string) http.Handler {
	h := &Handler{prom: prom}
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.Recoverer)
	r.Use(cors.Handler(cors.Options{
		AllowedOrigins: allowedOrigins,
		AllowedMethods: []string{"GET", "OPTIONS"},
		AllowedHeaders: []string{"Accept", "Authorization", "Content-Type"},
	}))

	metrics := httpmetrics.New()
	r.Use(httpmetrics.Middleware(metrics))
	r.Handle("/metrics", httpmetrics.Handler())

	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	r.Route("/api/v1", func(r chi.Router) {
		r.Use(authmiddleware.JWTMiddleware(jwtCfg))
		r.Use(superAdminOnly)
		r.Get("/services/metrics", h.serviceMetrics)
		r.Get("/endpoints/slowest", h.slowestEndpoints)
		r.Get("/endpoints/erroring", h.erroringEndpoints)
	})
	return r
}

func superAdminOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !authmiddleware.IsSuperAdmin(r.Context()) {
			writeError(w, http.StatusForbidden, "platform APM is for platform staff")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// params reads the namespace filter and window; false means it answered.
func params(w http.ResponseWriter, r *http.Request) (selector, window string, ok bool) {
	ns := r.URL.Query().Get("namespace")
	if ns != "" && !namespaceRegexp.MatchString(ns) {
		writeError(w, http.StatusBadRequest, "invalid namespace")
		return "", "", false
	}
	window = r.URL.Query().Get("window")
	if window == "" {
		window = "5m"
	}
	if !windows[window] {
		writeError(w, http.StatusBadRequest, "window must be 5m, 1h, 6h or 24h")
		return "", "", false
	}
	if ns != "" {
		selector = `exported_namespace="` + ns + `"`
	}
	return selector, window, true
}

func withExtra(selector, extra string) string {
	switch {
	case selector == "":
		return extra
	case extra == "":
		return selector
	}
	return selector + "," + extra
}

// serviceQueries are the per-ingress queries over window w.
func serviceQueries(sel, w string) map[string]string {
	by := "exported_namespace, ingress"
	rate := func(extra string) string {
		return "sum by (" + by + ") (rate(nginx_ingress_controller_requests{" + withExtra(sel, extra) + "}[" + w + "]))"
	}
	q := func(p string) string {
		return "1000 * histogram_quantile(" + p + ", sum by (" + by + ", le) (rate(nginx_ingress_controller_request_duration_seconds_bucket{" + sel + "}[" + w + "])))"
	}
	return map[string]string{"rps": rate(""), "bad": rate(`status=~"5.."`), "p50": q("0.5"), "p99": q("0.99")}
}

type key struct{ ns, name string }

func (h *Handler) runAll(ctx context.Context, queries map[string]string) (map[string]map[key]float64, error) {
	out := map[string]map[key]float64{}
	var (
		mu       sync.Mutex
		wg       sync.WaitGroup
		firstErr error
	)
	for name, query := range queries {
		wg.Add(1)
		go func(name, query string) {
			defer wg.Done()
			res, err := h.prom.QueryInstant(ctx, query)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				return
			}
			m := map[key]float64{}
			for _, s := range res {
				m[key{s.Labels["exported_namespace"], s.Labels["ingress"]}] = s.Value
			}
			out[name] = m
		}(name, query)
	}
	wg.Wait()
	return out, firstErr
}

func (h *Handler) serviceMetrics(w http.ResponseWriter, r *http.Request) {
	sel, window, ok := params(w, r)
	if !ok {
		return
	}
	res, err := h.runAll(r.Context(), serviceQueries(sel, window))
	if err != nil {
		writeError(w, http.StatusBadGateway, "Prometheus couldn't be read")
		return
	}
	services := []domain.ServiceMetrics{}
	for k, rps := range res["rps"] {
		if rps <= 0 {
			continue
		}
		s := domain.ServiceMetrics{Service: k.name, Namespace: k.ns, RequestRate: rps}
		s.ErrorRate = 100 * res["bad"][k] / rps
		s.Availability = 100 - s.ErrorRate
		if v, ok := res["p50"][k]; ok {
			v := v
			s.P50LatencyMs = &v
		}
		if v, ok := res["p99"][k]; ok {
			v := v
			s.P99LatencyMs = &v
		}
		services = append(services, s)
	}
	sort.Slice(services, func(i, j int) bool { return services[i].RequestRate > services[j].RequestRate })
	writeJSON(w, http.StatusOK, map[string]interface{}{"services": services, "window": window})
}

func endpointsFrom(samples []promclient.Sample, fill func(*domain.EndpointMetrics, float64)) []domain.EndpointMetrics {
	out := make([]domain.EndpointMetrics, 0, len(samples))
	for _, s := range samples {
		e := domain.EndpointMetrics{Service: s.Labels["ingress"], Namespace: s.Labels["exported_namespace"], Endpoint: s.Labels["path"], Method: s.Labels["method"]}
		fill(&e, s.Value)
		out = append(out, e)
	}
	return out
}

const endpointBy = "exported_namespace, ingress, path, method"

func (h *Handler) slowestEndpoints(w http.ResponseWriter, r *http.Request) {
	sel, window, ok := params(w, r)
	if !ok {
		return
	}
	query := "topk(10, 1000 * histogram_quantile(0.99, sum by (" + endpointBy + ", le) (rate(nginx_ingress_controller_request_duration_seconds_bucket{" + sel + "}[" + window + "]))))"
	res, err := h.prom.QueryInstant(r.Context(), query)
	if err != nil {
		writeError(w, http.StatusBadGateway, "Prometheus couldn't be read")
		return
	}
	eps := endpointsFrom(res, func(e *domain.EndpointMetrics, v float64) { e.P99Ms = v })
	sort.Slice(eps, func(i, j int) bool { return eps[i].P99Ms > eps[j].P99Ms })
	writeJSON(w, http.StatusOK, map[string]interface{}{"endpoints": eps, "window": window})
}

func (h *Handler) erroringEndpoints(w http.ResponseWriter, r *http.Request) {
	sel, window, ok := params(w, r)
	if !ok {
		return
	}
	query := "topk(10, sum by (" + endpointBy + ") (rate(nginx_ingress_controller_requests{" + withExtra(sel, `status=~"5.."`) + "}[" + window + "])) > 0)"
	res, err := h.prom.QueryInstant(r.Context(), query)
	if err != nil {
		writeError(w, http.StatusBadGateway, "Prometheus couldn't be read")
		return
	}
	eps := endpointsFrom(res, func(e *domain.EndpointMetrics, v float64) { e.ErrorRate = v })
	sort.Slice(eps, func(i, j int) bool { return eps[i].ErrorRate > eps[j].ErrorRate })
	writeJSON(w, http.StatusOK, map[string]interface{}{"endpoints": eps, "window": window})
}

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
