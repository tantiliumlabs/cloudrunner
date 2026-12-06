package handler_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"

	"github.com/tantiliumlabs/cloudrunner/services/security-api/internal/adapters/http/handler"
	"github.com/tantiliumlabs/cloudrunner/services/security-api/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/security-api/internal/core/services"
)

const (
	testSecret = "test-jwt-secret"
	testKey    = "internal-key"
)

// fakeRepo holds one report per cluster ID and records which cluster was
// asked for.
type fakeRepo struct {
	reports map[string]*domain.SecurityPostureReport
	asked   []string
}

func (f *fakeRepo) UpsertReport(context.Context, *domain.SecurityPostureReport) error { return nil }

func (f *fakeRepo) GetLatestReport(_ context.Context, clusterID string) (*domain.SecurityPostureReport, error) {
	f.asked = append(f.asked, clusterID)
	if r, ok := f.reports[clusterID]; ok {
		return r, nil
	}
	return nil, errors.New("not found")
}

func (f *fakeRepo) GetHistoricalReports(_ context.Context, clusterID string, _, _ time.Time, _ int) ([]*domain.SecurityPostureReport, error) {
	f.asked = append(f.asked, clusterID)
	if r, ok := f.reports[clusterID]; ok {
		return []*domain.SecurityPostureReport{r}, nil
	}
	return nil, nil
}

func (f *fakeRepo) GetTrendPoints(context.Context, string, time.Time, time.Time) ([]domain.ScoreTrendPoint, error) {
	return nil, nil
}

type fakeResolver struct {
	namespaces []string
	err        error
	tokens     []string
}

func (f *fakeResolver) AllowedNamespaces(_ context.Context, token string) ([]string, error) {
	f.tokens = append(f.tokens, token)
	return f.namespaces, f.err
}

func sharedReport() *domain.SecurityPostureReport {
	return &domain.SecurityPostureReport{
		ClusterID:    "default",
		Timestamp:    time.Now(),
		OverallScore: 71,
		Vulnerabilities: domain.VulnerabilitySummary{
			CriticalCount: 9,
			TopAffectedNamespaces: []domain.NamespaceVulns{
				{Namespace: "vcluster-mine", CriticalCount: 2, HighCount: 3},
				{Namespace: "vcluster-other", CriticalCount: 7, HighCount: 1},
			},
			TopFindings: []domain.VulnerabilityFinding{
				{VulnerabilityID: "CVE-1", Namespace: "vcluster-mine"},
				{VulnerabilityID: "CVE-2", Namespace: "vcluster-other"},
			},
		},
		Compliance:      domain.ComplianceSummary{CompliancePercent: 80},
		NetworkSecurity: domain.NetworkSecuritySummary{NamespacesWithoutPolicies: []string{"vcluster-other"}},
	}
}

type setup struct {
	router   http.Handler
	repo     *fakeRepo
	resolver *fakeResolver
}

func newSetup(t *testing.T) *setup {
	t.Helper()
	repo := &fakeRepo{reports: map[string]*domain.SecurityPostureReport{"default": sharedReport(), "prod": sharedReport()}}
	resolver := &fakeResolver{namespaces: []string{"vcluster-mine"}}
	cfg := &handler.AuthConfig{
		JWTSecrets:      handler.JWTSecrets(testSecret),
		ServiceAPIKey:   testKey,
		Namespaces:      resolver,
		TenantClusterID: "default",
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	handler.RegisterRoutes(router, services.NewSecurityService(repo), cfg)
	return &setup{router: router, repo: repo, resolver: resolver}
}

func token(t *testing.T, userType string, secret string, exp time.Time) string {
	t.Helper()
	tok, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"user_id": "u1", "tenant_id": "t1", "user_type": userType, "exp": exp.Unix(),
	}).SignedString([]byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func (s *setup) get(path string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	s.router.ServeHTTP(rec, req)
	return rec
}

func bearer(tok string) map[string]string { return map[string]string{"Authorization": "Bearer " + tok} }

// --- who may call at all ---

func TestNoCredentials_Returns401(t *testing.T) {
	s := newSetup(t)
	if rec := s.get("/api/v1/posture/latest?clusterId=prod", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}
}

func TestWrongAPIKey_Returns401(t *testing.T) {
	s := newSetup(t)
	if rec := s.get("/api/v1/posture/latest?clusterId=prod", map[string]string{"X-API-Key": "nope"}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}
}

func TestAPIKeyNotConfigured_KeyIsRefused(t *testing.T) {
	repo := &fakeRepo{reports: map[string]*domain.SecurityPostureReport{"prod": sharedReport()}}
	cfg := &handler.AuthConfig{JWTSecrets: handler.JWTSecrets(testSecret), Namespaces: &fakeResolver{}, TenantClusterID: "default"}
	router := chi.NewRouter()
	handler.RegisterRoutes(router, services.NewSecurityService(repo), cfg)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/posture/latest?clusterId=prod", nil)
	req.Header.Set("X-API-Key", "")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("an unset API_KEY must not open the API: got %d", rec.Code)
	}
}

func TestBadSignature_Returns401(t *testing.T) {
	s := newSetup(t)
	tok := token(t, "super_admin", "some-other-secret", time.Now().Add(time.Hour))
	if rec := s.get("/api/v1/posture/latest?clusterId=prod", bearer(tok)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}
}

func TestExpiredToken_Returns401(t *testing.T) {
	s := newSetup(t)
	tok := token(t, "super_admin", testSecret, time.Now().Add(-time.Minute))
	if rec := s.get("/api/v1/posture/latest?clusterId=prod", bearer(tok)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}
}

func TestValidateRefusesNoSecret(t *testing.T) {
	cfg := &handler.AuthConfig{Namespaces: &fakeResolver{}, TenantClusterID: "default"}
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected an error without a JWT secret")
	}
}

// --- platform callers see everything ---

func TestAPIKey_IsPlatformWide(t *testing.T) {
	s := newSetup(t)
	rec := s.get("/api/v1/posture/latest?clusterId=prod", map[string]string{"X-API-Key": testKey})
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body)
	}
}

func TestSuperAdminAndService_SeeFullSummary(t *testing.T) {
	for _, ut := range []string{"super_admin", "service"} {
		s := newSetup(t)
		rec := s.get("/api/v1/posture/summary?clusterId=prod", bearer(token(t, ut, testSecret, time.Now().Add(time.Hour))))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: expected 200, got %d: %s", ut, rec.Code, rec.Body)
		}
		var got domain.DashboardSummary
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if len(got.VulnerabilitySummary.TopAffectedNamespaces) != 2 {
			t.Fatalf("%s: expected every namespace, got %+v", ut, got.VulnerabilitySummary.TopAffectedNamespaces)
		}
		if len(s.resolver.tokens) != 0 {
			t.Fatalf("%s: platform callers must not need namespace resolution", ut)
		}
	}
}

// --- tenants see only their own namespace ---

func TestTenant_SummaryIsReducedToTheirNamespace(t *testing.T) {
	s := newSetup(t)
	tok := token(t, "customer", testSecret, time.Now().Add(time.Hour))
	rec := s.get("/api/v1/posture/summary?namespace=vcluster-mine&clusterId=prod", bearer(tok))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body)
	}
	body := rec.Body.String()
	if strings.Contains(body, "vcluster-other") || strings.Contains(body, "CVE-2") || strings.Contains(body, "overall_score") {
		t.Fatalf("another tenant's data or a cluster aggregate leaked: %s", body)
	}
	var got domain.TenantSecurityView
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Namespace != "vcluster-mine" || len(got.VulnerabilityFindings) != 1 || got.VulnerabilityFindings[0].VulnerabilityID != "CVE-1" {
		t.Fatalf("unexpected tenant view: %+v", got)
	}
	if got.HasNetworkPolicyGap {
		t.Fatal("vcluster-mine has a network policy")
	}
	// The tenant's own clusterId is ignored: they read the host cluster's report.
	if len(s.repo.asked) == 0 || s.repo.asked[0] != "default" {
		t.Fatalf("expected the tenant cluster report, asked for %v", s.repo.asked)
	}
	if len(s.resolver.tokens) != 1 || s.resolver.tokens[0] != tok {
		t.Fatalf("namespaces must be resolved with the caller's own token")
	}
}

func TestTenant_HistoryIsReducedToTheirNamespace(t *testing.T) {
	s := newSetup(t)
	tok := token(t, "customer", testSecret, time.Now().Add(time.Hour))
	rec := s.get("/api/v1/posture/history?namespace=vcluster-mine", bearer(tok))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body)
	}
	var got []domain.TenantTrendPoint
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].CriticalCount != 2 || got[0].HighCount != 3 || got[0].CompliancePercent != 80 {
		t.Fatalf("unexpected trend: %+v", got)
	}
}

func TestTenant_Refusals(t *testing.T) {
	tok := token(t, "customer", testSecret, time.Now().Add(time.Hour))
	cases := map[string]string{
		"another tenant's namespace": "/api/v1/posture/summary?namespace=vcluster-other",
		"no namespace":               "/api/v1/posture/summary",
		"cluster-wide route":         "/api/v1/posture/latest?namespace=vcluster-mine&clusterId=default",
		"vulnerabilities route":      "/api/v1/posture/vulnerabilities?namespace=vcluster-mine",
	}
	for name, path := range cases {
		s := newSetup(t)
		if rec := s.get(path, bearer(tok)); rec.Code != http.StatusForbidden {
			t.Errorf("%s: expected 403, got %d", name, rec.Code)
		}
	}
}

func TestTenant_ResolverErrorFailsClosed(t *testing.T) {
	s := newSetup(t)
	s.resolver.err = errors.New("auth-service down")
	tok := token(t, "customer", testSecret, time.Now().Add(time.Hour))
	if rec := s.get("/api/v1/posture/summary?namespace=vcluster-mine", bearer(tok)); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", rec.Code)
	}
}

// --- input validation still applies ---

func TestClusterID_Validation(t *testing.T) {
	key := map[string]string{"X-API-Key": testKey}
	for _, path := range []string{
		"/api/v1/posture/latest",
		"/api/v1/posture/latest?clusterId=bad/cluster!",
		"/api/v1/posture/latest?clusterId=" + strings.Repeat("a", 256),
		"/api/v1/posture/trend?clusterId=prod&window=9999d",
	} {
		s := newSetup(t)
		if rec := s.get(path, key); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: expected 400, got %d", path, rec.Code)
		}
	}
}

func TestHealth_NoAuth_Returns200(t *testing.T) {
	s := newSetup(t)
	if rec := s.get("/health", nil); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for /health, got %d", rec.Code)
	}
}
