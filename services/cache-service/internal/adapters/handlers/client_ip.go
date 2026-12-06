package handlers

import (
	"net/http"

	chimw "github.com/go-chi/chi/v5/middleware"
)

// trustedProxyRanges are the private ranges that ingress-nginx, the load
// balancer and the frontend's server-side proxy connect from.
var trustedProxyRanges = []string{
	"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "127.0.0.0/8", "::1/128", "fc00::/7",
}

// clientIP replaces chi's deprecated RealIP, which believed X-Forwarded-For,
// X-Real-IP and True-Client-IP from anyone, so a client could choose its own
// address and get a fresh per-IP rate limit on every request. Here
// X-Forwarded-For is read only on connections from trustedProxyRanges, right
// to left past those hops, so an address the client wrote itself is never
// picked. RemoteAddr is then set to the result, as RealIP did, for rate
// limits and logs.
func clientIP(next http.Handler) http.Handler {
	return chimw.ClientIPFromXFF(trustedProxyRanges...)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ip := chimw.GetClientIP(r.Context()); ip != "" {
			r.RemoteAddr = ip
		}
		next.ServeHTTP(w, r)
	}))
}
