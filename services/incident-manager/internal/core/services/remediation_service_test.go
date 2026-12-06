package services_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/ports"
	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/services"
)

// remRepo is fakeAppRepo plus incidents by ID, the timeline and fixes.
type remRepo struct {
	*fakeAppRepo
	fixes map[string]*domain.Remediation
}

func (f *remRepo) GetIncident(_ context.Context, id string) (*domain.Incident, error) {
	for _, inc := range f.incidents {
		if inc.ID == id {
			return inc, nil
		}
	}
	return nil, errors.New("not found")
}

func (f *remRepo) ListEvents(_ context.Context, incidentID string) ([]domain.IncidentEvent, error) {
	var out []domain.IncidentEvent
	for _, e := range f.events {
		if e.IncidentID == incidentID {
			out = append(out, *e)
		}
	}
	return out, nil
}

func (f *remRepo) SaveRemediation(_ context.Context, rm *domain.Remediation) (bool, error) {
	for _, o := range f.fixes {
		if o.IncidentID == rm.IncidentID && o.Kind == rm.Kind {
			return false, nil
		}
	}
	cp := *rm
	f.fixes[rm.ID] = &cp
	return true, nil
}

func (f *remRepo) UpdateRemediation(_ context.Context, rm *domain.Remediation, from domain.RemediationStatus) (bool, error) {
	cur, ok := f.fixes[rm.ID]
	if !ok || cur.Status != from {
		return false, nil
	}
	cp := *rm
	f.fixes[rm.ID] = &cp
	return true, nil
}

func (f *remRepo) GetRemediation(_ context.Context, id string) (*domain.Remediation, error) {
	rm, ok := f.fixes[id]
	if !ok {
		return nil, errors.New("not found")
	}
	cp := *rm
	return &cp, nil
}

func (f *remRepo) ListRemediations(_ context.Context, incidentID string) ([]domain.Remediation, error) {
	var out []domain.Remediation
	for rank := 0; rank < 5; rank++ {
		for _, rm := range f.fixes {
			if rm.IncidentID == incidentID && rm.Rank == rank {
				out = append(out, *rm)
			}
		}
	}
	return out, nil
}

func (f *remRepo) ListRemediationsByStatus(_ context.Context, status domain.RemediationStatus) ([]domain.Remediation, error) {
	var out []domain.Remediation
	for _, rm := range f.fixes {
		if rm.Status == status {
			out = append(out, *rm)
		}
	}
	return out, nil
}

type platformCall struct {
	op       string
	revision int
	limit    string
	actor    string
}

type fakePlatform struct {
	revs     *ports.AppRevisions
	health   *ports.AppHealth
	failNext bool
	calls    []platformCall
}

func (f *fakePlatform) ListRevisions(context.Context, string, string) (*ports.AppRevisions, error) {
	return f.revs, nil
}

func (f *fakePlatform) Rollback(_ context.Context, tenantID, _ string, revision int, actor ports.Actor, _, _ string) error {
	if f.failNext {
		f.failNext = false
		return errors.New("GitOps push failed")
	}
	f.calls = append(f.calls, platformCall{op: "rollback:" + tenantID, revision: revision, actor: actor.Email})
	return nil
}

func (f *fakePlatform) SetMemory(_ context.Context, _, _, limit, request string, actor ports.Actor, _, _ string) (string, string, error) {
	f.calls = append(f.calls, platformCall{op: "memory", limit: limit + "/" + request, actor: actor.Email})
	return "512Mi", "256Mi", nil
}

func (f *fakePlatform) Health(context.Context, string, string) (*ports.AppHealth, error) {
	return f.health, nil
}

type remFixture struct {
	svc      *services.RemediationService
	repo     *remRepo
	platform *fakePlatform
	inc      *domain.Incident
	now      time.Time
}

var maya = ports.Actor{ID: "u-1", Email: "maya@acme.test"}

func newRemFixture(t *testing.T) *remFixture {
	t.Helper()
	repo := &remRepo{fakeAppRepo: &fakeAppRepo{fakeRepo: &fakeRepo{}}, fixes: map[string]*domain.Remediation{}}
	inc := &domain.Incident{
		ID: "inc-1", Title: "mpayer is crashing", Status: domain.StatusOpen, AppID: "app-1", AppName: "mpayer",
		TenantID: "tenant-a", CreatedAt: signalAt,
		SummaryEvidence: []domain.Evidence{{Kind: "instance", Label: "mpayer-7d9 restarted 5 times", Ref: "pod/default/mpayer-7d9"}},
	}
	repo.incidents = append(repo.incidents, inc)
	repo.changes = []domain.AppChange{
		{EventID: "d-1", AppID: "app-1", AppName: "mpayer", Kind: "update", Image: "mpayer:v2", Version: "v2", ActorEmail: "maya@acme.test", OccurredAt: signalAt.Add(-10 * time.Minute)},
	}
	p := &fakePlatform{
		revs: &ports.AppRevisions{MemoryLimit: "512Mi", MemoryRequest: "256Mi", Replicas: 2, Revisions: []ports.AppRevision{
			{Revision: 4, Image: "mpayer:v2", IsCurrent: true, MemoryLimit: "512Mi", CreatedAt: signalAt.Add(-9 * time.Minute)},
			{Revision: 3, Image: "mpayer:v1", MemoryLimit: "512Mi", CreatedAt: signalAt.Add(-48 * time.Hour)},
			{Revision: 2, Image: "mpayer:v0", MemoryLimit: "256Mi", CreatedAt: signalAt.Add(-96 * time.Hour)},
		}},
		health: &ports.AppHealth{Healthy: true, Ready: 2, Desired: 2, Images: []string{"mpayer:v1"}},
	}
	f := &remFixture{repo: repo, platform: p, inc: inc, now: signalAt.Add(5 * time.Minute)}
	f.svc = services.NewRemediationService(repo, repo, repo, p, 10*time.Minute).WithClock(func() time.Time { return f.now })
	return f
}

func (f *remFixture) events(kind string) []string {
	var out []string
	for _, e := range f.repo.events {
		if e.EventType == kind {
			out = append(out, e.Message)
		}
	}
	return out
}

func (f *remFixture) list(t *testing.T) []domain.Remediation {
	t.Helper()
	fixes, err := f.svc.List(context.Background(), f.inc)
	if err != nil {
		t.Fatal(err)
	}
	return fixes
}

func TestProposesRollingBackTheDeployBeforeTheIncident(t *testing.T) {
	f := newRemFixture(t)
	fixes := f.list(t)
	if len(fixes) != 1 {
		t.Fatalf("want 1 fix, got %d", len(fixes))
	}
	rm := fixes[0]
	if rm.Kind != domain.RemediationRollback || rm.TargetRevision != 3 || rm.TargetImage != "mpayer:v1" || rm.Status != domain.RemediationProposed {
		t.Fatalf("fix = %+v", rm)
	}
	if rm.Title != "Roll mpayer back to v1" || !strings.Contains(rm.Rationale, "10 minutes after v2 was deployed by maya@acme.test") {
		t.Fatalf("title %q rationale %q", rm.Title, rm.Rationale)
	}
	br := rm.BlastRadius
	if len(br.AppsAffected) != 1 || !br.OtherAppsUntouched || br.Migrations != "unknown" || br.ResourceChange != "Same size as now" ||
		len(br.ChangesUndone) != 1 || br.ChangesUndone[0].Version != "v2" || br.ChangesUndone[0].ActorEmail != "maya@acme.test" {
		t.Fatalf("blast radius = %+v", br)
	}
	if len(rm.Evidence) != 2 || rm.Evidence[1].Ref != "change/d-1" {
		t.Fatalf("evidence = %+v", rm.Evidence)
	}
	// Listing again neither proposes nor announces it twice.
	if again := f.list(t); len(again) != 1 || len(f.events("fix_proposed")) != 1 {
		t.Fatalf("fixes=%d proposed events=%d", len(again), len(f.events("fix_proposed")))
	}
}

func TestNoRollbackWithoutARecentDeploy(t *testing.T) {
	f := newRemFixture(t)
	f.repo.changes[0].OccurredAt = signalAt.Add(-2 * time.Hour)
	if fixes := f.list(t); len(fixes) != 0 {
		t.Fatalf("want no fix, got %+v", fixes)
	}
}

func TestNoRollbackWhenTheImageDidNotChange(t *testing.T) {
	f := newRemFixture(t)
	// A config change: the version before the deploy runs the same image.
	f.platform.revs.Revisions[1].Image = f.platform.revs.Revisions[0].Image
	if fixes := f.list(t); len(fixes) != 0 {
		t.Fatalf("want no fix, got %+v", fixes)
	}
}

func TestOutOfMemoryAlsoProposesMoreMemory(t *testing.T) {
	f := newRemFixture(t)
	_ = f.repo.AppendEvent(context.Background(), &domain.IncidentEvent{
		IncidentID: "inc-1", EventType: "signal", Metadata: map[string]interface{}{"kind": "oom_killed"},
	})
	fixes := f.list(t)
	if len(fixes) != 2 || fixes[0].Kind != domain.RemediationRollback || fixes[1].Kind != domain.RemediationRaiseMemory {
		t.Fatalf("fixes = %+v", fixes)
	}
	mem := fixes[1]
	if mem.MemoryLimit != "1Gi" || mem.BlastRadius.ResourceChange != "Memory limit 512Mi → 1Gi" || mem.BlastRadius.Migrations != "none" {
		t.Fatalf("memory fix = %+v", mem)
	}
}

func TestApproveRollsBackAsTheApproverAndVerifies(t *testing.T) {
	f := newRemFixture(t)
	rm := f.list(t)[0]
	ctx := context.Background()

	got, err := f.svc.Approve(ctx, f.inc, rm.ID, maya, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != domain.RemediationVerifying || got.FromRevision != 4 || got.FromImage != "mpayer:v2" || got.DecidedBy != "maya@acme.test" {
		t.Fatalf("after approve: %+v", got)
	}
	if len(f.platform.calls) != 1 || f.platform.calls[0] != (platformCall{op: "rollback:tenant-a", revision: 3, actor: "maya@acme.test"}) {
		t.Fatalf("platform calls = %+v", f.platform.calls)
	}
	if _, err := f.svc.Approve(ctx, f.inc, rm.ID, maya, nil); !errors.Is(err, services.ErrRemediationState) {
		t.Fatalf("second approve: %v", err)
	}

	// Rolling out: a ready copy still runs v2, so it isn't verified yet.
	f.platform.health = &ports.AppHealth{Healthy: true, Ready: 2, Desired: 2, Images: []string{"mpayer:v1", "mpayer:v2"}}
	f.svc.VerifyAll(ctx)
	f.platform.health = &ports.AppHealth{Healthy: true, Ready: 2, Desired: 2, Images: []string{"mpayer:v1"}}
	for i := 0; i < 2; i++ {
		f.now = f.now.Add(30 * time.Second)
		f.svc.VerifyAll(ctx)
	}
	if st := f.repo.fixes[rm.ID].Status; st != domain.RemediationVerifying {
		t.Fatalf("verified after only 2 good checks: %s", st)
	}
	f.now = f.now.Add(30 * time.Second)
	f.svc.VerifyAll(ctx)
	if st := f.repo.fixes[rm.ID]; st.Status != domain.RemediationSucceeded || len(st.Checks) != 4 || st.Checks[0].RolledOut {
		t.Fatalf("after 3 good checks: status=%s checks=%+v", st.Status, st.Checks)
	}
	if v := f.events("verification"); len(v) != 1 || !strings.HasPrefix(v[0], "Fix verified: mpayer is healthy again") {
		t.Fatalf("verification events = %q", v)
	}
	if a := f.events("fix_approved"); len(a) != 1 || a[0] != "maya@acme.test approved: Roll mpayer back to v1" {
		t.Fatalf("approved events = %q", a)
	}
}

func TestUnverifiedFixFailsAfterTheWindowAndCanBeUndone(t *testing.T) {
	f := newRemFixture(t)
	rm := f.list(t)[0]
	ctx := context.Background()
	if _, err := f.svc.Approve(ctx, f.inc, rm.ID, maya, nil); err != nil {
		t.Fatal(err)
	}
	f.platform.health = &ports.AppHealth{Summary: "mpayer keeps crashing", Ready: 0, Desired: 2, Images: []string{}}
	f.now = f.now.Add(11 * time.Minute)
	f.svc.VerifyAll(ctx)
	if st := f.repo.fixes[rm.ID].Status; st != domain.RemediationFailed {
		t.Fatalf("status = %s", st)
	}
	if v := f.events("verification"); len(v) != 1 || !strings.Contains(v[0], "after 10 minutes, mpayer is still not healthy (mpayer keeps crashing)") {
		t.Fatalf("verification events = %q", v)
	}

	got, err := f.svc.Undo(ctx, f.inc, rm.ID, maya, "made it worse")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != domain.RemediationUndone || got.UndoneBy != "maya@acme.test" {
		t.Fatalf("after undo: %+v", got)
	}
	if last := f.platform.calls[len(f.platform.calls)-1]; last.op != "rollback:tenant-a" || last.revision != 4 {
		t.Fatalf("undo went to %+v", last)
	}
	if u := f.events("undo"); len(u) != 1 || u[0] != "maya@acme.test undid: Roll mpayer back to v1. mpayer is back on v2" {
		t.Fatalf("undo events = %q", u)
	}
	if _, err := f.svc.Undo(ctx, f.inc, rm.ID, maya, ""); !errors.Is(err, services.ErrRemediationState) {
		t.Fatalf("second undo: %v", err)
	}
}

func TestApproveCanPickAnotherEarlierVersion(t *testing.T) {
	f := newRemFixture(t)
	rm := f.list(t)[0]
	ctx := context.Background()
	for _, bad := range []int{4, 9} { // the current one, and one that doesn't exist
		if _, err := f.svc.Approve(ctx, f.inc, rm.ID, maya, &services.Edits{TargetRevision: bad}); !errors.Is(err, services.ErrInvalidEdit) {
			t.Fatalf("revision %d: err = %v", bad, err)
		}
	}
	got, err := f.svc.Approve(ctx, f.inc, rm.ID, maya, &services.Edits{TargetRevision: 2})
	if err != nil {
		t.Fatal(err)
	}
	if got.TargetRevision != 2 || got.TargetImage != "mpayer:v0" || got.Title != "Roll mpayer back to v0" || f.platform.calls[0].revision != 2 {
		t.Fatalf("after edit: %+v calls=%+v", got, f.platform.calls)
	}
}

func TestFailedApplyChangesNothingAndCannotBeUndone(t *testing.T) {
	f := newRemFixture(t)
	rm := f.list(t)[0]
	ctx := context.Background()
	f.platform.failNext = true
	got, err := f.svc.Approve(ctx, f.inc, rm.ID, maya, nil)
	if !errors.Is(err, services.ErrApplyFailed) || got == nil || got.Status != domain.RemediationFailed || got.AppliedAt != nil {
		t.Fatalf("got=%+v err=%v", got, err)
	}
	if _, err := f.svc.Undo(ctx, f.inc, rm.ID, maya, ""); !errors.Is(err, services.ErrRemediationState) {
		t.Fatalf("undo of a fix never applied: %v", err)
	}
}

func TestOnlyOneFixRunsAtATime(t *testing.T) {
	f := newRemFixture(t)
	_ = f.repo.AppendEvent(context.Background(), &domain.IncidentEvent{
		IncidentID: "inc-1", EventType: "signal", Metadata: map[string]interface{}{"kind": "oom_killed"},
	})
	fixes := f.list(t)
	ctx := context.Background()
	if _, err := f.svc.Approve(ctx, f.inc, fixes[0].ID, maya, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Approve(ctx, f.inc, fixes[1].ID, maya, nil); !errors.Is(err, services.ErrRemediationState) {
		t.Fatalf("second fix while the first is verifying: %v", err)
	}
}

func TestMemoryFixUndoRestoresThePreviousSize(t *testing.T) {
	f := newRemFixture(t)
	f.repo.changes = nil // no deploy, so only the memory fix
	_ = f.repo.AppendEvent(context.Background(), &domain.IncidentEvent{
		IncidentID: "inc-1", EventType: "signal", Metadata: map[string]interface{}{"kind": "oom_killed"},
	})
	rm := f.list(t)[0]
	ctx := context.Background()
	got, err := f.svc.Approve(ctx, f.inc, rm.ID, maya, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.FromMemoryLimit != "512Mi" || f.platform.calls[0].limit != "1Gi/" {
		t.Fatalf("approve: %+v calls=%+v", got, f.platform.calls)
	}
	if _, err := f.svc.Undo(ctx, f.inc, rm.ID, maya, ""); err != nil {
		t.Fatal(err)
	}
	if last := f.platform.calls[len(f.platform.calls)-1]; last.op != "memory" || last.limit != "512Mi/256Mi" {
		t.Fatalf("undo: %+v", last)
	}
}

func TestRejectRecordsTheReason(t *testing.T) {
	f := newRemFixture(t)
	rm := f.list(t)[0]
	ctx := context.Background()
	if _, err := f.svc.Reject(ctx, f.inc, rm.ID, maya, "v2 has the payments fix"); err != nil {
		t.Fatal(err)
	}
	if r := f.events("fix_rejected"); len(r) != 1 || r[0] != "maya@acme.test rejected: Roll mpayer back to v1 (v2 has the payments fix)" {
		t.Fatalf("rejected events = %q", r)
	}
	if _, err := f.svc.Approve(ctx, f.inc, rm.ID, maya, nil); !errors.Is(err, services.ErrRemediationState) {
		t.Fatalf("approve after reject: %v", err)
	}
	other := &domain.Incident{ID: "inc-2", AppID: "app-1", TenantID: "tenant-a"}
	if _, err := f.svc.Reject(ctx, other, rm.ID, maya, ""); !errors.Is(err, services.ErrRemediationNotFound) {
		t.Fatalf("fix used through another incident: %v", err)
	}
}
