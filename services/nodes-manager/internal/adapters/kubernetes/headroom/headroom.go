// Package headroom keeps placeholder pods on a cluster: one Deployment of
// pause pods per pool, at a priority below every real pod. Real pods
// preempt them, and the autoscaler (Karpenter or Cluster Autoscaler) buys
// a node for the placeholders that were pushed out, so the next real pod
// finds room at once. Plimsoll decides how many; this package only applies.
package headroom

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	schedulingv1 "k8s.io/api/scheduling/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/port"
)

const (
	// Namespace holds the placeholders on each cluster.
	Namespace = "capacity-headroom"
	// PriorityClass is theirs. Its value is -10, not lower: Cluster
	// Autoscaler ignores pending pods below -10 by default
	// (--expendable-pods-priority-cutoff), so lower placeholders would
	// never make it buy a node. Karpenter has no cut-off.
	PriorityClass = "capacity-headroom"
	Priority      = int32(-10)
	// PauseImage does nothing and needs no pull secret.
	PauseImage = "registry.k8s.io/pause:3.10"

	// MaxReplicas bounds one pool's set, whatever is asked.
	MaxReplicas = int32(200)

	KindLabel      = "capacity.kubeopera.io/pool-kind"
	managedByLabel = "app.kubernetes.io/managed-by"
	managedBy      = "nodes-manager"

	updatedByAnnotation = "capacity.kubeopera.io/updated-by"
	updatedAtAnnotation = "capacity.kubeopera.io/updated-at"
	reasonAnnotation    = "capacity.kubeopera.io/reason"
)

// ErrWouldLower: the change asked only to raise headroom, and it would lower it.
var ErrWouldLower = errors.New("the change would lower headroom, and only raising was allowed")

// Target says where a pool's placeholders must run.
type Target struct {
	Pool, Kind   string
	NodeSelector map[string]string
	Tolerations  []corev1.Toleration
}

// Change is the size asked for.
type Change struct {
	Replicas       int32
	PodCPUMillis   int64
	PodMemoryBytes int64
	Actor, Reason  string
	// OnlyRaise refuses any change that lowers the CPU or memory held, so
	// a caller allowed only to expand can't shrink by mistake or by race.
	OnlyRaise bool
}

// Validate checks a change on its own.
func (c Change) Validate() error {
	switch {
	case c.Replicas < 0 || c.Replicas > MaxReplicas:
		return fmt.Errorf("%w: replicas must be between 0 and %d", port.ErrInvalid, MaxReplicas)
	case c.Replicas > 0 && (c.PodCPUMillis < 1 || c.PodMemoryBytes < 1<<20):
		return fmt.Errorf("%w: each placeholder needs at least 1m CPU and 1Mi memory", port.ErrInvalid)
	case c.PodCPUMillis < 0 || c.PodMemoryBytes < 0:
		return fmt.Errorf("%w: sizes can't be negative", port.ErrInvalid)
	case len(c.Reason) > 1024:
		return fmt.Errorf("%w: reason is over 1024 characters", port.ErrInvalid)
	}
	return nil
}

// Manager applies placeholder sets on one cluster.
type Manager struct {
	kube  kubernetes.Interface
	image string
	now   func() time.Time
}

func New(kube kubernetes.Interface) *Manager {
	return &Manager{kube: kube, image: PauseImage, now: time.Now}
}

// List returns every pool's set.
func (m *Manager) List(ctx context.Context) ([]entity.HeadroomSet, error) {
	list, err := m.kube.AppsV1().Deployments(Namespace).List(ctx, metav1.ListOptions{
		LabelSelector: entity.HeadroomLabel + "=true," + managedByLabel + "=" + managedBy,
	})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return []entity.HeadroomSet{}, nil
		}
		return nil, err
	}
	out := make([]entity.HeadroomSet, 0, len(list.Items))
	for i := range list.Items {
		out = append(out, toSet(&list.Items[i]))
	}
	sort.Slice(out, func(a, b int) bool {
		if out[a].Kind != out[b].Kind {
			return out[a].Kind < out[b].Kind
		}
		return out[a].Pool < out[b].Pool
	})
	return out, nil
}

// Get returns one pool's set, or nil when it has none.
func (m *Manager) Get(ctx context.Context, kind, pool string) (*entity.HeadroomSet, error) {
	d, err := m.kube.AppsV1().Deployments(Namespace).Get(ctx, Name(kind, pool), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	s := toSet(d)
	return &s, nil
}

// Set sizes a pool's placeholders. Setting the size it already has
// changes nothing, so a retried or repeated call is safe.
func (m *Manager) Set(ctx context.Context, t Target, c Change) (*entity.HeadroomSet, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	if err := ValidPool(t.Kind, t.Pool); err != nil {
		return nil, err
	}
	if c.Replicas == 0 {
		c.PodCPUMillis, c.PodMemoryBytes = 0, 0
	}
	deps := m.kube.AppsV1().Deployments(Namespace)
	cur, err := deps.Get(ctx, Name(t.Kind, t.Pool), metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		cur = nil
	case err != nil:
		return nil, err
	}
	if cur != nil && c.OnlyRaise {
		old := toSet(cur)
		next := entity.HeadroomSet{Replicas: c.Replicas, PodCPUMillis: c.PodCPUMillis, PodMemoryBytes: c.PodMemoryBytes}
		if next.Total().CPUMillis < old.Total().CPUMillis || next.Total().MemoryBytes < old.Total().MemoryBytes {
			return nil, ErrWouldLower
		}
	}
	if cur == nil && c.Replicas == 0 {
		return &entity.HeadroomSet{Pool: t.Pool, Kind: t.Kind}, nil
	}
	if err := m.ensureBase(ctx); err != nil {
		return nil, err
	}
	want := m.deployment(t, c)
	if cur == nil {
		got, err := deps.Create(ctx, want, metav1.CreateOptions{})
		if err != nil {
			return nil, err
		}
		s := toSet(got)
		return &s, nil
	}
	if same(cur, want) {
		s := toSet(cur)
		return &s, nil
	}
	cur = cur.DeepCopy()
	cur.Labels, cur.Annotations, cur.Spec = want.Labels, want.Annotations, want.Spec
	got, err := deps.Update(ctx, cur, metav1.UpdateOptions{}) // resourceVersion from Get: a racing writer gets a conflict
	if apierrors.IsConflict(err) {
		return nil, fmt.Errorf("%w: the placeholders changed while this change was applied; read them again", port.ErrConflict)
	}
	if err != nil {
		return nil, err
	}
	s := toSet(got)
	return &s, nil
}

// ensureBase makes the namespace and the PriorityClass when missing. Each is
// read first: where GitOps owns them, nodes-manager needs only read access
// (an API server refuses a create it isn't allowed before it checks whether
// the object exists).
func (m *Manager) ensureBase(ctx context.Context) error {
	_, err := m.kube.CoreV1().Namespaces().Get(ctx, Namespace, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: Namespace, Labels: map[string]string{
			managedByLabel: managedBy,
			// pause runs as non-root with nothing mounted.
			"pod-security.kubernetes.io/enforce": "restricted",
		}}}
		_, err = m.kube.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{})
		if apierrors.IsAlreadyExists(err) {
			err = nil
		}
	}
	if err != nil {
		return fmt.Errorf("namespace %s: %w", Namespace, err)
	}

	got, err := m.kube.SchedulingV1().PriorityClasses().Get(ctx, PriorityClass, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		never := corev1.PreemptNever
		pc := &schedulingv1.PriorityClass{
			ObjectMeta:       metav1.ObjectMeta{Name: PriorityClass, Labels: map[string]string{managedByLabel: managedBy}},
			Value:            Priority,
			PreemptionPolicy: &never,
			Description:      "Placeholder pods that hold spare node capacity. Every real pod preempts them.",
		}
		got, err = m.kube.SchedulingV1().PriorityClasses().Create(ctx, pc, metav1.CreateOptions{})
		if apierrors.IsAlreadyExists(err) {
			got, err = m.kube.SchedulingV1().PriorityClasses().Get(ctx, PriorityClass, metav1.GetOptions{})
		}
	}
	if err != nil {
		return fmt.Errorf("PriorityClass %s: %w", PriorityClass, err)
	}
	// The value is immutable. Placeholders at any other priority could keep
	// real pods out, or never trigger a scale-up.
	if got.Value != Priority || got.PreemptionPolicy == nil || *got.PreemptionPolicy != corev1.PreemptNever {
		return fmt.Errorf("%w: PriorityClass %s exists with value %d; it must be %d with preemptionPolicy Never",
			port.ErrInvalid, PriorityClass, got.Value, Priority)
	}
	return nil
}

func (m *Manager) deployment(t Target, c Change) *appsv1.Deployment {
	labels := map[string]string{
		entity.HeadroomLabel:     "true",
		entity.HeadroomPoolLabel: t.Pool,
		KindLabel:                t.Kind,
		managedByLabel:           managedBy,
	}
	podLabels := map[string]string{
		entity.HeadroomLabel:     "true",
		entity.HeadroomPoolLabel: t.Pool,
		KindLabel:                t.Kind,
	}
	res := corev1.ResourceList{
		corev1.ResourceCPU:    *resource.NewMilliQuantity(c.PodCPUMillis, resource.DecimalSI),
		corev1.ResourceMemory: *resource.NewQuantity(c.PodMemoryBytes, resource.BinarySI),
	}
	replicas := c.Replicas
	zero := int64(0)
	no, yes := false, true
	uid := int64(65535)
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name: Name(t.Kind, t.Pool), Namespace: Namespace, Labels: labels,
			Annotations: map[string]string{
				updatedByAnnotation: c.Actor,
				updatedAtAnnotation: m.now().UTC().Format(time.RFC3339),
				reasonAnnotation:    c.Reason,
			},
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{MatchLabels: podLabels},
			// Recreate: a rolling update would add new placeholders before
			// removing old ones, and could buy a node for that moment.
			Strategy:             appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType},
			RevisionHistoryLimit: ptr(int32(2)),
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels: podLabels,
					// Placeholders never block a node's removal.
					Annotations: map[string]string{"cluster-autoscaler.kubernetes.io/safe-to-evict": "true"},
				},
				Spec: corev1.PodSpec{
					PriorityClassName:             PriorityClass,
					NodeSelector:                  t.NodeSelector,
					Tolerations:                   t.Tolerations,
					TerminationGracePeriodSeconds: &zero,
					AutomountServiceAccountToken:  &no,
					EnableServiceLinks:            &no,
					SecurityContext: &corev1.PodSecurityContext{
						RunAsNonRoot: &yes, RunAsUser: &uid, RunAsGroup: &uid,
						SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
					},
					Containers: []corev1.Container{{
						Name: "pause", Image: m.image, ImagePullPolicy: corev1.PullIfNotPresent,
						Resources: corev1.ResourceRequirements{Requests: res, Limits: res},
						SecurityContext: &corev1.SecurityContext{
							AllowPrivilegeEscalation: &no, ReadOnlyRootFilesystem: &yes,
							Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
						},
					}},
				},
			},
		},
	}
}

// same: the Deployment already has this size and placement.
func same(cur, want *appsv1.Deployment) bool {
	a, b := toSet(cur), toSet(want)
	if a.Replicas != b.Replicas || a.PodCPUMillis != b.PodCPUMillis || a.PodMemoryBytes != b.PodMemoryBytes {
		return false
	}
	cs, ws := cur.Spec.Template.Spec, want.Spec.Template.Spec
	return mapsEqual(cs.NodeSelector, ws.NodeSelector) && tolerationsEqual(cs.Tolerations, ws.Tolerations) &&
		cs.PriorityClassName == ws.PriorityClassName
}

func toSet(d *appsv1.Deployment) entity.HeadroomSet {
	s := entity.HeadroomSet{
		Pool: d.Labels[entity.HeadroomPoolLabel], Kind: d.Labels[KindLabel],
		Running:   d.Status.ReadyReplicas,
		UpdatedBy: d.Annotations[updatedByAnnotation], Reason: d.Annotations[reasonAnnotation],
	}
	if d.Spec.Replicas != nil {
		s.Replicas = *d.Spec.Replicas
	}
	if at, err := time.Parse(time.RFC3339, d.Annotations[updatedAtAnnotation]); err == nil {
		s.UpdatedAt = at
	}
	if cs := d.Spec.Template.Spec.Containers; len(cs) > 0 {
		s.PodCPUMillis = cs[0].Resources.Requests.Cpu().MilliValue()
		s.PodMemoryBytes = cs[0].Resources.Requests.Memory().Value()
	}
	return s
}

var unsafeChars = regexp.MustCompile(`[^a-z0-9-]+`)

// Name is the Deployment's name for a pool: readable, and unique even when
// two pool names differ only in case or punctuation.
func Name(kind, pool string) string {
	sum := sha256.Sum256([]byte(kind + "/" + pool))
	base := strings.Trim(unsafeChars.ReplaceAllString(strings.ToLower(kind+"-"+pool), "-"), "-")
	if len(base) > 40 {
		base = strings.TrimRight(base[:40], "-")
	}
	return "headroom-" + base + "-" + hex.EncodeToString(sum[:])[:8]
}

// ValidPool checks a pool can be named in a label.
func ValidPool(kind, pool string) error {
	if kind != entity.PoolKarpenter && kind != entity.PoolNodeGroup {
		return fmt.Errorf("%w: placeholders go in a Karpenter pool or a node group, not %q", port.ErrInvalid, kind)
	}
	if pool == "" || len(validation.IsValidLabelValue(pool)) > 0 {
		return fmt.Errorf("%w: pool name %q can't be used in a label", port.ErrInvalid, pool)
	}
	return nil
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

func tolerationsEqual(a, b []corev1.Toleration) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Key != b[i].Key || a[i].Operator != b[i].Operator || a[i].Value != b[i].Value || a[i].Effect != b[i].Effect {
			return false
		}
	}
	return true
}

func ptr[T any](v T) *T { return &v }
