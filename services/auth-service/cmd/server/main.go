package main

import (
	"context"
	"crypto/tls"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/joho/godotenv"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"
	"github.com/uptrace/bun/driver/pgdriver"
	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/auth-service/docs" // Swagger docs
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/adapters/cache"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/adapters/crypto"
	httpAdapter "github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/adapters/http"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/adapters/http/entitlements"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/adapters/http/handlers"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/adapters/jwt"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/adapters/notification"
	oauthAdapter "github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/adapters/oauth"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/adapters/otp"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/adapters/postgres"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/adapters/smtpmail"
	aicredentialapp "github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/application/aicredential"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/application/apikey"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/application/auth"
	cloudcredentialapp "github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/application/cloudcredential"
	registryapp "github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/application/registry"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/application/telemetrykey"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/app"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/user"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
)

// @title Auth Service API
// @version 1.0
// @description A comprehensive authentication and authorization service with MFA, OAuth, API keys, and role-based access control.
// @termsOfService http://swagger.io/terms/

// @contact.name API Support
// @contact.url https://github.com/tantiliumlabs/cloudrunner/issues

// @license.name Apache 2.0
// @license.url http://www.apache.org/licenses/LICENSE-2.0.html

// @host localhost:8082
// @BasePath /api/v1

// @securityDefinitions.apikey BearerAuth
// @in header
// @name Authorization
// @description Type "Bearer" followed by a space and JWT token.

// @securityDefinitions.apikey ApiKeyAuth
// @in header
// @name X-API-Key

type Config struct {
	Port             string
	Environment      string
	DatabaseURL      string
	JWTAccessSecret  string
	JWTRefreshSecret string
	MasterKey        string
	CertFile         string
	KeyFile          string
	EnableMTLS       bool
	// RegistryTokenPrivateKeyPEM signs KubeOpera's self-hosted OCI
	// registry's token-auth JWTs -- a deliberately separate trust domain
	// from JWTAccessSecret/JWTRefreshSecret (a leaked registry key only
	// ever grants scoped image pulls/pushes, never session impersonation).
	// No insecure default: empty means the feature is simply not enabled,
	// not "enabled with a fake key" -- registry token routes are skipped
	// entirely by the router in that case (see router.go).
	RegistryTokenPrivateKeyPEM string
	RegistryTokenIssuer        string
	// JWTSigningKeyPEM is an Ed25519 PKCS#8 private key for access tokens.
	// When set, its public key is published at /.well-known/jwks.json and
	// EdDSA access tokens are accepted; JWTSigningAlg=EdDSA also issues them.
	JWTSigningKeyPEM string
	// JWTPreviousPublicKeysPEM are older public keys still published while
	// tokens signed with them expire (rotation).
	JWTPreviousPublicKeysPEM string
	// JWTSigningAlg is HS256 (shared secret, the default) or EdDSA.
	JWTSigningAlg string
	JWTIssuer     string
}

// insecureDefaultSecrets are the placeholder values Config falls back to when
// the corresponding environment variable isn't set. They're fine for local
// development but must never be used outside it.
var insecureDefaultSecrets = map[string]string{
	"JWT_ACCESS_SECRET":  "your-access-secret",
	"JWT_REFRESH_SECRET": "your-refresh-secret",
	"MASTER_KEY":         "your-32-byte-master-key-here!!",
}

// loadSigningKeys parses the Ed25519 access token key, if any. Issuing
// EdDSA without a key is a configuration error.
func loadSigningKeys(config *Config) (*jwt.SigningKeys, error) {
	switch config.JWTSigningAlg {
	case "HS256", "EDDSA":
	default:
		return nil, fmt.Errorf("JWT_SIGNING_ALG must be HS256 or EdDSA, got %q", config.JWTSigningAlg)
	}
	if strings.TrimSpace(config.JWTSigningKeyPEM) == "" {
		if config.JWTSigningAlg == "EDDSA" {
			return nil, fmt.Errorf("JWT_SIGNING_ALG=EdDSA needs JWT_SIGNING_KEY")
		}
		return nil, nil
	}
	return jwt.ParseSigningKeys([]byte(config.JWTSigningKeyPEM), []byte(config.JWTPreviousPublicKeysPEM))
}

func validateProductionSecrets(config *Config) error {
	env := strings.ToLower(config.Environment)
	if env == "" || env == "development" || env == "dev" || env == "local" {
		return nil
	}

	configured := map[string]string{
		"JWT_ACCESS_SECRET":  config.JWTAccessSecret,
		"JWT_REFRESH_SECRET": config.JWTRefreshSecret,
		"MASTER_KEY":         config.MasterKey,
	}
	for key, defaultValue := range insecureDefaultSecrets {
		if configured[key] == defaultValue {
			return fmt.Errorf("%s must be set to a non-default value when ENVIRONMENT=%q", key, config.Environment)
		}
	}
	return nil
}

func main() {
	// Load environment variables
	if err := godotenv.Load(); err != nil {
		log.Println("No .env file found")
	}
	// The generated Swagger spec says localhost; deployments set their public host.
	if h := os.Getenv("SWAGGER_HOST"); h != "" {
		docs.SwaggerInfo.Host = h
	}

	// Setup logger
	logger, _ := zap.NewProduction()
	defer func() { _ = logger.Sync() }()

	// Load configuration
	config := &Config{
		Port:                       getEnv("PORT", "8080"),
		Environment:                getEnv("ENVIRONMENT", "development"),
		DatabaseURL:                getEnv("DATABASE_URL", "postgres://user:pass@localhost:5432/authdb?sslmode=disable"),
		JWTAccessSecret:            getEnv("JWT_ACCESS_SECRET", insecureDefaultSecrets["JWT_ACCESS_SECRET"]),
		JWTRefreshSecret:           getEnv("JWT_REFRESH_SECRET", insecureDefaultSecrets["JWT_REFRESH_SECRET"]),
		MasterKey:                  getEnv("MASTER_KEY", insecureDefaultSecrets["MASTER_KEY"]),
		CertFile:                   getEnv("TLS_CERT_FILE", ""),
		KeyFile:                    getEnv("TLS_KEY_FILE", ""),
		EnableMTLS:                 getEnv("ENABLE_MTLS", "false") == "true",
		RegistryTokenPrivateKeyPEM: getEnv("REGISTRY_TOKEN_PRIVATE_KEY_PEM", ""),
		RegistryTokenIssuer:        getEnv("REGISTRY_TOKEN_ISSUER", "kubeopera-registry-issuer"),
		JWTSigningKeyPEM:           getEnv("JWT_SIGNING_KEY", ""),
		JWTPreviousPublicKeysPEM:   getEnv("JWT_PREVIOUS_PUBLIC_KEYS", ""),
		JWTSigningAlg:              strings.ToUpper(getEnv("JWT_SIGNING_ALG", "HS256")),
		JWTIssuer:                  getEnv("JWT_ISSUER", "tantilium-auth"),
	}

	if err := validateProductionSecrets(config); err != nil {
		log.Fatalf("insecure configuration: %v", err)
	}

	// Setup database
	db := setupDatabase(config.DatabaseURL)
	defer db.Close()

	// Initialize all repositories using the factory
	repos := postgres.NewRepositories(db)

	// Initialize services
	signingKeys, err := loadSigningKeys(config)
	if err != nil {
		log.Fatalf("access token signing key: %v", err)
	}
	tokenService := jwt.NewTokenService(
		config.JWTAccessSecret,
		config.JWTRefreshSecret,
		15*time.Minute, // access token TTL
		7*24*time.Hour, // refresh token TTL
		jwt.WithSigningKeys(signingKeys, config.JWTSigningAlg == "EDDSA", config.JWTIssuer),
	)
	if signingKeys != nil {
		logger.Info("access token signing key loaded",
			zap.String("kid", signingKeys.KeyID()), zap.String("issuing", config.JWTSigningAlg))
	}
	cryptoService := crypto.NewCryptoService(config.MasterKey)
	otpService := otp.NewOTPService("AuthService", repos.OTP)
	cacheService := setupCacheService(logger)
	oauthService := oauthAdapter.NewOAuthService()

	// Initialize application services
	authService := auth.NewService(
		repos.User,
		repos.Session,
		tokenService,
		otpService,
		cacheService,
		repos.Role,
		repos.App,
		repos.CloudSpace,
		repos.Tenant,
	).WithMailer(setupMailer(logger), logger)
	apiKeyService := apikey.NewService(repos.APIKey, cryptoService)

	// Initialize HTTP handlers
	authHandler := handlers.NewAuthHandler(authService)
	apiKeyHandler := handlers.NewAPIKeyHandler(apiKeyService)
	oauthHandler := handlers.NewOAuthHandler(repos.OAuth, oauthService, repos.User, tokenService).
		WithTenantProvisioning(repos.Tenant, repos.Role)
	userHandler := handlers.NewUserHandler(repos.User)
	roleHandler := handlers.NewRoleHandler(repos.Role, repos.User)
	secureHandler := handlers.NewSecureHandler()
	// Plan limits (CloudSpaces, team seats) from an optional entitlements
	// API. Enforcement is off unless ENTITLEMENTS_BASE_URL (or the older
	// BILLING_SERVICE_BASE_URL) is set; see handlers.allowedByPlan.
	planLimits := entitlements.NewClient(getEnv("ENTITLEMENTS_BASE_URL", getEnv("BILLING_SERVICE_BASE_URL", "")), 30*time.Second)
	cloudHandler := handlers.NewCloudSpaceHandler(repos.CloudSpace, repos.App, repos.User, getEnv("KUBEOPERA_API_BASE_URL", "http://localhost:8080")).
		WithEntitlements(planLimits)
	appHandler := handlers.NewAppHandler(repos.App, repos.User)
	introspectHandler := handlers.NewIntrospectHandler(tokenService)
	tenantHandler := handlers.NewTenantHandler(repos.Tenant, repos.User, repos.Role).WithEntitlements(planLimits)

	// Self-hosted OCI registry token-auth -- only wired up when a signing
	// key is actually configured, so a local/dev auth-service that hasn't
	// set REGISTRY_TOKEN_PRIVATE_KEY_PEM still starts up fine without this
	// feature (registryHandler stays nil; router.go skips its routes).
	var registryHandler *handlers.RegistryHandler
	if config.RegistryTokenPrivateKeyPEM != "" {
		registryTokenService, err := jwt.NewRegistryTokenService([]byte(config.RegistryTokenPrivateKeyPEM), config.RegistryTokenIssuer)
		if err != nil {
			log.Fatalf("invalid REGISTRY_TOKEN_PRIVATE_KEY_PEM: %v", err)
		}
		registryService := registryapp.NewService(repos.RegistryCredential, registryTokenService)
		registryHandler = handlers.NewRegistryHandler(registryService)
	} else {
		logger.Warn("REGISTRY_TOKEN_PRIVATE_KEY_PEM not set; self-hosted registry token-auth routes are disabled")
	}

	aiCredentialService := aicredentialapp.NewService(repos.AICredential, cryptoService)
	aiCredentialHandler := handlers.NewAICredentialHandler(aiCredentialService, repos.User)

	cloudCredentialService := cloudcredentialapp.NewService(repos.CloudCredential, cryptoService)
	cloudCredentialHandler := handlers.NewCloudCredentialHandler(cloudCredentialService)

	bootstrapHandler := handlers.NewBootstrapHandler(authService)

	// Initialize middleware
	authMiddleware := middleware.NewAuthMiddleware(tokenService, apiKeyService)
	mtlsMiddleware := middleware.NewMTLSMiddleware(cryptoService)

	// Setup router
	router := httpAdapter.NewRouter(
		authHandler,
		apiKeyHandler,
		userHandler,
		roleHandler,
		secureHandler,
		cloudHandler,
		appHandler,
		oauthHandler,
		introspectHandler,
		tenantHandler,
		registryHandler,
		aiCredentialHandler,
		cloudCredentialHandler,
		bootstrapHandler,
		authMiddleware,
		mtlsMiddleware,
	)
	telemetryKeyHandler := handlers.NewTelemetryKeyHandler(telemetrykey.NewService(repos.TelemetryKey), repos.User)
	routes := router.WithJWKS(jwt.JWKSHandler(signingKeys)).WithTelemetryKeys(telemetryKeyHandler).Setup()

	// Setup server
	srv := &http.Server{
		Addr:         ":" + config.Port,
		Handler:      routes,
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 15 * time.Second,
		IdleTimeout:  60 * time.Second,
	}

	// Configure TLS if enabled
	if config.CertFile != "" && config.KeyFile != "" {
		tlsConfig := &tls.Config{
			MinVersion: tls.VersionTLS12,
			CurvePreferences: []tls.CurveID{
				tls.CurveP521,
				tls.CurveP384,
				tls.CurveP256,
			},
			CipherSuites: []uint16{
				tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,
				tls.TLS_ECDHE_RSA_WITH_AES_256_CBC_SHA,
				tls.TLS_RSA_WITH_AES_256_GCM_SHA384,
				tls.TLS_RSA_WITH_AES_256_CBC_SHA,
			},
		}

		if config.EnableMTLS {
			tlsConfig.ClientAuth = tls.RequireAndVerifyClientCert
		}

		srv.TLSConfig = tlsConfig
	}

	// Start server
	go func() {
		logger.Info("Starting server", zap.String("port", config.Port))
		var err error
		if config.CertFile != "" && config.KeyFile != "" {
			err = srv.ListenAndServeTLS(config.CertFile, config.KeyFile)
		} else {
			err = srv.ListenAndServe()
		}
		if err != nil && err != http.ErrServerClosed {
			logger.Fatal("Server failed to start", zap.Error(err))
		}
	}()

	// Graceful shutdown
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit

	logger.Info("Shutting down server...")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if err := srv.Shutdown(ctx); err != nil {
		logger.Fatal("Server forced to shutdown", zap.Error(err))
	}

	logger.Info("Server exited")
}

// setupCacheService talks to cache-service (a shared Redis-or-memory wrapper
// used by every service, so nothing embeds its own Redis client) when
// CACHE_SERVICE_BASE_URL is configured, and falls back to the in-memory
// cache otherwise (local dev, or cache-service briefly unavailable) rather
// than failing to start. Rate limits and sessions won't survive a restart
// or be shared across replicas on the fallback.
func setupCacheService(logger *zap.Logger) ports.CacheService {
	baseURL := strings.TrimSpace(os.Getenv("CACHE_SERVICE_BASE_URL"))
	if baseURL == "" {
		baseURL = strings.TrimSpace(os.Getenv("REDIS_URL"))
	}
	if baseURL == "" {
		logger.Warn("CACHE_SERVICE_BASE_URL not set; using in-memory cache (rate limits and sessions will not survive a restart or be shared across replicas)")
		return cache.NewMemoryCache()
	}
	if !strings.Contains(baseURL, "://") {
		baseURL = "https://" + baseURL
	}

	apiKey := os.Getenv("CACHE_SERVICE_API_KEY")
	client := cache.NewServiceClient(baseURL, apiKey)

	healthCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.Health(healthCtx); err != nil {
		logger.Warn("failed to reach cache-service, falling back to in-memory cache",
			zap.String("base_url", baseURL), zap.Error(err))
		return cache.NewMemoryCache()
	}

	logger.Info("connected to cache-service", zap.String("base_url", baseURL))
	return client
}

func setupDatabase(url string) *bun.DB {
	desiredSearchPath := strings.TrimSpace(getEnv("DB_SEARCH_PATH", "auth,public"))
	if desiredSearchPath == "" {
		desiredSearchPath = "auth,public"
	}

	if !searchPathPattern.MatchString(desiredSearchPath) {
		log.Printf("Invalid DB_SEARCH_PATH value; falling back to auth,public")
		desiredSearchPath = "auth,public"
	}

	// Set search_path on every new connection, not once on the pool: a
	// one-off `SET search_path` only reaches whichever pooled connection runs
	// it, so other connections and every reconnect (e.g. after postgres
	// restarts) fall back to "$user", public, and unqualified queries fail with
	// `relation "users" does not exist`. (pgdriver.WithConnParams can't be used:
	// it binds the value as one parameter, turning "auth,public" into a single
	// schema name.)
	sqldb := sql.OpenDB(searchPathConnector{
		Connector:  pgdriver.NewConnector(pgdriver.WithDSN(url)),
		searchPath: desiredSearchPath,
	})
	db := bun.NewDB(sqldb, pgdialect.New())

	// Register many-to-many models
	db.RegisterModel((*user.UserRole)(nil))
	db.RegisterModel((*app.AppUser)(nil))

	// Test connection
	if err := db.Ping(); err != nil {
		log.Fatalf("Failed to connect to database: %v", err)
	}

	return db
}

// searchPathPattern allows a comma-separated list of plain schema names
// (letters, digits, _ and $), e.g. "auth,public" or "auth, public".
var searchPathPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_$]*(\s*,\s*[A-Za-z_][A-Za-z0-9_$]*)*$`)

// searchPathConnector wraps a driver.Connector and sets search_path on each
// connection as it is opened, so it holds for every connection in the pool.
type searchPathConnector struct {
	driver.Connector
	searchPath string
}

func (c searchPathConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	execer, ok := conn.(driver.ExecerContext)
	if !ok {
		_ = conn.Close()
		return nil, fmt.Errorf("database driver connection does not support ExecContext")
	}
	if _, err := execer.ExecContext(ctx, "SET search_path TO "+c.searchPath, nil); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("set search_path to %q: %w", c.searchPath, err)
	}
	return conn, nil
}

func getEnv(key, defaultValue string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return defaultValue
}

// setupMailer sends one-time codes through Xenia when XENIA_BASE_URL is set,
// otherwise over SMTP. With neither it returns nil: no code can reach anyone,
// and none is ever put in a response instead.
func setupMailer(logger *zap.Logger) ports.Mailer {
	if baseURL := getEnv("XENIA_BASE_URL", ""); baseURL != "" {
		return notification.NewXenia(baseURL, getEnv("PASSWORD_RESET_URL", ""), logger).
			WithAPIKey(getEnv("XENIA_API_KEY", "")).
			WithLearningSite(getEnv("LEARNING_SITE_URL", ""))
	}
	cfg := smtpmail.Config{
		Host:     getEnv("SMTP_HOST", ""),
		Port:     getEnv("SMTP_PORT", "587"),
		Username: getEnv("SMTP_USERNAME", ""),
		Password: getEnv("SMTP_PASSWORD", ""),
		From:     getEnv("SMTP_FROM", ""),
	}
	if !cfg.Enabled() {
		logger.Warn("SMTP_HOST or SMTP_FROM is not set: email verification and password reset can't be completed")
		return nil
	}
	return notification.NewCodes(smtpmail.New(cfg))
}
