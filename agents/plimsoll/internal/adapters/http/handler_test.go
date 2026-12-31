package http

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/application"
	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/domain"
)

const secret = "test-secret"

type nm struct{}

func (nm) Clusters(context.Context) ([]domain.Cluster, error) {
	return []domain.Cluster{{ID: "host", IsHost: true, IsTKS: true}, {ID: "t1", TenantID: "acme"}}, nil
}
func (nm) Snapshot(context.Context, string) (*domain.Snapshot, error)     { return nil, nil }
func (nm) Headroom(context.Context, string) ([]domain.HeadroomSet, error) { return nil, nil }
func (nm) SetHeadroom(context.Context, string, string, string, domain.HeadroomChange) (*domain.HeadroomSet, error) {
	return nil, nil
}
func (nm) RaiseNodeGroup(context.Context, string, string, int, string) error { return nil }

type hist struct{}

func (hist) SaveSample(context.Context, domain.PoolKey, domain.Sample) error { return nil }
func (hist) Samples(_ context.Context, _ domain.PoolKey, since, _ time.Time) ([]domain.Sample, error) {
	s := domain.EmptySample(since)
	s.DemandCPU = 1500
	return []domain.Sample{s}, nil
}
func (hist) Pools(context.Context) ([]domain.PoolKey, error) {
	return []domain.PoolKey{{Cluster: "host", Pool: "general"}}, nil
}
func (hist) SaveForecast(context.Context, domain.ForecastRecord) error { return nil }
func (hist) Forecasts(context.Context, domain.PoolKey, time.Time) ([]domain.ForecastRecord, error) {
	return nil, nil
}
func (hist) Coverage(context.Context, domain.PoolKey, time.Time) ([]domain.Coverage, error) {
	return []domain.Coverage{{Resource: domain.CPU, Covered: 9, Total: 10}}, nil
}
func (hist) SaveDecision(context.Context, domain.Decision) (int64, error) { return 0, nil }
func (hist) Decisions(_ context.Context, cluster string, _ int) ([]domain.Decision, error) {
	if cluster != "host" && cluster != "" {
		return nil, nil
	}
	return []domain.Decision{{ID: 2, Mode: domain.ModeObserve, Verdict: "observe",
		Plan: domain.Plan{PoolKey: domain.PoolKey{Cluster: "host", Pool: "general"}, Action: domain.ActionHold}}}, nil
}
func (hist) Prune(context.Context, time.Time) error { return nil }
func (hist) PoolPrices(context.Context) (map[domain.PoolKey]domain.SeenPrice, error) {
	return nil, nil
}
func (hist) SavePoolPrice(context.Context, domain.PoolKey, domain.SeenPrice) error { return nil }

type settings struct{}

func (settings) Settings(context.Context) (domain.Settings, error) {
	s := domain.DefaultSettings()
	s.ReadAt, s.Available = time.Now(), true
	s.Agent.DefaultMode = domain.ModeAuto
	// Git's limits for the host, so the limits tests see sources.
	s.Policies = []domain.Policy{{Cluster: "host", Mode: domain.ModeAuto, MaxNodes: 6, MaxHourlyCost: 3}}
	s.Profiles = []domain.NodePoolProfile{{Cluster: "host", Pool: "general", MinNodes: 2, NodeHourlyCost: 0.2}}
	return s, nil
}

func server() http.Handler {
	return Router(Deps{NodesManager: nm{}, History: hist{}, Settings: application.WithLimits(settings{}, people), Reviews: people, Pauses: people, Limits: people, Explanations: people, Reviewer: people, Auth: middleware.NewJWTAuth(secret),
		Ready: func(context.Context) error { return nil }, Log: zap.NewNop()})
}

func get(t *testing.T, path, userType, userID string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if userType != "" {
		tok, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"user_id": userID, "email": userID + "@example.test", "user_type": userType,
			"exp": time.Now().Add(time.Hour).Unix()}).SignedString([]byte(secret))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	w := httptest.NewRecorder()
	server().ServeHTTP(w, req)
	var body map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	return w.Code, body
}

func TestServicesAndStrangersAreRefused(t *testing.T) {
	for _, c := range []struct {
		kind, id string
		want     int
	}{
		{"super_admin", "u1", 200},
		{"service", "plimsoll", 403},
		{"", "", 401},
	} {
		for _, p := range []string{"/api/v1/clusters", "/api/v1/decisions", "/api/v1/reviews", "/api/v1/settings", "/api/v1/clusters/host/pools/general"} {
			if code, _ := get(t, p, c.kind, c.id); code != c.want {
				t.Errorf("%s as %q: %d, want %d", p, c.kind, code, c.want)
			}
		}
	}
	if code, _ := get(t, "/health", "", ""); code != 200 {
		t.Errorf("health %d", code)
	}
}

func TestClustersSayWhatTheyAskForAndWhatIsDone(t *testing.T) {
	_, body := get(t, "/api/v1/clusters", "super_admin", "u1")
	cs := body["clusters"].([]any)
	host, tenant := cs[0].(map[string]any), cs[1].(map[string]any)
	if host["mode"] != "Auto" || host["acting"] != "Auto" || len(host["latest_decisions"].([]any)) != 1 {
		t.Errorf("host %v", host)
	}
	if tenant["acting"] != "Observe" || tenant["mode"] != "Observe" || !strings.Contains(tenant["mode_note"].(string), "opts in") {
		t.Errorf("tenant %v", tenant)
	}
}

func TestUnknownValuesAreNull(t *testing.T) {
	code, body := get(t, "/api/v1/clusters/host/pools/general?hours=2", "super_admin", "u1")
	if code != 200 {
		t.Fatal(code)
	}
	s := body["samples"].([]any)[0].(map[string]any)
	if s["demand"].(map[string]any)["cpu_millis"] != 1500.0 || s["used"].(map[string]any)["cpu_millis"] != nil {
		t.Errorf("sample %v", s)
	}
	cov := body["coverage_7d"].([]any)[0].(map[string]any)
	if math.Abs(cov["ratio"].(float64)-0.9) > 1e-9 {
		t.Errorf("coverage %v", cov)
	}
}

func (hist) NodesAddedSince(context.Context, domain.PoolKey, time.Time) (int, error) { return 0, nil }
func (settings) Paused(context.Context, string) (bool, error)                        { return false, nil }
func (hist) Changes(context.Context, domain.PoolKey, time.Time) ([]domain.Decision, error) {
	return nil, nil
}
func (nm) HoldPool(context.Context, string, string, string, time.Duration, string) (time.Time, error) {
	return time.Time{}, nil
}
func (nm) ReleasePool(context.Context, string, string, string) error { return nil }
func (nm) RemoveNode(context.Context, string, string, string) (*domain.Drain, error) {
	return nil, nil
}
func (nm) Drain(context.Context, string) (*domain.Drain, error) { return nil, nil }
