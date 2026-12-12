package services

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

type logsFake struct {
	got     ports.LogQuery
	calls   int
	entries []ports.LogEntry
	err     error
}

func (l *logsFake) QueryLogs(_ context.Context, q ports.LogQuery) ([]ports.LogEntry, error) {
	l.calls++
	l.got = q
	return l.entries, l.err
}

var logsNow = time.Date(2026, 12, 10, 18, 0, 0, 0, time.UTC)

func newLogs(l *logsFake) *TenantLogsService {
	s := NewTenantLogsService(l, twoEnvs, appsFake{apps: map[string]*models.App{
		"shop":  {Name: "shop", TenantID: "t1", CloudSpaceID: "cs-1", Namespace: "shop.ns", TenantCRName: "cs-1-prod"},
		"other": {Name: "other", TenantID: "t2", CloudSpaceID: "cs-9", Namespace: "other"},
	}})
	s.now = func() time.Time { return logsNow }
	return s
}

func TestLogSearchIsPinnedToTheTenant(t *testing.T) {
	l := &logsFake{}
	s := newLogs(l)
	ctx := context.Background()
	if _, err := s.Search(ctx, "t1", "cs-1", LogSearch{}); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(l.got.LogQL, `{namespace=~"^(?:vcluster-dev|vcluster-prod)$",`) || l.got.Limit != 200 || l.got.Oldest ||
		!l.got.Start.Equal(logsNow.Add(-time.Hour)) || !l.got.End.Equal(logsNow) {
		t.Fatalf("%+v", l.got)
	}
	// One app: its own environment only.
	if _, err := s.Search(ctx, "t1", "cs-1", LogSearch{AppID: "shop"}); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(l.got.LogQL, `{namespace=~"^(?:vcluster-prod)$",`) || !strings.Contains(l.got.LogQL, `| pod=~".+-x-shop\\.ns-x-.+" or (app="shop" and pod=~`) {
		t.Fatalf("%s", l.got.LogQL)
	}
	calls := l.calls
	for want, in := range map[error]LogSearch{
		ErrUnknownEnvironment: {Environment: "vcluster-someone-else"},
		ErrUnknownApp:         {AppID: "other"},
		ErrInvalidRange:       {Range: "90d"},
		ErrLogQueryInvalid:    {Text: strings.Repeat("x", 201)},
	} {
		if _, err := s.Search(ctx, "t1", "cs-1", in); !errors.Is(err, want) {
			t.Errorf("%+v: %v", in, err)
		}
	}
	for _, in := range []LogSearch{{Level: "debug"}, {Text: "\xff"}, {Before: 1, After: 1}} {
		if _, err := s.Search(ctx, "t1", "cs-1", in); !errors.Is(err, ErrLogQueryInvalid) {
			t.Errorf("%+v: %v", in, err)
		}
	}
	if l.calls != calls {
		t.Error("a refused search reached the log store")
	}
}

// Search text can't break out of its string.
func TestLogSearchTextIsQuoted(t *testing.T) {
	l := &logsFake{}
	if _, err := newLogs(l).Search(context.Background(), "t1", "cs-1", LogSearch{Text: "\"} or {namespace=\"x\\", Level: "error"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(l.got.LogQL, ` |~ "(?i)\"\\} or \\{namespace=\"x\\\\" |~ `) {
		t.Fatalf("%s", l.got.LogQL)
	}
}

func TestLogSearchPodNames(t *testing.T) {
	match := func(re, s string) bool { return regexp.MustCompile("^(?:" + re + ")$").MatchString(s) }
	for pod, want := range map[string]bool{
		"m-payer-54bdb4cd8c-n6wzv-x-m-payer-x-vc-sandbox":                 true,
		"a-very-long-application-name-for-testing-6cbc756fcc--4cfc5a59c7": true,
		"vc-sandbox-0": false,
		"coredns-df8c87f55-9cv4x-x-kube-system-x-vc-sandbox":              false,
		"image-automation-controller-648bfd7b65-5dhgd-x-flux--4cfc5a59c7": false,
		"image-reflector-controller-db759556d-dq68q-x-flux-sy-6332e953a9": false,
	} {
		if got := match(logTenantPods, pod) && !match(logSystemPods, pod); got != want {
			t.Errorf("%s: %v", pod, got)
		}
	}
}

func TestLogSearchLines(t *testing.T) {
	line := func(ns int64, namespace string) ports.LogEntry {
		return ports.LogEntry{TimeNS: ns, Line: strings.Repeat("é", 10000), Labels: map[string]string{
			"namespace": namespace, "app": "shop", "pod": "shop-1-x-shop-x-vc", "container": "web"}}
	}
	l := &logsFake{entries: []ports.LogEntry{line(1796927809709961722, "vcluster-dev"), line(1796927814709604245, "vcluster-prod")}}
	s := newLogs(l)
	rep, err := s.Search(context.Background(), "t1", "cs-1", LogSearch{Limit: 2})
	if err != nil || !rep.Available || !rep.More || len(rep.Lines) != 2 {
		t.Fatalf("%+v %v", rep, err)
	}
	if g := rep.Lines[0]; g.Time != "1796927814709604245" || g.Pod != "shop-1" || g.App != "shop" || g.Container != "web" || len(g.Message) > logsMaxLine+4 {
		t.Errorf("%+v", g)
	}
	// A line from anywhere else must never be shown.
	l.entries = append(l.entries, line(1, "vcluster-someone-else"))
	if rep, err := s.Search(context.Background(), "t1", "cs-1", LogSearch{}); err == nil || rep != nil {
		t.Fatalf("leaked: %+v", rep)
	}
}

func TestLogSearchPagingAndFailure(t *testing.T) {
	l := &logsFake{}
	s := newLogs(l)
	ctx := context.Background()
	at := logsNow.Add(-10 * time.Minute)
	_, _ = s.Search(ctx, "t1", "cs-1", LogSearch{Before: at.UnixNano()})
	if !l.got.End.Equal(at) || l.got.Oldest {
		t.Errorf("before: %+v", l.got)
	}
	_, _ = s.Search(ctx, "t1", "cs-1", LogSearch{After: at.UnixNano(), Limit: 9999})
	if !l.got.Start.Equal(at) || !l.got.Oldest || l.got.Limit != logsMaxLimit {
		t.Errorf("after: %+v", l.got)
	}
	// Older than the range: nothing to ask for, and no reaching further back.
	calls := l.calls
	if rep, err := s.Search(ctx, "t1", "cs-1", LogSearch{Before: 1}); err != nil || len(rep.Lines) != 0 || l.calls != calls {
		t.Errorf("too old: %+v %v", rep, err)
	}
	_, _ = s.Search(ctx, "t1", "cs-1", LogSearch{After: 1})
	if !l.got.Start.Equal(logsNow.Add(-time.Hour)) {
		t.Errorf("after reached back to %s", l.got.Start)
	}
	l.err = errors.New("loki is down")
	rep, err := s.Search(ctx, "t1", "cs-1", LogSearch{})
	if !errors.Is(err, ErrLogsUnavailable) || rep == nil || rep.Available || rep.Reason == "" {
		t.Errorf("%+v %v", rep, err)
	}
}
