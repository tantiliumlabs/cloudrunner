package handlers

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/primary/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/services"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/infrastructure/auth"
)

type handlerGitHubApp struct{ ports.GitHubApp }

func (handlerGitHubApp) RepoToken(_ context.Context, _ int64, fullName string) (string, error) {
	if fullName == "acme/unshared" {
		return "", ports.ErrGitHubNotFound
	}
	return "ghs_for_" + fullName, nil
}

type handlerInstallations struct{ ports.GitHubInstallationRepository }

func (handlerInstallations) Exists(_ context.Context, tenantID string, id int64) (bool, error) {
	return tenantID == "tenant-a" && id == 42, nil
}

func (handlerInstallations) ListByTenant(context.Context, string) ([]*models.GitHubInstallation, error) {
	return []*models.GitHubInstallation{}, nil
}

func githubTestService() *services.GitHubService {
	return services.NewGitHubService(handlerGitHubApp{}, handlerInstallations{}, []byte("k"))
}

// asTenant runs a request through the real JWT middleware so handlers see
// the same context values they do in production.
func asTenant(t *testing.T, tenantID string, h http.HandlerFunc, req *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	ja := auth.NewJWTAuth("secret")
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, auth.Claims{
		UserID:           "user-1",
		Email:            "u@acme.test",
		TenantID:         tenantID,
		RegisteredClaims: jwt.RegisteredClaims{ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour))},
	}).SignedString([]byte("secret"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	middleware.JWTMiddleware(ja)(h).ServeHTTP(rec, req)
	return rec
}

func TestGitHubStatusWhenNotConfigured(t *testing.T) {
	h := NewGitHubHandler(nil, zap.NewNop())
	rec := asTenant(t, "tenant-a", h.Status, httptest.NewRequest(http.MethodGet, "/api/v1/integrations/github", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"enabled":false`) {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
	rec = asTenant(t, "tenant-a", h.Repos, httptest.NewRequest(http.MethodGet, "/api/v1/integrations/github/repos", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("repos with GitHub unconfigured: %d", rec.Code)
	}
}

func TestGitHubRoutesNeedATenant(t *testing.T) {
	h := NewGitHubHandler(githubTestService(), zap.NewNop())
	rec := asTenant(t, "", h.InstallURL, httptest.NewRequest(http.MethodGet, "/api/v1/integrations/github/install-url", nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("staff caller: %d", rec.Code)
	}
}

func TestBuildWithGitHubInstallation(t *testing.T) {
	var forwarded map[string]interface{}
	buildService := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &forwarded)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"b1","status":"queued"}`))
	}))
	defer buildService.Close()

	post := func(h *BuildHandler, tenantID, body string) *httptest.ResponseRecorder {
		forwarded = nil
		return asTenant(t, tenantID, h.CreateBuild, httptest.NewRequest(http.MethodPost, "/api/v1/builds", strings.NewReader(body)))
	}
	h := NewBuildHandler(buildService.URL, "key", nil, zap.NewNop()).WithGitHub(githubTestService())

	rec := post(h, "tenant-a", `{"repository":"acme/web","branch":"main","github_installation_id":42}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
	if forwarded["git_token"] != "ghs_for_acme/web" || forwarded["tenant_id"] != "tenant-a" {
		t.Fatalf("build-service got %+v", forwarded)
	}
	if _, ok := forwarded["github_installation_id"]; ok {
		t.Fatal("github_installation_id forwarded to build-service")
	}
	if strings.Contains(rec.Body.String(), "ghs_") {
		t.Fatal("token returned to the caller")
	}

	// Another tenant's installation, or a repository it doesn't share.
	if rec := post(h, "tenant-b", `{"repository":"acme/web","github_installation_id":42}`); rec.Code != http.StatusNotFound || forwarded != nil {
		t.Fatalf("other tenant: %d, forwarded %v", rec.Code, forwarded)
	}
	if rec := post(h, "tenant-a", `{"repository":"acme/unshared","github_installation_id":42}`); rec.Code != http.StatusNotFound || forwarded != nil {
		t.Fatalf("unshared repo: %d, forwarded %v", rec.Code, forwarded)
	}

	// Without the field, the request goes through exactly as before.
	if rec := post(h, "tenant-a", `{"repository":"acme/web","git_token":"ghp_pat"}`); rec.Code != http.StatusCreated || forwarded["git_token"] != "ghp_pat" {
		t.Fatalf("PAT build: %d, forwarded %v", rec.Code, forwarded)
	}

	// GitHub connect unconfigured: a request that relies on it is refused.
	plain := NewBuildHandler(buildService.URL, "key", nil, zap.NewNop())
	if rec := post(plain, "tenant-a", `{"repository":"acme/web","github_installation_id":42}`); rec.Code != http.StatusServiceUnavailable || forwarded != nil {
		t.Fatalf("unconfigured: %d, forwarded %v", rec.Code, forwarded)
	}
}
