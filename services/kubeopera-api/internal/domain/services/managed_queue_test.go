package services_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/services"
)

type queueSealer struct{}

func (queueSealer) Seal(_ context.Context, _, _ string, value []byte) (string, error) {
	return "sealed:" + string(value), nil
}

// queueRepo adds the filters a managed queue uses to the image source fake.
type queueRepo struct{ *sourceRepo }

func (r *queueRepo) FindAll(_ context.Context, f ports.AppFilter) ([]*models.App, int, error) {
	out := []*models.App{}
	for _, a := range r.apps {
		used := a.Workload != nil && a.Workload.Queue != nil && a.Workload.Queue.ManagedQueueID == f.ManagedQueueID
		if (f.ManagedQueueID == "" || used) && (f.Kind == "" || string(a.EffectiveKind()) == f.Kind) && (f.CloudSpaceID == "" || a.CloudSpaceID == f.CloudSpaceID) && (f.Namespace == "" || a.Namespace == f.Namespace) {
			out = append(out, copyApp(a))
		}
	}
	return out, len(out), nil
}

func (r *queueRepo) Create(_ context.Context, app *models.App) error {
	r.apps[app.ID] = copyApp(app)
	return nil
}

// queueK8s satisfies ManagedQueueReader on top of the rollout fake.
type queueK8s struct {
	rolloutK8s
	url string
	err error
}

func (q *queueK8s) GetStatefulSetStatus(context.Context, string, string, string, string) (*models.App, error) {
	return nil, nil
}
func (q *queueK8s) ManagedQueueURL(context.Context, *models.App) (string, error) { return q.url, q.err }

func queueFixture(url string) (*services.AppService, *queueRepo, *queueK8s) {
	repo := &queueRepo{&sourceRepo{&fakeAppRepository{apps: map[string]*models.App{}}}}
	k8s := &queueK8s{url: url}
	svc := services.NewAppService(repo, k8s, &crUpdates{}, nil, nil, nil, nil).WithSecretSealer(queueSealer{})
	return svc, repo, k8s
}

func newQueue(id, env string) *models.App {
	return &models.App{ID: id, Name: id, Namespace: id, TenantID: "t1", CloudSpaceID: "cs1", TenantCRName: env, Kind: models.AppKindManagedQueue}
}

func newWorker(queueID string) *models.App {
	w, _ := services.PrepareWorkload(models.AppKindQueueWorker, &models.Workload{Queue: &models.QueueTrigger{Name: "orders", ManagedQueueID: queueID}})
	return &models.App{ID: "w", Name: "w", Namespace: "w", TenantID: "t1", CloudSpaceID: "cs1", TenantCRName: "dev", Kind: models.AppKindQueueWorker, Image: "busybox", Workload: w}
}

func TestCreatingAManagedQueueSealsWhatItGenerates(t *testing.T) {
	svc, repo, _ := queueFixture("")
	if err := svc.CreateApp(context.Background(), newQueue("q", "dev"), nil); err != nil {
		t.Fatal(err)
	}
	q := repo.apps["q"]
	if q.Image != models.ManagedQueueImage || q.Configuration.Port != 5672 {
		t.Fatalf("queue %+v", q)
	}
	found := map[string]models.EnvVar{}
	for _, e := range q.Configuration.EnvVars {
		found[e.Key] = e
		if e.IsSecret && e.Value != "" {
			t.Errorf("%s kept in plain text", e.Key)
		}
	}
	url := found[models.ManagedQueueURLKey]
	if !strings.HasPrefix(url.Sealed, "sealed:amqp://app:") || !strings.Contains(url.Sealed, "@q.q.svc:5672/") {
		t.Fatalf("url %+v", url)
	}
	pass := strings.TrimPrefix(found["RABBITMQ_DEFAULT_PASS"].Sealed, "sealed:")
	if len(pass) != 48 || !strings.Contains(url.Sealed, ":"+pass+"@") {
		t.Fatalf("password %q doesn't match the URL %q", pass, url.Sealed)
	}
}

func TestOneManagedQueuePerEnvironment(t *testing.T) {
	svc, _, _ := queueFixture("")
	ctx := context.Background()
	if err := svc.CreateApp(ctx, newQueue("q1", "dev"), nil); err != nil {
		t.Fatal(err)
	}
	if err := svc.CreateApp(ctx, newQueue("q2", "dev"), nil); err == nil || !strings.Contains(err.Error(), "already has") {
		t.Fatalf("second in dev: %v", err)
	}
	if err := svc.CreateApp(ctx, newQueue("q3", "prod"), nil); err != nil {
		t.Fatalf("another environment: %v", err)
	}
}

func TestAttachingAWorkerToAManagedQueue(t *testing.T) {
	ctx := context.Background()
	svc, repo, k8s := queueFixture("amqp://app:pw@q.q.svc:5672/")
	if err := svc.CreateApp(ctx, newWorker("missing"), nil); err == nil {
		t.Fatal("a missing queue should be refused")
	}
	if err := svc.CreateApp(ctx, newQueue("q", "prod"), nil); err != nil {
		t.Fatal(err)
	}
	if err := svc.CreateApp(ctx, newWorker("q"), nil); err == nil || !strings.Contains(err.Error(), "same environment") {
		t.Fatalf("other environment: %v", err)
	}
	repo.apps["q"].TenantCRName = "dev"

	k8s.url = ""
	if err := svc.CreateApp(ctx, newWorker("q"), nil); err == nil || !strings.Contains(err.Error(), "isn't ready") {
		t.Fatalf("not ready: %v", err)
	}
	k8s.url, k8s.err = "", errors.New("vCluster down")
	if err := svc.CreateApp(ctx, newWorker("q"), nil); err == nil {
		t.Fatal("an unreadable queue should be refused")
	}

	k8s.url, k8s.err = "amqp://app:pw@q.q.svc:5672/", nil
	if err := svc.CreateApp(ctx, newWorker("q"), nil); err != nil {
		t.Fatal(err)
	}
	w := repo.apps["w"]
	if w.Workload.Queue.Type != "rabbitmq" || w.Workload.Queue.ConnectionEnvKey != models.ManagedQueueURLKey {
		t.Fatalf("queue %+v", w.Workload.Queue)
	}
	if len(w.Configuration.EnvVars) != 1 || w.Configuration.EnvVars[0].Sealed != "sealed:amqp://app:pw@q.q.svc:5672/" || w.Configuration.EnvVars[0].Value != "" {
		t.Fatalf("env %+v", w.Configuration.EnvVars)
	}

	// The queue can't go while it's in use.
	repo.apps["q"].Status = models.AppStatusRunning
	if err := svc.DeleteApp(ctx, "q", "t1"); err == nil || !strings.Contains(err.Error(), "still uses") {
		t.Fatalf("delete in use: %v", err)
	}
	delete(repo.apps, "w")
	if err := svc.DeleteApp(ctx, "q", "t1"); err != nil {
		t.Fatalf("delete unused: %v", err)
	}
}

func TestAManagedQueueCantBeChangedOrScaled(t *testing.T) {
	ctx := context.Background()
	svc, repo, _ := queueFixture("")
	if err := svc.CreateApp(ctx, newQueue("q", "dev"), nil); err != nil {
		t.Fatal(err)
	}
	repo.apps["q"].Status = models.AppStatusRunning
	if _, err := svc.SetAppImage(ctx, "q", "t1", "rabbitmq:4"); err == nil {
		t.Error("another image could not read its data")
	}
	app := copyApp(repo.apps["q"])
	app.Configuration.EnvVars = app.Configuration.EnvVars[:1]
	if err := svc.UpdateApp(ctx, app, "t1"); err == nil {
		t.Error("dropping its variables should be refused")
	}
	if err := svc.ScaleApp(ctx, "q", 3, "t1"); err == nil {
		t.Error("scaling should be refused")
	}
	if err := svc.RestartApp(ctx, "q", "t1"); err == nil {
		t.Error("restart should be refused")
	}
}
