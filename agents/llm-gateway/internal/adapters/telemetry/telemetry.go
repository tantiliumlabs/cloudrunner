// Package telemetry traces and measures model calls following the
// OpenTelemetry GenAI semantic conventions: a client span per model attempt
// (fallbacks included), the gen_ai.client.token.usage and
// gen_ai.client.operation.duration histograms, and the gateway's own
// counters for cost, refusals, fallbacks and breakers. Prompts and outputs
// are never put on spans or metrics.
package telemetry

import (
	"context"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/llm"
)

const instrumentation = "llm-gateway"

// Setup exports traces over OTLP/HTTP when OTEL_EXPORTER_OTLP_ENDPOINT (or
// the traces endpoint) is set; without one tracing is a no-op. The returned
// function flushes and stops the exporter.
func Setup(ctx context.Context, version string) (func(context.Context) error, error) {
	// Callers' trace context is honoured whether or not this process exports.
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))
	if strings.EqualFold(os.Getenv("OTEL_SDK_DISABLED"), "true") ||
		(os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") == "" && os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT") == "") {
		return func(context.Context) error { return nil }, nil
	}
	exp, err := otlptracehttp.New(ctx)
	if err != nil {
		return nil, err
	}
	res, err := resource.New(ctx,
		resource.WithTelemetrySDK(),
		resource.WithAttributes(
			attribute.String("service.name", "llm-gateway"),
			attribute.String("service.version", version),
		),
		resource.WithFromEnv(),
	)
	if err != nil {
		return nil, err
	}
	tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(exp), sdktrace.WithResource(res))
	otel.SetTracerProvider(tp)
	return tp.Shutdown, nil
}

// Extract continues the caller's trace (traceparent header).
func Extract(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := otel.GetTextMapPropagator().Extract(r.Context(), propagation.HeaderCarrier(r.Header))
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// Span opens a client span for one model attempt. The returned function
// records usage and the outcome, then ends the span.
func Span(ctx context.Context, call domain.Call, alias, ref string) (context.Context, func(llm.Usage, error)) {
	provider, model := llm.SplitRef(ref)
	op := string(call.Op)
	ctx, span := otel.Tracer(instrumentation).Start(ctx, op+" "+model, trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			attribute.String("gen_ai.operation.name", op),
			attribute.String("gen_ai.provider.name", provider),
			attribute.String("gen_ai.request.model", firstNonEmpty(call.Model, alias)),
			attribute.String("gen_ai.response.model", model),
			attribute.String("llm_gateway.alias", alias),
			attribute.String("llm_gateway.caller", call.Caller),
			attribute.String("tenant.id", call.Tenant),
			attribute.String("gen_ai.agent.id", call.Agent),
			attribute.String("gen_ai.conversation.id", call.Run),
		))
	return ctx, func(u llm.Usage, err error) {
		span.SetAttributes(
			attribute.Int64("gen_ai.usage.input_tokens", u.InputTokens+u.CacheReadTokens+u.CacheWriteTokens),
			attribute.Int64("gen_ai.usage.output_tokens", u.OutputTokens),
			attribute.Int64("gen_ai.usage.cache_read.input_tokens", u.CacheReadTokens),
			attribute.Int64("gen_ai.usage.cache_creation.input_tokens", u.CacheWriteTokens),
		)
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
		}
		span.End()
	}
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// Metrics implements ports.Observer with Prometheus.
type Metrics struct {
	tokens      *prometheus.HistogramVec
	duration    *prometheus.HistogramVec
	ttft        *prometheus.HistogramVec
	cost        *prometheus.CounterVec
	tokensTotal *prometheus.CounterVec
	calls       *prometheus.CounterVec
	refused     *prometheus.CounterVec
	overPlat    prometheus.Counter
	rateLimited *prometheus.CounterVec
	fallbacks   *prometheus.CounterVec
	breaker     *prometheus.GaugeVec
	limiterDown prometheus.Counter
}

// NewMetrics registers the gateway's metrics with reg.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		tokens: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "gen_ai_client_token_usage",
			Help:    "Tokens per model call (GenAI semantic conventions).",
			Buckets: []float64{1, 4, 16, 64, 256, 1024, 4096, 16384, 65536, 262144, 1048576, 4194304},
		}, []string{"gen_ai_operation_name", "gen_ai_provider_name", "gen_ai_request_model", "gen_ai_response_model", "gen_ai_token_type"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "gen_ai_client_operation_duration_seconds",
			Help:    "Model call duration (GenAI semantic conventions).",
			Buckets: []float64{0.01, 0.02, 0.04, 0.08, 0.16, 0.32, 0.64, 1.28, 2.56, 5.12, 10.24, 20.48, 40.96, 81.92, 163.84},
		}, []string{"gen_ai_operation_name", "gen_ai_provider_name", "gen_ai_request_model", "gen_ai_response_model", "error_type"}),
		ttft: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "llm_gateway_time_to_first_byte_seconds",
			Help:    "Time from the start of a model call to the first byte sent to the caller.",
			Buckets: []float64{0.05, 0.1, 0.25, 0.5, 1, 2, 4, 8, 16, 32, 64},
		}, []string{"gen_ai_provider_name", "gen_ai_request_model", "gen_ai_response_model"}),
		cost: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "llm_gateway_cost_usd_total", Help: "Model spend in US dollars.",
		}, []string{"tenant", "model", "kind"}),
		tokensTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "llm_gateway_tokens_total", Help: "Tokens by tenant, model and type.",
		}, []string{"tenant", "model", "type"}),
		calls: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "llm_gateway_calls_total", Help: "Model attempts by caller, alias, model and status.",
		}, []string{"caller", "alias", "model", "status"}),
		refused: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "llm_gateway_budget_refusals_total", Help: "Calls refused because the tenant spent its monthly AI cap.",
		}, []string{"tenant"}),
		overPlat: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "llm_gateway_platform_over_budget_total", Help: "Platform calls let through over the platform's monthly AI cap.",
		}),
		rateLimited: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "llm_gateway_rate_limited_total", Help: "Calls refused by a token-rate limit.",
		}, []string{"scope", "alias"}),
		fallbacks: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "llm_gateway_fallbacks_total", Help: "Moves from one model to the next.",
		}, []string{"from", "to"}),
		breaker: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "llm_gateway_breaker_open", Help: "1 while a provider's circuit breaker is open.",
		}, []string{"provider"}),
		limiterDown: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "llm_gateway_rate_limiter_unavailable_total", Help: "Calls let through unlimited because the rate-limit store failed.",
		}),
	}
	reg.MustRegister(m.tokens, m.duration, m.ttft, m.cost, m.tokensTotal, m.calls, m.refused, m.overPlat, m.rateLimited, m.fallbacks, m.breaker, m.limiterDown)
	return m
}

func (m *Metrics) CallDone(u *domain.Usage, ttft time.Duration) {
	provider, model := llm.SplitRef(u.Model)
	op := string(u.Operation)
	errType := ""
	if u.Status != "ok" {
		errType = "error"
	}
	m.duration.WithLabelValues(op, provider, u.Alias, model, errType).Observe(float64(u.LatencyMS) / 1000)
	m.calls.WithLabelValues(u.Caller, u.Alias, u.Model, u.Status).Inc()
	if ttft > 0 {
		m.ttft.WithLabelValues(provider, u.Alias, model).Observe(ttft.Seconds())
	}
	in := u.InputTokens + u.CacheReadTokens + u.CacheWriteTokens
	if in > 0 {
		m.tokens.WithLabelValues(op, provider, u.Alias, model, "input").Observe(float64(in))
	}
	if u.OutputTokens > 0 {
		m.tokens.WithLabelValues(op, provider, u.Alias, model, "output").Observe(float64(u.OutputTokens))
	}
	tenant := u.TenantID
	if tenant == "" {
		tenant = domain.ScopePlatform
	}
	for typ, n := range map[string]int64{"input": u.InputTokens, "output": u.OutputTokens, "cache_read": u.CacheReadTokens, "cache_write": u.CacheWriteTokens} {
		if n > 0 {
			m.tokensTotal.WithLabelValues(tenant, u.Model, typ).Add(float64(n))
		}
	}
	if u.CostUSD > 0 {
		m.cost.WithLabelValues(tenant, u.Model, string(u.Kind)).Add(u.CostUSD)
	}
}

func (m *Metrics) BudgetRefused(tenant string) { m.refused.WithLabelValues(tenant).Inc() }
func (m *Metrics) PlatformOverBudget()         { m.overPlat.Inc() }
func (m *Metrics) RateLimited(scope, alias string) {
	m.rateLimited.WithLabelValues(scope, alias).Inc()
}
func (m *Metrics) Fallback(from, to string) { m.fallbacks.WithLabelValues(from, to).Inc() }
func (m *Metrics) BreakerOpen(provider string, open bool) {
	v := 0.0
	if open {
		v = 1
	}
	m.breaker.WithLabelValues(provider).Set(v)
}
func (m *Metrics) LimiterUnavailable() { m.limiterDown.Inc() }
