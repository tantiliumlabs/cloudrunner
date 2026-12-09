package http

import (
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"
	httpSwagger "github.com/swaggo/http-swagger"
	"github.com/swaggo/swag"

	docs "github.com/tantiliumlabs/cloudrunner/services/auth-service/docs"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/adapters/http/handlers"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/adapters/http/httpmetrics"
	mw "github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/adapters/http/middleware"
)

func firstForwardedValue(headerValue string) string {
	if headerValue == "" {
		return ""
	}
	if comma := strings.IndexByte(headerValue, ','); comma >= 0 {
		return strings.TrimSpace(headerValue[:comma])
	}
	return strings.TrimSpace(headerValue)
}

func forwardedProtoFromForwardedHeader(forwardedHeader string) string {
	// RFC 7239 Forwarded: for=...;proto=https;host=...
	// We only need a best-effort parse of the first element.
	forwardedHeader = strings.TrimSpace(forwardedHeader)
	if forwardedHeader == "" {
		return ""
	}
	if comma := strings.IndexByte(forwardedHeader, ','); comma >= 0 {
		forwardedHeader = forwardedHeader[:comma]
	}
	parts := strings.Split(forwardedHeader, ";")
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if strings.HasPrefix(strings.ToLower(part), "proto=") {
			value := strings.TrimSpace(part[len("proto="):])
			value = strings.Trim(value, "\"")
			return value
		}
	}
	return ""
}

type Router struct {
	// jwks serves auth-service's public signing keys (WithJWKS).
	jwks http.Handler
	// telemetryKeys serves tenant telemetry ingest keys (WithTelemetryKeys); nil leaves the routes off.
	telemetryKeys     *handlers.TelemetryKeyHandler
	authHandler       *handlers.AuthHandler
	apiKeyHandler     *handlers.APIKeyHandler
	appHandler        *handlers.AppHandler
	cloudHandler      *handlers.CloudSpaceHandler
	userHandler       *handlers.UserHandler
	roleHandler       *handlers.RoleHandler
	secureHandler     *handlers.SecureHandler
	oauthHandler      *handlers.OAuthHandler
	introspectHandler *handlers.IntrospectHandler
	tenantHandler     *handlers.TenantHandler
	// registryHandler is nil when REGISTRY_TOKEN_PRIVATE_KEY_PEM isn't
	// configured (e.g. local dev that doesn't need the self-hosted
	// registry feature) -- Setup skips registering its routes entirely in
	// that case rather than failing to start.
	registryHandler *handlers.RegistryHandler
	// aiCredentialHandler is nil only if never constructed by main.go --
	// unlike registryHandler it has no optional-config gate, so this is
	// just defensive; Setup checks it the same way for consistency.
	aiCredentialHandler *handlers.AICredentialHandler
	// cloudCredentialHandler backs Phase 15 Tier 2's cluster-provisioner
	// credential store -- platform-admin-only, no tenant self-service
	// (see cloud_credential_handler.go doc comments).
	cloudCredentialHandler *handlers.CloudCredentialHandler
	// bootstrapHandler backs the umbrella Helm chart's post-install
	// super-admin seed (Phase 16, Tier 4) -- always constructed, no
	// optional-config gate.
	bootstrapHandler *handlers.BootstrapHandler
	authMW           *mw.AuthMiddleware
	mtlsMW           *mw.MTLSMiddleware
}

func NewRouter(
	authHandler *handlers.AuthHandler,
	apiKeyHandler *handlers.APIKeyHandler,
	userHandler *handlers.UserHandler,
	roleHandler *handlers.RoleHandler,
	secureHandler *handlers.SecureHandler,
	cloudHandler *handlers.CloudSpaceHandler,
	appHandler *handlers.AppHandler,
	oauthHandler *handlers.OAuthHandler,
	introspectHandler *handlers.IntrospectHandler,
	tenantHandler *handlers.TenantHandler,
	registryHandler *handlers.RegistryHandler,
	aiCredentialHandler *handlers.AICredentialHandler,
	cloudCredentialHandler *handlers.CloudCredentialHandler,
	bootstrapHandler *handlers.BootstrapHandler,
	authMW *mw.AuthMiddleware,
	mtlsMW *mw.MTLSMiddleware,
) *Router {
	return &Router{
		jwks:                   http.NotFoundHandler(),
		authHandler:            authHandler,
		apiKeyHandler:          apiKeyHandler,
		userHandler:            userHandler,
		roleHandler:            roleHandler,
		secureHandler:          secureHandler,
		cloudHandler:           cloudHandler,
		appHandler:             appHandler,
		oauthHandler:           oauthHandler,
		introspectHandler:      introspectHandler,
		tenantHandler:          tenantHandler,
		registryHandler:        registryHandler,
		aiCredentialHandler:    aiCredentialHandler,
		cloudCredentialHandler: cloudCredentialHandler,
		bootstrapHandler:       bootstrapHandler,
		authMW:                 authMW,
		mtlsMW:                 mtlsMW,
	}
}

// WithJWKS serves h at /.well-known/jwks.json: the public keys services use
// to verify EdDSA access tokens.
func (rt *Router) WithJWKS(h http.Handler) *Router {
	rt.jwks = h
	return rt
}

// WithTelemetryKeys serves tenant telemetry ingest keys under
// /api/v1/telemetry/ingest-keys and their check for tracing-gateway under
// /internal/telemetry/ingest-keys.
func (rt *Router) WithTelemetryKeys(h *handlers.TelemetryKeyHandler) *Router {
	rt.telemetryKeys = h
	return rt
}

func (rt *Router) Setup() chi.Router {
	appRouter := chi.NewRouter()

	// CORS middleware - configure allowed origins (development mode - allows all localhost/127.0.0.1)
	appRouter.Use(cors.Handler(cors.Options{
		AllowOriginFunc: func(r *http.Request, origin string) bool {
			// Allow all localhost and 127.0.0.1 origins in development
			return strings.HasPrefix(origin, "http://localhost:") ||
				strings.HasPrefix(origin, "https://localhost:") ||
				strings.HasPrefix(origin, "http://127.0.0.1:") ||
				strings.HasPrefix(origin, "https://127.0.0.1:")
		},
		AllowedMethods:   []string{"GET", "POST", "PUT", "DELETE", "OPTIONS", "PATCH"},
		AllowedHeaders:   []string{"Accept", "Authorization", "Content-Type", "X-API-Key", "X-Requested-With"},
		ExposedHeaders:   []string{"Link"},
		AllowCredentials: true,
		MaxAge:           300, // Maximum value not ignored by any of major browsers
	}))

	// Global middleware
	appRouter.Use(middleware.RequestID)
	appRouter.Use(clientIP)
	appRouter.Use(middleware.Logger)
	appRouter.Use(middleware.Recoverer)
	appRouter.Use(middleware.Timeout(60 * time.Second))

	// Prometheus HTTP metrics (KUB-39). Registered at the top level, before
	// any auth-gated grouping below, so /metrics itself stays unauthenticated
	// for the Prometheus scraper.
	metrics := httpmetrics.New()
	appRouter.Use(httpmetrics.Middleware(metrics))
	appRouter.Handle("/metrics", httpmetrics.Handler())

	// Health check
	appRouter.Method(http.MethodGet, "/.well-known/jwks.json", rt.jwks)

	appRouter.Get("/health", func(httpResponseWriter http.ResponseWriter, httpRequestReader *http.Request) {
		httpResponseWriter.WriteHeader(http.StatusOK)
		_, _ = httpResponseWriter.Write([]byte("OK"))
	})

	// Swagger documentation
	swaggerDocMu := &sync.Mutex{}

	// Convenience redirect so /swagger works in a browser.
	appRouter.Get("/swagger", func(httpResponseWriter http.ResponseWriter, httpRequestReader *http.Request) {
		http.Redirect(httpResponseWriter, httpRequestReader, "/swagger/index.html", http.StatusMovedPermanently)
	})

	// Serve doc.json with the correct host/scheme so Swagger "Try it out" works behind proxies.
	appRouter.Get("/swagger/doc.json", func(httpResponseWriter http.ResponseWriter, httpRequestReader *http.Request) {
		swaggerDocMu.Lock()
		defer swaggerDocMu.Unlock()

		forwardedHost := firstForwardedValue(httpRequestReader.Header.Get("X-Forwarded-Host"))
		if forwardedHost == "" {
			forwardedHost = httpRequestReader.Host
		}
		if forwardedHost != "" {
			docs.SwaggerInfo.Host = forwardedHost
		}

		forwardedProto := firstForwardedValue(httpRequestReader.Header.Get("X-Forwarded-Proto"))
		if forwardedProto == "" {
			forwardedProto = forwardedProtoFromForwardedHeader(httpRequestReader.Header.Get("Forwarded"))
		}
		forwardedPort := firstForwardedValue(httpRequestReader.Header.Get("X-Forwarded-Port"))
		if forwardedProto == "" {
			if httpRequestReader.TLS != nil {
				forwardedProto = "https"
			} else {
				forwardedProto = "http"
			}
		}
		// Common ALB -> ingress pattern: TLS terminates at ALB, upstream is HTTP, so
		// X-Forwarded-Proto seen by the app may be "http" even for external HTTPS.
		if forwardedProto == "http" {
			if forwardedPort == "443" || strings.HasSuffix(forwardedHost, ":443") {
				forwardedProto = "https"
			}
			// If the swagger host looks like a public FQDN, prefer https so Swagger UI
			// generates requests to the externally reachable TLS endpoint.
			swaggerHost := docs.SwaggerInfo.Host
			lowerHost := strings.ToLower(swaggerHost)
			isLocalHost := strings.Contains(lowerHost, "localhost") || strings.HasPrefix(lowerHost, "127.0.0.1")
			isClusterHost := strings.Contains(lowerHost, ".svc") || strings.Contains(lowerHost, "cluster.local")
			looksPublic := strings.Contains(swaggerHost, ".") && !isLocalHost && !isClusterHost
			if looksPublic {
				forwardedProto = "https"
			}
		}
		docs.SwaggerInfo.Schemes = []string{forwardedProto}

		docJSON, err := swag.ReadDoc()
		if err != nil {
			http.Error(httpResponseWriter, "failed to render swagger doc", http.StatusInternalServerError)
			return
		}

		httpResponseWriter.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = httpResponseWriter.Write([]byte(docJSON))
	})

	appRouter.Get("/swagger/*", httpSwagger.WrapHandler)

	// Self-hosted OCI registry token-auth realm + internal provisioning --
	// fixed protocol paths (Docker Registry v2 token-auth spec expects a
	// realm URL, not a versioned app route), registered only when the
	// feature is actually configured (see registryHandler's doc comment).
	if rt.registryHandler != nil {
		appRouter.Get("/v2/registry-token", rt.registryHandler.Token)
		appRouter.Route("/internal", func(r chi.Router) {
			r.Use(mw.InternalAPIKeyAuth)
			r.Post("/registry-credentials/{tenantID}", rt.registryHandler.ProvisionCredentials)
		})
	}

	// AI credential resolution -- called by every AI-consuming service
	// (app-advisor-srv, agent-runtime, recommendation-agent-srv,
	// kubeopera-ai, the frontend chat route) on every AI call, so this is
	// registered unconditionally rather than gated behind an optional
	// feature flag the way registryHandler is.
	if rt.aiCredentialHandler != nil {
		appRouter.Route("/internal/ai-credentials", func(r chi.Router) {
			r.Use(mw.InternalAPIKeyAuth)
			r.Get("/resolve", rt.aiCredentialHandler.Resolve)
			r.Post("/usage", rt.aiCredentialHandler.RecordUsage)
		})
	}

	// Cloud-provider credential resolution -- called by cluster-provisioner
	// (Phase 15, Tier 2) immediately before starting a Terraform Job.
	if rt.cloudCredentialHandler != nil {
		appRouter.Route("/internal/cloud-credentials", func(r chi.Router) {
			r.Use(mw.InternalAPIKeyAuth)
			r.Get("/{id}/resolve", rt.cloudCredentialHandler.ResolveCloudCredential)
		})
	}

	// Budgets for kubeopera-api's budget alerts. Trusted-caller-only: the
	// answer names every tenant's budget and a person to email.
	if rt.cloudHandler != nil {
		appRouter.Route("/internal/cloudspace-budgets", func(r chi.Router) {
			r.Use(mw.InternalAPIKeyAuth)
			r.Get("/", rt.cloudHandler.ListBudgets)
		})
	}

	// Telemetry ingest key check for tracing-gateway. Trusted-caller-only.
	if rt.telemetryKeys != nil {
		appRouter.Route("/internal/telemetry/ingest-keys", func(r chi.Router) {
			r.Use(mw.InternalAPIKeyAuth)
			r.Post("/introspect", rt.telemetryKeys.Introspect)
		})
	}

	// Super-admin bootstrap -- the umbrella Helm chart's post-install hook
	// Job (Phase 16, Tier 4). Trusted-caller-only, same as every other
	// /internal/* route above.
	if rt.bootstrapHandler != nil {
		appRouter.Route("/internal/bootstrap", func(r chi.Router) {
			r.Use(mw.InternalAPIKeyAuth)
			r.Post("/super-admin", rt.bootstrapHandler.BootstrapSuperAdmin)
		})
	}

	// API v1
	appRouter.Route("/api/v1", func(router chi.Router) {
		// Public routes
		router.Group(func(groupRouter chi.Router) {
			groupRouter.Post("/auth/register", rt.authHandler.Register)
			groupRouter.Post("/auth/login", rt.authHandler.Login)
			groupRouter.Post("/auth/refresh", rt.authHandler.RefreshToken)
			groupRouter.Post("/auth/send-verification-email", rt.authHandler.SendVerificationEmail)
			groupRouter.Post("/auth/verify-email", rt.authHandler.VerifyEmail)
			groupRouter.Post("/auth/forgot-password", rt.authHandler.ForgotPassword)
			groupRouter.Post("/auth/reset-password", rt.authHandler.ResetPassword)
			// Introspects its own Bearer token internally rather than
			// requiring one via the Authenticate middleware — that's the
			// token being validated, not a separate credential.
			groupRouter.Get("/auth/introspect", rt.introspectHandler.Introspect)
		})

		// Protected routes (Bearer token or API key)
		router.Group(func(r chi.Router) {
			r.Use(rt.authMW.Authenticate)

			// Auth endpoints
			r.Post("/auth/logout", rt.authHandler.Logout)
			r.Post("/auth/mfa/enable", rt.authHandler.EnableMFA)
			r.Post("/auth/mfa/disable", rt.authHandler.DisableMFA)
			r.Post("/auth/mfa/verify", rt.authHandler.VerifyMFA)

			// API Key management
			r.Post("/apikeys", rt.apiKeyHandler.CreateAPIKey)
			r.Get("/apikeys", rt.apiKeyHandler.ListAPIKeys)
			r.Delete("/apikeys/{id}", rt.apiKeyHandler.RevokeAPIKey)

			// Self-service profile: any authenticated user, scoped to their own
			// account via the JWT (no id in the URL to tamper with). Static
			// "me" takes precedence over the "{id}" wildcard registered below
			// regardless of route-group boundaries, so this can't be shadowed.
			r.Get("/users/me", rt.userHandler.GetMe)
			r.Put("/users/me", rt.userHandler.UpdateMe)
			r.Post("/users/me/change-password", rt.userHandler.ChangePassword)

			// User management (admin only)
			r.Group(func(r chi.Router) {
				r.Use(rt.authMW.RequireRole("Super Admin"))
				r.Get("/users", rt.userHandler.ListUsers)
				r.Get("/users/{id}", rt.userHandler.GetProfile)
				r.Put("/users/{id}", rt.userHandler.UpdateProfile)
				r.Delete("/users/{id}", rt.userHandler.DeleteUser)
				r.Get("/users/{id}/roles", rt.userHandler.ListUserRoles)
				r.Post("/users/{id}/roles/{roleId}", rt.userHandler.AssignRole)
				r.Delete("/users/{id}/roles/{roleId}", rt.userHandler.RemoveRole)
				r.Get("/users/{userId}/apps", rt.appHandler.ListAppsForUser)
			})

			// Role management (admin only)
			r.Group(func(r chi.Router) {
				r.Use(rt.authMW.RequireRole("Super Admin"))
				r.Post("/roles", rt.roleHandler.CreateRole)
				r.Get("/roles", rt.roleHandler.ListRoles)
				r.Get("/roles/{id}", rt.roleHandler.GetRole)
				r.Put("/roles/{id}", rt.roleHandler.UpdateRole)
				r.Delete("/roles/{id}", rt.roleHandler.DeleteRole)
				r.Post("/roles/{id}/permissions", rt.roleHandler.AddPermissionToRole)
				r.Delete("/roles/{id}/permissions/{permissionId}", rt.roleHandler.RemovePermissionFromRole)
				r.Get("/roles/{id}/users", rt.roleHandler.ListUsersForRole)
				r.Post("/roles/{roleId}/users/{userId}", rt.roleHandler.AssignRoleToUserPath)
				r.Delete("/roles/{roleId}/users/{userId}", rt.roleHandler.RemoveRoleFromUserPath)
			})

			// Cloudspaces are tenant-scoped infra/billing containers, not a
			// user-management boundary (that's Tenant, see the /tenants
			// routes below). Create/Get/List/SetDefault are self-service
			// for any member of the caller's own tenant; Update/Delete
			// require that tenant's "Tenant Admin" role (or Super Admin) --
			// see isSameTenantOrSuperAdmin / isTenantAdminOrSuperAdmin in
			// cloudspace_handler.go. Get additionally gates every
			// kubeopera-api vCluster operation, since verifyCloudSpaceOwnership
			// calls this exact endpoint. Delete also requires the cloudspace
			// to be empty of vClusters (checked in-handler against
			// kubeopera-api). ListApps still operates on an arbitrary
			// cloudspace by ID and stays Super Admin only.
			r.Route("/cloudspaces", func(r chi.Router) {
				r.Post("/", rt.cloudHandler.Create)
				r.Get("/", rt.cloudHandler.List)
				r.Get("/{id}", rt.cloudHandler.Get)
				r.Put("/{id}", rt.cloudHandler.Update)
				r.Delete("/{id}", rt.cloudHandler.Delete)
				r.Post("/{id}/default", rt.cloudHandler.SetDefault)

				r.Group(func(r chi.Router) {
					r.Use(rt.authMW.RequireRole("Super Admin"))
					r.Get("/{id}/apps", rt.cloudHandler.ListApps)
				})
			})

			// Tenants: the real customer/user boundary. Get is self-service
			// (in-handler: Super Admin or a member of that tenant); List/
			// Update/Delete stay Super-Admin-only at the router level since
			// they're platform-wide/destructive actions. Tenant-scoped user
			// create/list/remove are self-service in-handler (Super Admin,
			// or that tenant's own "Tenant Admin" -- see
			// isTenantAdminOrSuperAdmin in tenant_handler.go).
			r.Route("/tenants", func(r chi.Router) {
				r.Get("/{id}", rt.tenantHandler.Get)

				r.Post("/{id}/users", rt.tenantHandler.CreateTenantUser)
				r.Get("/{id}/users", rt.tenantHandler.ListTenantUsers)
				r.Delete("/{id}/users/{userId}", rt.tenantHandler.RemoveTenantUser)

				r.Group(func(r chi.Router) {
					r.Use(rt.authMW.RequireRole("Super Admin"))
					r.Get("/", rt.tenantHandler.List)
					r.Put("/{id}", rt.tenantHandler.Update)
					r.Delete("/{id}", rt.tenantHandler.Delete)
				})
			})

			// AI provider credentials: self-service for any authenticated
			// user with a tenant context (in-handler: callerTenantID
			// rejects a Super Admin acting with no tenant, since they use
			// the /admin/ai-credentials/host endpoints below instead).
			if rt.aiCredentialHandler != nil {
				r.Route("/ai-credentials", func(r chi.Router) {
					r.Get("/", rt.aiCredentialHandler.GetMyAICredential)
					r.Put("/", rt.aiCredentialHandler.SetMyAICredential)
					r.Delete("/", rt.aiCredentialHandler.DeleteMyAICredential)
				})

				r.Route("/admin/ai-credentials", func(r chi.Router) {
					r.Use(rt.authMW.RequireRole("Super Admin"))
					r.Get("/host", rt.aiCredentialHandler.GetHostAICredential)
					r.Put("/host", rt.aiCredentialHandler.SetHostAICredential)
				})
			}

			// Telemetry ingest keys: list for any tenant member, create and
			// revoke for its Tenant Admin (checked in the handler).
			if rt.telemetryKeys != nil {
				r.Route("/telemetry/ingest-keys", func(r chi.Router) {
					r.Get("/", rt.telemetryKeys.List)
					r.Post("/", rt.telemetryKeys.Create)
					r.Delete("/{id}", rt.telemetryKeys.Revoke)
				})
			}

			// Cloud-provider credentials (Phase 15, Tier 2): platform-admin
			// only, no tenant self-service dimension at all -- provisioning
			// a host cluster is a super_admin-only operation.
			if rt.cloudCredentialHandler != nil {
				r.Route("/admin/cloud-credentials", func(r chi.Router) {
					r.Use(rt.authMW.RequireRole("Super Admin"))
					r.Get("/", rt.cloudCredentialHandler.ListCloudCredentials)
					r.Post("/", rt.cloudCredentialHandler.CreateCloudCredential)
					r.Delete("/{id}", rt.cloudCredentialHandler.DeleteCloudCredential)
				})
			}

			// Apps (admin only)
			r.Group(func(r chi.Router) {
				r.Use(rt.authMW.RequireRole("Super Admin"))
				r.Route("/apps", func(r chi.Router) {
					r.Post("/", rt.appHandler.Create)
					r.Get("/", rt.appHandler.List)
					r.Get("/{id}", rt.appHandler.Get)
					r.Put("/{id}", rt.appHandler.Update)
					r.Delete("/{id}", rt.appHandler.Delete)
					r.Get("/{id}/users", rt.appHandler.ListUsers)
					r.Post("/{id}/users/{userId}", rt.appHandler.AssignUser)
					r.Delete("/{id}/users/{userId}", rt.appHandler.RemoveUser)
				})
			})
		})

		// mTLS protected routes
		router.Group(func(r chi.Router) {
			r.Use(rt.mtlsMW.VerifyClientCert)
			r.Post("/secure/data", rt.secureHandler.HandleSecureData)
		})

		// OAuth2 routes
		router.Get("/oauth/auth-url", rt.oauthHandler.GetAuthURL)
		router.Get("/oauth/{provider}", rt.oauthHandler.Redirect)
		router.Get("/oauth/{provider}/callback", rt.oauthHandler.Callback)
	})

	return appRouter
}
