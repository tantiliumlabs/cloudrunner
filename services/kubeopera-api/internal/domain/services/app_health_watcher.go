package services

import (
	"context"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

// confirmChecks is how many checks in a row must agree before the watcher
// reports a change: a normal rollout passes through "0 ready" for a few
// seconds, and one bad read must not open an incident.
const confirmChecks = 2

// AppHealthWatcher looks at every running app's pods on an interval and
// publishes app.signal when an app goes bad (crash loop, out of memory,
// image pull failure, no ready copies) or recovers. Only changes are
// published; incident-manager turns them into app-linked incidents.
//
// State lives in memory, so after a restart a still-broken app is reported
// once more; incident-manager appends that to the app's open incident.
type AppHealthWatcher struct {
	apps      ports.AppRepository
	pods      ports.AppPodSource
	publisher ports.AppSignalPublisher
	interval  time.Duration
	logger    *zap.Logger
	now       func() time.Time

	state map[string]*appWatchState
}

type appWatchState struct {
	reported models.SignalKind // last kind published, "" when healthy
	seen     models.SignalKind // kind seen on the latest check
	streak   int               // checks in a row that saw `seen`
}

func NewAppHealthWatcher(apps ports.AppRepository, pods ports.AppPodSource, publisher ports.AppSignalPublisher, interval time.Duration, logger *zap.Logger) *AppHealthWatcher {
	if logger == nil {
		logger = zap.NewNop()
	}
	return &AppHealthWatcher{
		apps: apps, pods: pods, publisher: publisher, interval: interval, logger: logger,
		now:   time.Now,
		state: make(map[string]*appWatchState),
	}
}

// Run checks every app each interval until ctx is cancelled.
func (w *AppHealthWatcher) Run(ctx context.Context) {
	tick := time.NewTicker(w.interval)
	defer tick.Stop()
	for {
		w.CheckAll(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// CheckAll looks at every app once.
func (w *AppHealthWatcher) CheckAll(ctx context.Context) {
	const perPage = 200
	listed := make(map[string]bool)
	for page := 1; ; page++ {
		apps, _, err := w.apps.FindAll(ctx, ports.AppFilter{Page: page, PerPage: perPage})
		if err != nil {
			w.logger.Warn("app health check: list apps failed", zap.Error(err))
			return // keep state as it is; try again next interval
		}
		for _, app := range apps {
			listed[app.ID] = true
			w.check(ctx, app)
		}
		if len(apps) < perPage {
			break
		}
	}
	for id := range w.state {
		if !listed[id] {
			delete(w.state, id)
		}
	}
}

func (w *AppHealthWatcher) check(ctx context.Context, app *models.App) {
	// Pods of a job that ran and exited are not a sick app: run failures
	// are signalled from run history instead (background services, BS-B3).
	if app.EffectiveKind().IsBatch() {
		return
	}
	if app.Status == models.AppStatusStopped || app.Status == models.AppStatusCreating {
		return
	}
	snap, err := w.pods.AppPods(ctx, app)
	if err != nil || snap == nil {
		// Can't see the app right now (vCluster not ready, API error):
		// that says nothing about the app itself.
		return
	}
	d := models.DiagnosePods(app.Name, snap.Desired, snap.Pods, w.now())

	st := w.state[app.ID]
	if st == nil {
		st = &appWatchState{}
		w.state[app.ID] = st
	}
	if d.Kind == st.seen {
		st.streak++
	} else {
		st.seen, st.streak = d.Kind, 1
	}
	if st.streak < confirmChecks || d.Kind == st.reported {
		return
	}

	signal := &models.AppSignal{
		ID: uuid.NewString(), Kind: d.Kind, Severity: d.Severity,
		TenantID: app.TenantID, CloudSpaceID: app.CloudSpaceID, AppID: app.ID, AppName: app.Name,
		HostNamespace: snap.HostNamespace, Summary: d.Summary, Evidence: d.Evidence,
		DetectedAt: w.now().UTC(),
	}
	if d.Kind == "" {
		signal.Kind = models.SignalRecovered
		signal.Summary = app.Name + " is healthy again."
		signal.Evidence = []models.SignalEvidence{{Kind: "replicas", Label: "all copies ready", Ref: "deployment/" + app.Name}}
	}
	w.publisher.PublishSignal(ctx, signal)
	st.reported = d.Kind
}
