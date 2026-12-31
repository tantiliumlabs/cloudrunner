package application

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/ports"
)

func TestGuardWantsABigShrinkReviewed(t *testing.T) {
	yes, no := &domain.Opinion{Approve: true, Reason: "quiet"}, &domain.Opinion{Reason: "a launch is near"}
	later, gone := guardNow.Add(time.Hour), guardNow.Add(-time.Minute)
	for name, c := range map[string]struct {
		review  *domain.Review
		unknown bool
		done    bool
		ask     bool
		want    string
	}{
		"none":                     {ask: true, want: "needs a review"},
		"unreadable":               {unknown: true, want: "reviews couldn't be read"},
		"waiting":                  {review: &domain.Review{Nodes: 2, ExpiresAt: later}, want: "waiting for an answer"},
		"agent gave none":          {review: &domain.Review{Nodes: 2, ExpiresAt: later, AgentError: "timed out"}, want: "waiting for an answer"},
		"agent says yes":           {review: &domain.Review{Nodes: 2, ExpiresAt: later, Agent: yes}, done: true},
		"agent says no":            {review: &domain.Review{Nodes: 2, ExpiresAt: later, Agent: no}, want: "the reviewing agent said no"},
		"person over agent: yes":   {review: &domain.Review{Nodes: 2, ExpiresAt: later, Agent: no, Person: yes}, done: true},
		"person over agent: no":    {review: &domain.Review{Nodes: 2, ExpiresAt: later, Agent: yes, Person: no}, want: "a person said no"},
		"an old yes":               {review: &domain.Review{Nodes: 2, ExpiresAt: gone, Person: yes}, ask: true, want: "needs a review"},
		"more than was approved":   {review: &domain.Review{Nodes: 1, CreatedAt: guardNow.Add(-time.Hour), ExpiresAt: later, Agent: yes}, ask: true, want: "1 were approved"},
		"more, but asked just now": {review: &domain.Review{Nodes: 1, CreatedAt: guardNow.Add(-time.Minute), ExpiresAt: later, Agent: yes}, want: "1 were approved"},
	} {
		for _, kind := range []string{"karpenter", "nodegroup"} {
			in := shrinkInput()
			if kind == "nodegroup" {
				in.Pool.Kind, in.Caps = kind, domain.Capabilities{NodeGroups: true}
			}
			in.Review, in.ReviewKnown = c.review, !c.unknown
			v := Guard(in)
			if (v.Change != nil) != c.done || v.AskReview != c.ask || !strings.Contains(v.Reason, c.want) {
				t.Errorf("%s on a %s: %+v", name, kind, v)
			}
		}
	}

	// A fifth of the pool or less needs none, and a review never lifts the
	// other rules or is asked for while they say no.
	in := shrinkInput()
	in.Review, in.Pool.Nodes = nil, 10
	if v := Guard(in); v.Change == nil || v.AskReview {
		t.Errorf("2 of 10: %+v", v)
	}
	in = shrinkInput()
	in.Shrink.BlockedUntil = later
	if v := Guard(in); v.Change != nil {
		t.Errorf("approved but blocked: %+v", v)
	}
	in.Review = nil
	if v := Guard(in); v.AskReview {
		t.Error("asked for a review of a shrink that can't happen")
	}
}

func TestParseVerdict(t *testing.T) {
	for text, want := range map[string]string{
		`{"verdict":"approve","reason":"quiet"}`:                               "yes",
		"```json\n{\"verdict\": \"reject\", \"reason\": \"busy\"}\n```\n":      "no",
		`{"verdict":"approve","reason":""}`:                                    "",
		`{"verdict":"Approved","reason":"x"}`:                                  "",
		`{"reason":"approve"}`:                                                 "",
		"I approve this.":                                                      "",
		`I'd say {"verdict":"approve","reason":"x"}`:                           "",
		`{"verdict":"approve","reason":"x"} {"verdict":"reject","reason":"y"}`: "",
		"": "",
	} {
		approve, _, ok := ParseVerdict(text)
		got := ""
		if ok {
			got = map[bool]string{true: "yes", false: "no"}[approve]
		}
		if got != want {
			t.Errorf("%q: %q, want %q", text, got, want)
		}
	}
	if _, r, _ := ParseVerdict(`{"verdict":"reject","reason":"` + strings.Repeat("é", 5000) + `"}`); len([]rune(r)) != maxReason {
		t.Errorf("reason of %d characters kept", len([]rune(r)))
	}
}

func reviewRig(t *testing.T) *rig {
	r := autoRig(t, 9)
	r.h.needApproval = true
	return r
}

func TestABigShrinkWaitsForTheAgentsYes(t *testing.T) {
	r := reviewRig(t)
	r.minutes(6)
	if len(r.nm.sets) != 0 || len(r.agent.asked) != 1 || len(r.h.reviews) != 1 || r.h.reviews[0].RunID != "run-1" {
		t.Fatalf("sets %v asked %d reviews %+v", r.nm.sets, len(r.agent.asked), r.h.reviews)
	}
	p := r.agent.asked[0]
	for _, want := range []string{"Task: review", `"nodes_now": 4`, `"pool": "general"`, `"floor_set_by_people"`} {
		if !strings.Contains(p, want) {
			t.Errorf("the prompt lacks %s:\n%s", want, p)
		}
	}
	r.agent.answer = ports.AgentAnswer{Done: true, Text: `{"verdict":"approve","reason":"demand is flat"}`}
	r.minutes(6)
	if len(r.nm.sets) != 1 || len(r.agent.asked) != 1 || r.h.reviews[0].Agent.Reason != "demand is flat" {
		t.Errorf("sets %d asked %d review %+v", len(r.nm.sets), len(r.agent.asked), r.h.reviews[0])
	}
}

func TestNoAnswerMeansNoUntilAPersonSaysYes(t *testing.T) {
	for name, set := range map[string]func(*fakeReviewer){
		"silent":       func(*fakeReviewer) {},
		"failed run":   func(f *fakeReviewer) { f.answer = ports.AgentAnswer{Done: true, Failed: true} },
		"rambles":      func(f *fakeReviewer) { f.answer = ports.AgentAnswer{Done: true, Text: "Looks fine to me, approve!"} },
		"can't be had": func(f *fakeReviewer) { f.err = errors.New("down") },
	} {
		r := reviewRig(t)
		set(r.agent)
		r.minutes(40)
		if len(r.nm.sets) != 0 || len(r.h.reviews) != 1 || r.h.reviews[0].AgentError == "" || len(r.agent.asked) != 1 {
			t.Fatalf("%s: sets %d, reviews %+v, asked %d", name, len(r.nm.sets), r.h.reviews, len(r.agent.asked))
		}
		_, _ = r.h.SetReviewPerson(context.Background(), 1, domain.Opinion{Approve: true, By: "ops"})
		r.minutes(6)
		if len(r.nm.sets) != 1 {
			t.Errorf("%s: a person's yes was not followed", name)
		}
	}
}

func TestWithoutAnAgentAPersonIsAsked(t *testing.T) {
	r := reviewRig(t)
	r.o.reviewer = nil
	r.minutes(20)
	if len(r.h.reviews) != 1 || r.h.reviews[0].AgentError == "" || len(r.nm.sets) != 0 {
		t.Errorf("%+v, sets %d", r.h.reviews, len(r.nm.sets))
	}
}

func TestNothingIsReviewedOutsideAuto(t *testing.T) {
	for _, m := range []domain.Mode{domain.ModeObserve, domain.ModeExpandOnly} {
		r := reviewRig(t)
		fs := r.o.settings.(fixedSettings)
		fs.s.Agent.DefaultMode = m
		r.o.settings = fs
		r.minutes(40)
		if len(r.h.reviews)+len(r.agent.asked) != 0 {
			t.Errorf("%s: %d reviews", m, len(r.h.reviews))
		}
	}
}

type memPauses struct {
	p   []domain.Pause
	err error
}

func (m *memPauses) Pauses(context.Context) ([]domain.Pause, error) { return m.p, m.err }
func (m *memPauses) SetPause(context.Context, domain.Pause) error   { return nil }
func (m *memPauses) EndPause(context.Context, string) error         { return nil }

func TestPausesStopOnlyTheirCluster(t *testing.T) {
	ps := &memPauses{}
	r := newRig(expandOnly(), c1)
	r.nm.caps = domain.Capabilities{Karpenter: true}
	r.nm.demand["c1"] = 8000
	r.o.settings = WithPauses(r.o.settings, ps)

	ps.p = []domain.Pause{{Cluster: "c1", Reason: "migration"}}
	r.minutes(11)
	if len(r.nm.sets) != 0 || !strings.Contains(r.h.decisions[0].Verdict, "paused: migration") {
		t.Fatalf("sets %d, %s", len(r.nm.sets), r.h.decisions[0].Verdict)
	}
	// Pauses that can't be read leave the last ones standing.
	ps.err = errors.New("database away")
	r.minutes(10)
	if len(r.nm.sets) != 0 {
		t.Fatal("changed without reading the pauses")
	}
	ps.p, ps.err = []domain.Pause{{Cluster: "c2"}}, nil
	r.minutes(6)
	if len(r.nm.sets) != 1 {
		t.Errorf("another cluster's pause stopped this one: %d", len(r.nm.sets))
	}

	for _, c := range []struct {
		p    []domain.Pause
		err  error
		want bool
	}{{nil, nil, false}, {[]domain.Pause{{Cluster: "c1"}}, nil, true}, {[]domain.Pause{{Cluster: domain.AllClusters}}, nil, true}, {[]domain.Pause{{Cluster: "c2"}}, nil, false}} {
		ps.p, ps.err = c.p, c.err
		if got, err := r.o.settings.Paused(context.Background(), "c1"); got != c.want || err != nil {
			t.Errorf("%+v: %t %v", c.p, got, err)
		}
	}
	ps.err = errors.New("database away")
	if _, err := r.o.settings.Paused(context.Background(), "c1"); err == nil {
		t.Error("an unreadable pause must be an error")
	}
}

func TestATenantsReviewSeesOnlyTheirCluster(t *testing.T) {
	for _, tenant := range []string{"", "acme"} {
		r := reviewRig(t)
		r.nm.clusters[0].TenantID = tenant
		fs := r.o.settings.(fixedSettings)
		fs.s.Policies = []domain.Policy{{Cluster: "c1", TenantOptIn: true}}
		r.o.settings = fs
		r.minutes(6)
		if len(r.agent.asked) != 1 || r.agent.only != (tenant != "") {
			t.Errorf("tenant %q: asked %d, only %t", tenant, len(r.agent.asked), r.agent.only)
		}
	}
}
