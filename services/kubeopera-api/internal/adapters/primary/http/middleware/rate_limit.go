package middleware

import (
	"net/http"
	"time"

	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/httprate"
)

const (
	// AddressRequestsPerMinute is the flood guard in front of everything.
	// Behind ingress-nginx the address is the ingress pod, so every browser
	// routed through that pod shares it: keep it well above one user's use.
	AddressRequestsPerMinute = 3000
	// UserRequestsPerMinute is what one signed-in user may make.
	UserRequestsPerMinute = 600
)

func addressKey(r *http.Request) string {
	return "addr:" + httprate.CanonicalizeIP(middleware.GetClientIP(r.Context()))
}

// LimitByAddress limits requests per connection address. It needs
// middleware.ClientIPFromRemoteAddr before it.
func LimitByAddress(perMinute int) func(http.Handler) http.Handler {
	return httprate.LimitBy(perMinute, time.Minute, func(r *http.Request) (string, error) {
		return addressKey(r), nil
	})
}

// LimitByUser limits requests per signed-in user, so one user's polling
// can't use up another's allowance. It must come after JWTMiddleware: the
// key is from the verified token, never from a header the caller controls.
func LimitByUser(perMinute int) func(http.Handler) http.Handler {
	return httprate.LimitBy(perMinute, time.Minute, func(r *http.Request) (string, error) {
		if id, _ := r.Context().Value(ctxKeyUserID).(string); id != "" {
			return "user:" + id, nil
		}
		return addressKey(r), nil // a token with no user id
	})
}
