package handlers_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/adapters/http/handlers"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/adapters/jwt"
)

func TestIntrospect_NoAuthHeader_ReturnsInactive(t *testing.T) {
	tokenService := jwt.NewTokenService("access-secret", "refresh-secret", time.Hour, time.Hour)
	handler := handlers.NewIntrospectHandler(tokenService)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/introspect", nil)
	recorder := httptest.NewRecorder()

	handler.Introspect(recorder, req)

	assert.Equal(t, http.StatusUnauthorized, recorder.Code)
	assert.Contains(t, recorder.Body.String(), `"active":false`)
}

func TestIntrospect_InvalidToken_ReturnsInactive(t *testing.T) {
	tokenService := jwt.NewTokenService("access-secret", "refresh-secret", time.Hour, time.Hour)
	handler := handlers.NewIntrospectHandler(tokenService)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/introspect", nil)
	req.Header.Set("Authorization", "Bearer not-a-real-token")
	recorder := httptest.NewRecorder()

	handler.Introspect(recorder, req)

	assert.Equal(t, http.StatusUnauthorized, recorder.Code)
	assert.Contains(t, recorder.Body.String(), `"active":false`)
}

func TestIntrospect_ValidToken_ReturnsClaims(t *testing.T) {
	tokenService := jwt.NewTokenService("access-secret", "refresh-secret", time.Hour, time.Hour)
	handler := handlers.NewIntrospectHandler(tokenService)

	userID := uuid.New()
	appID := uuid.New()
	token, err := tokenService.GenerateAccessToken(
		context.Background(), userID, "user@example.com", appID, "kubeopera",
		[]string{"Customer"}, nil, "tenant-123", "customer",
	)
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/introspect", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	recorder := httptest.NewRecorder()

	handler.Introspect(recorder, req)

	assert.Equal(t, http.StatusOK, recorder.Code)
	body := recorder.Body.String()
	assert.Contains(t, body, `"active":true`)
	assert.Contains(t, body, userID.String())
	assert.Contains(t, body, "tenant-123")
	assert.Contains(t, body, "customer")
}
