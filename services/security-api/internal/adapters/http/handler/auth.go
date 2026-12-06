package handler

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/golang-jwt/jwt/v5"

	"github.com/tantiliumlabs/cloudrunner/services/security-api/internal/core/ports"
)

// AuthConfig says who may read security posture.
//
//   - A platform user (user_type super_admin) or a platform service token
//     (user_type service, e.g. agent-runtime runs started by the platform)
//     sees every cluster and every report.
//   - A tenant user (any other user_type) sees only posture/summary and
//     posture/history, for one namespace they own, reduced server-side to
//     that namespace's entries (see domain.SummaryForNamespace).
//   - ServiceAPIKey, when set, is accepted in X-API-Key from internal callers
//     that have no user token (observability-agent-srv) and is treated as a
//     platform service. When unset, key auth is off, never auth as a whole.
type AuthConfig struct {
	// JWTSecrets verify HS256 access tokens issued by auth-service. At least
	// one is required.
	JWTSecrets [][]byte
	// ServiceAPIKey is the internal callers' key; empty disables key auth.
	ServiceAPIKey string
	// Namespaces resolves the namespaces a tenant user owns.
	Namespaces ports.NamespaceResolver
	// TenantClusterID is the cluster whose report tenants read: the host
	// cluster their environments run on. A tenant's own cluster ID input is
	// ignored.
	TenantClusterID string
}

// Validate refuses a configuration that would leave the API open.
func (c *AuthConfig) Validate() error {
	if c == nil || len(c.JWTSecrets) == 0 {
		return errors.New("a JWT secret is required (JWT_SECRET or AUTH_JWT_ACCESS_SECRET)")
	}
	if c.Namespaces == nil {
		return errors.New("a namespace resolver is required")
	}
	if !clusterIDRegexp.MatchString(c.TenantClusterID) {
		return fmt.Errorf("invalid tenant cluster ID %q", c.TenantClusterID)
	}
	return nil
}

type callerKey struct{}

type caller struct {
	platform bool
	// superAdmin is a signed-in platform user (not a service token or the
	// API key); only they may change platform settings such as the scanner
	// schedule.
	superAdmin bool
	// subject names the person, for "changed by" records.
	subject string
	// namespace is the one namespace a tenant caller asked for and owns.
	namespace string
}

func callerFrom(ctx context.Context) caller {
	c, _ := ctx.Value(callerKey{}).(caller)
	return c
}

// tenantPaths are the only routes a tenant may call, each of which reduces
// its response to the caller's namespace.
var tenantPaths = map[string]bool{
	"/api/v1/posture/summary": true,
	"/api/v1/posture/history": true,
}

func requireCaller(cfg *AuthConfig) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if key := strings.TrimSpace(r.Header.Get("X-API-Key")); key != "" {
				if cfg.ServiceAPIKey == "" || subtle.ConstantTimeCompare([]byte(key), []byte(cfg.ServiceAPIKey)) != 1 {
					writeError(w, http.StatusUnauthorized, "invalid API key")
					return
				}
				next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), callerKey{}, caller{platform: true})))
				return
			}

			token := bearerToken(r)
			if token == "" {
				writeError(w, http.StatusUnauthorized, "missing bearer token")
				return
			}
			claims, err := verifyToken(token, cfg.JWTSecrets)
			if err != nil {
				writeError(w, http.StatusUnauthorized, "invalid token")
				return
			}
			userType, _ := claims["user_type"].(string)
			if userType == "super_admin" || userType == "service" {
				c := caller{platform: true, superAdmin: userType == "super_admin", subject: subjectOf(claims)}
				next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), callerKey{}, c)))
				return
			}

			// Tenant user.
			if !tenantPaths[r.URL.Path] {
				writeError(w, http.StatusForbidden, "forbidden")
				return
			}
			namespace := strings.TrimSpace(r.URL.Query().Get("namespace"))
			if namespace == "" {
				writeError(w, http.StatusForbidden, "namespace is required")
				return
			}
			owned, err := cfg.Namespaces.AllowedNamespaces(r.Context(), token)
			if err != nil {
				slog.Warn("could not resolve tenant namespaces", "error", err)
				writeError(w, http.StatusForbidden, "could not verify your environments")
				return
			}
			if !slices.Contains(owned, namespace) {
				writeError(w, http.StatusForbidden, "outside your cloudspace")
				return
			}

			// The tenant reads the host cluster's report, whatever cluster they
			// named.
			q := r.URL.Query()
			q.Set("clusterId", cfg.TenantClusterID)
			r.URL.RawQuery = q.Encode()
			r.Header.Del("X-Cluster-ID")

			ctx := context.WithValue(r.Context(), callerKey{}, caller{namespace: namespace})
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// subjectOf is the token's email, or its subject when it has none.
func subjectOf(claims jwt.MapClaims) string {
	if email, _ := claims["email"].(string); email != "" {
		return email
	}
	sub, _ := claims["sub"].(string)
	return sub
}

func bearerToken(r *http.Request) string {
	h := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(h) > 7 && strings.EqualFold(h[:7], "bearer ") {
		return strings.TrimSpace(h[7:])
	}
	return ""
}

func verifyToken(tokenStr string, secrets [][]byte) (jwt.MapClaims, error) {
	for _, secret := range candidateSecrets(secrets) {
		token, err := jwt.Parse(tokenStr, Keyfunc(secret, DefaultJWKS()), jwt.WithExpirationRequired())
		if err == nil && token.Valid {
			if claims, ok := token.Claims.(jwt.MapClaims); ok {
				return claims, nil
			}
		}
	}
	return nil, errors.New("invalid token")
}

// JWTSecrets returns the distinct non-empty secrets, in order.
func JWTSecrets(values ...string) [][]byte {
	var out [][]byte
	seen := map[string]bool{}
	for _, v := range values {
		v = strings.TrimSpace(v)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, []byte(v))
	}
	return out
}

func writeError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `{"error":%q}`, msg)
}
