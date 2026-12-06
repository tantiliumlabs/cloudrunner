// Package kubernetes starts and stops the cluster scanner workloads.
package kubernetes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"

	"github.com/tantiliumlabs/cloudrunner/services/security-api/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/security-api/internal/core/ports"
)

const (
	// PauseNodeSelector is added to a paused DaemonSet's pod template. No
	// node carries it, so the DaemonSet runs no pods until it is removed.
	PauseNodeSelector = "security.tantilium.io/scanners-paused"
	// ReplicasAnnotation remembers a Deployment's replicas while it is
	// scaled to zero.
	ReplicasAnnotation = "security.tantilium.io/scanner-replicas"
)

// Target is one scanner workload.
type Target struct {
	Name      string // shown to people, e.g. "Trivy"
	Kind      string // "deployment" or "daemonset"
	Namespace string
	Workload  string
}

// DefaultTargets is Trivy's operator, Falco, and Kyverno's background-scan
// and reports controllers. Kyverno's admission controller is left running:
// with it down, the API server would reject requests that a fail-closed
// policy webhook should have checked.
const DefaultTargets = "Trivy=deployment:trivy-system/trivy-operator," +
	"Falco=daemonset:falco/falco," +
	"Kyverno background scans=deployment:kyverno/kyverno-background-controller," +
	"Kyverno reports=deployment:kyverno/kyverno-reports-controller"

// ParseTargets reads "Name=kind:namespace/workload,..." (SCANNER_TARGETS).
func ParseTargets(spec string) ([]Target, error) {
	var out []Target
	for _, item := range strings.Split(spec, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		name, ref, ok := strings.Cut(item, "=")
		if !ok {
			return nil, fmt.Errorf("scanner target %q: want Name=kind:namespace/workload", item)
		}
		kind, path, ok := strings.Cut(ref, ":")
		ns, workload, ok2 := strings.Cut(path, "/")
		kind = strings.ToLower(strings.TrimSpace(kind))
		if !ok || !ok2 || ns == "" || workload == "" || (kind != "deployment" && kind != "daemonset") {
			return nil, fmt.Errorf("scanner target %q: want Name=kind:namespace/workload with kind deployment or daemonset", item)
		}
		out = append(out, Target{Name: strings.TrimSpace(name), Kind: kind, Namespace: strings.TrimSpace(ns), Workload: strings.TrimSpace(workload)})
	}
	if len(out) == 0 {
		return nil, errors.New("no scanner targets")
	}
	return out, nil
}

// Scanners runs and pauses Targets through the Kubernetes API.
type Scanners struct {
	client  kubernetes.Interface
	targets []Target
}

func NewScanners(client kubernetes.Interface, targets []Target) *Scanners {
	return &Scanners{client: client, targets: targets}
}

var _ ports.ScannerRuntime = (*Scanners)(nil)

// Apply runs or pauses every target. A target that isn't installed is
// skipped; other failures are returned together after trying them all.
func (s *Scanners) Apply(ctx context.Context, run bool) error {
	var errs []error
	for _, t := range s.targets {
		var err error
		switch t.Kind {
		case "deployment":
			err = s.applyDeployment(ctx, t, run)
		case "daemonset":
			err = s.applyDaemonSet(ctx, t, run)
		}
		if err != nil && !apierrors.IsNotFound(err) {
			errs = append(errs, fmt.Errorf("%s (%s/%s): %w", t.Name, t.Namespace, t.Workload, err))
		}
	}
	return errors.Join(errs...)
}

func (s *Scanners) applyDeployment(ctx context.Context, t Target, run bool) error {
	d, err := s.client.AppsV1().Deployments(t.Namespace).Get(ctx, t.Workload, metav1.GetOptions{})
	if err != nil {
		return err
	}
	current := int32(1)
	if d.Spec.Replicas != nil {
		current = *d.Spec.Replicas
	}
	var patch map[string]any
	switch {
	case run && current == 0:
		want := int32(1)
		if v, err := strconv.Atoi(d.Annotations[ReplicasAnnotation]); err == nil && v > 0 {
			want = int32(v)
		}
		patch = map[string]any{
			"metadata": map[string]any{"annotations": map[string]any{ReplicasAnnotation: nil}},
			"spec":     map[string]any{"replicas": want},
		}
	case !run && current > 0:
		patch = map[string]any{
			"metadata": map[string]any{"annotations": map[string]any{ReplicasAnnotation: strconv.Itoa(int(current))}},
			"spec":     map[string]any{"replicas": 0},
		}
	default:
		return nil
	}
	body, _ := json.Marshal(patch)
	_, err = s.client.AppsV1().Deployments(t.Namespace).Patch(ctx, t.Workload, types.MergePatchType, body, metav1.PatchOptions{FieldManager: "github.com/tantiliumlabs/cloudrunner/services/security-api"})
	return err
}

func (s *Scanners) applyDaemonSet(ctx context.Context, t Target, run bool) error {
	ds, err := s.client.AppsV1().DaemonSets(t.Namespace).Get(ctx, t.Workload, metav1.GetOptions{})
	if err != nil {
		return err
	}
	paused := ds.Spec.Template.Spec.NodeSelector[PauseNodeSelector] == "true"
	var value any
	switch {
	case run && paused:
		value = nil
	case !run && !paused:
		value = "true"
	default:
		return nil
	}
	body, _ := json.Marshal(map[string]any{
		"spec": map[string]any{"template": map[string]any{"spec": map[string]any{
			"nodeSelector": map[string]any{PauseNodeSelector: value},
		}}},
	})
	_, err = s.client.AppsV1().DaemonSets(t.Namespace).Patch(ctx, t.Workload, types.MergePatchType, body, metav1.PatchOptions{FieldManager: "github.com/tantiliumlabs/cloudrunner/services/security-api"})
	return err
}

// States reports every target, with an error message for any that can't
// be read (for example, not installed).
func (s *Scanners) States(ctx context.Context) []domain.ScannerState {
	out := make([]domain.ScannerState, 0, len(s.targets))
	for _, t := range s.targets {
		st := domain.ScannerState{Name: t.Name, Kind: t.Kind, Namespace: t.Namespace, Workload: t.Workload}
		switch t.Kind {
		case "deployment":
			d, err := s.client.AppsV1().Deployments(t.Namespace).Get(ctx, t.Workload, metav1.GetOptions{})
			if err != nil {
				st.Error = readError(err)
				break
			}
			if d.Spec.Replicas != nil {
				st.Desired = int(*d.Spec.Replicas)
			} else {
				st.Desired = 1
			}
			st.Ready = int(d.Status.ReadyReplicas)
			st.Paused = st.Desired == 0
		case "daemonset":
			ds, err := s.client.AppsV1().DaemonSets(t.Namespace).Get(ctx, t.Workload, metav1.GetOptions{})
			if err != nil {
				st.Error = readError(err)
				break
			}
			st.Desired = int(ds.Status.DesiredNumberScheduled)
			st.Ready = int(ds.Status.NumberReady)
			st.Paused = ds.Spec.Template.Spec.NodeSelector[PauseNodeSelector] == "true"
		}
		out = append(out, st)
	}
	return out
}

func readError(err error) string {
	switch {
	case apierrors.IsNotFound(err):
		return "not installed"
	case apierrors.IsForbidden(err):
		return "no permission to read it"
	default:
		return "could not read it"
	}
}
