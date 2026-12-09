package llm

import (
	"context"
	"errors"
	"os"
)

// NewRouterFromEnv builds the gateway from the process environment (see
// ConfigFromEnv), with no legacy settings.
func NewRouterFromEnv() (*Router, error) {
	r, err := NewRouterFromConfig(ConfigFromEnv(os.Getenv, nil))
	if err != nil {
		return nil, err
	}
	// With AI_USAGE_* set, calls are metered and budget-checked in
	// agent-runtime (see RemoteUsage). agent-runtime itself leaves them
	// unset and sets its own local Meter and Budget.
	RemoteUsageFromEnv(os.Getenv).Attach(r)
	return r, nil
}

// ErrRefused means the model declined to answer.
var ErrRefused = errors.New("llm: the model declined this request")

// Complete makes one call with a single user prompt and returns the text of
// the answer. It is the replacement for single-shot Messages calls.
func Complete(ctx context.Context, m Model, tier Tier, system, prompt string, maxTokens int64) (string, error) {
	resp, err := m.Generate(ctx, &Request{
		Tier:      tier,
		System:    system,
		Messages:  []Message{UserText(prompt)},
		MaxTokens: maxTokens,
	}, nil)
	if err != nil {
		return "", err
	}
	if resp.Stop == StopRefusal {
		return "", ErrRefused
	}
	return resp.Message.Text(), nil
}
