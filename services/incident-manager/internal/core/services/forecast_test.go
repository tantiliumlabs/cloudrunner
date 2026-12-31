package services_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/ports"
	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/services"
)

type fakeAgents struct {
	res   ports.InvestigationResult
	err   error
	asked []ports.Investigation
}

func (f *fakeAgents) Investigate(_ context.Context, in ports.Investigation) (ports.InvestigationResult, error) {
	f.asked = append(f.asked, in)
	return f.res, f.err
}

func forecastSignal() services.AppSignal {
	s := crashSignal("sig-f", "high")
	s.Kind, s.Summary = "alert_memory_forecast", "mpayer will run out of memory in about 14 minutes."
	return s
}

func TestForecastStartsAnInvestigation(t *testing.T) {
	svc, repo := newAppSignalServiceForTest()
	agents := &fakeAgents{res: ports.InvestigationResult{Status: "started", RunID: "run-1"}}
	svc.WithAgents(agents)
	if err := svc.ProcessSignal(context.Background(), forecastSignal()); err != nil {
		t.Fatal(err)
	}
	inc := repo.incidents[0]
	if inc.Title != "mpayer is going to run out of memory" || inc.Category != domain.CategoryPerformance {
		t.Fatalf("incident %+v", inc)
	}
	if len(agents.asked) != 1 || agents.asked[0].Namespace != "vcluster-acme" || agents.asked[0].AppName != "mpayer" || !strings.Contains(agents.asked[0].Message, "14 minutes") {
		t.Fatalf("asked %+v", agents.asked)
	}
	if ev := eventsOfType(repo, "investigation"); len(ev) != 1 || ev[0].Metadata["run_id"] != "run-1" {
		t.Fatalf("events %+v", ev)
	}
}

func TestAnIncidentStandsWithoutItsInvestigation(t *testing.T) {
	for _, a := range []*fakeAgents{{err: errors.New("down")}, {res: ports.InvestigationResult{Status: "already_active"}}} {
		svc, repo := newAppSignalServiceForTest()
		if err := svc.WithAgents(a).ProcessSignal(context.Background(), forecastSignal()); err != nil {
			t.Fatal(err)
		}
		if len(repo.incidents) != 1 || len(eventsOfType(repo, "investigation")) != 0 {
			t.Fatalf("incidents %d events %+v", len(repo.incidents), repo.events)
		}
	}
}

func TestOnlyForecastsAreInvestigated(t *testing.T) {
	svc, _ := newAppSignalServiceForTest()
	agents := &fakeAgents{}
	_ = svc.WithAgents(agents).ProcessSignal(context.Background(), crashSignal("sig-1", "high"))
	if len(agents.asked) != 0 {
		t.Fatalf("asked %+v", agents.asked)
	}
}

func TestForecastFixDoesNotClaimAFailure(t *testing.T) {
	f := newRemFixture(t)
	_ = f.repo.AppendEvent(context.Background(), &domain.IncidentEvent{
		IncidentID: "inc-1", EventType: "signal", Metadata: map[string]interface{}{"kind": "alert_memory_forecast"},
	})
	fixes := f.list(t)
	if len(fixes) != 1 || !strings.Contains(fixes[0].Rationale, "hasn't failed yet") || strings.Contains(fixes[0].Rationale, "started failing") {
		t.Fatalf("fixes %+v", fixes)
	}
}

func TestARollbackMadeElsewhereWithdrawsTheProposal(t *testing.T) {
	f := newRemFixture(t)
	f.list(t)
	f.platform.revs.Revisions = append([]ports.AppRevision{{Revision: 5, Image: "mpayer:v1", IsCurrent: true}}, f.platform.revs.Revisions...)
	f.platform.revs.Revisions[1].IsCurrent = false
	fixes := f.list(t)
	if len(fixes) != 1 || fixes[0].Status != domain.RemediationRejected || fixes[0].Reason != "mpayer already runs v1" {
		t.Fatalf("fixes %+v", fixes)
	}
	f.list(t)
	if n := len(f.events("fix_rejected")); n != 1 {
		t.Fatalf("%d events", n)
	}
}
