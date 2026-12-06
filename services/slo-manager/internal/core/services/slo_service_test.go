package services

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/slo-manager/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/slo-manager/internal/core/ports"
)

type repoFake struct {
	slos   map[string]*domain.SLO
	evals  []domain.Evaluation
	alerts map[string]bool
}

func newRepo(slos ...domain.SLO) *repoFake {
	r := &repoFake{slos: map[string]*domain.SLO{}, alerts: map[string]bool{}}
	for i := range slos {
		s := slos[i]
		r.slos[s.ID] = &s
	}
	return r
}
func (r *repoFake) Save(_ context.Context, s *domain.SLO) error {
	c := *s
	r.slos[s.ID] = &c
	return nil
}
func (r *repoFake) Get(_ context.Context, id string) (*domain.SLO, error) {
	s, ok := r.slos[id]
	if !ok {
		return nil, ports.ErrNotFound
	}
	c := *s
	return &c, nil
}
func (r *repoFake) List(context.Context, string) ([]domain.SLO, error) {
	var out []domain.SLO
	for _, s := range r.slos {
		out = append(out, *s)
	}
	return out, nil
}
func (r *repoFake) Update(_ context.Context, s *domain.SLO) error {
	c := *s
	r.slos[s.ID] = &c
	return nil
}
func (r *repoFake) Delete(_ context.Context, id string) error { delete(r.slos, id); return nil }
func (r *repoFake) RecordEvaluations(_ context.Context, e []domain.Evaluation) error {
	r.evals = append(r.evals, e...)
	return nil
}
func (r *repoFake) Evaluations(context.Context, string, time.Time) ([]domain.Evaluation, error) {
	return r.evals, nil
}
func (r *repoFake) MarkAlert(_ context.Context, id, sev string, p time.Time) (bool, error) {
	k := id + sev + p.String()
	first := !r.alerts[k]
	r.alerts[k] = true
	return first, nil
}

// promFake answers by query: good queries and total queries per range.
type promFake struct {
	queries []string
	answer  func(q string) (float64, bool)
	err     error
}

func (p *promFake) QueryInstant(_ context.Context, q string) (float64, bool, error) {
	p.queries = append(p.queries, q)
	if p.err != nil {
		return 0, false, p.err
	}
	v, ok := p.answer(q)
	return v, ok, nil
}

type notifierFake struct{ subjects []string }

func (n *notifierFake) Notify(_ context.Context, subject, _ string) error {
	n.subjects = append(n.subjects, subject)
	return nil
}

var apiSLO = domain.SLO{
	ID: "api", Name: "Platform API availability", Service: "kubeopera-api", Type: domain.SLOTypeAvailability,
	Target: 0.995, WindowDays: 30, Enabled: true,
	GoodQuery:  `sum(increase(reqs{status!~"5.."}[$__window]))`,
	TotalQuery: `sum(increase(reqs[$__window]))`,
}

// failing makes good/total a given ratio, with 1000 events per window.
func failing(goodRatio float64) func(q string) (float64, bool) {
	return func(q string) (float64, bool) {
		if strings.Contains(q, `status!~"5.."`) {
			return 1000 * goodRatio, true
		}
		return 1000, true
	}
}

func TestValidate(t *testing.T) {
	cases := []struct {
		slo  domain.SLO
		want bool
	}{
		{apiSLO, true},
		{domain.SLO{Name: "x", Service: "y", Target: 0.99, PromQuery: "up"}, true},
		{domain.SLO{Name: "x", Service: "y", Target: 0.99}, false},                                          // no query
		{domain.SLO{Name: "x", Service: "y", Target: 0.99, GoodQuery: "a[$__window]"}, false},               // half a pair
		{domain.SLO{Name: "x", Service: "y", Target: 0.99, GoodQuery: "a[5m]", TotalQuery: "b[5m]"}, false}, // no placeholder
		{domain.SLO{Name: "x", Service: "y", Target: 1, PromQuery: "up"}, false},                            // target 100%
		{domain.SLO{Name: "", Service: "y", Target: 0.99, PromQuery: "up"}, false},                          // no name
		{domain.SLO{Name: "x", Service: "y", Target: 0.99, PromQuery: "up", WindowDays: 365}, false},        // window
		{domain.SLO{Name: "x", Service: "y", Target: 0.99, PromQuery: "up", Type: "vibes"}, false},          // type
	}
	for i, c := range cases {
		err := Validate(&c.slo)
		if (err == nil) != c.want {
			t.Errorf("case %d: err = %v", i, err)
		}
		if err != nil && !errors.Is(err, ErrInvalid) {
			t.Errorf("case %d: want ErrInvalid, got %v", i, err)
		}
	}
}

func TestStatusUsesTheWindowAndShortBurns(t *testing.T) {
	prom := &promFake{answer: failing(0.999)} // 0.1% errors against a 0.5% budget
	svc := NewSLOService(newRepo(apiSLO), prom)
	st, err := svc.GetStatus(context.Background(), "api")
	if err != nil {
		t.Fatal(err)
	}
	if st.Status != domain.StatusHealthy || st.NoData || st.Burn1h == nil || *st.Burn1h < 0.19 || *st.Burn1h > 0.21 {
		t.Fatalf("status: %+v", st)
	}
	var ranges []string
	for _, q := range prom.queries {
		if strings.Contains(q, domain.WindowPlaceholder) {
			t.Fatalf("placeholder left in %s", q)
		}
		if i := strings.Index(q, "["); i >= 0 {
			ranges = append(ranges, q[i:strings.Index(q, "]")+1])
		}
	}
	joined := strings.Join(ranges, " ")
	for _, want := range []string{"[30d]", "[1h]", "[6h]"} {
		if !strings.Contains(joined, want) {
			t.Errorf("no %s query in %v", want, ranges)
		}
	}

	breach := NewSLOService(newRepo(apiSLO), &promFake{answer: failing(0.98)})
	if st, _ := breach.GetStatus(context.Background(), "api"); st.Status != domain.StatusBreaching || st.ErrorBudget >= 0 {
		t.Fatalf("breaching: %+v", st)
	}
	empty := NewSLOService(newRepo(apiSLO), &promFake{answer: func(string) (float64, bool) { return 0, false }})
	if st, _ := empty.GetStatus(context.Background(), "api"); st.Status != domain.StatusNoData {
		t.Fatalf("no traffic must be no data, not 0%%: %+v", st)
	}
	down := NewSLOService(newRepo(apiSLO), &promFake{err: errors.New("down")})
	if st, _ := down.GetStatus(context.Background(), "api"); st.Status != domain.StatusNoData || st.Error == "" {
		t.Fatalf("Prometheus down: %+v", st)
	}
	if _, err := svc.GetStatus(context.Background(), "nope"); !errors.Is(err, ports.ErrNotFound) {
		t.Fatalf("unknown SLO: %v", err)
	}
}

func TestBurnAlertsGoToOnCallOncePerPeriod(t *testing.T) {
	repo := newRepo(apiSLO)
	n := &notifierFake{}
	svc := NewSLOService(repo, &promFake{answer: failing(0.5)}).WithNotifier(n, nil)
	svc.CheckBurnOnce(context.Background())
	svc.CheckBurnOnce(context.Background())
	if len(n.subjects) != 1 || !strings.Contains(n.subjects[0], "[CRITICAL]") {
		t.Fatalf("alerts: %v", n.subjects)
	}

	calm := &notifierFake{}
	NewSLOService(newRepo(apiSLO), &promFake{answer: failing(0.9999)}).WithNotifier(calm, nil).CheckBurnOnce(context.Background())
	if len(calm.subjects) != 0 {
		t.Fatalf("a healthy SLO alerted: %v", calm.subjects)
	}
}

func TestBurnAlert(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	if got := BurnAlert(f(20), f(1), f(20), f(1)); got != "critical" {
		t.Errorf("fast: %q", got)
	}
	if got := BurnAlert(f(1), f(7), f(7), f(7)); got != "high" {
		t.Errorf("slow: %q", got)
	}
	if got := BurnAlert(f(1), f(1), f(20), f(1)); got != "" {
		t.Errorf("1h alone must not alert: %q", got)
	}
	if got := BurnAlert(nil, nil, nil, nil); got != "" {
		t.Errorf("no data: %q", got)
	}
}

func TestRecordOnceStoresAnHourPerEnabledSLO(t *testing.T) {
	off := apiSLO
	off.ID, off.Enabled = "off", false
	repo := newRepo(apiSLO, off)
	svc := NewSLOService(repo, &promFake{answer: failing(0.999)})
	svc.RecordOnce(context.Background())
	if len(repo.evals) != 1 || repo.evals[0].SLOID != "api" || repo.evals[0].SLI == nil {
		t.Fatalf("evaluations: %+v", repo.evals)
	}
}

func TestCreateAndUpdate(t *testing.T) {
	repo := newRepo()
	svc := NewSLOService(repo, &promFake{answer: failing(1)})
	s := apiSLO
	s.ID = ""
	if err := svc.Create(context.Background(), &s); err != nil || s.ID == "" || !s.Enabled {
		t.Fatalf("create: %+v %v", s, err)
	}
	upd := s
	upd.Target = 0.999
	got, err := svc.Update(context.Background(), s.ID, &upd)
	if err != nil || got.Target != 0.999 || !got.CreatedAt.Equal(s.CreatedAt) {
		t.Fatalf("update: %+v %v", got, err)
	}
	bad := s
	bad.Target = 2
	if _, err := svc.Update(context.Background(), s.ID, &bad); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid update: %v", err)
	}
	if err := svc.Delete(context.Background(), "nope"); !errors.Is(err, ports.ErrNotFound) {
		t.Fatalf("delete unknown: %v", err)
	}
}

func TestPromRange(t *testing.T) {
	for d, want := range map[time.Duration]string{30 * 24 * time.Hour: "30d", 6 * time.Hour: "6h", 5 * time.Minute: "5m", 90 * time.Minute: "90m"} {
		if got := promRange(d); got != want {
			t.Errorf("%v: %s, want %s", d, got, want)
		}
	}
}
