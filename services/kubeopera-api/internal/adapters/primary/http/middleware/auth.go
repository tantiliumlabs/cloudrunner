package middleware

import (
	"context"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/infrastructure/auth"
)

type ctxKey string

const (
	ctxKeyUserID    ctxKey = "user_id"
	ctxKeyUserEmail ctxKey = "user_email"
	ctxKeyTenantID  ctxKey = "tenant_id"
	ctxKeyUserType  ctxKey = "user_type"
	ctxKeyRole      ctxKey = "role"
	ctxKeyRoles     ctxKey = "roles"
	ctxKeyPerms     ctxKey = "permissions"
)

func JWTMiddleware(jwtAuth *auth.JWTAuth) func(next http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			authHeader := r.Header.Get("Authorization")
			if authHeader == "" {
				http.Error(w, "Unauthorized", http.StatusUnauthorized)
				return
			}

			tokenString := strings.TrimPrefix(authHeader, "Bearer ")
			claims, err := jwtAuth.ValidateToken(tokenString)
			if err != nil {
				http.Error(w, "Invalid token", http.StatusUnauthorized)
				return
			}

			ctx := context.WithValue(r.Context(), ctxKeyUserID, claims.UserID)
			ctx = context.WithValue(ctx, ctxKeyUserEmail, claims.Email)
			ctx = context.WithValue(ctx, ctxKeyTenantID, claims.TenantID)
			ctx = context.WithValue(ctx, ctxKeyUserType, claims.UserType)
			ctx = context.WithValue(ctx, ctxKeyRole, claims.Role)
			ctx = context.WithValue(ctx, ctxKeyRoles, claims.Roles)
			ctx = context.WithValue(ctx, ctxKeyPerms, claims.Permissions)
			// Domain-level identity for audit records (e.g. deploy events),
			// so services don't need to import this package.
			ctx = models.WithActor(ctx, models.Actor{Kind: models.ActorUser, ID: claims.UserID, Email: claims.Email})
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func GetTenantID(ctx context.Context) string {
	v, _ := ctx.Value(ctxKeyTenantID).(string)
	return v
}

// ActingTenantID is the tenant a request works in: the caller's own, or for
// a super admin, the tenant named by ?acting_tenant=<id>. A super admin
// belongs to no tenant (they run the main cluster), so without the parameter
// it's empty. Anyone else's acting_tenant is ignored, as is a value that
// isn't a tenant ID.
func ActingTenantID(r *http.Request) string {
	if GetUserType(r.Context()) == "super_admin" {
		if acting := strings.TrimSpace(r.URL.Query().Get("acting_tenant")); acting != "" {
			if _, err := uuid.Parse(acting); err == nil {
				return acting
			}
		}
	}
	return GetTenantID(r.Context())
}

func GetUserType(ctx context.Context) string {
	v, _ := ctx.Value(ctxKeyUserType).(string)
	return v
}

// GetRole is the caller's KubeOpera role (admin, developer, viewer, ...).
func GetRole(ctx context.Context) string {
	v, _ := ctx.Value(ctxKeyRole).(string)
	return v
}

// GetRoles is every role in the caller's token (e.g. "Customer",
// "Tenant Admin").
func GetRoles(ctx context.Context) []string {
	v, _ := ctx.Value(ctxKeyRoles).([]string)
	return v
}

// GetPermissions is every "resource:action" permission in the caller's
// token.
func GetPermissions(ctx context.Context) []string {
	v, _ := ctx.Value(ctxKeyPerms).([]string)
	return v
}

func GetUserID(ctx context.Context) string {
	v, _ := ctx.Value(ctxKeyUserID).(string)
	return v
}

func GetUserEmail(ctx context.Context) string {
	v, _ := ctx.Value(ctxKeyUserEmail).(string)
	return v
}

func IsCustomer(ctx context.Context) bool {
	return GetUserType(ctx) == "customer"
}
