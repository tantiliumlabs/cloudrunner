// Package leader elects one replica to run the observer. A copy of
// nodes-manager's internal/infrastructure/leader.
package leader

import (
	"context"
	"sync/atomic"
	"time"

	"go.uber.org/zap"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/leaderelection"
	"k8s.io/client-go/tools/leaderelection/resourcelock"
)

// Elector says whether this replica leads.
type Elector struct{ leading atomic.Bool }

// Always is an Elector that always leads, for a single replica.
func Always() *Elector {
	e := &Elector{}
	e.leading.Store(true)
	return e
}

// Leading reports whether this replica leads now. Loops ask before each
// pass, so a replica that loses the lease stops at its next one.
func (e *Elector) Leading() bool { return e.leading.Load() }

// Config is where the lease lives and who is asking.
type Config struct {
	Namespace, Name, Identity string
	// LeaseDuration is how long a silent leader keeps the lease; 0 means 30s.
	LeaseDuration time.Duration
}

// Start contends for the lease until ctx ends. Losing it doesn't stop the
// process: the replica still serves the API, and contends again.
func Start(ctx context.Context, kube kubernetes.Interface, cfg Config, log *zap.Logger) *Elector {
	e := &Elector{}
	if cfg.LeaseDuration <= 0 {
		cfg.LeaseDuration = 30 * time.Second
	}
	lock := &resourcelock.LeaseLock{
		LeaseMeta:  metav1.ObjectMeta{Namespace: cfg.Namespace, Name: cfg.Name},
		Client:     kube.CoordinationV1(),
		LockConfig: resourcelock.ResourceLockConfig{Identity: cfg.Identity},
	}
	go func() {
		for ctx.Err() == nil {
			leaderelection.RunOrDie(ctx, leaderelection.LeaderElectionConfig{
				Lock:            lock,
				ReleaseOnCancel: true,
				LeaseDuration:   cfg.LeaseDuration,
				RenewDeadline:   cfg.LeaseDuration * 2 / 3,
				RetryPeriod:     cfg.LeaseDuration / 6,
				Callbacks: leaderelection.LeaderCallbacks{
					OnStartedLeading: func(context.Context) {
						e.leading.Store(true)
						log.Info("leading: background loops run here", zap.String("identity", cfg.Identity))
					},
					OnStoppedLeading: func() {
						if e.leading.Swap(false) {
							log.Warn("no longer leading: background loops paused", zap.String("identity", cfg.Identity))
						}
					},
				},
			})
		}
	}()
	return e
}
