package http

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/ports"
)

// fakePeople: review 1 is on the host cluster, 2 on tenant acme's t1.
type fakePeople struct {
	reviews map[int64]domain.Review
	pauses  map[string]domain.Pause
	limits  map[[2]string]domain.Limits
	changes []domain.LimitChange
	run     string
	asked   int
	answer  ports.AgentAnswer
}

var people *fakePeople

func reset() {
	open := func(id int64, cluster string) domain.Review {
		return domain.Review{ID: id, PoolKey: domain.PoolKey{Cluster: cluster, Pool: "general"}, ExpiresAt: time.Now().Add(time.Hour),
			Agent: &domain.Opinion{By: "capacity-reviewer", Reason: "busy"}}
	}
	people = &fakePeople{reviews: map[int64]domain.Review{1: open(1, "host"), 2: open(2, "t1")}, pauses: map[string]domain.Pause{}, limits: map[[2]string]domain.Limits{}}
}

func init() { reset() }

func (f *fakePeople) SaveReview(context.Context, domain.Review) (int64, error) { return 0, nil }
func (f *fakePeople) Review(_ context.Context, id int64) (*domain.Review, error) {
	r, ok := f.reviews[id]
	if !ok {
		return nil, ports.ErrNotFound
	}
	return &r, nil
}
func (f *fakePeople) LatestReview(context.Context, domain.PoolKey) (*domain.Review, error) {
	return nil, nil
}
func (f *fakePeople) UnansweredReviews(context.Context, time.Time) ([]domain.Review, error) {
	return nil, nil
}
func (f *fakePeople) SetReviewRun(context.Context, int64, string) error { return nil }
func (f *fakePeople) SetReviewAgent(context.Context, int64, *domain.Opinion, string) error {
	return nil
}
func (f *fakePeople) SetReviewPerson(_ context.Context, id int64, o domain.Opinion) (*domain.Review, error) {
	r := f.reviews[id]
	if !o.At.Before(r.ExpiresAt) {
		return nil, ports.ErrReviewClosed
	}
	r.Person = &o
	f.reviews[id] = r
	return &r, nil
}
func (f *fakePeople) Reviews(_ context.Context, cluster string, _ int) ([]domain.Review, error) {
	var out []domain.Review
	for _, r := range f.reviews {
		if cluster == "" || r.Cluster == cluster {
			out = append(out, r)
		}
	}
	return out, nil
}
func (f *fakePeople) Pauses(context.Context) ([]domain.Pause, error) {
	var out []domain.Pause
	for _, p := range f.pauses {
		out = append(out, p)
	}
	return out, nil
}
func (f *fakePeople) SetPause(_ context.Context, p domain.Pause) error {
	f.pauses[p.Cluster] = p
	return nil
}
func (f *fakePeople) EndPause(_ context.Context, c string) error {
	delete(f.pauses, c)
	return nil
}
func (f *fakePeople) Limits(context.Context) ([]domain.Limits, error) {
	var out []domain.Limits
	for _, l := range f.limits {
		out = append(out, l)
	}
	return out, nil
}
func (f *fakePeople) SetLimits(_ context.Context, l domain.Limits) (domain.Limits, error) {
	k := [2]string{l.Cluster, l.Pool}
	old, ok := f.limits[k]
	if !ok {
		old = domain.Limits{Cluster: l.Cluster, Pool: l.Pool}
	}
	if l.Empty() {
		delete(f.limits, k)
	} else {
		f.limits[k] = l
	}
	f.changes = append([]domain.LimitChange{{ID: int64(len(f.changes) + 1), Cluster: l.Cluster, Pool: l.Pool, By: l.By, Staff: l.Staff, At: l.At, Old: old, New: l}}, f.changes...)
	return old, nil
}
func (f *fakePeople) LimitChanges(_ context.Context, cluster string, _ int) ([]domain.LimitChange, error) {
	out := []domain.LimitChange{}
	for _, c := range f.changes {
		if c.Cluster == cluster {
			out = append(out, c)
		}
	}
	return out, nil
}
func (f *fakePeople) Decision(_ context.Context, id int64) (*domain.Decision, error) {
	if id != 7 {
		return nil, ports.ErrNotFound
	}
	return &domain.Decision{ID: 7, ExplainRun: f.run}, nil
}
func (f *fakePeople) SetExplainRun(_ context.Context, _ int64, run string) error {
	f.run = run
	return nil
}
func (f *fakePeople) Ask(context.Context, string, bool, string) (string, error) {
	f.asked++
	return "r" + string(rune('0'+f.asked)), nil
}
func (f *fakePeople) Answer(context.Context, string) (ports.AgentAnswer, error) {
	return f.answer, nil
}

// as calls the API as a super admin ("admin") or a user of the tenant named.
func as(t *testing.T, who, method, path, body string) (int, map[string]any) {
	t.Helper()
	c := jwt.MapClaims{"user_id": "u-" + who, "email": who + "@example.test", "exp": time.Now().Add(time.Minute).Unix(), "user_type": "customer", "tenant_id": who}
	if who == "admin" {
		c["user_type"], c["tenant_id"] = "super_admin", ""
	}
	tok, err := jwt.NewWithClaims(jwt.SigningMethodHS256, c).SignedString([]byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	server().ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func TestATenantReachesOnlyItsOwnClusters(t *testing.T) {
	for _, c := range []struct {
		method, path, body string
		acme, other, admin int
	}{
		{"GET", "/api/v1/clusters/t1/pools/general", "", 200, 404, 200},
		{"GET", "/api/v1/clusters/host/pools/general", "", 404, 404, 200},
		{"GET", "/api/v1/decisions?cluster=t1", "", 200, 404, 200},
		{"GET", "/api/v1/decisions?cluster=host", "", 404, 404, 200},
		{"GET", "/api/v1/decisions", "", 400, 400, 200},
		{"GET", "/api/v1/reviews?cluster=t1", "", 200, 404, 200},
		{"GET", "/api/v1/reviews", "", 400, 400, 200},
		{"POST", "/api/v1/reviews/2/approve", "", 200, 404, 200},
		{"POST", "/api/v1/reviews/1/approve", "", 404, 404, 200},
		{"POST", "/api/v1/reviews/99/approve", "", 404, 404, 404},
		{"PUT", "/api/v1/clusters/t1/pause", `{"reason":"x"}`, 200, 404, 200},
		{"PUT", "/api/v1/clusters/host/pause", `{"reason":"x"}`, 404, 404, 200},
		{"DELETE", "/api/v1/clusters/host/pause", "", 404, 404, 200},
		{"PUT", "/api/v1/pause", `{"reason":"x"}`, 403, 403, 200},
		{"DELETE", "/api/v1/pause", "", 403, 403, 200},
		{"GET", "/api/v1/settings", "", 403, 403, 200},
		{"POST", "/api/v1/decisions/7/explain", "", 403, 403, 202},
		{"GET", "/api/v1/decisions/7/explanation", "", 403, 403, 404},
	} {
		for who, want := range map[string]int{"acme": c.acme, "other": c.other, "admin": c.admin} {
			reset()
			if got, body := as(t, who, c.method, c.path, c.body); got != want {
				t.Errorf("%s %s as %s: %d, want %d: %v", c.method, c.path, who, got, want, body)
			}
			if c.method != "GET" && want >= 400 && (len(people.pauses) > 0 || people.reviews[1].Person != nil || people.reviews[2].Person != nil || people.asked > 0) {
				t.Errorf("%s %s as %s: refused, but something changed", c.method, c.path, who)
			}
		}
	}
	if _, body := as(t, "acme", "GET", "/api/v1/clusters", ""); len(body["clusters"].([]any)) != 1 {
		t.Errorf("acme sees %v", body)
	}
	if _, body := as(t, "other", "GET", "/api/v1/clusters", ""); len(body["clusters"].([]any)) != 0 {
		t.Errorf("other sees %v", body)
	}
}

func TestAPersonsAnswerCountsOverTheAgents(t *testing.T) {
	reset()
	_, body := as(t, "admin", "POST", "/api/v1/reviews/2/approve", `{"reason":"checked with them"}`)
	if body["status"] != "approved" || body["person"].(map[string]any)["by"] != "admin@example.test" || body["agent"].(map[string]any)["approve"] != false {
		t.Errorf("%v", body)
	}
	// The tenant sees that someone decided, not which member of staff.
	_, body = as(t, "acme", "GET", "/api/v1/reviews?cluster=t1", "")
	r := body["reviews"].([]any)[0].(map[string]any)
	if r["person"].(map[string]any)["by"] != "" || r["status"] != "approved" {
		t.Errorf("tenant sees %v", r)
	}
	x := people.reviews[1]
	x.ExpiresAt = time.Now().Add(-time.Minute)
	people.reviews[1] = x
	if code, _ := as(t, "admin", "POST", "/api/v1/reviews/1/approve", ""); code != http.StatusConflict {
		t.Errorf("expired: %d", code)
	}
}

func TestPauseAndResume(t *testing.T) {
	reset()
	if code, _ := as(t, "acme", "PUT", "/api/v1/clusters/t1/pause", `{}`); code != http.StatusBadRequest {
		t.Errorf("no reason: %d", code)
	}
	if code, _ := as(t, "acme", "PUT", "/api/v1/clusters/t1/pause", `{"reason":"`+strings.Repeat("x", 501)+`"}`); code != http.StatusBadRequest {
		t.Errorf("long reason: %d", code)
	}
	as(t, "acme", "PUT", "/api/v1/clusters/t1/pause", `{"reason":"sale"}`)
	if code, _ := as(t, "acme", "DELETE", "/api/v1/clusters/t1/pause", ""); code != 200 || len(people.pauses) != 0 {
		t.Errorf("own pause: %d %v", code, people.pauses)
	}
	as(t, "admin", "PUT", "/api/v1/clusters/t1/pause", `{"reason":"incident"}`)
	if code, _ := as(t, "acme", "DELETE", "/api/v1/clusters/t1/pause", ""); code != http.StatusForbidden || len(people.pauses) != 1 {
		t.Errorf("a tenant ended the platform's pause: %d", code)
	}
}

func TestADecisionIsExplainedOnce(t *testing.T) {
	reset()
	as(t, "admin", "POST", "/api/v1/decisions/7/explain", "")
	as(t, "admin", "POST", "/api/v1/decisions/7/explain", "")
	if people.asked != 1 {
		t.Errorf("asked %d times", people.asked)
	}
	if _, b := as(t, "admin", "GET", "/api/v1/decisions/7/explanation", ""); b["status"] != "running" {
		t.Errorf("%v", b)
	}
	people.answer = ports.AgentAnswer{Done: true, Text: "Because."}
	if _, b := as(t, "admin", "GET", "/api/v1/decisions/7/explanation", ""); b["status"] != "done" || b["text"] != "Because." {
		t.Errorf("%v", b)
	}
	people.answer = ports.AgentAnswer{Done: true, Failed: true}
	as(t, "admin", "POST", "/api/v1/decisions/7/explain", "")
	if people.asked != 2 {
		t.Error("a failed explanation can be asked for again")
	}
}
