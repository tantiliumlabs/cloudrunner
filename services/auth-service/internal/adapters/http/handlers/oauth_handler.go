package handlers

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/adapters/http/middleware"
	oauthdom "github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/oauth"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/tenant"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/user"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
)

type OAuthHandler struct {
	oauthRepo    ports.OAuthRepository
	oauthService ports.OAuthService
	userRepo     ports.UserRepository
	tokenSvc     ports.TokenService
	tenantRepo   ports.TenantRepository
	roleRepo     ports.RoleRepository
}

// WithTenantProvisioning gives OAuth sign-ins the same tenant setup as
// password signup (application/auth.Service.Register): a user without a
// tenant gets their own and becomes its Tenant Admin. Without it, OAuth
// signups had no tenant and no role, so they could not create a
// CloudSpace, see billing or subscribe.
func (handler *OAuthHandler) WithTenantProvisioning(tenantRepo ports.TenantRepository, roleRepo ports.RoleRepository) *OAuthHandler {
	handler.tenantRepo = tenantRepo
	handler.roleRepo = roleRepo
	return handler
}

// ensureTenant provisions a tenant for a tenantless user who is not a
// Super Admin (Super Admins are platform-wide and have no tenant by
// design). It also repairs accounts created by OAuth before this existed,
// on their next sign-in. Returns the user reloaded with its new roles.
func (handler *OAuthHandler) ensureTenant(ctx context.Context, u *user.User) (*user.User, error) {
	if u.TenantID != nil || handler.tenantRepo == nil || handler.roleRepo == nil {
		return u, nil
	}
	for _, r := range u.Roles {
		if r.Name == "Super Admin" {
			return u, nil
		}
	}

	newTenant := &tenant.Tenant{TenantName: oauthTenantName(u)}
	if err := handler.tenantRepo.Create(ctx, newTenant); err != nil {
		return nil, fmt.Errorf("create tenant: %w", err)
	}
	u.TenantID = &newTenant.ID
	if err := handler.userRepo.Update(ctx, u); err != nil {
		return nil, fmt.Errorf("attach tenant: %w", err)
	}
	for _, name := range []string{"Customer", "Tenant Admin"} {
		r, err := handler.roleRepo.GetByName(ctx, name)
		if err != nil {
			return nil, fmt.Errorf("role %s: %w", name, err)
		}
		if err := handler.userRepo.AssignRole(ctx, u.ID, r.ID); err != nil && !errors.Is(err, ports.ErrAlreadyExists) {
			return nil, fmt.Errorf("assign %s: %w", name, err)
		}
	}
	return handler.userRepo.GetByID(ctx, u.ID)
}

// oauthTenantName mirrors application/auth.defaultTenantName.
func oauthTenantName(u *user.User) string {
	if full := strings.TrimSpace(u.FirstName + " " + u.LastName); full != "" {
		return full + "'s Tenant"
	}
	return u.Username + "'s Tenant"
}

type oauthStatePayload struct {
	State       string `json:"state"`
	RedirectURI string `json:"redirect_uri,omitempty"`
}

func NewOAuthHandler(
	oauthRepo ports.OAuthRepository,
	oauthService ports.OAuthService,
	userRepo ports.UserRepository,
	tokenSvc ports.TokenService,
) *OAuthHandler {
	return &OAuthHandler{
		oauthRepo:    oauthRepo,
		oauthService: oauthService,
		userRepo:     userRepo,
		tokenSvc:     tokenSvc,
	}
}

// defaultOAuthRedirectAllowedHosts is used when OAUTH_REDIRECT_ALLOWED_HOSTS
// is unset: local development only. Deployments list their own domains.
const defaultOAuthRedirectAllowedHosts = "localhost,127.0.0.1"

// oauthRedirectHostAllowed reports whether host (no port) may receive the
// OAuth tokens. OAUTH_REDIRECT_ALLOWED_HOSTS is a comma list: a plain entry
// matches that host exactly, and ".example.com" or "*.example.com" matches
// its subdomains (not the bare domain). The host of
// FRONTEND_OAUTH_REDIRECT_URL is always allowed.
func oauthRedirectHostAllowed(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if host == "" {
		return false
	}
	if configured, err := url.Parse(strings.TrimSpace(os.Getenv("FRONTEND_OAUTH_REDIRECT_URL"))); err == nil &&
		configured.Hostname() != "" && strings.EqualFold(configured.Hostname(), host) {
		return true
	}
	list := strings.TrimSpace(os.Getenv("OAUTH_REDIRECT_ALLOWED_HOSTS"))
	if list == "" {
		list = defaultOAuthRedirectAllowedHosts
	}
	for _, entry := range strings.Split(list, ",") {
		entry = strings.ToLower(strings.TrimSpace(entry))
		entry = strings.TrimPrefix(entry, "*")
		switch {
		case entry == "", entry == ".":
			continue
		case strings.HasPrefix(entry, "."):
			if strings.HasSuffix(host, entry) {
				return true
			}
		case host == entry:
			return true
		}
	}
	return false
}

func isLoopbackHost(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

// sanitizeRedirectURI returns the URI when the tokens may be sent there:
// https on an allowed host, or http only for localhost. Anything else is
// dropped, so a crafted redirect_uri can't send tokens to a foreign site.
func sanitizeRedirectURI(value string) string {
	trimmedValue := strings.TrimSpace(value)
	if trimmedValue == "" {
		return ""
	}

	parsedURL, err := url.Parse(trimmedValue)
	if err != nil {
		return ""
	}

	host := strings.ToLower(parsedURL.Hostname())
	if host == "" || parsedURL.User != nil {
		return ""
	}
	switch parsedURL.Scheme {
	case "https":
	case "http":
		if !isLoopbackHost(host) {
			return ""
		}
	default:
		return ""
	}
	if !oauthRedirectHostAllowed(host) {
		return ""
	}

	return parsedURL.String()
}

func buildOAuthState(state, redirectURI string) string {
	sanitizedRedirectURI := sanitizeRedirectURI(redirectURI)
	if sanitizedRedirectURI == "" {
		return state
	}

	payload, err := json.Marshal(oauthStatePayload{
		State:       state,
		RedirectURI: sanitizedRedirectURI,
	})
	if err != nil {
		return state
	}

	return base64.RawURLEncoding.EncodeToString(payload)
}

func parseOAuthState(rawState string) (string, string) {
	decodedPayload, err := base64.RawURLEncoding.DecodeString(rawState)
	if err != nil {
		return rawState, ""
	}

	var payload oauthStatePayload
	if err := json.Unmarshal(decodedPayload, &payload); err != nil {
		return rawState, ""
	}

	if payload.State == "" {
		return rawState, ""
	}

	return payload.State, sanitizeRedirectURI(payload.RedirectURI)
}

func resolveFrontendRedirectURI(httpRequest *http.Request, stateRedirectURI string) string {
	if redirectURI := sanitizeRedirectURI(httpRequest.URL.Query().Get("redirect_uri")); redirectURI != "" {
		return redirectURI
	}

	if stateRedirectURI != "" {
		return stateRedirectURI
	}

	if configuredRedirectURI := sanitizeRedirectURI(os.Getenv("FRONTEND_OAUTH_REDIRECT_URL")); configuredRedirectURI != "" {
		return configuredRedirectURI
	}

	return ""
}

func buildFrontendRedirectURL(frontendURL, accessToken, refreshToken, email, username, state string) string {
	parsedURL, err := url.Parse(frontendURL)
	if err != nil {
		return frontendURL
	}

	query := parsedURL.Query()
	query.Set("access_token", accessToken)
	query.Set("refresh_token", refreshToken)
	query.Set("email", email)
	query.Set("username", username)
	query.Set("state", state)
	parsedURL.RawQuery = query.Encode()

	return parsedURL.String()
}

// Redirect godoc
// @Summary Initiate OAuth flow
// @Description Redirects user to OAuth provider's authorization page
// @Tags OAuth
// @Param provider path string true "OAuth provider (google, github)"
// @Success 307 "Redirect to OAuth provider"
// @Failure 400 {object} ErrorResponse "Invalid provider"
// @Router /oauth/{provider} [get]
func (handler *OAuthHandler) Redirect(httpResponseWriter http.ResponseWriter, httpRequest *http.Request) {
	provider := chi.URLParam(httpRequest, "provider")
	if provider == "" {
		respondError(httpResponseWriter, http.StatusBadRequest, "provider is required")
		return
	}

	// Generate state for CSRF protection
	state := uuid.New().String()

	// Store state in session/cookie for validation in callback
	// For now, we'll just pass it to the OAuth service

	authURL, err := handler.oauthService.GetAuthURL(httpRequest.Context(), provider, state)
	if err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, err.Error())
		return
	}

	// Redirect user to OAuth provider
	http.Redirect(httpResponseWriter, httpRequest, authURL, http.StatusTemporaryRedirect)
}

// GetAuthURL godoc
// @Summary Get OAuth authorization URL
// @Description Generate OAuth authorization URL for a provider (used by frontend)
// @Tags OAuth
// @Produce json
// @Param provider query string true "OAuth provider (google, github)"
// @Param state query string false "CSRF protection state (auto-generated if not provided)"
// @Param redirect_uri query string false "Frontend callback URI to receive tokens after OAuth completes"
// @Success 200 {object} object{data=object{auth_url=string,state=string}} "OAuth authorization URL and state"
// @Failure 400 {object} ErrorResponse "Invalid provider"
// @Router /oauth/auth-url [get]
func (handler *OAuthHandler) GetAuthURL(httpResponseWriter http.ResponseWriter, httpRequest *http.Request) {
	provider := httpRequest.URL.Query().Get("provider")
	if provider == "" {
		respondError(httpResponseWriter, http.StatusBadRequest, "provider is required")
		return
	}

	state := httpRequest.URL.Query().Get("state")
	if state == "" {
		state = uuid.New().String() // Generate random state
	}

	state = buildOAuthState(state, httpRequest.URL.Query().Get("redirect_uri"))

	authURL, err := handler.oauthService.GetAuthURL(httpRequest.Context(), provider, state)
	if err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, err.Error())
		return
	}

	respondJSON(httpResponseWriter, http.StatusOK, SuccessResponse{
		Data: map[string]string{
			"auth_url": authURL,
			"state":    state,
		},
	})
}

// Callback godoc
// @Summary Handle OAuth callback
// @Description Process OAuth provider callback, create/login user, and return tokens
// @Tags OAuth
// @Produce json
// @Param provider path string true "OAuth provider (google, github)"
// @Param code query string true "Authorization code from OAuth provider"
// @Param state query string true "CSRF protection state"
// @Param redirect_uri query string false "Frontend redirect URI override when not provided in encoded state"
// @Success 307 "Redirect to frontend with access_token and refresh_token in URL"
// @Failure 400 {object} ErrorResponse "Invalid code or provider"
// @Failure 500 {object} ErrorResponse "Failed to process OAuth callback"
// @Router /oauth/{provider}/callback [get]
func (handler *OAuthHandler) Callback(httpResponseWriter http.ResponseWriter, httpRequest *http.Request) {
	provider := chi.URLParam(httpRequest, "provider")
	code := httpRequest.URL.Query().Get("code")
	state := httpRequest.URL.Query().Get("state")
	frontendState, stateRedirectURI := parseOAuthState(state)

	if provider == "" || code == "" {
		respondError(httpResponseWriter, http.StatusBadRequest, "provider and code are required")
		return
	}

	// TODO: Validate state for CSRF protection

	// Exchange code for tokens
	oauthTokens, err := handler.oauthService.ExchangeCode(httpRequest.Context(), provider, code)
	if err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, err.Error())
		return
	}

	// Get user info
	userInfo, err := handler.oauthService.GetUserInfo(httpRequest.Context(), provider, oauthTokens.AccessToken)
	if err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, err.Error())
		return
	}

	// Check if OAuth connection exists
	existingConnection, err := handler.oauthRepo.GetByProviderID(httpRequest.Context(), oauthdom.OAuthProvider(provider), userInfo.ProviderID)

	var userEntity *user.User

	if err != nil || existingConnection == nil {
		// No existing OAuth connection, check if user exists by email
		existingUser, err := handler.userRepo.GetByEmail(httpRequest.Context(), userInfo.Email)

		if err != nil || existingUser == nil {
			// Create new user
			nameParts := strings.Fields(userInfo.Name)
			firstName := ""
			lastName := ""
			if len(nameParts) > 0 {
				firstName = nameParts[0]
			}
			if len(nameParts) > 1 {
				lastName = strings.Join(nameParts[1:], " ")
			}

			userEntity = &user.User{
				Email:      userInfo.Email,
				Username:   strings.Split(userInfo.Email, "@")[0],
				FirstName:  firstName,
				LastName:   lastName,
				IsActive:   true,
				IsVerified: true, // OAuth users are auto-verified
			}

			if createdUser, err := handler.userRepo.Create(httpRequest.Context(), userEntity); err != nil {
				respondError(httpResponseWriter, http.StatusInternalServerError, "failed to create user")
				return
			} else {
				userEntity = createdUser
			}
		} else {
			// User exists, use existing user
			userEntity = existingUser
		}

		// Create OAuth connection for the user (new or existing)
		oauthConnection := &oauthdom.OAuthConnection{
			UserID:       userEntity.ID,
			Provider:     oauthdom.OAuthProvider(provider),
			ProviderID:   userInfo.ProviderID,
			AccessToken:  oauthTokens.AccessToken,
			RefreshToken: oauthTokens.RefreshToken,
		}

		if err := handler.oauthRepo.Create(httpRequest.Context(), oauthConnection); err != nil {
			respondError(httpResponseWriter, http.StatusInternalServerError, "failed to link OAuth account")
			return
		}
	} else {
		// Get existing user
		userEntity, err = handler.userRepo.GetByID(httpRequest.Context(), existingConnection.UserID)
		if err != nil {
			respondError(httpResponseWriter, http.StatusInternalServerError, "failed to get user")
			return
		}
	}

	provisioned, err := handler.ensureTenant(httpRequest.Context(), userEntity)
	if err != nil {
		log.Printf("oauth: tenant provisioning for user %s failed: %v", userEntity.ID, err)
		respondError(httpResponseWriter, http.StatusInternalServerError, "failed to set up your workspace")
		return
	}
	userEntity = provisioned

	// Generate JWT tokens
	roles := make([]string, 0, len(userEntity.Roles))
	permissionSet := make(map[string]struct{})
	for _, assignedRole := range userEntity.Roles {
		roles = append(roles, assignedRole.Name)
		for _, perm := range assignedRole.Permissions {
			permissionSet[perm.Resource+":"+perm.Action] = struct{}{}
		}
	}
	permissions := make([]string, 0, len(permissionSet))
	for permission := range permissionSet {
		permissions = append(permissions, permission)
	}
	userType := "customer"
	for _, r := range roles {
		if r == "Super Admin" {
			userType = "super_admin"
			break
		}
	}
	// Same tenant claim as password login (application/auth.Login). It was
	// hard-coded to "", so every OAuth user was rejected by tenant-scoped
	// services (billing: plan, checkout, plan-limit checks).
	tenantID := ""
	if userEntity.TenantID != nil {
		tenantID = userEntity.TenantID.String()
	}
	accessToken, err := handler.tokenSvc.GenerateAccessToken(httpRequest.Context(), userEntity.ID, userEntity.Email, uuid.Nil, "", roles, permissions, tenantID, userType)
	if err != nil {
		respondError(httpResponseWriter, http.StatusInternalServerError, "failed to generate access token")
		return
	}

	refreshToken, err := handler.tokenSvc.GenerateRefreshToken(httpRequest.Context(), userEntity.ID, userEntity.Email, uuid.Nil, "", roles, permissions, tenantID, userType)
	if err != nil {
		respondError(httpResponseWriter, http.StatusInternalServerError, "failed to generate refresh token")
		return
	}

	// Redirect to frontend with tokens
	frontendURL := resolveFrontendRedirectURI(httpRequest, stateRedirectURI)
	if frontendURL == "" {
		respondError(httpResponseWriter, http.StatusInternalServerError, "frontend OAuth redirect URL is not configured")
		return
	}

	redirectURL := buildFrontendRedirectURL(frontendURL, accessToken, refreshToken, userEntity.Email, userEntity.Username, frontendState)

	http.Redirect(httpResponseWriter, httpRequest, redirectURL, http.StatusTemporaryRedirect)
}

// LinkAccount links an OAuth account to the current user
func (handler *OAuthHandler) LinkAccount(httpResponseWriter http.ResponseWriter, httpRequest *http.Request) {
	userIDStr := httpRequest.Context().Value(middleware.ContextKeyUserID).(string)
	userUUID, err := uuid.Parse(userIDStr)
	if err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid user ID")
		return
	}

	var req struct {
		Provider     string `json:"provider"`
		ProviderID   string `json:"provider_id"`
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		Email        string `json:"email"`
	}
	if err := json.NewDecoder(httpRequest.Body).Decode(&req); err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid request body")
		return
	}

	oauthAccount := &oauthdom.OAuthConnection{
		UserID:       userUUID,
		Provider:     oauthdom.OAuthProvider(req.Provider),
		ProviderID:   req.ProviderID,
		AccessToken:  req.AccessToken,
		RefreshToken: req.RefreshToken,
	}

	if err := handler.oauthRepo.Create(httpRequest.Context(), oauthAccount); err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}

	respondJSON(httpResponseWriter, http.StatusCreated, SuccessResponse{
		Message: "OAuth account linked successfully",
		Data:    oauthAccount,
	})
}

// UnlinkAccount unlinks an OAuth account from the current user
func (handler *OAuthHandler) UnlinkAccount(httpResponseWriter http.ResponseWriter, httpRequest *http.Request) {
	accountIDStr := httpRequest.URL.Query().Get("id")
	if accountIDStr == "" {
		respondError(httpResponseWriter, http.StatusBadRequest, "account ID is required")
		return
	}

	accountID, err := uuid.Parse(accountIDStr)
	if err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid account ID")
		return
	}

	if err := handler.oauthRepo.Delete(httpRequest.Context(), accountID); err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}

	respondJSON(httpResponseWriter, http.StatusOK, SuccessResponse{
		Message: "OAuth account unlinked successfully",
	})
}

// ListAccounts lists all linked OAuth accounts for the current user
func (handler *OAuthHandler) ListAccounts(httpResponseWriter http.ResponseWriter, httpRequest *http.Request) {
	userIDStr := httpRequest.Context().Value(middleware.ContextKeyUserID).(string)
	userUUID, err := uuid.Parse(userIDStr)
	if err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid user ID")
		return
	}

	accounts, err := handler.oauthRepo.GetByUserID(httpRequest.Context(), userUUID)
	if err != nil {
		respondDomainError(httpResponseWriter, err)
		return
	}

	respondJSON(httpResponseWriter, http.StatusOK, SuccessResponse{
		Data: accounts,
	})
}
