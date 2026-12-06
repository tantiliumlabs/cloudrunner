package services

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
	pkgerrors "github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/pkg/errors"
)

// prepareManagedQueue fills in what a new managed queue runs. The caller chooses
// only its name and environment. There's one per environment: it's meant to be
// shared by the services there, and each one holds a disk and reserved memory.
func (s *AppService) prepareManagedQueue(ctx context.Context, app *models.App) error {
	if app.EffectiveKind() != models.AppKindManagedQueue {
		return nil
	}
	if s.sealer == nil {
		return pkgerrors.NewValidationError("managed queues need secret variables, which aren't turned on here")
	}
	existing, _, err := s.appRepo.FindAll(ctx, ports.AppFilter{TenantID: app.TenantID, CloudSpaceID: app.CloudSpaceID, Kind: string(models.AppKindManagedQueue), PerPage: 100})
	if err != nil {
		return err
	}
	for _, q := range existing {
		if q.TenantCRName == app.TenantCRName {
			return pkgerrors.NewValidationError("this environment already has a managed queue: " + q.Name)
		}
	}
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return fmt.Errorf("generate queue password: %w", err)
	}
	app.Image = models.ManagedQueueImage
	app.Source = models.Source{Type: models.SourceTypeRegistry}
	app.Configuration = models.Configuration{
		Port: models.ManagedQueuePort,
		Resources: models.Resources{
			Requests: models.ResourceSpec{CPU: "100m", Memory: "512Mi"},
			Limits:   models.ResourceSpec{CPU: "1", Memory: "1Gi"},
		},
		EnvVars: models.ManagedQueueEnvVars(app.Name, hex.EncodeToString(raw)),
	}
	return nil
}

// attachManagedQueue gives a new queue worker the connection to the managed queue
// it asked for. The URL is read from the queue's own Secret, so it's stored
// nowhere readable, then sealed for the worker like any other secret variable.
func (s *AppService) attachManagedQueue(ctx context.Context, app *models.App) error {
	if app.EffectiveKind() != models.AppKindQueueWorker || app.Workload == nil || app.Workload.Queue == nil || app.Workload.Queue.ManagedQueueID == "" {
		return nil
	}
	q := app.Workload.Queue
	broker, err := s.appRepo.FindByID(ctx, q.ManagedQueueID, app.TenantID)
	if err != nil || broker.EffectiveKind() != models.AppKindManagedQueue {
		return pkgerrors.NewValidationError("that managed queue wasn't found")
	}
	if broker.CloudSpaceID != app.CloudSpaceID ||
		(broker.TenantCRName != "" && app.TenantCRName != "" && broker.TenantCRName != app.TenantCRName) {
		return pkgerrors.NewValidationError("the managed queue must be in the same environment")
	}
	reader, ok := s.k8sService.(ports.ManagedQueueReader)
	if !ok {
		return pkgerrors.NewValidationError("managed queues aren't available here")
	}
	url, err := reader.ManagedQueueURL(ctx, broker)
	if err != nil {
		return fmt.Errorf("read managed queue connection: %w", err)
	}
	if url == "" {
		return pkgerrors.NewValidationError(broker.Name + " isn't ready yet: try again in a minute")
	}
	if app.TenantCRName == "" {
		app.TenantCRName = broker.TenantCRName
	}
	for _, e := range app.Configuration.EnvVars {
		if e.Key == q.ConnectionEnvKey {
			return pkgerrors.NewValidationError("this service already has a variable named " + e.Key)
		}
	}
	app.Configuration.EnvVars = append(app.Configuration.EnvVars, models.EnvVar{Key: q.ConnectionEnvKey, Value: url, IsSecret: true})
	return nil
}

// checkManagedQueueUnused refuses to delete a queue that services still use, since
// its messages and their connection would go with it.
func (s *AppService) checkManagedQueueUnused(ctx context.Context, app *models.App) error {
	if app.EffectiveKind() != models.AppKindManagedQueue {
		return nil
	}
	users, _, err := s.appRepo.FindAll(ctx, ports.AppFilter{TenantID: app.TenantID, ManagedQueueID: app.ID, PerPage: 1})
	if err != nil {
		return err
	}
	if len(users) > 0 {
		return pkgerrors.NewConflictError(users[0].Name + " still uses this queue: delete that first")
	}
	return nil
}

// checkManagedQueueEdit refuses edits that would break a running queue: another
// image could not read its data, and its variables are how it and its users
// connect. Everything about it is set by prepareManagedQueue.
func checkManagedQueueEdit(existing, app *models.App) error {
	if existing.EffectiveKind() != models.AppKindManagedQueue {
		return nil
	}
	if existing.Image != app.Image || len(existing.Configuration.EnvVars) != len(app.Configuration.EnvVars) {
		return pkgerrors.NewValidationError("a managed queue's image and variables can't be changed")
	}
	for i, e := range existing.Configuration.EnvVars {
		if e.Key != app.Configuration.EnvVars[i].Key {
			return pkgerrors.NewValidationError("a managed queue's image and variables can't be changed")
		}
	}
	return nil
}
