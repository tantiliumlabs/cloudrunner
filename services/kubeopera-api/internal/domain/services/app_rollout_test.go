package services_test

import (
	"context"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/services"
)

type statusCRClient struct {
	fakeKubeOperaAppClient
	status *ports.KubeOperaAppStatus
}

func (f *statusCRClient) GetKubeOperaAppStatus(ctx context.Context, name, namespace, appID string) (*ports.KubeOperaAppStatus, error) {
	return f.status, nil
}

// rolloutK8s implements only GetRolloutStatus; any other call panics on the
// nil embedded interface, which would flag ImageRolloutStatus reaching for
// something it shouldn't.
type rolloutK8s struct {
	ports.KubernetesService
	rollout *ports.RolloutStatus
}

func (f *rolloutK8s) GetRolloutStatus(ctx context.Context, cloudSpaceID, tenantCRName, namespace, name string) (*ports.RolloutStatus, error) {
	return f.rollout, nil
}

const (
	oldImage = "registry.example.com:5000/tenant-a/web:v1"
	newImage = "registry.example.com:5000/tenant-a/web:v2"
)

func rolloutFixture(cr *ports.KubeOperaAppStatus, rs *ports.RolloutStatus) *services.AppService {
	repo := &fakeAppRepository{apps: map[string]*models.App{
		"app-1": {ID: "app-1", Name: "web", Namespace: "web", TenantID: "tenant-a", Status: models.AppStatusRunning},
	}}
	return services.NewAppService(repo, &rolloutK8s{rollout: rs}, &statusCRClient{status: cr}, nil, nil, nil, nil)
}

func completeRollout(image string) *ports.RolloutStatus {
	return &ports.RolloutStatus{
		Image: image, Generation: 4, ObservedGeneration: 4,
		DesiredReplicas: 2, TotalReplicas: 2, UpdatedReplicas: 2, AvailableReplicas: 2,
	}
}

func TestImageRolloutStatus(t *testing.T) {
	readyCR := &ports.KubeOperaAppStatus{Phase: "Ready", Generation: 7, ObservedGeneration: 7, SpecImage: newImage, Image: newImage}

	tests := []struct {
		name      string
		cr        *ports.KubeOperaAppStatus
		rollout   *ports.RolloutStatus
		wantPhase string
	}{
		{
			// The previous generation's Ready must not count as this image's.
			name:      "CR ready but for an older generation",
			cr:        &ports.KubeOperaAppStatus{Phase: "Ready", Generation: 7, ObservedGeneration: 6, SpecImage: newImage, Image: oldImage},
			rollout:   completeRollout(oldImage),
			wantPhase: services.RolloutPhaseSyncing,
		},
		{
			name:      "app-controller still pushing",
			cr:        &ports.KubeOperaAppStatus{Phase: "Syncing", Generation: 7, ObservedGeneration: 7, SpecImage: newImage},
			rollout:   completeRollout(newImage),
			wantPhase: services.RolloutPhaseSyncing,
		},
		{
			name:      "a newer image replaced ours",
			cr:        &ports.KubeOperaAppStatus{Phase: "Ready", Generation: 8, ObservedGeneration: 8, SpecImage: "registry.example.com:5000/tenant-a/web:v3"},
			rollout:   completeRollout(newImage),
			wantPhase: services.RolloutPhaseSuperseded,
		},
		{
			name:      "Flux hasn't created the Deployment yet",
			cr:        readyCR,
			rollout:   nil,
			wantPhase: services.RolloutPhaseProgressing,
		},
		{
			// Old pods all healthy and Ready -- exactly the case the old
			// GetDeployStatus would have reported as ready.
			name:      "Flux hasn't applied the new image yet",
			cr:        readyCR,
			rollout:   completeRollout(oldImage),
			wantPhase: services.RolloutPhaseProgressing,
		},
		{
			name: "old ReplicaSet pods still present",
			cr:   readyCR,
			rollout: &ports.RolloutStatus{
				Image: newImage, Generation: 5, ObservedGeneration: 5,
				DesiredReplicas: 2, TotalReplicas: 3, UpdatedReplicas: 2, AvailableReplicas: 2,
			},
			wantPhase: services.RolloutPhaseProgressing,
		},
		{
			name: "Deployment controller hasn't observed the new spec",
			cr:   readyCR,
			rollout: &ports.RolloutStatus{
				Image: newImage, Generation: 5, ObservedGeneration: 4,
				DesiredReplicas: 2, TotalReplicas: 2, UpdatedReplicas: 2, AvailableReplicas: 2,
			},
			wantPhase: services.RolloutPhaseProgressing,
		},
		{
			name: "rollout stalled",
			cr:   readyCR,
			rollout: &ports.RolloutStatus{
				Image: newImage, Generation: 5, ObservedGeneration: 5,
				DesiredReplicas: 2, TotalReplicas: 3, UpdatedReplicas: 1, AvailableReplicas: 2,
				ProgressDeadlineExceeded: true, Message: "ReplicaSet has timed out progressing",
			},
			wantPhase: services.RolloutPhaseFailed,
		},
		{
			name:      "fully rolled out",
			cr:        readyCR,
			rollout:   completeRollout(newImage),
			wantPhase: services.RolloutPhaseReady,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			svc := rolloutFixture(tc.cr, tc.rollout)
			got, err := svc.ImageRolloutStatus(context.Background(), "app-1", "tenant-a", newImage, 7)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got.Phase != tc.wantPhase {
				t.Fatalf("phase = %q (%s), want %q", got.Phase, got.Message, tc.wantPhase)
			}
		})
	}
}

func TestImageRolloutStatus_OtherTenant_NotFound(t *testing.T) {
	svc := rolloutFixture(&ports.KubeOperaAppStatus{Phase: "Ready"}, completeRollout(newImage))
	if _, err := svc.ImageRolloutStatus(context.Background(), "app-1", "tenant-b", newImage, 1); err == nil {
		t.Fatal("expected another tenant's app to be not found")
	}
}

func TestSetAppImage_StillCreating_Conflict(t *testing.T) {
	repo := &fakeAppRepository{apps: map[string]*models.App{
		"app-1": {ID: "app-1", Name: "web", TenantID: "tenant-a", Status: models.AppStatusCreating},
	}}
	svc := services.NewAppService(repo, nil, &fakeKubeOperaAppClient{}, nil, nil, nil, nil)

	if _, err := svc.SetAppImage(context.Background(), "app-1", "tenant-a", newImage); err == nil {
		t.Fatal("expected a conflict while the app is still creating")
	}
	if repo.apps["app-1"].Image == newImage {
		t.Fatal("image was changed on an app that is still creating")
	}
}

func TestSetAppImage_UpdatesImageAndReturnsGeneration(t *testing.T) {
	repo := &fakeAppRepository{apps: map[string]*models.App{
		"app-1": {ID: "app-1", Name: "web", TenantID: "tenant-a", Status: models.AppStatusRunning, Image: oldImage},
	}}
	cr := &statusCRClient{status: &ports.KubeOperaAppStatus{Generation: 9}}
	svc := services.NewAppService(repo, nil, cr, nil, nil, nil, nil)

	gen, err := svc.SetAppImage(context.Background(), "app-1", "tenant-a", newImage)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gen != 9 {
		t.Fatalf("generation = %d, want 9", gen)
	}
	if repo.apps["app-1"].Image != newImage {
		t.Fatalf("image = %q, want %q", repo.apps["app-1"].Image, newImage)
	}
}

// jobRolloutK8s reports a live Job or CronJob; a nil live app means it
// doesn't exist yet.
type jobRolloutK8s struct {
	ports.KubernetesService
	live *models.App
}

func (f *jobRolloutK8s) GetCronJobStatus(context.Context, string, string, string, string) (*models.App, error) {
	return f.live, nil
}

func (f *jobRolloutK8s) GetJobStatus(context.Context, string, string, string, string) (*models.App, error) {
	return f.live, nil
}

func TestImageRolloutStatus_Jobs(t *testing.T) {
	readyCR := &ports.KubeOperaAppStatus{Phase: "Ready", Generation: 7, ObservedGeneration: 7, SpecImage: newImage, Image: newImage}
	app := func(kind models.AppKind) *models.App {
		return &models.App{ID: "app-1", Name: "report", Namespace: "report", TenantID: "tenant-a", Kind: kind, Image: newImage, Status: models.AppStatusScheduled}
	}
	onThisRelease := func(status models.AppStatus) *models.App {
		return &models.App{Image: newImage, Status: status, LiveRevision: models.WorkloadRevision(app(models.AppKindJobOnDeploy))}
	}
	tests := []struct {
		name string
		kind models.AppKind
		live *models.App
		want string
	}{
		{"cron not created yet", models.AppKindCron, nil, services.RolloutPhaseProgressing},
		{"cron still on the old image", models.AppKindCron, &models.App{Image: oldImage, Status: models.AppStatusScheduled}, services.RolloutPhaseProgressing},
		{"cron on the new image", models.AppKindCron, &models.App{Image: newImage, Status: models.AppStatusScheduled}, services.RolloutPhaseReady},
		{"on-demand on the new image", models.AppKindJob, &models.App{Image: newImage, Status: models.AppStatusPaused}, services.RolloutPhaseReady},
		{"release job from the old image, succeeded", models.AppKindJobOnDeploy, &models.App{Image: oldImage, Status: models.AppStatusSucceeded, LiveRevision: "old"}, services.RolloutPhaseProgressing},
		{"release job running", models.AppKindJobOnDeploy, onThisRelease(models.AppStatusRunning), services.RolloutPhaseProgressing},
		{"release job succeeded", models.AppKindJobOnDeploy, onThisRelease(models.AppStatusSucceeded), services.RolloutPhaseReady},
		{"release job failed", models.AppKindJobOnDeploy, onThisRelease(models.AppStatusFailed), services.RolloutPhaseFailed},
		{"release job cancelled", models.AppKindJobOnDeploy, onThisRelease(models.AppStatusCancelled), services.RolloutPhaseFailed},
		{"same image, older spec", models.AppKindJobOnDeploy, &models.App{Image: newImage, Status: models.AppStatusSucceeded, LiveRevision: "old"}, services.RolloutPhaseProgressing},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			repo := &fakeAppRepository{apps: map[string]*models.App{"app-1": app(tc.kind)}}
			svc := services.NewAppService(repo, &jobRolloutK8s{live: tc.live}, &statusCRClient{status: readyCR}, nil, nil, nil, nil)
			got, err := svc.ImageRolloutStatus(context.Background(), "app-1", "tenant-a", newImage, 7)
			if err != nil || got.Phase != tc.want {
				t.Fatalf("want %s, got %+v %v", tc.want, got, err)
			}
		})
	}

	// Not synced to git yet: never reaches the cluster.
	pending := *readyCR
	pending.ObservedGeneration = 6
	repo := &fakeAppRepository{apps: map[string]*models.App{"app-1": app(models.AppKindJobOnDeploy)}}
	svc := services.NewAppService(repo, &jobRolloutK8s{live: onThisRelease(models.AppStatusSucceeded)}, &statusCRClient{status: &pending}, nil, nil, nil, nil)
	if got, _ := svc.ImageRolloutStatus(context.Background(), "app-1", "tenant-a", newImage, 7); got.Phase != services.RolloutPhaseSyncing {
		t.Fatalf("before sync: %+v", got)
	}
}

func TestFailedManifestsUnblockACreatingApp(t *testing.T) {
	failed := &ports.KubeOperaAppStatus{Phase: "Failed", Message: "each container requires name and image"}
	for _, tc := range []struct {
		name   string
		status models.AppStatus
		cr     *ports.KubeOperaAppStatus
		live   *models.App
		want   models.AppStatus
	}{
		{"generation failed", models.AppStatusCreating, failed, nil, models.AppStatusError},
		{"still syncing", models.AppStatusCreating, &ports.KubeOperaAppStatus{Phase: "Syncing"}, nil, models.AppStatusCreating},
		{"a job's failed run isn't overwritten", models.AppStatusFailed, failed, nil, models.AppStatusFailed},
		{"a live workload wins", models.AppStatusError, failed, &models.App{Status: models.AppStatusScheduled, Health: models.HealthHealthy}, models.AppStatusScheduled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := &models.App{ID: "app-1", Name: "report", TenantID: "tenant-a", Kind: models.AppKindCron,
				Status: tc.status, Health: models.HealthHealthy, CreatedAt: time.Now()}
			repo := &fakeAppRepository{apps: map[string]*models.App{"app-1": app}}
			svc := services.NewAppService(repo, &jobRolloutK8s{live: tc.live}, &statusCRClient{status: tc.cr}, nil, nil, nil, nil)

			got, err := svc.GetApp(context.Background(), "app-1", "tenant-a")
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != tc.want {
				t.Fatalf("status %s, want %s", got.Status, tc.want)
			}
			if tc.want == models.AppStatusError {
				if got.Health != models.HealthUnhealthy || repo.apps["app-1"].Status != models.AppStatusError {
					t.Fatalf("error not persisted: %+v", repo.apps["app-1"])
				}
				if err := svc.DeleteApp(context.Background(), "app-1", "tenant-a"); err != nil {
					t.Fatalf("delete blocked: %v", err)
				}
			}
		})
	}
}
