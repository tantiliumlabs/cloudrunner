package services_test

import (
	"context"
	"strings"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/services"
)

// batchK8s embeds the port; only the status reads and the Deployment
// actions are real, and each records that it was called.
type batchK8s struct {
	ports.KubernetesService
	calls       []string
	jobRevision string
}

func (f *batchK8s) GetDeployment(context.Context, string, string, string, string) (*models.App, error) {
	f.calls = append(f.calls, "deployment")
	return &models.App{Status: models.AppStatusRunning, Health: models.HealthHealthy}, nil
}

func (f *batchK8s) GetCronJobStatus(context.Context, string, string, string, string) (*models.App, error) {
	f.calls = append(f.calls, "cronjob")
	return &models.App{Status: models.AppStatusScheduled, Health: models.HealthHealthy}, nil
}

func (f *batchK8s) GetJobStatus(context.Context, string, string, string, string) (*models.App, error) {
	f.calls = append(f.calls, "job")
	return &models.App{Status: models.AppStatusSucceeded, Health: models.HealthHealthy, LiveRevision: f.jobRevision}, nil
}

func (f *batchK8s) ScaleDeployment(context.Context, string, string, string, string, int32) error {
	f.calls = append(f.calls, "scale")
	return nil
}

func (f *batchK8s) RestartDeployment(context.Context, string, string, string, string) error {
	f.calls = append(f.calls, "restart")
	return nil
}

func TestStatusSyncReadsTheKindsObject(t *testing.T) {
	for kind, want := range map[models.AppKind]struct {
		call   string
		status models.AppStatus
	}{
		"":                        {"deployment", models.AppStatusRunning},
		models.AppKindWorker:      {"deployment", models.AppStatusRunning},
		models.AppKindCron:        {"cronjob", models.AppStatusScheduled},
		models.AppKindJob:         {"cronjob", models.AppStatusScheduled},
		models.AppKindJobOnDeploy: {"job", models.AppStatusSucceeded},
	} {
		repo := &fakeAppRepository{apps: map[string]*models.App{
			"app-1": {ID: "app-1", Name: "report", Kind: kind, Status: models.AppStatusCreating},
		}}
		k8s := &batchK8s{jobRevision: models.WorkloadRevision(repo.apps["app-1"])}
		app, err := services.NewAppService(repo, k8s, nil, nil, nil, nil, nil).GetApp(context.Background(), "app-1", "")
		if err != nil {
			t.Fatal(err)
		}
		if len(k8s.calls) != 1 || k8s.calls[0] != want.call || app.Status != want.status {
			t.Errorf("kind %q: calls %v, status %s", kind, k8s.calls, app.Status)
		}
	}
}

func TestDeploymentActionsRefuseJobs(t *testing.T) {
	for _, kind := range []models.AppKind{models.AppKindCron, models.AppKindJob, models.AppKindJobOnDeploy} {
		repo := &fakeAppRepository{apps: map[string]*models.App{"app-1": {ID: "app-1", Name: "report", Kind: kind}}}
		k8s := &batchK8s{}
		svc := services.NewAppService(repo, k8s, nil, nil, nil, nil, nil)
		if err := svc.ScaleApp(context.Background(), "app-1", 0, ""); err == nil || !strings.Contains(err.Error(), "pause the schedule") {
			t.Errorf("%s scale: %v", kind, err)
		}
		if err := svc.RestartApp(context.Background(), "app-1", ""); err == nil {
			t.Errorf("%s restart allowed", kind)
		}
		if len(k8s.calls) != 0 {
			t.Errorf("%s: reached kubernetes: %v", kind, k8s.calls)
		}
	}

	repo := &fakeAppRepository{apps: map[string]*models.App{"app-1": {ID: "app-1", Name: "consumer", Kind: models.AppKindWorker}}}
	k8s := &batchK8s{}
	if err := services.NewAppService(repo, k8s, nil, nil, nil, nil, nil).ScaleApp(context.Background(), "app-1", 3, ""); err != nil || k8s.calls[0] != "scale" {
		t.Fatalf("worker scale: %v %v", err, k8s.calls)
	}
}

// A Job built from an older spec must not report the old run's result as
// this release's.
func TestStatusSyncDoesNotReportAnOlderJobsResult(t *testing.T) {
	stored := &models.App{ID: "app-1", Name: "migrate", Kind: models.AppKindJobOnDeploy, Image: "busybox:1", Status: models.AppStatusSucceeded,
		Workload: &models.Workload{Command: []string{"echo", "two"}}}
	repo := &fakeAppRepository{apps: map[string]*models.App{"app-1": stored}}
	previous := *stored
	previous.Workload = &models.Workload{Command: []string{"echo", "one"}}

	k8s := &batchK8s{jobRevision: models.WorkloadRevision(&previous)}
	app, err := services.NewAppService(repo, k8s, nil, nil, nil, nil, nil).GetApp(context.Background(), "app-1", "")
	if err != nil || app.Status != models.AppStatusDeploying {
		t.Fatalf("older Job: %s %v", app.Status, err)
	}

	k8s.jobRevision = models.WorkloadRevision(stored)
	app, err = services.NewAppService(repo, k8s, nil, nil, nil, nil, nil).GetApp(context.Background(), "app-1", "")
	if err != nil || app.Status != models.AppStatusSucceeded {
		t.Fatalf("current Job: %s %v", app.Status, err)
	}
}
