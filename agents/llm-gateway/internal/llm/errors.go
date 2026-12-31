package llm

import "strings"

// AccountError reports whether a provider refused a call because of the
// account or the model rather than the request: no credit or quota (402, or
// a 400 that says so), a key it does not accept (401, 403), or a model it no
// longer serves (404). Another model, usually on another provider, may still
// serve the call, so the gateway falls back. These never count against the
// provider's breaker: they can be one tenant's key.
func AccountError(status int, msg string) bool {
	switch status {
	case 401, 402, 403, 404:
		return true
	case 400:
		m := strings.ToLower(msg)
		return strings.Contains(m, "credit balance") || strings.Contains(m, "billing")
	}
	return false
}
