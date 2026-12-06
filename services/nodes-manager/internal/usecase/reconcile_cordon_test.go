package usecase

import (
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
)

func cordonedNode(annotations map[string]string, cordonedFor time.Duration) *entity.Node {
	at := time.Now().Add(-cordonedFor)
	return &entity.Node{
		Name:        "w1",
		State:       entity.NodeStateDeprovisioning,
		Annotations: annotations,
		Taints:      []entity.Taint{{Key: unschedulableTaintKey, Effect: "NoSchedule", TimeAdded: at}},
		Conditions:  []entity.NodeCondition{{Type: "Ready", Status: "True", LastTransitionTime: at.Add(-time.Hour)}},
	}
}

func TestAutoUncordonReversesStrayCordons(t *testing.T) {
	if _, ok := autoUncordonCandidate(cordonedNode(nil, time.Hour), 15*time.Minute); !ok {
		t.Error("a bare cordon past the grace period should be reversed")
	}
	if _, ok := autoUncordonCandidate(cordonedNode(nil, 5*time.Minute), 15*time.Minute); ok {
		t.Error("a cordon inside the grace period must be left alone")
	}
}

func TestAutoUncordonLeavesDeliberateCordons(t *testing.T) {
	n := cordonedNode(map[string]string{entity.CordonedByAnnotation: entity.CordonedByNodesManager}, time.Hour)
	if _, ok := autoUncordonCandidate(n, 15*time.Minute); ok {
		t.Error("a cordon made through nodes-manager (page or drain) must never be auto-reversed")
	}
}
