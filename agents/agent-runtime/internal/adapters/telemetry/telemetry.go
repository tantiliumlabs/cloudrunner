// Package telemetry traces agent work with OpenTelemetry, following the
// GenAI semantic conventions: an invoke_agent span per run or chat, a chat
// span per model call (each fallback attempt) and an execute_tool span per
// tool call. Prompts and outputs are not recorded, only their shape.
package telemetry

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/llm"
)

const instrumentation = "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime"

// Enabled reports whether an OTLP endpoint is configured.
func Enabled(getenv func(string) string) bool {
	if strings.EqualFold(getenv("OTEL_SDK_DISABLED"), "true") {
		return false
	}
	return getenv("OTEL_EXPORTER_OTLP_ENDPOINT") != "" || getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT") != ""
}

// Setup exports traces over OTLP/HTTP when OTEL_EXPORTER_OTLP_ENDPOINT (or the
// traces-specific endpoint) is set; the standard OTEL_* variables configure
// the rest. Without an endpoint tracing stays a no-op. The returned function
// flushes and stops the exporter.
func Setup(ctx context.Context, version string) (func(context.Context) error, error) {
	if !Enabled(os.Getenv) {
		return func(context.Context) error { return nil }, nil
	}
	exp, err := otlptracehttp.New(ctx)
	if err != nil {
		return nil, err
	}
	// Later options win, so OTEL_SERVICE_NAME / OTEL_RESOURCE_ATTRIBUTES
	// override the defaults.
	res, err := resource.New(ctx,
		resource.WithTelemetrySDK(),
		resource.WithAttributes(
			attribute.String("service.name", "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime"),
			attribute.String("service.version", version),
		),
		resource.WithFromEnv(),
	)
	if err != nil {
		return nil, err
	}
	tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(exp), sdktrace.WithResource(res))
	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))
	return tp.Shutdown, nil
}

func tracer() trace.Tracer { return otel.Tracer(instrumentation) }

// AgentSpan describes an agent invocation.
type AgentSpan struct {
	Agent        string // the agent's ID from its agent.yaml
	AgentVersion string
	RunID        string // also the conversation id; empty for chat
	Tenant       string
	Trigger      string
	Attempt      int
}

// StartAgent opens the invoke_agent span for a run or chat turn. End it with
// EndAgent.
func StartAgent(ctx context.Context, a AgentSpan) (context.Context, trace.Span) {
	attrs := []attribute.KeyValue{
		attribute.String("gen_ai.operation.name", "invoke_agent"),
		attribute.String("gen_ai.agent.name", a.Agent),
		attribute.String("gen_ai.agent.id", a.Agent),
	}
	if a.AgentVersion != "" {
		attrs = append(attrs, attribute.String("tantilium.agent.version", a.AgentVersion))
	}
	if a.RunID != "" {
		attrs = append(attrs, attribute.String("gen_ai.conversation.id", a.RunID))
	}
	if a.Tenant != "" {
		attrs = append(attrs, attribute.String("tantilium.tenant_id", a.Tenant))
	}
	if a.Trigger != "" {
		attrs = append(attrs, attribute.String("tantilium.run.trigger", a.Trigger))
	}
	if a.Attempt > 0 {
		attrs = append(attrs, attribute.Int("tantilium.run.attempt", a.Attempt))
	}
	return tracer().Start(ctx, "invoke_agent "+a.Agent, trace.WithSpanKind(trace.SpanKindInternal), trace.WithAttributes(attrs...))
}

// EndAgent records a loop's totals and outcome on the invoke_agent span.
func EndAgent(span trace.Span, res *llm.LoopResult, err error) {
	if res != nil {
		span.SetAttributes(usageAttrs(res.Usage)...)
		span.SetAttributes(attribute.Int("tantilium.agent.iterations", res.Iterations))
		if res.Final != nil && res.Final.Model != "" {
			span.SetAttributes(attribute.String("gen_ai.response.model", modelName(res.Final.Model)))
		}
	}
	setError(span, err)
	span.End()
}

// MarkSuspicious records on an invoke_agent span that the agent read text
// that looked written to steer it.
func MarkSuspicious(span trace.Span) {
	span.SetAttributes(attribute.Bool("tantilium.agent.suspicious_input", true))
}

// ObserveModel is the router's Observe hook: one chat span per model call.
func ObserveModel(ctx context.Context, req *llm.Request, ref string) (context.Context, func(*llm.Response, error)) {
	provider, model := llm.SplitRef(ref)
	attrs := []attribute.KeyValue{
		attribute.String("gen_ai.operation.name", "chat"),
		attribute.String("gen_ai.provider.name", provider),
		attribute.String("gen_ai.request.model", model),
	}
	if req.MaxTokens > 0 {
		attrs = append(attrs, attribute.Int64("gen_ai.request.max_tokens", req.MaxTokens))
	}
	if req.Tier != "" {
		attrs = append(attrs, attribute.String("tantilium.llm.tier", string(req.Tier)))
	}
	if len(req.Tools) > 0 {
		attrs = append(attrs, attribute.Int("tantilium.llm.tools", len(req.Tools)))
	}
	ctx, span := tracer().Start(ctx, "chat "+model, trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(attrs...))
	return ctx, func(resp *llm.Response, err error) {
		if resp != nil {
			span.SetAttributes(attribute.String("gen_ai.response.model", model))
			span.SetAttributes(usageAttrs(resp.Usage)...)
			if resp.Stop != "" {
				span.SetAttributes(attribute.StringSlice("gen_ai.response.finish_reasons", []string{string(resp.Stop)}))
			}
		}
		setError(span, err)
		span.End()
	}
}

// StartTool opens an execute_tool span; call the returned function with the
// tool's output.
func StartTool(ctx context.Context, name string, effect llm.Effect) (context.Context, func(llm.ToolOutput)) {
	ctx, span := tracer().Start(ctx, "execute_tool "+name, trace.WithSpanKind(trace.SpanKindInternal), trace.WithAttributes(
		attribute.String("gen_ai.operation.name", "execute_tool"),
		attribute.String("gen_ai.tool.name", name),
		attribute.String("gen_ai.tool.type", "function"),
		attribute.String("tantilium.tool.effect", effect.String()),
	))
	return ctx, func(out llm.ToolOutput) {
		if out.IsError {
			span.SetAttributes(attribute.String("error.type", "tool_error"))
			span.SetStatus(codes.Error, "tool returned an error")
		}
		span.End()
	}
}

func usageAttrs(u llm.Usage) []attribute.KeyValue {
	return []attribute.KeyValue{
		// input_tokens counts every prompt token, cached ones included.
		attribute.Int64("gen_ai.usage.input_tokens", u.InputTokens+u.CacheReadTokens+u.CacheWriteTokens),
		attribute.Int64("gen_ai.usage.output_tokens", u.OutputTokens),
		attribute.Int64("gen_ai.usage.cache_read.input_tokens", u.CacheReadTokens),
		attribute.Int64("gen_ai.usage.cache_creation.input_tokens", u.CacheWriteTokens),
	}
}

func setError(span trace.Span, err error) {
	if err == nil {
		return
	}
	span.SetAttributes(attribute.String("error.type", errorType(err)))
	span.SetStatus(codes.Error, err.Error())
}

func errorType(err error) string {
	var pe *llm.ProviderError
	switch {
	case errors.As(err, &pe) && pe.Status != 0:
		return strconv.Itoa(pe.Status)
	case errors.As(err, &pe):
		return "provider_error"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	}
	return "_OTHER"
}

func modelName(ref string) string {
	_, m := llm.SplitRef(ref)
	return m
}
