package services_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/services"
)

// fakeAppRepository is an in-memory ports.AppRepository that actually
// enforces tenant scoping, the same way the real Postgres implementation
// does, so these tests catch a service layer that silently drops or
// mis-threads the tenantID it's given.
type fakeAppRepository struct {
	apps map[string]*models.App
}

func (f *fakeAppRepository) Create(ctx context.Context, app *models.App) error {
	f.apps[app.ID] = app
	return nil
}

func (f *fakeAppRepository) FindByID(ctx context.Context, id, tenantID string) (*models.App, error) {
	app, ok := f.apps[id]
	if !ok || (tenantID != "" && app.TenantID != tenantID) {
		return nil, fmt.Errorf("app not found")
	}
	return app, nil
}

func (f *fakeAppRepository) FindAll(ctx context.Context, filter ports.AppFilter) ([]*models.App, int, error) {
	return nil, 0, nil
}

func (f *fakeAppRepository) Update(ctx context.Context, app *models.App, tenantID string) error {
	existing, ok := f.apps[app.ID]
	if !ok || (tenantID != "" && existing.TenantID != tenantID) {
		return fmt.Errorf("not found")
	}
	f.apps[app.ID] = app
	return nil
}

func (f *fakeAppRepository) UpdateDomain(ctx context.Context, id, tenantID, domainType, businessDescription string) error {
	existing, ok := f.apps[id]
	if !ok || (tenantID != "" && existing.TenantID != tenantID) {
		return fmt.Errorf("not found")
	}
	existing.DomainType = domainType
	existing.BusinessDescription = businessDescription
	return nil
}

func (f *fakeAppRepository) Delete(ctx context.Context, id, tenantID string) error {
	existing, ok := f.apps[id]
	if !ok || (tenantID != "" && existing.TenantID != tenantID) {
		return fmt.Errorf("not found")
	}
	delete(f.apps, id)
	return nil
}

func TestAppService_GetApp_DifferentTenant_ReturnsNotFound(t *testing.T) {
	repo := &fakeAppRepository{apps: map[string]*models.App{
		"app-1": {ID: "app-1", Name: "victim-app", TenantID: "tenant-a"},
	}}
	svc := services.NewAppService(repo, nil, nil, nil, nil, nil, nil)

	_, err := svc.GetApp(context.Background(), "app-1", "tenant-b")

	if err == nil {
		t.Fatal("expected an error fetching another tenant's app, got nil")
	}
}

func TestAppService_GetApp_SameTenant_Succeeds(t *testing.T) {
	repo := &fakeAppRepository{apps: map[string]*models.App{
		"app-1": {ID: "app-1", Name: "my-app", TenantID: "tenant-a"},
	}}
	svc := services.NewAppService(repo, nil, nil, nil, nil, nil, nil)

	app, err := svc.GetApp(context.Background(), "app-1", "tenant-a")

	if err != nil {
		t.Fatalf("expected no error fetching own tenant's app, got %v", err)
	}
	if app.ID != "app-1" {
		t.Fatalf("expected app-1, got %s", app.ID)
	}
}

func TestAppService_UpdateAppDomain_DifferentTenant_ReturnsNotFound(t *testing.T) {
	repo := &fakeAppRepository{apps: map[string]*models.App{
		"app-1": {ID: "app-1", Name: "victim-app", TenantID: "tenant-a"},
	}}
	svc := services.NewAppService(repo, nil, nil, nil, nil, nil, nil)

	_, err := svc.UpdateAppDomain(context.Background(), "app-1", "tenant-b", "ecommerce", "checkout service")

	if err == nil {
		t.Fatal("expected an error updating another tenant's app domain, got nil")
	}
	if repo.apps["app-1"].DomainType != "" {
		t.Fatal("domain was updated despite belonging to a different tenant")
	}
}

func TestAppService_UpdateAppDomain_SameTenant_Succeeds(t *testing.T) {
	repo := &fakeAppRepository{apps: map[string]*models.App{
		"app-1": {ID: "app-1", Name: "my-app", TenantID: "tenant-a"},
	}}
	svc := services.NewAppService(repo, nil, nil, nil, nil, nil, nil)

	app, err := svc.UpdateAppDomain(context.Background(), "app-1", "tenant-a", "ecommerce", "checkout service")

	if err != nil {
		t.Fatalf("expected no error updating own tenant's app domain, got %v", err)
	}
	if app.DomainType != "ecommerce" || app.BusinessDescription != "checkout service" {
		t.Fatalf("expected domain fields to be persisted, got %+v", app)
	}
}

func TestAppService_UpdateAppDomain_UnknownApp_ReturnsNotFound(t *testing.T) {
	repo := &fakeAppRepository{apps: map[string]*models.App{}}
	svc := services.NewAppService(repo, nil, nil, nil, nil, nil, nil)

	_, err := svc.UpdateAppDomain(context.Background(), "does-not-exist", "tenant-a", "ecommerce", "checkout service")

	if err == nil {
		t.Fatal("expected an error updating an unknown app's domain, got nil")
	}
}

func TestAppService_DeleteApp_DifferentTenant_DoesNotDelete(t *testing.T) {
	repo := &fakeAppRepository{apps: map[string]*models.App{
		"app-1": {ID: "app-1", Name: "victim-app", TenantID: "tenant-a", Status: models.AppStatusRunning},
	}}
	svc := services.NewAppService(repo, nil, nil, nil, nil, nil, nil)

	err := svc.DeleteApp(context.Background(), "app-1", "tenant-b")

	if err == nil {
		t.Fatal("expected an error deleting another tenant's app, got nil")
	}
	if _, stillExists := repo.apps["app-1"]; !stillExists {
		t.Fatal("app was deleted despite belonging to a different tenant")
	}
}
