package middleware_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	mw "github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/adapters/http/middleware"
	"github.com/stretchr/testify/assert"
)

func passthroughHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
}

func TestRequireRole_APIKeyAuth_NoRolesSet_ReturnsForbiddenNotPanic(t *testing.T) {
	authMW := mw.NewAuthMiddleware(nil, nil)
	handler := authMW.RequireRole("admin")(passthroughHandler())

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	ctx := context.WithValue(req.Context(), mw.ContextKeyScopes, []string{"read:apikeys"})
	req = req.WithContext(ctx)
	recorder := httptest.NewRecorder()

	assert.NotPanics(t, func() {
		handler.ServeHTTP(recorder, req)
	})
	assert.Equal(t, http.StatusForbidden, recorder.Code)
}

func TestRequireRole_BearerAuth_WrongRole_Returns403(t *testing.T) {
	authMW := mw.NewAuthMiddleware(nil, nil)
	handler := authMW.RequireRole("admin")(passthroughHandler())

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	ctx := context.WithValue(req.Context(), mw.ContextKeyRoles, []string{"member"})
	req = req.WithContext(ctx)
	recorder := httptest.NewRecorder()

	handler.ServeHTTP(recorder, req)

	assert.Equal(t, http.StatusForbidden, recorder.Code)
}

func TestRequireRole_BearerAuth_CorrectRole_PassesThrough(t *testing.T) {
	authMW := mw.NewAuthMiddleware(nil, nil)
	handler := authMW.RequireRole("admin")(passthroughHandler())

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	ctx := context.WithValue(req.Context(), mw.ContextKeyRoles, []string{"member", "admin"})
	req = req.WithContext(ctx)
	recorder := httptest.NewRecorder()

	handler.ServeHTTP(recorder, req)

	assert.Equal(t, http.StatusOK, recorder.Code)
}
