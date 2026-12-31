package llm

import (
	"context"
	"errors"
	"os"
)

// NewRouterFromEnv builds the model router: every call goes through
// llm-gateway at LLM_GATEWAY_URL, which holds the provider keys, meters
// usage and enforces the caps.
func NewRouterFromEnv() (*Router, error) {
	g := GatewayFromEnv(os.Getenv)
	if g == nil {
		return nil, errors.New("llm: LLM_GATEWAY_URL is not set; model calls go through llm-gateway")
	}
	return NewGatewayRouter(g), nil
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
