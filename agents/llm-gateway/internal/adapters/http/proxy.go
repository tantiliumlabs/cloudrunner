package http

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/application"
	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/llm"
)

// result is what one attempt produced.
type result struct {
	usage      llm.Usage
	completion string // text of the answer, for capture
}

// attemptFunc runs one model. It writes to cw only once it commits to the
// answer; until then the gateway may still fall back.
type attemptFunc func(ctx context.Context, ref, key string, cw *commitWriter) (result, error)

// serve runs a call through the gateway policy: plan (alias + budget),
// rate-limit reservation, then each model in order with breaker, key,
// tracing and metering, falling back on retryable errors until an attempt
// commits to the response.
func (h *handler) serve(w http.ResponseWriter, r *http.Request, f format, call domain.Call, body []byte, estimate int64, run attemptFunc) {
	ctx := r.Context()
	gw := h.d.Gateway
	alias, refs, err := gw.Plan(ctx, call)
	if err != nil {
		writeError(w, f, err)
		return
	}
	res, err := gw.Reserve(ctx, call, alias, estimate)
	if err != nil {
		writeError(w, f, err)
		return
	}
	var total int64
	defer func() { res.Settle(ctx, total) }()

	cw := &commitWriter{w: w}
	var keyErr, lastErr error
	prev := ""
	for _, ref := range refs {
		provider, _ := llm.SplitRef(ref)
		if gw.Breakers != nil && !gw.Breakers.Allow(provider) {
			lastErr = &domain.UserError{Status: http.StatusServiceUnavailable, Type: "overloaded_error",
				Msg: "The model provider is failing; try again shortly.", RetryAfter: 30, Err: domain.ErrUnavailable}
			continue
		}
		key, src, err := gw.Keys.For(ctx, call.Tenant, provider)
		if err != nil {
			h.release(provider)
			if keyErr == nil {
				keyErr = err
			}
			continue
		}
		if prev != "" {
			gw.Fallback(prev, ref)
		}
		prev = ref

		started := time.Now()
		actx, end := ctx, func(llm.Usage, error) {}
		if h.d.Trace != nil {
			actx, end = h.d.Trace(ctx, call, alias, ref)
		}
		out, err := run(actx, ref, key, cw)
		end(out.usage, err)
		var ttft time.Duration
		if cw.committed {
			ttft = cw.committedAt.Sub(started)
		}
		gw.Record(ctx, call, application.Attempt{Alias: alias, Model: ref, KeySource: src, Usage: out.usage, Err: err, Started: started, TTFT: ttft})
		total += out.usage.Total()

		retryable, unhealthy := classify(err)
		switch {
		case err == nil:
			h.success(provider)
			if gw.Capture.Wants(call) {
				gw.Capture.Save(ctx, call, ref, string(body), out.completion)
			}
			return
		case unhealthy && gw.Breakers != nil:
			gw.Breakers.Failure(provider)
		case errors.Is(err, context.Canceled):
			h.release(provider)
		default:
			// The provider answered (a bad request, a rate limit on one
			// key): it is healthy.
			h.success(provider)
		}
		if cw.committed || !retryable || ctx.Err() != nil {
			if !cw.committed && ctx.Err() == nil {
				writeError(w, f, err)
			}
			return
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = keyErr
	}
	if lastErr == nil {
		lastErr = &domain.UserError{Status: http.StatusServiceUnavailable, Type: "api_error", Msg: "No model is available for this request.", Err: domain.ErrUnavailable}
	}
	writeError(w, f, lastErr)
}

func (h *handler) success(provider string) {
	if h.d.Gateway.Breakers != nil {
		h.d.Gateway.Breakers.Success(provider)
	}
}

func (h *handler) release(provider string) {
	if h.d.Gateway.Breakers != nil {
		h.d.Gateway.Breakers.Release(provider)
	}
}
