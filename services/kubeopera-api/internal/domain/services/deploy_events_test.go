package services_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/services"
)

type fakeDeployEvents struct {
	recorded []*models.DeployEvent
	failWith error
}

func (f *fakeDeployEvents) Record(_ context.Context, e *models.DeployEvent) error {
	if f.failWith != nil {
		return f.failWith
	}
	e.CreatedAt = time.Now()
	f.recorded = append(f.recorded, e)
	return nil
}

func (f *fakeDeployEvents) List(_ context.Context, filter ports.DeployEventFilter) ([]*models.DeployEvent, error) {
	out := []*models.DeployEvent{}
	for i := len(f.recorded) - 1; i >= 0; i-- {
		e := f.recorded[i]
		if (filter.TenantID == "" || e.TenantID == filter.TenantID) && (filter.AppID == "" || e.AppID == filter.AppID) {
			out = append(out, e)
		}
	}
	return out, nil
}

func (f *fakeDeployEvents) Summarize(context.Context, ports.DeployEventFilter) (models.DeploySummary, error) {
	return models.DeploySummary{}, nil
}

func (f *fakeDeployEvents) LatestByApp(_ context.Context, tenantID string, appIDs []string) (map[string]*models.DeployEvent, error) {
	out := map[string]*models.DeployEvent{}
	for _, e := range f.recorded {
		if tenantID == "" || e.TenantID == tenantID {
			out[e.AppID] = e
		}
	}
	return out, nil
}

// listingAppRepository adds a working FindAll to the tenant-scoping fake.
type listingAppRepository struct {
	*fakeAppRepository
}

func (f *listingAppRepository) FindAll(_ context.Context, filter ports.AppFilter) ([]*models.App, int, error) {
	out := []*models.App{}
	for _, a := range f.apps {
		if (filter.TenantID == "" || a.TenantID == filter.TenantID) && (filter.CloudSpaceID == "" || a.CloudSpaceID == filter.CloudSpaceID) {
			out = append(out, a)
		}
	}
	return out, len(out), nil
}

func deployFixture(events *fakeDeployEvents) (*services.AppService, *listingAppRepository) {
	repo := &listingAppRepository{&fakeAppRepository{apps: map[string]*models.App{
		"app-1": {ID: "app-1", Name: "api", TenantID: "tenant-a", CloudSpaceID: "cs-1", Status: models.AppStatusRunning, Image: "api:v1.41"},
	}}}
	svc := services.NewAppService(repo, nil, nil, nil, nil, nil, nil)
	if events != nil {
		svc.WithDeployEvents(events)
	}
	return svc, repo
}

var maya = models.Actor{Kind: models.ActorUser, ID: "user-1", Email: "maya@acme.test"}

func TestUpdateRecordsActorAndKind(t *testing.T) {
	events := &fakeDeployEvents{}
	svc, repo := deployFixture(events)
	ctx := models.WithActor(context.Background(), maya)

	app := *repo.apps["app-1"]
	app.Image = "api:v1.42"
	if err := svc.UpdateApp(ctx, &app, "tenant-a"); err != nil {
		t.Fatal(err)
	}
	if len(events.recorded) != 1 {
		t.Fatalf("want 1 event, got %d", len(events.recorded))
	}
	e := events.recorded[0]
	if e.Kind != models.DeployKindUpdate || e.ActorEmail != "maya@acme.test" || e.ActorKind != models.ActorUser ||
		e.Image != "api:v1.42" || e.TenantID != "tenant-a" || e.CloudSpaceID != "cs-1" {
		t.Fatalf("unexpected event %+v", e)
	}
}

func TestRollbackLabelIsRecorded(t *testing.T) {
	events := &fakeDeployEvents{}
	svc, repo := deployFixture(events)
	ctx := models.WithDeployKind(models.WithActor(context.Background(), maya), models.DeployKindRollback, map[string]any{"to_revision": 3})

	app := *repo.apps["app-1"]
	if err := svc.UpdateApp(ctx, &app, "tenant-a"); err != nil {
		t.Fatal(err)
	}
	e := events.recorded[0]
	if e.Kind != models.DeployKindRollback || e.Detail["to_revision"] != 3 {
		t.Fatalf("rollback not labelled: %+v", e)
	}
}

func TestScaleAndImageAreRecorded(t *testing.T) {
	events := &fakeDeployEvents{}
	svc, _ := deployFixture(events)
	ci := models.WithActor(context.Background(), models.Actor{Kind: models.ActorCI, ID: "run-9"})

	if err := svc.ScaleApp(context.Background(), "app-1", 4, "tenant-a"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetAppImage(ci, "app-1", "tenant-a", "api:v1.43"); err != nil {
		t.Fatal(err)
	}
	if len(events.recorded) != 2 {
		t.Fatalf("want 2 events, got %d", len(events.recorded))
	}
	scale, image := events.recorded[0], events.recorded[1]
	if scale.Kind != models.DeployKindScale || scale.Detail["replicas"] != 4 || scale.ActorKind != models.ActorSystem {
		t.Fatalf("unexpected scale event %+v", scale)
	}
	if image.Kind != models.DeployKindImage || image.ActorKind != models.ActorCI || image.ActorID != "run-9" || image.Image != "api:v1.43" {
		t.Fatalf("unexpected image event %+v", image)
	}
}

func TestRecordingFailureNeverFailsTheChange(t *testing.T) {
	svc, repo := deployFixture(&fakeDeployEvents{failWith: errors.New("db down")})
	app := *repo.apps["app-1"]
	app.Image = "api:v1.42"
	if err := svc.UpdateApp(context.Background(), &app, "tenant-a"); err != nil {
		t.Fatalf("an attribution failure must not fail the update: %v", err)
	}
	if repo.apps["app-1"].Image != "api:v1.42" {
		t.Fatal("the update itself must still apply")
	}
}

func TestWithoutRecorderNothingChanges(t *testing.T) {
	svc, repo := deployFixture(nil)
	app := *repo.apps["app-1"]
	if err := svc.UpdateApp(context.Background(), &app, "tenant-a"); err != nil {
		t.Fatal(err)
	}
	events, err := svc.ListDeployEvents(context.Background(), ports.DeployEventFilter{TenantID: "tenant-a"})
	if err != nil || len(events) != 0 {
		t.Fatalf("want an empty list without a recorder, got %v %v", events, err)
	}
}

func TestSummaryAndEventsAreTenantScoped(t *testing.T) {
	events := &fakeDeployEvents{}
	svc, repo := deployFixture(events)
	repo.apps["app-2"] = &models.App{ID: "app-2", Name: "other", TenantID: "tenant-b", CloudSpaceID: "cs-9", Status: models.AppStatusRunning}
	ctx := models.WithActor(context.Background(), maya)
	app := *repo.apps["app-1"]
	if err := svc.UpdateApp(ctx, &app, "tenant-a"); err != nil {
		t.Fatal(err)
	}

	summary, err := svc.AppSummaries(context.Background(), ports.AppFilter{TenantID: "tenant-a"})
	if err != nil {
		t.Fatal(err)
	}
	if len(summary) != 1 || summary[0].ID != "app-1" || summary[0].LastDeploy == nil || summary[0].LastDeploy.ActorEmail != "maya@acme.test" {
		t.Fatalf("unexpected summary %+v", summary)
	}
	if want := models.DefaultAppDomain(repo.apps["app-1"]); summary[0].Host != want || summary[0].Host == "" {
		t.Fatalf("host %q, want %q", summary[0].Host, want)
	}

	if _, err := svc.ListDeployEvents(context.Background(), ports.DeployEventFilter{TenantID: "tenant-b", AppID: "app-1"}); err == nil {
		t.Fatal("another tenant must not read app-1's events")
	}
}

type fakePublisher struct {
	published []*models.DeployEvent
}

func (f *fakePublisher) PublishDeployed(_ context.Context, e *models.DeployEvent) {
	f.published = append(f.published, e)
}

func TestDeletingAnAppIsPublishedAndStored(t *testing.T) {
	events, pub := &fakeDeployEvents{}, &fakePublisher{}
	svc, repo := deployFixture(events)
	svc.WithDeployEventPublisher(pub)
	before := len(events.recorded)

	if err := svc.DeleteApp(models.WithActor(context.Background(), maya), "app-1", "tenant-a"); err != nil {
		t.Fatal(err)
	}
	if _, exists := repo.apps["app-1"]; exists {
		t.Fatal("app not deleted")
	}
	if len(pub.published) != 1 {
		t.Fatalf("published %d events", len(pub.published))
	}
	e := pub.published[0]
	if e.Kind != models.DeployKindDelete || e.AppID != "app-1" || e.TenantID != "tenant-a" || e.ActorEmail != "maya@acme.test" {
		t.Fatalf("event: %+v", e)
	}
	if len(events.recorded) != before+1 {
		t.Fatalf("want the removal in the audit trail, got %d new events", len(events.recorded)-before)
	}
	if stored := events.recorded[len(events.recorded)-1]; stored.Kind != models.DeployKindDelete || stored.ID != e.ID || stored.ActorEmail != "maya@acme.test" {
		t.Fatalf("stored event: %+v", stored)
	}
}

func TestPublishedEventMatchesTheStoredOne(t *testing.T) {
	events, pub := &fakeDeployEvents{}, &fakePublisher{}
	svc, repo := deployFixture(events)
	svc.WithDeployEventPublisher(pub)
	ctx := models.WithDeployKind(models.WithActor(context.Background(), maya), models.DeployKindRollback, nil)

	app := *repo.apps["app-1"]
	if err := svc.UpdateApp(ctx, &app, "tenant-a"); err != nil {
		t.Fatal(err)
	}
	if len(pub.published) != 1 || len(events.recorded) != 1 {
		t.Fatalf("want one stored and one published event, got %d/%d", len(events.recorded), len(pub.published))
	}
	if pub.published[0].ID == "" || pub.published[0].ID != events.recorded[0].ID || pub.published[0].Kind != models.DeployKindRollback {
		t.Fatalf("bus and feed must carry the same event: %+v vs %+v", pub.published[0], events.recorded[0])
	}
}

func TestPublishesEvenWhenStoringFails(t *testing.T) {
	pub := &fakePublisher{}
	svc, repo := deployFixture(&fakeDeployEvents{failWith: errors.New("db down")})
	svc.WithDeployEventPublisher(pub)
	app := *repo.apps["app-1"]
	if err := svc.UpdateApp(context.Background(), &app, "tenant-a"); err != nil {
		t.Fatal(err)
	}
	if len(pub.published) != 1 {
		t.Fatal("the bus is an independent channel and must still get the event")
	}
}

func TestPublisherWorksWithoutARepository(t *testing.T) {
	pub := &fakePublisher{}
	svc, _ := deployFixture(nil)
	svc.WithDeployEventPublisher(pub)
	if err := svc.ScaleApp(context.Background(), "app-1", 2, "tenant-a"); err != nil {
		t.Fatal(err)
	}
	if len(pub.published) != 1 || pub.published[0].Kind != models.DeployKindScale {
		t.Fatalf("unexpected publishes: %+v", pub.published)
	}
}

func TestAppSummaries_BackgroundServicesHaveNoAddress(t *testing.T) {
	svc, repo := deployFixture(&fakeDeployEvents{})
	repo.apps["app-1"].Kind = models.AppKindWorker

	summary, err := svc.AppSummaries(context.Background(), ports.AppFilter{TenantID: "tenant-a"})
	if err != nil {
		t.Fatal(err)
	}
	if len(summary) != 1 || summary[0].Kind != models.AppKindWorker || summary[0].Host != "" {
		t.Fatalf("summary: %+v", summary)
	}
}
