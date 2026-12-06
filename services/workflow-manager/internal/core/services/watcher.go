package services

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/ports"
)

// Watcher keeps workflow_runs in step with every watched cluster: one
// informer per cluster (Argo Workflow CRD, all namespaces), started and
// stopped as clusters come and go from the registry. Only the replica
// holding the leader lease runs it.
type Watcher struct {
	registry     ports.ClusterRegistry
	runs         ports.RunRepository
	clusters     ports.ClusterStore
	log          *slog.Logger
	refreshEvery time.Duration
	poke         <-chan struct{}
	// observe sees every saved run (run notifications). Optional.
	observe func(*domain.WorkflowRecord)

	mu      sync.Mutex
	running map[string]runningWatch
	// seen is each Workflow's last written resourceVersion, so informer
	// resyncs don't rewrite (and re-NOTIFY) unchanged rows.
	seen sync.Map
}

type runningWatch struct {
	cancel  context.CancelFunc
	cluster ports.ArgoCluster
}

// NewWatcher builds a watcher. A receive on poke triggers an immediate
// registry refresh (kubeopera-api pokes it when the host gets registered or
// a cluster is connected or removed).
func NewWatcher(registry ports.ClusterRegistry, runs ports.RunRepository, clusters ports.ClusterStore, poke <-chan struct{},
	observe func(*domain.WorkflowRecord), log *slog.Logger) *Watcher {
	return &Watcher{registry: registry, runs: runs, clusters: clusters, poke: poke, observe: observe, log: log,
		refreshEvery: 5 * time.Minute, running: map[string]runningWatch{}}
}

func (w *Watcher) Run(ctx context.Context) {
	w.sync(ctx)
	t := time.NewTicker(w.refreshEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			w.mu.Lock()
			for id, rw := range w.running {
				rw.cancel()
				delete(w.running, id)
			}
			w.mu.Unlock()
			return
		case <-t.C:
			w.sync(ctx)
		case <-w.poke:
			w.sync(ctx)
		}
	}
}

func (w *Watcher) sync(ctx context.Context) {
	prevHost := w.registry.HostID()
	if err := w.registry.Refresh(ctx); err != nil {
		w.log.Warn("refreshing cluster registry failed; keeping current clusters", "error", err)
	}
	// The host was registered (or re-registered) in the UI: its runs move
	// from the provisional id to the registered one, so the history stays
	// one cluster. Stop the old watch first so it can't write under the
	// old id after the move.
	if newHost := w.registry.HostID(); prevHost != "" && newHost != prevHost {
		w.mu.Lock()
		if rw, ok := w.running[prevHost]; ok {
			rw.cancel()
			delete(w.running, prevHost)
		}
		w.mu.Unlock()
		if err := w.clusters.RenameCluster(ctx, prevHost, newHost); err != nil {
			w.log.Error("moving host cluster history to its registered id failed", "from", prevHost, "to", newHost, "error", err)
		} else {
			w.log.Info("host cluster registered; history moved", "from", prevHost, "to", newHost)
		}
		w.seen.Range(func(k, _ interface{}) bool { w.seen.Delete(k); return true })
	}
	live := map[string]bool{}
	var ids []string
	w.mu.Lock()
	for _, c := range w.registry.List() {
		id := c.Info().ID
		live[id] = true
		ids = append(ids, id)
		rw, ok := w.running[id]
		if ok && rw.cluster == c {
			continue
		}
		if ok {
			// Same cluster, new client (kubeconfig or metadata changed).
			w.log.Info("cluster connection changed; restarting its watcher", "cluster", id)
			rw.cancel()
		}
		cctx, cancel := context.WithCancel(ctx)
		w.running[id] = runningWatch{cancel: cancel, cluster: c}
		go w.watchCluster(cctx, c)
	}
	for id, rw := range w.running {
		if !live[id] {
			w.log.Info("cluster left the registry; stopping its watcher", "cluster", id)
			rw.cancel()
			delete(w.running, id)
		}
	}
	w.mu.Unlock()
	if err := w.clusters.DeleteClustersExcept(ctx, ids); err != nil {
		w.log.Warn("pruning watched clusters failed", "error", err)
	}
}

// watchCluster discovers Argo on one cluster and watches it until ctx is
// cancelled, retrying with backoff. A cluster without Argo is re-probed
// every refresh interval.
func (w *Watcher) watchCluster(ctx context.Context, c ports.ArgoCluster) {
	info := c.Info()
	log := w.log.With("cluster", info.ID)
	status := &domain.WorkflowCluster{ClusterID: info.ID, Name: info.Name, Provider: info.Provider, Region: info.Region, IsHost: info.IsHost}
	backoff := 10 * time.Second
	for ctx.Err() == nil {
		now := time.Now()
		status.LastSyncedAt = &now
		d, err := c.Discover(ctx)
		status.ArgoDetected, status.ArgoServerRef, status.Watching, status.Error = d.Detected, d.ServerRef, false, ""
		switch {
		case err != nil:
			status.Error = err.Error()
			log.Warn("argo discovery failed", "error", err)
		case !d.Detected:
			status.Error = "Argo Workflows isn't installed (no workflows.argoproj.io CRD)"
		}
		if err != nil || !d.Detected {
			w.saveStatus(ctx, status)
			if !sleep(ctx, w.refreshEvery) {
				return
			}
			continue
		}

		status.Watching = true
		w.saveStatus(ctx, status)
		log.Info("watching argo workflows")
		started := time.Now()
		err = c.Watch(ctx, ports.WatchHandler{
			Upsert: func(rec *domain.WorkflowRecord) { w.upsert(ctx, rec) },
			Delete: func(ns, name, uid string) { w.markDeleted(ctx, info.ID, ns, name, uid) },
		})
		if ctx.Err() != nil {
			return
		}
		status.Watching = false
		if err != nil {
			status.Error = "watch failed: " + err.Error()
			log.Warn("argo watch ended", "error", err)
		}
		w.saveStatus(ctx, status)
		if time.Since(started) > 5*time.Minute {
			backoff = 10 * time.Second
		}
		if !sleep(ctx, backoff) {
			return
		}
		if backoff < 5*time.Minute {
			backoff *= 2
		}
	}
}

func (w *Watcher) upsert(ctx context.Context, rec *domain.WorkflowRecord) {
	key := rec.ClusterID + "/" + rec.Namespace + "/" + rec.Name
	if rv, ok := w.seen.Load(key); ok && rec.ResourceVersion != "" && rv == rec.ResourceVersion {
		return
	}
	if err := w.runs.UpsertRun(ctx, rec); err != nil {
		w.log.Error("saving workflow failed", "workflow", key, "error", err)
		return
	}
	w.seen.Store(key, rec.ResourceVersion)
	if w.observe != nil {
		w.observe(rec)
	}
}

func (w *Watcher) markDeleted(ctx context.Context, clusterID, ns, name, uid string) {
	key := clusterID + "/" + ns + "/" + name
	w.seen.Delete(key)
	if err := w.runs.MarkRunDeleted(ctx, clusterID, ns, name, uid, time.Now()); err != nil {
		w.log.Error("marking workflow deleted failed", "workflow", key, "error", err)
	}
}

func (w *Watcher) saveStatus(ctx context.Context, s *domain.WorkflowCluster) {
	if err := w.clusters.UpsertCluster(ctx, s); err != nil {
		w.log.Warn("saving cluster status failed", "cluster", s.ClusterID, "error", err)
	}
}

// PruneLoop deletes history older than retention once a day.
func PruneLoop(ctx context.Context, runs ports.RunRepository, retention time.Duration, log *slog.Logger) {
	for {
		if n, err := runs.PruneRuns(ctx, time.Now().Add(-retention)); err != nil {
			log.Warn("pruning workflow history failed", "error", err)
		} else if n > 0 {
			log.Info("pruned workflow history", "rows", n)
		}
		if !sleep(ctx, 24*time.Hour) {
			return
		}
	}
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
