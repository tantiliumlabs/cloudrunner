package usecase

import (
	"context"
	"fmt"
	"time"

	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/messaging/rabbitmq"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/repository/postgres"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
)

// unschedulableTaintKey is the taint Kubernetes adds automatically when a
// node is cordoned (kubectl cordon, or aws-node-termination-handler's
// rebalance-recommendation handling in this cluster's own config).
const unschedulableTaintKey = "node.kubernetes.io/unschedulable"

// NodeCordonManager is the narrow k8s-write capability this reconciler
// needs -- satisfied structurally by internal/adapter/kubernetes.NodeAdapter.
type NodeCordonManager interface {
	UncordonNode(ctx context.Context, nodeName string) error
}

// ReconcileCordonUseCase detects nodes left cordoned by an external actor
// with no follow-through, and uncordons them again.
//
// Concretely: aws-node-termination-handler reacts to an AWS EC2 Spot
// rebalance recommendation by cordoning the flagged node (by design), but
// this cluster's NTH config (ENABLE_REBALANCE_DRAINING=false) never
// drains or reverses that cordon -- a rebalance recommendation is only an
// elevated-risk signal, not a guaranteed interruption, and most of the
// time no real reclaim ever follows. Confirmed live 2026-09-09: 3 of 5
// worker nodes sat healthy but Ready,SchedulingDisabled for hours with no
// automated recovery, fixed only by a manual `kubectl uncordon`. See
// project memory project_dev_infra_spot_rebalance_cordon.md for the full
// incident this reconciler exists to stop from recurring.
type ReconcileCordonUseCase struct {
	cordonManager NodeCordonManager
	eventRepo     *postgres.ScalingEventRepository // nil-safe
	publisher     *rabbitmq.Publisher              // nil-safe
	gracePeriod   time.Duration
	log           *zap.Logger
	// eventsEnabled gates eventRepo writes (nil = always), so a database
	// that is down doesn't add a failed write to every uncordon.
	eventsEnabled func() bool
}

func NewReconcileCordonUseCase(
	cordonManager NodeCordonManager,
	eventRepo *postgres.ScalingEventRepository,
	publisher *rabbitmq.Publisher,
	gracePeriod time.Duration,
	log *zap.Logger,
) *ReconcileCordonUseCase {
	return &ReconcileCordonUseCase{
		cordonManager: cordonManager,
		eventRepo:     eventRepo,
		publisher:     publisher,
		gracePeriod:   gracePeriod,
		log:           log,
	}
}

// WithEventsEnabled makes the scaling-event history write conditional on
// enabled, e.g. on the database being reachable. The uncordon itself and the
// RabbitMQ event never depend on it.
func (u *ReconcileCordonUseCase) WithEventsEnabled(enabled func() bool) *ReconcileCordonUseCase {
	u.eventsEnabled = enabled
	return u
}

// Execute inspects the node list already fetched by this cycle's
// Kubernetes sync (avoids a second API/DB round trip) and uncordons any
// node that qualifies.
func (u *ReconcileCordonUseCase) Execute(ctx context.Context, clusterName string, nodes []*entity.Node) {
	for _, n := range nodes {
		taintAddedAt, ok := autoUncordonCandidate(n, u.gracePeriod)
		if !ok {
			continue
		}

		cordonedFor := time.Since(taintAddedAt).Round(time.Second)

		if err := u.cordonManager.UncordonNode(ctx, n.Name); err != nil {
			u.log.Warn("auto-uncordon failed",
				zap.String("node", n.Name), zap.Duration("was_cordoned_for", cordonedFor), zap.Error(err))
			continue
		}

		u.log.Info("auto-uncordoned node whose cordon reason appears to have expired",
			zap.String("node", n.Name), zap.Duration("was_cordoned_for", cordonedFor))

		reason := fmt.Sprintf(
			"node %s was cordoned (only the %s taint present) for %s with no follow-through -- "+
				"auto-reversed on the assumption the underlying risk (e.g. a Spot rebalance recommendation) "+
				"did not materialize into a real interruption",
			n.Name, unschedulableTaintKey, cordonedFor,
		)

		if u.eventRepo != nil && (u.eventsEnabled == nil || u.eventsEnabled()) {
			if err := u.eventRepo.Save(ctx, &postgres.ScalingEvent{
				ClusterID:     clusterName,
				EventType:     "AUTO_UNCORDON",
				Status:        "completed",
				NodesAffected: []string{n.Name},
				Reason:        reason,
			}); err != nil {
				u.log.Warn("failed to record auto-uncordon scaling event", zap.String("node", n.Name), zap.Error(err))
			}
		}

		if u.publisher != nil {
			if err := u.publisher.PublishScalingEvent(ctx, rabbitmq.ScalingEventMessage{
				ClusterID:     clusterName,
				EventType:     "AUTO_UNCORDON",
				Status:        "completed",
				NodesAffected: []string{n.Name},
				Reason:        reason,
				OccurredAt:    time.Now(),
			}); err != nil {
				u.log.Warn("failed to publish auto-uncordon event", zap.String("node", n.Name), zap.Error(err))
			}
		}
	}
}

// autoUncordonCandidate reports whether n should be auto-uncordoned, and
// if so, when its cordon taint was added. Deliberately conservative: any
// taint besides exactly node.kubernetes.io/unschedulable (a real
// maintenance cordon, a Karpenter disruption/drain taint, anything
// manually added) disqualifies the node -- this reconciler only ever
// reverses the one specific pattern it was built for.
func autoUncordonCandidate(n *entity.Node, gracePeriod time.Duration) (time.Time, bool) {
	if n.State != entity.NodeStateDeprovisioning {
		// node_adapter.go maps Spec.Unschedulable=true to this state --
		// the name is a legacy misnomer for a merely-cordoned node, not
		// an indication anything is actually being torn down.
		return time.Time{}, false
	}
	if n.Annotations[entity.CordonedByAnnotation] != "" {
		// Cordoned on purpose through nodes-manager (or by anyone who set
		// the annotation): never ours to reverse.
		return time.Time{}, false
	}
	if len(n.Taints) != 1 || n.Taints[0].Key != unschedulableTaintKey {
		return time.Time{}, false
	}
	taintAddedAt := n.Taints[0].TimeAdded
	if taintAddedAt.IsZero() || time.Since(taintAddedAt) < gracePeriod {
		return time.Time{}, false
	}

	for _, c := range n.Conditions {
		if c.Type != "Ready" {
			continue
		}
		if c.Status != "True" {
			return time.Time{}, false
		}
		if c.LastTransitionTime.After(taintAddedAt) {
			// Went NotReady at some point during the cordon window --
			// something real may have happened; too risky to reverse.
			return time.Time{}, false
		}
	}

	return taintAddedAt, true
}
