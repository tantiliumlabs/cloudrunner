package handlers

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/google/uuid"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/application/auth"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
)

type AuthHandler struct {
	authService *auth.Service
}

func NewAuthHandler(authService *auth.Service) *AuthHandler {
	return &AuthHandler{authService: authService}
}

type ErrorResponse struct {
	Error   string `json:"error"`
	Message string `json:"message,omitempty"`
}

type SuccessResponse struct {
	Data    interface{} `json:"data,omitempty"`
	Message string      `json:"message,omitempty"`
}

// Register godoc
// @Summary Register a new user
// @Description Create a new user account scoped to an app (requires app_id)
// @Tags Auth
// @Accept json
// @Produce json
// @Param request body auth.RegisterRequest true "Registration details"
// @Success 201 {object} SuccessResponse "User registered successfully"
// @Failure 400 {object} ErrorResponse "Invalid request or user already exists"
// @Router /auth/register [post]
func (authHandler *AuthHandler) Register(response http.ResponseWriter, request *http.Request) {

	var req auth.RegisterRequest
	body, err := io.ReadAll(io.LimitReader(request.Body, 1<<20))
	if err != nil || json.Unmarshal(body, &req) != nil {
		respondError(response, http.StatusBadRequest, "invalid request body")
		return
	}
	// site picks the look of the verification email: "learning" for
	// Tantilium Learning, otherwise the platform.
	var from struct {
		Site string `json:"site"`
	}
	_ = json.Unmarshal(body, &from)

	user, err := authHandler.authService.Register(request.Context(), req)

	if err != nil {
		if err == auth.ErrTooManyAttempts {
			respondError(response, http.StatusTooManyRequests, err.Error())
			return
		}
		respondError(response, http.StatusBadRequest, err.Error())
		return
	}

	// Generate and send verification email
	userUUID, err := uuid.Parse(user.ID.String())

	if err != nil {
		respondError(response, http.StatusInternalServerError, "failed to parse user ID")
		return
	}

	// The code goes only to the new address, never into this response.
	if err := authHandler.authService.SendVerificationEmail(request.Context(), userUUID, ports.ParseSite(from.Site)); err != nil {
		respondJSON(response, http.StatusCreated, SuccessResponse{
			Data:    map[string]interface{}{"user": user, "email_sent": false},
			Message: "user registered successfully but failed to send verification email. Please request a new code.",
		})
		return
	}

	respondJSON(response, http.StatusCreated, SuccessResponse{
		Data:    map[string]interface{}{"user": user, "email_sent": true},
		Message: "user registered successfully; a verification code was emailed",
	})
}

// Login godoc
// @Summary User login
// @Description Authenticate user for a specific app and return access and refresh tokens (requires app_id)
// @Tags Auth
// @Accept json
// @Produce json
// @Param request body auth.LoginRequest true "Login credentials"
// @Success 200 {object} auth.LoginResponse "Login successful"
// @Failure 401 {object} ErrorResponse "Invalid credentials"
// @Failure 400 {object} ErrorResponse "Invalid request body"
// @Router /auth/login [post]
func (handler *AuthHandler) Login(httpResponse http.ResponseWriter, httpRequest *http.Request) {

	var req auth.LoginRequest

	if err := json.NewDecoder(httpRequest.Body).Decode(&req); err != nil {
		respondError(httpResponse, http.StatusBadRequest, "invalid request body")
		return
	}

	loginResponse, err := handler.authService.Login(httpRequest.Context(), req)

	if err != nil {

		if err == auth.ErrTooManyAttempts {
			respondError(httpResponse, http.StatusTooManyRequests, err.Error())
			return
		}

		if err == auth.ErrMFARequired {
			respondJSON(httpResponse, http.StatusOK, SuccessResponse{
				Data:    loginResponse,
				Message: "mfa code required",
			})
			return
		}

		if err == auth.ErrAppIDRequired {
			respondError(httpResponse, http.StatusUnauthorized, "invalid app user credentials")
			return
		}

		if err == auth.ErrInvalidApp {
			respondError(httpResponse, http.StatusUnauthorized, "unrecognized user credentials")
			return
		}

		if err == auth.ErrEmailNotVerified {
			responseData := map[string]interface{}{}
			if loginResponse != nil && loginResponse.User != nil {
				responseData["user"] = loginResponse.User
			}

			respondJSON(httpResponse, http.StatusForbidden, SuccessResponse{
				Data:    responseData,
				Message: "email not verified. Please verify your email before signing in",
			})
			return
		}

		respondError(httpResponse, http.StatusUnauthorized, "invalid credentials")
		return
	}

	respondJSON(httpResponse, http.StatusOK, loginResponse)
}

// RefreshToken godoc
// @Summary Refresh access token
// @Description Generate new access token using refresh token
// @Tags Auth
// @Accept json
// @Produce json
// @Param request body object{refresh_token=string} true "Refresh token"
// @Success 200 {object} object{access_token=string,refresh_token=string} "Tokens refreshed successfully"
// @Failure 401 {object} ErrorResponse "Invalid refresh token"
// @Failure 400 {object} ErrorResponse "Invalid request body"
// @Router /auth/refresh [post]
func (handler *AuthHandler) RefreshToken(httpResponse http.ResponseWriter, httpRequest *http.Request) {

	var req struct {
		RefreshToken string `json:"refresh_token"`
	}

	if err := json.NewDecoder(httpRequest.Body).Decode(&req); err != nil {
		respondError(httpResponse, http.StatusBadRequest, "invalid request body")
		return
	}

	accessToken, refreshToken, err := handler.authService.RefreshToken(httpRequest.Context(), req.RefreshToken)
	if err != nil {
		respondError(httpResponse, http.StatusUnauthorized, "invalid refresh token")
		return
	}

	respondJSON(httpResponse, http.StatusOK, map[string]string{
		"access_token":  accessToken,
		"refresh_token": refreshToken,
	})
}

// Logout godoc
// @Summary User logout
// @Description Revoke the current session
// @Tags Auth
// @Security BearerAuth
// @Produce json
// @Success 200 {object} SuccessResponse "Logged out successfully"
// @Failure 401 {object} ErrorResponse "Missing or invalid authorization token"
// @Failure 500 {object} ErrorResponse "Failed to logout"
// @Router /auth/logout [post]
func (handler *AuthHandler) Logout(httpResponseWriter http.ResponseWriter, httpRequest *http.Request) {
	token := httpRequest.Header.Get("Authorization")
	if token == "" {
		respondError(httpResponseWriter, http.StatusUnauthorized, "missing authorization token")
		return
	}

	// Remove "Bearer " prefix
	if len(token) > 7 && token[:7] == "Bearer " {
		token = token[7:]
	}

	if err := handler.authService.Logout(httpRequest.Context(), token); err != nil {
		respondError(httpResponseWriter, http.StatusInternalServerError, "failed to logout")
		return
	}

	respondJSON(httpResponseWriter, http.StatusOK, SuccessResponse{Message: "logged out successfully"})
}

// EnableMFA godoc
// @Summary Enable MFA
// @Description Generate MFA secret and QR code for two-factor authentication
// @Tags Auth
// @Security BearerAuth
// @Produce json
// @Success 200 {object} object{secret=string,qr_code=string} "MFA enabled successfully"
// @Failure 500 {object} ErrorResponse "Failed to enable MFA"
// @Router /auth/mfa/enable [post]
func (handler *AuthHandler) EnableMFA(httpResponseWriter http.ResponseWriter, httpRequest *http.Request) {
	userIDStr := httpRequest.Context().Value(middleware.ContextKeyUserID).(string)
	userUUID, _ := uuid.Parse(userIDStr)

	secret, qr, err := handler.authService.EnableMFA(httpRequest.Context(), userUUID)
	if err != nil {
		respondError(httpResponseWriter, http.StatusInternalServerError, err.Error())
		return
	}

	respondJSON(httpResponseWriter, http.StatusOK, map[string]interface{}{
		"secret":  secret,
		"qr_code": string(qr),
	})
}

// VerifyMFA godoc
// @Summary Verify MFA code
// @Description Verify MFA code and complete MFA setup
// @Tags Auth
// @Security BearerAuth
// @Accept json
// @Produce json
// @Param request body object{code=string} true "MFA verification code"
// @Success 200 {object} SuccessResponse "MFA verified successfully"
// @Failure 400 {object} ErrorResponse "Invalid code or request"
// @Router /auth/mfa/verify [post]
func (handler *AuthHandler) VerifyMFA(httpResponseWriter http.ResponseWriter, httpRequest *http.Request) {
	userIDStr := httpRequest.Context().Value(middleware.ContextKeyUserID).(string)
	userUUID, _ := uuid.Parse(userIDStr)

	var req struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(httpRequest.Body).Decode(&req); err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid request body")
		return
	}

	if err := handler.authService.VerifyMFA(httpRequest.Context(), userUUID, req.Code); err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, err.Error())
		return
	}

	respondJSON(httpResponseWriter, http.StatusOK, SuccessResponse{
		Message: "MFA verified successfully",
	})
}

// DisableMFA godoc
// @Summary Disable MFA
// @Description Disable two-factor authentication for the user
// @Tags Auth
// @Security BearerAuth
// @Accept json
// @Produce json
// @Param request body object{code=string} true "MFA code for verification"
// @Success 200 {object} SuccessResponse "MFA disabled successfully"
// @Failure 400 {object} ErrorResponse "Invalid code or request"
// @Router /auth/mfa/disable [post]
func (handler *AuthHandler) DisableMFA(httpResponseWriter http.ResponseWriter, httpRequest *http.Request) {
	userIDStr := httpRequest.Context().Value(middleware.ContextKeyUserID).(string)
	userUUID, _ := uuid.Parse(userIDStr)

	var req struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(httpRequest.Body).Decode(&req); err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid request body")
		return
	}

	if err := handler.authService.DisableMFA(httpRequest.Context(), userUUID, req.Code); err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, err.Error())
		return
	}

	respondJSON(httpResponseWriter, http.StatusOK, SuccessResponse{
		Message: "MFA disabled successfully",
	})
}

// SendVerificationEmail godoc
// @Summary Send verification email
// @Description Generate and send OTP code to user's email for verification
// @Tags Auth
// @Accept json
// @Produce json
// @Param request body object{user_id=string} true "User ID"
// @Success 200 {object} SuccessResponse "Verification email sent successfully"
// @Failure 400 {object} ErrorResponse "Invalid request or user not found"
// @Router /auth/send-verification-email [post]
func (handler *AuthHandler) SendVerificationEmail(httpResponseWriter http.ResponseWriter, httpRequest *http.Request) {
	var req struct {
		UserID string `json:"user_id"`
		Site   string `json:"site"`
	}
	if err := json.NewDecoder(httpRequest.Body).Decode(&req); err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid request body")
		return
	}

	uid, err := uuid.Parse(req.UserID)
	if err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid user ID")
		return
	}

	if err := handler.authService.SendVerificationEmail(httpRequest.Context(), uid, ports.ParseSite(req.Site)); err != nil {
		switch {
		case errors.Is(err, auth.ErrTooManyAttempts):
			respondError(httpResponseWriter, http.StatusTooManyRequests, err.Error())
		case errors.Is(err, auth.ErrEmailNotSent):
			respondError(httpResponseWriter, http.StatusServiceUnavailable, err.Error())
		default:
			respondError(httpResponseWriter, http.StatusBadRequest, err.Error())
		}
		return
	}

	respondJSON(httpResponseWriter, http.StatusOK, SuccessResponse{
		Data:    map[string]string{"user_id": req.UserID},
		Message: "verification email sent successfully",
	})
}

// VerifyEmail godoc
// @Summary Verify email with OTP
// @Description Validate OTP code and mark user's email as verified
// @Tags Auth
// @Accept json
// @Produce json
// @Param request body object{user_id=string,code=string,site=string} true "User ID, OTP code, and site (learning for Tantilium Learning)"
// @Success 200 {object} SuccessResponse "Email verified successfully"
// @Failure 400 {object} ErrorResponse "Invalid code or request"
// @Router /auth/verify-email [post]
func (handler *AuthHandler) VerifyEmail(httpResponseWriter http.ResponseWriter, httpRequest *http.Request) {
	var req struct {
		UserID string `json:"user_id"`
		Code   string `json:"code"`
		Site   string `json:"site"`
	}
	if err := json.NewDecoder(httpRequest.Body).Decode(&req); err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid request body")
		return
	}

	uid, err := uuid.Parse(req.UserID)
	if err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid user ID")
		return
	}

	if err := handler.authService.VerifyEmail(httpRequest.Context(), uid, req.Code, ports.ParseSite(req.Site)); err != nil {
		if errors.Is(err, auth.ErrTooManyAttempts) {
			respondError(httpResponseWriter, http.StatusTooManyRequests, err.Error())
			return
		}
		respondError(httpResponseWriter, http.StatusBadRequest, err.Error())
		return
	}

	respondJSON(httpResponseWriter, http.StatusOK, SuccessResponse{
		Message: "email verified successfully",
	})
}

// ForgotPassword godoc
// @Summary Request password reset
// @Description Generate password reset OTP and send to user's email
// @Tags Auth
// @Accept json
// @Produce json
// @Param request body object{email=string,site=string} true "User email, and site (learning for Tantilium Learning)"
// @Success 200 {object} SuccessResponse "Password reset code sent"
// @Failure 400 {object} ErrorResponse "Invalid request"
// @Router /auth/forgot-password [post]
func (handler *AuthHandler) ForgotPassword(httpResponseWriter http.ResponseWriter, httpRequest *http.Request) {
	var req struct {
		Email string `json:"email"`
		Site  string `json:"site"`
	}
	if err := json.NewDecoder(httpRequest.Body).Decode(&req); err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid request body")
		return
	}

	if req.Email == "" {
		respondError(httpResponseWriter, http.StatusBadRequest, "email is required")
		return
	}

	// The code goes only to the address, by email. The answer is the same
	// whether or not the address has an account.
	if err := handler.authService.ForgotPassword(httpRequest.Context(), req.Email, ports.ParseSite(req.Site)); err != nil {
		if errors.Is(err, auth.ErrTooManyAttempts) {
			respondError(httpResponseWriter, http.StatusTooManyRequests, err.Error())
			return
		}
		respondError(httpResponseWriter, http.StatusInternalServerError, "failed to process password reset request")
		return
	}

	respondJSON(httpResponseWriter, http.StatusOK, SuccessResponse{
		Data:    map[string]interface{}{"email": req.Email},
		Message: "if an account exists for this email, a reset code has been sent",
	})
}

// ResetPassword godoc
// @Summary Reset password with OTP
// @Description Validate OTP code and set new password
// @Tags Auth
// @Accept json
// @Produce json
// @Param request body object{email=string,code=string,new_password=string} true "Email, OTP code, and new password"
// @Success 200 {object} SuccessResponse "Password reset successfully"
// @Failure 400 {object} ErrorResponse "Invalid code or request"
// @Router /auth/reset-password [post]
func (handler *AuthHandler) ResetPassword(httpResponseWriter http.ResponseWriter, httpRequest *http.Request) {
	var req struct {
		Email       string `json:"email"`
		Code        string `json:"code"`
		NewPassword string `json:"new_password"`
	}
	if err := json.NewDecoder(httpRequest.Body).Decode(&req); err != nil {
		respondError(httpResponseWriter, http.StatusBadRequest, "invalid request body")
		return
	}

	if req.Email == "" || req.Code == "" || req.NewPassword == "" {
		respondError(httpResponseWriter, http.StatusBadRequest, "email, code, and new password are required")
		return
	}

	if err := handler.authService.ResetPassword(httpRequest.Context(), req.Email, req.Code, req.NewPassword); err != nil {
		if errors.Is(err, auth.ErrTooManyAttempts) {
			respondError(httpResponseWriter, http.StatusTooManyRequests, err.Error())
			return
		}
		respondError(httpResponseWriter, http.StatusBadRequest, err.Error())
		return
	}

	respondJSON(httpResponseWriter, http.StatusOK, SuccessResponse{
		Message: "password reset successfully",
	})
}
