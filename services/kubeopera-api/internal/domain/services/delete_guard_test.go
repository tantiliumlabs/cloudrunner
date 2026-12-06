package services_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/services"
	pkgerrors "github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/pkg/errors"
)

// fakeKubeOperaAppClient tracks calls so tests can assert DeleteApp prefers
// the GitOps CR-deletion path over the host-cluster-only k8sService fallback
// whenever a crClient is configured, matching CreateApp/UpdateApp's shape.
type fakeKubeOperaAppClient struct {
	deletedNames []string
	// nameTaken makes CheckAppNameFree and status report another app
	// holding the name.
	nameTaken bool
	created   int
}

func (f *fakeKubeOperaAppClient) CheckAppNameFree(ctx context.Context, app *models.App) error {
	if f.nameTaken {
		return ports.ErrAppNameTaken
	}
	return nil
}

func (f *fakeKubeOperaAppClient) CreateKubeOperaApp(ctx context.Context, app *models.App, registry *ports.RegistryCredentials) error {
	f.created++
	return nil
}
func (f *fakeKubeOperaAppClient) UpdateKubeOperaApp(ctx context.Context, app *models.App) error {
	return nil
}
func (f *fakeKubeOperaAppClient) DeleteKubeOperaApp(ctx context.Context, name, namespace, appID string) error {
	f.deletedNames = append(f.deletedNames, name)
	return nil
}
func (f *fakeKubeOperaAppClient) GetKubeOperaAppStatus(ctx context.Context, name, namespace, appID string) (*ports.KubeOperaAppStatus, error) {
	if f.nameTaken {
		return nil, ports.ErrAppNameTaken
	}
	return &ports.KubeOperaAppStatus{Phase: "Ready"}, nil
}

func TestAppService_DeleteApp_RecentlyCreating_StillBlocked(t *testing.T) {
	repo := &fakeAppRepository{apps: map[string]*models.App{
		"app-1": {ID: "app-1", Name: "my-app", TenantID: "tenant-a", Status: models.AppStatusCreating, CreatedAt: time.Now()},
	}}
	svc := services.NewAppService(repo, nil, nil, nil, nil, nil, nil)

	err := svc.DeleteApp(context.Background(), "app-1", "tenant-a")

	if err == nil {
		t.Fatal("expected a freshly-creating app to still be blocked from deletion")
	}
	if _, stillExists := repo.apps["app-1"]; !stillExists {
		t.Fatal("app was deleted despite still being within the creating window")
	}
}

func TestAppService_DeleteApp_StuckCreatingPastTimeout_Succeeds(t *testing.T) {
	repo := &fakeAppRepository{apps: map[string]*models.App{
		"app-1": {ID: "app-1", Name: "my-app", TenantID: "tenant-a", Status: models.AppStatusCreating, CreatedAt: time.Now().Add(-20 * time.Minute)},
	}}
	svc := services.NewAppService(repo, nil, nil, nil, nil, nil, nil)

	err := svc.DeleteApp(context.Background(), "app-1", "tenant-a")

	if err != nil {
		t.Fatalf("expected an app stuck creating for 20 minutes to be deletable, got %v", err)
	}
	if _, stillExists := repo.apps["app-1"]; stillExists {
		t.Fatal("app was not deleted despite exceeding the stuck-creating timeout")
	}
}

func TestAppService_DeleteApp_WithCRClient_DeletesCRNotHostDeployment(t *testing.T) {
	repo := &fakeAppRepository{apps: map[string]*models.App{
		"app-1": {ID: "app-1", Name: "my-app", Namespace: "my-app", TenantID: "tenant-a", Status: models.AppStatusRunning},
	}}
	crClient := &fakeKubeOperaAppClient{}
	svc := services.NewAppService(repo, nil, crClient, nil, nil, nil, nil)

	err := svc.DeleteApp(context.Background(), "app-1", "tenant-a")

	if err != nil {
		t.Fatalf("expected deletion to succeed, got %v", err)
	}
	if len(crClient.deletedNames) != 1 || crClient.deletedNames[0] != "my-app" {
		t.Fatalf("expected DeleteKubeOperaApp to be called with 'my-app', got %+v", crClient.deletedNames)
	}
}

// A name held by another app's CR is refused before anything is saved, so
// the wizard says so instead of reporting an app that can never deploy.
func TestAppService_CreateApp_NameTakenElsewhere_SavesNothing(t *testing.T) {
	repo := &fakeAppRepository{apps: map[string]*models.App{}}
	cr := &fakeKubeOperaAppClient{nameTaken: true}
	svc := services.NewAppService(repo, nil, cr, nil, nil, nil, nil)

	err := svc.CreateApp(context.Background(), &models.App{ID: "app-2", Name: "mpayer", Namespace: "mpayer", TenantID: "tenant-a", CloudSpaceID: "cs-demo", Image: "nginx"}, nil)

	var appErr *pkgerrors.AppError
	if !errors.As(err, &appErr) || appErr.Code != "CONFLICT" || !strings.Contains(appErr.Message, "choose a different name") {
		t.Fatalf("expected a conflict naming the problem, got %v", err)
	}
	if len(repo.apps) != 0 || cr.created != 0 {
		t.Fatalf("saved %d apps and created %d CRs; expected none", len(repo.apps), cr.created)
	}
}

// An app saved before the name check existed can be deleted straight away,
// without waiting out the creating timeout.
func TestAppService_DeleteApp_NameTakenElsewhere_DeletableWhileCreating(t *testing.T) {
	repo := &fakeAppRepository{apps: map[string]*models.App{
		"app-2": {ID: "app-2", Name: "mpayer", TenantID: "tenant-a", Status: models.AppStatusCreating, CreatedAt: time.Now()},
	}}
	svc := services.NewAppService(repo, noDeployment{}, &fakeKubeOperaAppClient{nameTaken: true}, nil, nil, nil, nil)

	if err := svc.DeleteApp(context.Background(), "app-2", "tenant-a"); err != nil {
		t.Fatalf("expected the stray app to be deletable, got %v", err)
	}
	if _, still := repo.apps["app-2"]; still {
		t.Fatal("the stray app is still saved")
	}
}

// noDeployment has no workload for any app, like an environment the app never
// reached. Any other call panics on the nil embedded interface.
type noDeployment struct{ ports.KubernetesService }

func (noDeployment) GetDeployment(ctx context.Context, cloudSpaceID, tenantCRName, namespace, name string) (*models.App, error) {
	return nil, errors.New("deployment not found")
}
