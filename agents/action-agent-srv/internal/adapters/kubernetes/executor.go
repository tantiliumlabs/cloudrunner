package kubernetes

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"time"

	policyv1 "k8s.io/api/policy/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/tantiliumlabs/cloudrunner/agents/action-agent-srv/internal/core/domain"
)

var (
	k8sMonitorURL    = envOr("K8S_MONITOR_URL", "http://k8s-monitor-srv:8085")
	canaryEnabled    = envBool("CANARY_ENABLED", true)
	canarySettleS    = envInt("CANARY_SETTLE_SECONDS", 60)
	canaryHealthDrop = envFloat("CANARY_ROLLBACK_HEALTH_DROP", 10.0)
)

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envBool(key string, def bool) bool {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return def
	}
	return b
}

func envInt(key string, def int) int {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return def
	}
	return n
}

func envFloat(key string, def float64) float64 {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return def
	}
	return f
}

type Executor struct {
	client kubernetes.Interface
}

func NewExecutor() (*Executor, error) {
	cfg, err := rest.InClusterConfig()
	if err != nil {
		cfg, err = clientcmd.BuildConfigFromFlags("", clientcmd.RecommendedHomeFile)
		if err != nil {
			return nil, fmt.Errorf("k8s config: %w", err)
		}
	}
	c, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("k8s client: %w", err)
	}
	return &Executor{client: c}, nil
}

// ─── Health Score (for canary verification) ───────────────────────────────────

func fetchHealthScore() (float64, bool) {
	cl := &http.Client{Timeout: 5 * time.Second}
	resp, err := cl.Get(k8sMonitorURL + "/api/health")
	if err != nil || resp.StatusCode != 200 {
		return 0, false
	}
	defer resp.Body.Close()
	var data struct {
		HealthScore float64 `json:"healthScore"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
		return 0, false
	}
	return data.HealthScore, true
}

// canaryVerify waits settle seconds then rolls back via rollbackFn if health drops.
func canaryVerify(ctx context.Context, target string, rollbackFn func() error) {
	if !canaryEnabled {
		return
	}
	pre, ok := fetchHealthScore()
	if !ok {
		return
	}
	select {
	case <-ctx.Done():
		return
	case <-time.After(time.Duration(canarySettleS) * time.Second):
	}
	post, ok := fetchHealthScore()
	if !ok {
		return
	}
	if pre-post > canaryHealthDrop {
		slog.Warn("canary rollback triggered",
			"target", target,
			"pre_health", pre,
			"post_health", post,
			"drop", pre-post,
			"threshold", canaryHealthDrop,
		)
		if err := rollbackFn(); err != nil {
			slog.Error("rollback failed", "target", target, "err", err)
		}
	} else {
		slog.Info("canary promoted", "target", target, "pre", pre, "post", post)
	}
}

// ─── ScaleDeployment ──────────────────────────────────────────────────────────

// ScaleDeployment increments replica count by 1 (replicas=0) or to an explicit value.
// For scale-down it checks PDB first; for scale-up it runs canary verification.
func (e *Executor) ScaleDeployment(ctx context.Context, namespace, name string, replicas int32) error {
	deploy, err := e.client.AppsV1().Deployments(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("get deployment %s/%s: %w", namespace, name, err)
	}
	current := int32(1)
	if deploy.Spec.Replicas != nil {
		current = *deploy.Spec.Replicas
	}
	target := current + 1
	if replicas > 0 {
		target = replicas
	}

	// PDB check for scale-down
	if target < current {
		if blocked, reason := e.pdbBlocksScaleDown(ctx, namespace, name, current); blocked {
			return fmt.Errorf("PDB violation: %s", reason)
		}
	}

	patch := map[string]interface{}{"spec": map[string]interface{}{"replicas": target}}
	data, _ := json.Marshal(patch)
	_, err = e.client.AppsV1().Deployments(namespace).Patch(ctx, name, types.MergePatchType, data, metav1.PatchOptions{})
	if err != nil {
		return err
	}

	// Canary verification for scale-up (async, doesn't block caller)
	if target > current {
		go canaryVerify(context.Background(), fmt.Sprintf("%s/%s", namespace, name), func() error {
			rollback := map[string]interface{}{"spec": map[string]interface{}{"replicas": current}}
			d, _ := json.Marshal(rollback)
			_, err := e.client.AppsV1().Deployments(namespace).Patch(context.Background(), name, types.MergePatchType, d, metav1.PatchOptions{})
			return err
		})
	}
	return nil
}

// ─── RestartPod ───────────────────────────────────────────────────────────────

func (e *Executor) RestartPod(ctx context.Context, namespace, name string) error {
	return e.client.CoreV1().Pods(namespace).Delete(ctx, name, metav1.DeleteOptions{})
}

// ─── CordonNode ───────────────────────────────────────────────────────────────

func (e *Executor) CordonNode(ctx context.Context, name string) error {
	patch := map[string]interface{}{"spec": map[string]interface{}{"unschedulable": true}}
	data, _ := json.Marshal(patch)
	_, err := e.client.CoreV1().Nodes().Patch(ctx, name, types.MergePatchType, data, metav1.PatchOptions{})
	return err
}

// ─── UncordonNode ─────────────────────────────────────────────────────────────

func (e *Executor) UncordonNode(ctx context.Context, name string) error {
	patch := map[string]interface{}{"spec": map[string]interface{}{"unschedulable": false}}
	data, _ := json.Marshal(patch)
	_, err := e.client.CoreV1().Nodes().Patch(ctx, name, types.MergePatchType, data, metav1.PatchOptions{})
	return err
}

// ─── RollbackDeployment ───────────────────────────────────────────────────────

func (e *Executor) RollbackDeployment(ctx context.Context, namespace, name string) error {
	deploy, err := e.client.AppsV1().Deployments(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("get deployment %s/%s: %w", namespace, name, err)
	}
	annotations := deploy.Spec.Template.Annotations
	if annotations == nil {
		annotations = map[string]string{}
	}
	annotations["kubectl.kubernetes.io/restartedAt"] = metav1.Now().UTC().Format("2006-01-02T15:04:05Z")
	patch := map[string]interface{}{
		"spec": map[string]interface{}{
			"template": map[string]interface{}{
				"metadata": map[string]interface{}{"annotations": annotations},
			},
		},
	}
	data, _ := json.Marshal(patch)
	_, err = e.client.AppsV1().Deployments(namespace).Patch(ctx, name, types.MergePatchType, data, metav1.PatchOptions{})
	return err
}

// ─── DrainNode (PDB-aware via Eviction API) ───────────────────────────────────

// DrainNode cordons the node then evicts all non-DaemonSet pods using the Eviction API.
// Eviction automatically respects PodDisruptionBudgets — the API returns 429 if the
// eviction would violate a PDB, so we retry with backoff.
func (e *Executor) DrainNode(ctx context.Context, name string) error {
	if err := e.CordonNode(ctx, name); err != nil {
		return fmt.Errorf("cordon: %w", err)
	}

	pods, err := e.client.CoreV1().Pods("").List(ctx, metav1.ListOptions{
		FieldSelector: "spec.nodeName=" + name,
	})
	if err != nil {
		return fmt.Errorf("list pods on node %s: %w", name, err)
	}

	grace := int64(30)
	for _, pod := range pods.Items {
		// Skip DaemonSet-owned pods
		isDaemonSet := false
		for _, ref := range pod.OwnerReferences {
			if ref.Kind == "DaemonSet" {
				isDaemonSet = true
				break
			}
		}
		if isDaemonSet {
			continue
		}

		eviction := &policyv1.Eviction{
			ObjectMeta: metav1.ObjectMeta{
				Name:      pod.Name,
				Namespace: pod.Namespace,
			},
			DeleteOptions: &metav1.DeleteOptions{
				GracePeriodSeconds: &grace,
			},
		}

		// Retry with backoff to respect PDB (429 = PDB-blocked, retry later)
		if err := e.evictWithRetry(ctx, eviction); err != nil {
			return fmt.Errorf("evict pod %s/%s: %w", pod.Namespace, pod.Name, err)
		}
	}
	return nil
}

// evictWithRetry calls the Eviction API and retries on 429 (PDB block) up to 5 times.
func (e *Executor) evictWithRetry(ctx context.Context, eviction *policyv1.Eviction) error {
	const maxRetries = 5
	backoff := 5 * time.Second
	for i := 0; i < maxRetries; i++ {
		err := e.client.PolicyV1().Evictions(eviction.Namespace).Evict(ctx, eviction)
		if err == nil {
			return nil
		}
		// If context is done, stop
		if ctx.Err() != nil {
			return ctx.Err()
		}
		slog.Warn("eviction attempt failed, retrying with backoff",
			"pod", eviction.Name,
			"namespace", eviction.Namespace,
			"attempt", i+1,
			"err", err,
		)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 60*time.Second)
	}
	return fmt.Errorf("eviction of %s/%s failed after %d retries", eviction.Namespace, eviction.Name, maxRetries)
}

// ─── PDB helpers ─────────────────────────────────────────────────────────────

// pdbBlocksScaleDown returns (true, reason) if scaling the named deployment down by 1
// would violate any matching PodDisruptionBudget.
func (e *Executor) pdbBlocksScaleDown(ctx context.Context, namespace, deploymentName string, currentReplicas int32) (bool, string) {
	pdbs, err := e.client.PolicyV1().PodDisruptionBudgets(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		slog.Warn("could not list PDBs", "namespace", namespace, "err", err)
		return false, ""
	}
	for _, pdb := range pdbs.Items {
		if pdb.Spec.Selector == nil {
			continue
		}
		// Check if any pods of this deployment match the PDB selector by listing pods
		selector := metav1.FormatLabelSelector(pdb.Spec.Selector)
		pods, err := e.client.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
		if err != nil || len(pods.Items) == 0 {
			continue
		}
		// Check if these pods belong to the deployment in question
		belongsToDeployment := false
		for _, pod := range pods.Items {
			for _, ref := range pod.OwnerReferences {
				if ref.Kind == "ReplicaSet" {
					belongsToDeployment = true
					break
				}
			}
		}
		if !belongsToDeployment {
			continue
		}
		// MinAvailable check
		if pdb.Spec.MinAvailable != nil {
			if pdb.Spec.MinAvailable.Type == 0 { // IntOrString with int type
				minAvail := int32(pdb.Spec.MinAvailable.IntVal)
				if currentReplicas-1 < minAvail {
					return true, fmt.Sprintf("PDB %s requires minAvailable=%d, would have %d", pdb.Name, minAvail, currentReplicas-1)
				}
			}
		}
		// MaxUnavailable=0 check
		if pdb.Spec.MaxUnavailable != nil {
			if pdb.Spec.MaxUnavailable.Type == 0 && pdb.Spec.MaxUnavailable.IntVal == 0 {
				return true, fmt.Sprintf("PDB %s has maxUnavailable=0", pdb.Name)
			}
		}
	}
	return false, ""
}

func min(a, b time.Duration) time.Duration {
	if a < b {
		return a
	}
	return b
}

// ─── Dry-run plans ────────────────────────────────────────────────────────────

// PlanDrain lists what DrainNode would evict, changing nothing.
func (e *Executor) PlanDrain(ctx context.Context, name string) (*domain.DrainPlan, error) {
	node, err := e.client.CoreV1().Nodes().Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("get node %s: %w", name, err)
	}
	plan := &domain.DrainPlan{Node: name, Unschedulable: node.Spec.Unschedulable}
	for _, c := range node.Status.Conditions {
		if c.Type == "Ready" {
			plan.Ready = c.Status == "True"
		}
	}
	pods, err := e.client.CoreV1().Pods("").List(ctx, metav1.ListOptions{FieldSelector: "spec.nodeName=" + name})
	if err != nil {
		return nil, fmt.Errorf("list pods on node %s: %w", name, err)
	}
	for _, pod := range pods.Items {
		ref := domain.PodRef{Namespace: pod.Namespace, Name: pod.Name}
		daemon := false
		for _, o := range pod.OwnerReferences {
			ref.Owner = o.Kind + "/" + o.Name
			if o.Kind == "DaemonSet" {
				daemon = true
			}
		}
		if daemon {
			plan.Skipped = append(plan.Skipped, ref)
		} else {
			plan.Evict = append(plan.Evict, ref)
		}
	}
	plan.Summary = fmt.Sprintf("Cordon node %s and evict %d pod(s) through the Eviction API (PodDisruptionBudgets respected); %d DaemonSet pod(s) stay.", name, len(plan.Evict), len(plan.Skipped))
	return plan, nil
}

// PlanRollback describes what RollbackDeployment would do, changing nothing.
func (e *Executor) PlanRollback(ctx context.Context, namespace, name string) (*domain.RollbackPlan, error) {
	deploy, err := e.client.AppsV1().Deployments(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("get deployment %s/%s: %w", namespace, name, err)
	}
	plan := &domain.RollbackPlan{Namespace: namespace, Deployment: name, ReadyReplicas: deploy.Status.ReadyReplicas,
		Revision: deploy.Annotations["deployment.kubernetes.io/revision"]}
	if deploy.Spec.Replicas != nil {
		plan.Replicas = *deploy.Spec.Replicas
	}
	for _, c := range deploy.Spec.Template.Spec.Containers {
		plan.Images = append(plan.Images, c.Image)
	}
	plan.Summary = fmt.Sprintf("Restart the rollout of %s/%s: its %d pod(s) are replaced one by one with the same spec and images. The image and revision do not change.", namespace, name, plan.Replicas)
	return plan, nil
}
