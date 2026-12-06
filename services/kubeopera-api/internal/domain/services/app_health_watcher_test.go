package services

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

type watchApps struct {
	ports.AppRepository
	apps []*models.App
	err  error
}

func (w *watchApps) FindAll(_ context.Context, f ports.AppFilter) ([]*models.App, int, error) {
	if w.err != nil {
		return nil, 0, w.err
	}
	if f.Page > 1 {
		return nil, len(w.apps), nil
	}
	return w.apps, len(w.apps), nil
}

type watchPods struct {
	snaps map[string]*ports.AppPodSnapshot
	err   error
}

func (w *watchPods) AppPods(_ context.Context, app *models.App) (*ports.AppPodSnapshot, error) {
	if w.err != nil {
		return nil, w.err
	}
	return w.snaps[app.ID], nil
}

type watchPublisher struct{ signals []*models.AppSignal }

func (w *watchPublisher) PublishSignal(_ context.Context, s *models.AppSignal) {
	w.signals = append(w.signals, s)
}

func healthySnap() *ports.AppPodSnapshot {
	return &ports.AppPodSnapshot{HostNamespace: "vcluster-acme", Desired: 1,
		Pods: []models.PodState{{Name: "api-1", Ready: true, Containers: []models.ContainerState{{Name: "api"}}}}}
}

func crashingSnap() *ports.AppPodSnapshot {
	return &ports.AppPodSnapshot{HostNamespace: "vcluster-acme", Desired: 1,
		Pods: []models.PodState{{Name: "api-1", Containers: []models.ContainerState{{Name: "api", WaitingReason: "CrashLoopBackOff", RestartCount: 4}}}}}
}

func newWatchTest(apps ...*models.App) (*AppHealthWatcher, *watchPods, *watchPublisher) {
	pods := &watchPods{snaps: map[string]*ports.AppPodSnapshot{}}
	pub := &watchPublisher{}
	w := NewAppHealthWatcher(&watchApps{apps: apps}, pods, pub, time.Minute, nil)
	w.now = func() time.Time { return time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC) }
	return w, pods, pub
}

var watchedApp = &models.App{ID: "app-1", Name: "api", Status: models.AppStatusRunning, TenantID: "tenant-a", CloudSpaceID: "cs-1"}

func TestWatcherReportsAProblemOnlyOnceConfirmed(t *testing.T) {
	w, pods, pub := newWatchTest(watchedApp)
	pods.snaps["app-1"] = crashingSnap()

	w.CheckAll(context.Background())
	if len(pub.signals) != 0 {
		t.Fatal("one bad look must not be reported")
	}
	w.CheckAll(context.Background())
	w.CheckAll(context.Background())
	if len(pub.signals) != 1 {
		t.Fatalf("want exactly one signal while the problem lasts, got %d", len(pub.signals))
	}
	s := pub.signals[0]
	if s.Kind != models.SignalCrashLoop || s.AppID != "app-1" || s.TenantID != "tenant-a" || s.CloudSpaceID != "cs-1" ||
		s.HostNamespace != "vcluster-acme" || s.ID == "" || len(s.Evidence) == 0 {
		t.Fatalf("unexpected signal: %+v", s)
	}
}

func TestWatcherReportsRecovery(t *testing.T) {
	w, pods, pub := newWatchTest(watchedApp)
	pods.snaps["app-1"] = crashingSnap()
	w.CheckAll(context.Background())
	w.CheckAll(context.Background())

	pods.snaps["app-1"] = healthySnap()
	w.CheckAll(context.Background())
	if len(pub.signals) != 1 {
		t.Fatal("one good look must not be reported as recovery")
	}
	w.CheckAll(context.Background())
	if len(pub.signals) != 2 || pub.signals[1].Kind != models.SignalRecovered || pub.signals[1].Severity != "" {
		t.Fatalf("want a recovered signal, got %+v", pub.signals)
	}
}

func TestWatcherIgnoresAFlap(t *testing.T) {
	w, pods, pub := newWatchTest(watchedApp)
	for i := 0; i < 4; i++ {
		if i%2 == 0 {
			pods.snaps["app-1"] = crashingSnap()
		} else {
			pods.snaps["app-1"] = healthySnap()
		}
		w.CheckAll(context.Background())
	}
	if len(pub.signals) != 0 {
		t.Fatalf("alternating looks should never be reported, got %d", len(pub.signals))
	}
}

func TestWatcherSkipsStoppedAndCreatingApps(t *testing.T) {
	stopped := &models.App{ID: "app-2", Name: "web", Status: models.AppStatusStopped}
	creating := &models.App{ID: "app-3", Name: "job", Status: models.AppStatusCreating}
	w, pods, pub := newWatchTest(stopped, creating)
	pods.snaps["app-2"] = crashingSnap()
	pods.snaps["app-3"] = crashingSnap()
	for i := 0; i < 3; i++ {
		w.CheckAll(context.Background())
	}
	if len(pub.signals) != 0 {
		t.Fatalf("got %d signals", len(pub.signals))
	}
}

func TestWatcherTreatsUnreadablePodsAsNoInformation(t *testing.T) {
	w, pods, pub := newWatchTest(watchedApp)
	pods.snaps["app-1"] = crashingSnap()
	w.CheckAll(context.Background())
	w.CheckAll(context.Background())

	pods.err = errors.New("vcluster not ready")
	for i := 0; i < 3; i++ {
		w.CheckAll(context.Background())
	}
	if len(pub.signals) != 1 {
		t.Fatalf("an unreadable app must neither recover nor re-alert, got %+v", pub.signals)
	}
}
