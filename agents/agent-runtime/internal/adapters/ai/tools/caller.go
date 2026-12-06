package tools

import (
	"context"
	"strings"
)

type callerAuthKey struct{}

// WithCallerAuth attaches the Authorization header of the person a tool call
// is made for (a chat user, an MCP client). Tools then call downstream
// services as that person, so the services' own tenant and role checks apply,
// instead of with agent-runtime's service token.
func WithCallerAuth(ctx context.Context, authorization string) context.Context {
	token := strings.TrimSpace(authorization)
	if len(token) > 7 && strings.EqualFold(token[:7], "bearer ") {
		token = strings.TrimSpace(token[7:])
	}
	if token == "" {
		return ctx
	}
	return context.WithValue(ctx, callerAuthKey{}, token)
}

// CallerToken returns the bearer token attached by WithCallerAuth, if any.
func CallerToken(ctx context.Context) (string, bool) {
	t, ok := ctx.Value(callerAuthKey{}).(string)
	return t, ok && t != ""
}

// tokenFor is the bearer token for a downstream call: the caller's own token
// when the call is made for a person, otherwise a fresh service token (agent
// runs triggered by the platform).
func (u *ServiceURLs) tokenFor(ctx context.Context) (string, error) {
	if t, ok := CallerToken(ctx); ok {
		return t, nil
	}
	return u.ServiceToken()
}
