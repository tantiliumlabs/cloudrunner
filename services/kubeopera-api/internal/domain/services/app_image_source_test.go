package services_test

import (
	"context"
	"errors"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/services"
	pkgerrors "github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/pkg/errors"
)

// sourceRepo hands out copies, as the database does, and applies the filters
// these tests depend on.
type sourceRepo struct {
	*fakeAppRepository
}

func copyApp(a *models.App) *models.App {
	c := *a
	if a.Workload != nil {
		w := *a.Workload
		c.Workload = &w
	}
	return &c
}

func (r *sourceRepo) FindByID(_ context.Context, id, tenantID string) (*models.App, error) {
	a, ok := r.apps[id]
	if !ok || (tenantID != "" && a.TenantID != tenantID) {
		return nil, errors.New("app not found")
	}
	return copyApp(a), nil
}

func (r *sourceRepo) FindAll(_ context.Context, f ports.AppFilter) ([]*models.App, int, error) {
	out := []*models.App{}
	for _, a := range r.apps {
		src := ""
		if a.Workload != nil {
			src = a.Workload.SourceAppID
		}
		if (f.SourceAppID == "" || src == f.SourceAppID) && (!f.HasImageSource || src != "") && (f.TenantID == "" || a.TenantID == f.TenantID) {
			out = append(out, copyApp(a))
		}
	}
	return out, len(out), nil
}

func (r *sourceRepo) Update(_ context.Context, app *models.App, _ string) error {
	r.apps[app.ID] = copyApp(app)
	return nil
}

// crUpdates records what reaches git, and can fail.
type crUpdates struct {
	fakeKubeOperaAppClient
	images []string
	fail   bool
}

func (c *crUpdates) UpdateKubeOperaApp(_ context.Context, app *models.App) error {
	if c.fail {
		return errors.New("api server down")
	}
	c.images = append(c.images, app.Name+"="+app.Image)
	return nil
}

func sourceFixture() (*services.AppService, *sourceRepo, *crUpdates) {
	repo := &sourceRepo{&fakeAppRepository{apps: map[string]*models.App{
		"web":    {ID: "web", Name: "web", TenantID: "t1", CloudSpaceID: "cs1", TenantCRName: "dev", Status: models.AppStatusRunning, Image: "shop:v2"},
		"worker": {ID: "worker", Name: "worker", TenantID: "t1", CloudSpaceID: "cs1", TenantCRName: "dev", Status: models.AppStatusRunning, Kind: models.AppKindWorker, Image: "shop:v1", Workload: &models.Workload{SourceAppID: "web"}},
	}}}
	cr := &crUpdates{}
	return services.NewAppService(repo, nil, cr, nil, nil, nil, nil), repo, cr
}

func TestSyncMovesAFollowerToItsSourcesImage(t *testing.T) {
	svc, repo, cr := sourceFixture()
	svc.SyncImageSources(context.Background())
	if got := repo.apps["worker"].Image; got != "shop:v2" {
		t.Fatalf("worker image = %q, want shop:v2", got)
	}
	if len(cr.images) != 1 || cr.images[0] != "worker=shop:v2" {
		t.Fatalf("git updates = %v", cr.images)
	}
	// Already in step: nothing more reaches git.
	svc.SyncImageSources(context.Background())
	if len(cr.images) != 1 {
		t.Fatalf("second pass updated git again: %v", cr.images)
	}
}

func TestSyncLeavesAServiceThatTurnedItOff(t *testing.T) {
	svc, repo, cr := sourceFixture()
	off := false
	repo.apps["worker"].Workload.KeepInStep = &off
	svc.SyncImageSources(context.Background())
	if repo.apps["worker"].Image != "shop:v1" || len(cr.images) != 0 {
		t.Fatalf("image = %q, git updates = %v", repo.apps["worker"].Image, cr.images)
	}
}

func TestSyncCatchesUpAfterCreatingAndAfterFailure(t *testing.T) {
	svc, repo, cr := sourceFixture()
	repo.apps["worker"].Status = models.AppStatusCreating
	svc.SyncImageSources(context.Background())
	if repo.apps["worker"].Image != "shop:v1" {
		t.Fatal("moved an app that is still being created")
	}

	repo.apps["worker"].Status = models.AppStatusRunning
	cr.fail = true
	svc.SyncImageSources(context.Background())
	if len(cr.images) != 0 {
		t.Fatalf("git updates = %v", cr.images)
	}

	if repo.apps["worker"].Image != "shop:v1" {
		t.Fatalf("row says %q after git failed, so nothing would retry", repo.apps["worker"].Image)
	}

	cr.fail = false
	svc.SyncImageSources(context.Background())
	if len(cr.images) != 1 || cr.images[0] != "worker=shop:v2" {
		t.Fatalf("git updates = %v", cr.images)
	}
}

func TestAFollowersImageCanOnlyComeFromItsSource(t *testing.T) {
	svc, repo, _ := sourceFixture()
	repo.apps["worker"].Image = "shop:v2"

	_, err := svc.SetAppImage(context.Background(), "worker", "t1", "shop:hotfix")
	var appErr *pkgerrors.AppError
	if !errors.As(err, &appErr) || appErr.Code != "CONFLICT" {
		t.Fatalf("SetAppImage err = %v, want a conflict", err)
	}
	if repo.apps["worker"].Image != "shop:v2" {
		t.Fatal("image changed")
	}

	off := false
	repo.apps["worker"].Workload.KeepInStep = &off
	if _, err := svc.SetAppImage(context.Background(), "worker", "t1", "shop:hotfix"); err != nil {
		t.Fatalf("with keep in step off: %v", err)
	}
	if repo.apps["worker"].Image != "shop:hotfix" {
		t.Fatal("image not changed with keep in step off")
	}
}

func TestChangingASourcesImageIsNotRefused(t *testing.T) {
	svc, repo, _ := sourceFixture()
	if _, err := svc.SetAppImage(context.Background(), "web", "t1", "shop:v3"); err != nil {
		t.Fatal(err)
	}
	if repo.apps["web"].Image != "shop:v3" {
		t.Fatal("source image not changed")
	}
}

func TestImageSourceRules(t *testing.T) {
	svc, repo, _ := sourceFixture()
	repo.apps["prod-web"] = &models.App{ID: "prod-web", Name: "prod-web", TenantID: "t1", CloudSpaceID: "cs1", TenantCRName: "prod", Image: "shop:v9"}
	repo.apps["other"] = &models.App{ID: "other", Name: "other", TenantID: "t2", CloudSpaceID: "cs1", TenantCRName: "dev", Image: "theirs:v1"}
	here := &models.App{ID: "new", CloudSpaceID: "cs1", TenantCRName: "dev"}

	cases := []struct {
		name   string
		app    *models.App
		source string
		ok     bool
	}{
		{"same environment", here, "web", true},
		{"unpinned service in the same cloudspace", &models.App{CloudSpaceID: "cs1"}, "web", true},
		{"another environment", here, "prod-web", false},
		{"another tenant", here, "other", false},
		{"missing", here, "nope", false},
		{"itself", here, "new", false},
		{"a source that follows another app", here, "worker", false},
		{"a service others follow", repo.apps["web"], "prod-web", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := svc.ImageSourceFor(context.Background(), c.app, c.source, "t1")
			if c.ok != (err == nil) {
				t.Fatalf("err = %v, want ok = %v", err, c.ok)
			}
		})
	}
}

func TestApplyImageSourceMovesImageOnlyWhenStartingToFollow(t *testing.T) {
	svc, repo, _ := sourceFixture()
	on, off := true, false
	ctx := context.Background()

	// Already following: other edits don't touch the image here.
	app := copyApp(repo.apps["worker"])
	if err := svc.ApplyImageSource(ctx, app, &models.Workload{SourceAppID: "web", KeepInStep: &on, Command: []string{"./work"}}, "t1"); err != nil {
		t.Fatal(err)
	}
	if app.Image != "shop:v1" {
		t.Fatalf("image = %q", app.Image)
	}

	// Turned off: keeps what it runs.
	if err := svc.ApplyImageSource(ctx, app, &models.Workload{SourceAppID: "web", KeepInStep: &off}, "t1"); err != nil {
		t.Fatal(err)
	}
	if app.Image != "shop:v1" {
		t.Fatalf("image = %q", app.Image)
	}

	// Turned back on: moves straight away.
	if err := svc.ApplyImageSource(ctx, app, &models.Workload{SourceAppID: "web", KeepInStep: &on}, "t1"); err != nil {
		t.Fatal(err)
	}
	if app.Image != "shop:v2" || app.Source.Type != models.SourceTypeApp {
		t.Fatalf("image = %q, source type = %q", app.Image, app.Source.Type)
	}
}

func TestInheritImageSource(t *testing.T) {
	off := false
	previous := &models.Workload{SourceAppID: "web", KeepInStep: &off}

	omitted := &models.Workload{Command: []string{"./work"}}
	services.InheritImageSource(previous, omitted)
	if omitted.SourceAppID != "web" || omitted.KeepInStep == nil || *omitted.KeepInStep {
		t.Fatalf("omitted link lost: %+v", omitted)
	}

	switched := &models.Workload{SourceAppID: "api"}
	services.InheritImageSource(previous, switched)
	if switched.SourceAppID != "api" || switched.KeepInStep != nil {
		t.Fatalf("a new source shouldn't inherit the old setting: %+v", switched)
	}
}

func TestDeletingASourceUnlinksItsFollowers(t *testing.T) {
	svc, repo, _ := sourceFixture()
	if err := svc.DeleteApp(context.Background(), "web", "t1"); err != nil {
		t.Fatal(err)
	}
	w := repo.apps["worker"]
	if w.Workload.SourceAppID != "" || w.Workload.KeepInStep != nil || w.Source.Type != models.SourceTypeRegistry {
		t.Fatalf("still linked: %+v source %+v", w.Workload, w.Source)
	}
	if w.Image != "shop:v1" {
		t.Fatalf("image changed to %q", w.Image)
	}
}

func TestPrepareWorkloadSourceRules(t *testing.T) {
	off := false
	if _, err := services.PrepareWorkload(models.AppKindWorker, &models.Workload{KeepInStep: &off}); err == nil {
		t.Fatal("keep_in_step with no source should be refused")
	}
	w, err := services.PrepareWorkload(models.AppKindWorker, &models.Workload{SourceAppID: "web"})
	if err != nil {
		t.Fatal(err)
	}
	if w.KeepInStep == nil || !*w.KeepInStep {
		t.Fatalf("keep in step should default on: %+v", w)
	}
}
