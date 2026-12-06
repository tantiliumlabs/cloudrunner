package services

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/llm"
)

func TestRetryable(t *testing.T) {
	live := context.Background()
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	cases := []struct {
		name string
		ctx  context.Context
		err  error
		want bool
	}{
		{"provider overloaded", live, &llm.ProviderError{Status: 529, Retryable: true, Err: errors.New("x")}, true},
		{"bad request", live, &llm.ProviderError{Status: 400, Err: errors.New("x")}, false},
		{"refusal", live, llm.ErrRefused, false},
		{"missing key", live, &domain.UserError{Msg: "no key"}, false},
		{"budget", live, fmt.Errorf("agent run: %w", domain.ErrBudgetExceeded), false},
		{"unknown agent", live, fmt.Errorf("%w: unknown agent type", domain.ErrRunNotRetryable), false},
		{"timed out", live, context.DeadlineExceeded, false},
		{"shutdown", cancelled, context.Canceled, true},
		{"interrupted", live, domain.ErrRunInterrupted, true},
		{"auth-service down", live, fmt.Errorf("agent run: %w", fmt.Errorf("%w: dial tcp: refused", domain.ErrTemporary)), true},
	}
	for _, c := range cases {
		if got := Retryable(c.ctx, c.err); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}
