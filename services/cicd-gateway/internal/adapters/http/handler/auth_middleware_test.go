package handler

import (
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

func withAPIKeyEnv(t *testing.T, value string) {
	t.Helper()
	old, hadOld := os.LookupEnv("API_KEY")
	os.Setenv("API_KEY", value)
	t.Cleanup(func() {
		if hadOld {
			os.Setenv("API_KEY", old)
		} else {
			os.Unsetenv("API_KEY")
		}
	})
}

func callAPIKeyAuth(headers map[string]string) *httptest.ResponseRecorder {
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/pipelines", nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	APIKeyAuth(ok).ServeHTTP(rec, req)
	return rec
}

func TestAPIKeyAuth_XApiKeyOnly_PassesThrough(t *testing.T) {
	withAPIKeyEnv(t, "real-key")
	rec := callAPIKeyAuth(map[string]string{"X-Api-Key": "real-key"})
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
}

func TestAPIKeyAuth_BearerOnly_PassesThrough(t *testing.T) {
	withAPIKeyEnv(t, "real-key")
	rec := callAPIKeyAuth(map[string]string{"Authorization": "Bearer real-key"})
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
}

// TestAPIKeyAuth_XApiKeyCorrect_AuthorizationCarriesUnrelatedUserJWT is the
// regression case: a caller that also happens to carry the end user's own
// JWT in Authorization (e.g. the frontend, which now attaches it to every
// same-origin fetch) must still authenticate via X-Api-Key -- the unrelated
// bearer token must not be allowed to shadow it.
func TestAPIKeyAuth_XApiKeyCorrect_AuthorizationCarriesUnrelatedUserJWT(t *testing.T) {
	withAPIKeyEnv(t, "real-key")
	rec := callAPIKeyAuth(map[string]string{
		"X-Api-Key":     "real-key",
		"Authorization": "Bearer some-unrelated-user-jwt",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
}

func TestAPIKeyAuth_WrongXApiKey_Returns401EvenWithCorrectBearer(t *testing.T) {
	withAPIKeyEnv(t, "real-key")
	rec := callAPIKeyAuth(map[string]string{
		"X-Api-Key":     "wrong-key",
		"Authorization": "Bearer real-key",
	})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}
}

func TestAPIKeyAuth_NoHeaders_Returns401(t *testing.T) {
	withAPIKeyEnv(t, "real-key")
	rec := callAPIKeyAuth(nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}
}

func TestAPIKeyAuth_UnsetAPIKey_DisablesMiddleware(t *testing.T) {
	withAPIKeyEnv(t, "")
	rec := callAPIKeyAuth(nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 (middleware disabled), got %d", rec.Code)
	}
}
