package application

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/domain"
)

// checkRun refuses a call once its run's metered calls have reached the
// run's token or spend limit (sent by the caller from the agent's
// definition). If usage cannot be read, a tenant's call waits and a platform
// call goes ahead, as with the monthly cap.
func (g *Gateway) checkRun(ctx context.Context, call domain.Call) error {
	if call.Run == "" || (call.RunMaxUSD <= 0 && call.RunMaxTokens <= 0) || g.Usage == nil {
		return nil
	}
	tokens, usd, err := g.Usage.RunUsage(ctx, call.Run)
	if err != nil {
		if call.Tenant == "" {
			slog.Warn("run usage unreadable; allowing platform call", "run", call.Run, "err", err)
			return nil
		}
		slog.Error("run usage unreadable; refusing tenant call", "run", call.Run, "tenant", call.Tenant, "err", err)
		return &domain.UserError{Status: http.StatusServiceUnavailable, Type: "overloaded_error",
			Msg: "AI spend could not be checked. Try again shortly.", RetryAfter: 15, Err: domain.ErrBudgetUnavailable}
	}
	var msg string
	switch {
	case call.RunMaxUSD > 0 && usd >= call.RunMaxUSD:
		msg = fmt.Sprintf("This run reached its spending limit ($%.2f of $%.2f).", usd, call.RunMaxUSD)
	case call.RunMaxTokens > 0 && tokens >= call.RunMaxTokens:
		msg = fmt.Sprintf("This run reached its token limit (%d of %d).", tokens, call.RunMaxTokens)
	default:
		return nil
	}
	slog.Warn("run over its limit; refused", "run", call.Run, "agent", call.Agent, "tenant", call.Tenant, "tokens", tokens, "usd", usd)
	return &domain.UserError{Status: http.StatusPaymentRequired, Type: "run_limit_exceeded", Msg: msg, Err: domain.ErrRunLimit}
}
