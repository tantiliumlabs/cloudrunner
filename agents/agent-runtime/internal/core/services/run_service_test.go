package services

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/ports"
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

type oneRun struct {
	ports.RunRepository
	run domain.AgentRun
}

func (r *oneRun) GetRun(context.Context, string) (*domain.AgentRun, error) {
	c := r.run
	return &c, nil
}
func (r *oneRun) UpdateRun(_ context.Context, run *domain.AgentRun) error { r.run = *run; return nil }

type failing struct{ err error }

func (f failing) Execute(context.Context, *domain.AgentRun, chan<- domain.SSEEvent) error {
	return f.err
}

type collect struct{ ch chan domain.SSEEvent }

func (c collect) NewSink(string) (chan<- domain.SSEEvent, func()) {
	return c.ch, func() { close(c.ch) }
}
func (collect) Subscribe(string) <-chan domain.SSEEvent    { return nil }
func (collect) Unsubscribe(string, <-chan domain.SSEEvent) {}

// Viewers hear when a run ends, and not when it will be retried.
func TestRunEndIsAnnounced(t *testing.T) {
	overloaded := &llm.ProviderError{Status: 529, Retryable: true, Err: errors.New("x")}
	for name, c := range map[string]struct {
		err   error
		final bool
		want  domain.RunStatus
	}{
		"completed": {nil, true, domain.RunStatusCompleted},
		"failed":    {llm.ErrRefused, false, domain.RunStatusFailed},
		"retrying":  {overloaded, false, ""},
	} {
		sink := make(chan domain.SSEEvent, 4)
		svc := NewRunService(&oneRun{run: domain.AgentRun{ID: "r1"}}, failing{c.err}, collect{sink})
		_ = svc.ExecuteRun(context.Background(), "r1", 1, c.final)
		var got domain.RunStatus
		for e := range sink {
			if e.Type == "done" {
				got = e.Payload.(map[string]any)["status"].(domain.RunStatus)
			}
		}
		if got != c.want {
			t.Errorf("%s: announced %q, want %q", name, got, c.want)
		}
	}
}

// A tenant must not read about the platform's own provider account.
func TestFailureReason(t *testing.T) {
	noCredit := fmt.Errorf("agent run: %w", &llm.ProviderError{Provider: "anthropic", Status: 400, Err: errors.New("Your credit balance is too low")})
	tenant, staff := &domain.AgentRun{TenantID: "t1"}, &domain.AgentRun{}
	if got := failureReason(staff, noCredit); got != noCredit.Error() {
		t.Errorf("staff: %q", got)
	}
	for want, err := range map[string]error{
		"The AI provider rejected the request. If you use your own API key, check that it is valid and has credit.": noCredit,
		"No key.":                             fmt.Errorf("agent run: %w", &domain.UserError{Msg: "No key."}),
		"The AI model declined this request.": llm.ErrRefused,
		"The agent reached its step limit before it finished.": fmt.Errorf("agent run: %w", llm.ErrMaxIterations),
		"The run took too long and was stopped.":               fmt.Errorf("x: %w", context.DeadlineExceeded),
		"The AI service was unavailable. Please try again.":    fmt.Errorf("dial tcp auth-service.internal: %w", domain.ErrTemporary),
	} {
		if got := failureReason(tenant, err); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	if err := fmt.Errorf("%w: %w", errors.New("x"), &llm.ProviderError{Status: 529, Retryable: true, Err: errors.New("overloaded_key")}); failureReason(tenant, err) != "The AI service was unavailable. Please try again." {
		t.Error("overloaded")
	}
}
