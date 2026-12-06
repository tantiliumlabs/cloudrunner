package kubernetes

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

type KubernetesService struct {
	clientset      *kubernetes.Clientset
	tenantResolver *TenantClientResolver
}

// NewKubernetesService wires the host-cluster clientset used by the
// CreateDeployment/UpdateDeployment/DeleteDeployment dev/local fallback
// path. tenantResolver is optional (nil in dev/local, where there's no
// app-controller/GitOps and no tenant vClusters to resolve) -- pass one via
// NewTenantAwareKubernetesService once GitOps is configured.
func NewKubernetesService(clientset *kubernetes.Clientset) *KubernetesService {
	return &KubernetesService{clientset: clientset}
}

// NewTenantAwareKubernetesService is NewKubernetesService plus a resolver
// so GetDeployment/ScaleDeployment/RestartDeployment/GetPods/GetEvents/
// GetLogs target the app's actual tenant vCluster instead of the host
// cluster.
func NewTenantAwareKubernetesService(clientset *kubernetes.Clientset, tenantResolver *TenantClientResolver) *KubernetesService {
	return &KubernetesService{clientset: clientset, tenantResolver: tenantResolver}
}

// resolveClientset returns the clientset a read/operate call should target:
// the tenant's vCluster when a resolver is configured and cloudSpaceID is
// given, otherwise the host clientset (dev/local, or callers that predate
// tenant scoping). When a resolver IS configured, a resolution failure is
// returned as an error rather than silently falling back to the host
// clientset -- silently falling back would just reproduce the original bug
// this resolver exists to fix (looking in the wrong cluster and finding
// nothing). tenantCRName disambiguates which vCluster to target when a
// CloudSpace owns more than one; empty keeps the old "any Ready vCluster"
// behavior via TenantClientResolver.Resolve.
func (s *KubernetesService) resolveClientset(ctx context.Context, cloudSpaceID, tenantCRName string) (*kubernetes.Clientset, error) {
	if s.tenantResolver != nil && cloudSpaceID != "" {
		return s.tenantResolver.ResolveNamed(ctx, cloudSpaceID, tenantCRName)
	}
	if s.clientset == nil {
		return nil, fmt.Errorf("kubernetes client not configured")
	}
	return s.clientset, nil
}

// NewInClusterOrKubeconfig creates a Kubernetes clientset from in-cluster config
// or falls back to the default kubeconfig path for local development.
func NewInClusterOrKubeconfig() (*kubernetes.Clientset, error) {
	// Try in-cluster config first
	cfg, err := rest.InClusterConfig()
	if err != nil {
		// Fallback to kubeconfig (e.g. ~/.kube/config)
		kubeconfig := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
			clientcmd.NewDefaultClientConfigLoadingRules(),
			&clientcmd.ConfigOverrides{},
		)
		cfg, err = kubeconfig.ClientConfig()
		if err != nil {
			return nil, err
		}
	}

	return kubernetes.NewForConfig(cfg)
}

func (s *KubernetesService) CreateDeployment(ctx context.Context, app *models.App) error {
	if s.clientset == nil {
		return nil
	}

	deployment := buildDeploymentSpec(app)
	_, err := s.clientset.AppsV1().
		Deployments(app.Namespace).
		Create(ctx, deployment, metav1.CreateOptions{})
	return err
}

func (s *KubernetesService) GetDeployment(ctx context.Context, cloudSpaceID, tenantCRName, namespace, name string) (*models.App, error) {
	clientset, err := s.resolveClientset(ctx, cloudSpaceID, tenantCRName)
	if err != nil {
		return nil, err
	}

	deploy, err := clientset.AppsV1().
		Deployments(namespace).
		Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}

	return mapDeploymentToApp(deploy), nil
}

func (s *KubernetesService) GetRolloutStatus(ctx context.Context, cloudSpaceID, tenantCRName, namespace, name string) (*ports.RolloutStatus, error) {
	clientset, err := s.resolveClientset(ctx, cloudSpaceID, tenantCRName)
	if err != nil {
		return nil, err
	}

	deploy, err := clientset.AppsV1().Deployments(namespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	rs := &ports.RolloutStatus{
		Generation:         deploy.Generation,
		ObservedGeneration: deploy.Status.ObservedGeneration,
		DesiredReplicas:    1,
		TotalReplicas:      deploy.Status.Replicas,
		UpdatedReplicas:    deploy.Status.UpdatedReplicas,
		AvailableReplicas:  deploy.Status.AvailableReplicas,
	}
	if deploy.Spec.Replicas != nil {
		rs.DesiredReplicas = *deploy.Spec.Replicas
	}
	if len(deploy.Spec.Template.Spec.Containers) > 0 {
		rs.Image = deploy.Spec.Template.Spec.Containers[0].Image
	}
	for _, c := range deploy.Status.Conditions {
		if c.Type == appsv1.DeploymentProgressing && c.Status == corev1.ConditionFalse && c.Reason == "ProgressDeadlineExceeded" {
			rs.ProgressDeadlineExceeded = true
			rs.Message = c.Message
		}
	}
	return rs, nil
}

func (s *KubernetesService) UpdateDeployment(ctx context.Context, app *models.App) error {
	if s.clientset == nil {
		return nil
	}

	deployment := buildDeploymentSpec(app)
	_, err := s.clientset.AppsV1().
		Deployments(app.Namespace).
		Update(ctx, deployment, metav1.UpdateOptions{})
	return err
}

func (s *KubernetesService) DeleteDeployment(ctx context.Context, namespace, name string) error {
	if s.clientset == nil {
		return nil
	}
	return s.clientset.AppsV1().
		Deployments(namespace).
		Delete(ctx, name, metav1.DeleteOptions{})
}

func (s *KubernetesService) ScaleDeployment(ctx context.Context, cloudSpaceID, tenantCRName, namespace, name string, replicas int32) error {
	clientset, err := s.resolveClientset(ctx, cloudSpaceID, tenantCRName)
	if err != nil {
		return err
	}

	scale, err := clientset.AppsV1().
		Deployments(namespace).
		GetScale(ctx, name, metav1.GetOptions{})
	if err != nil {
		return err
	}

	scale.Spec.Replicas = replicas
	_, err = clientset.AppsV1().
		Deployments(namespace).
		UpdateScale(ctx, name, scale, metav1.UpdateOptions{})
	return err
}

func (s *KubernetesService) RestartDeployment(ctx context.Context, cloudSpaceID, tenantCRName, namespace, name string) error {
	clientset, err := s.resolveClientset(ctx, cloudSpaceID, tenantCRName)
	if err != nil {
		return err
	}

	patch := []byte(`{"spec": {"template": {"metadata": {"annotations": {"kubeopera.io/restarted-at": "` + time.Now().Format(time.RFC3339Nano) + `"}}}}}`)
	_, err = clientset.AppsV1().
		Deployments(namespace).
		Patch(ctx, name, types.StrategicMergePatchType, patch, metav1.PatchOptions{})
	return err
}

func (s *KubernetesService) GetPods(ctx context.Context, cloudSpaceID, tenantCRName, namespace, appName string) ([]*corev1.Pod, error) {
	clientset, err := s.resolveClientset(ctx, cloudSpaceID, tenantCRName)
	if err != nil {
		return nil, err
	}

	selector := fmt.Sprintf("app=%s", appName)
	podList, err := clientset.CoreV1().
		Pods(namespace).
		List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return nil, err
	}

	var pods []*corev1.Pod
	for i := range podList.Items {
		p := podList.Items[i]
		pods = append(pods, &p)
	}
	return pods, nil
}

func (s *KubernetesService) GetEvents(ctx context.Context, cloudSpaceID, tenantCRName, namespace string) ([]corev1.Event, error) {
	clientset, err := s.resolveClientset(ctx, cloudSpaceID, tenantCRName)
	if err != nil {
		return nil, err
	}

	events, err := clientset.CoreV1().
		Events(namespace).
		List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	return events.Items, nil
}

func (s *KubernetesService) GetLogs(ctx context.Context, cloudSpaceID, tenantCRName, namespace, podName string, options ports.LogOptions) ([]string, error) {
	clientset, err := s.resolveClientset(ctx, cloudSpaceID, tenantCRName)
	if err != nil {
		return nil, err
	}

	req := clientset.CoreV1().
		Pods(namespace).
		GetLogs(podName, &corev1.PodLogOptions{
			Container: options.Container,
			TailLines: int64Ptr(int64(options.Tail)),
			Follow:    options.Follow,
		})

	result := req.Do(ctx)
	if result.Error() != nil {
		return nil, result.Error()
	}

	bytes, err := result.Raw()
	if err != nil {
		return nil, err
	}

	// Simple split by newline
	lines := []string{}
	current := ""
	for _, b := range bytes {
		if b == '\n' {
			lines = append(lines, current)
			current = ""
		} else {
			current += string(b)
		}
	}
	if current != "" {
		lines = append(lines, current)
	}
	return lines, nil
}

// systemNamespaces are excluded from ListVClusterPods/ListVClusterEvents --
// a tenant's vCluster still has its own kube-system etc. (plus flux-system,
// where the GitOps machinery itself lives), and a tenant customer has no
// reason to see any of that in a "my apps" view.
var systemNamespaces = map[string]bool{
	"kube-system":     true,
	"kube-public":     true,
	"kube-node-lease": true,
	"flux-system":     true,
}

// ListVClusterPods/ListVClusterEvents span every app's namespace inside the
// tenant's vCluster -- unlike GetPods/GetEvents above, which target one
// app's own namespace, these back the tenant dashboard's Workloads/Home/
// Performance views, which show a whole vCluster's pods at once. Always
// requires cloudSpaceID and a configured tenant resolver: unlike
// resolveClientset's other callers, there is no sensible host-cluster
// fallback for "list my whole vCluster" -- silently listing the ADMIN host
// cluster instead would be a real data leak, so this fails closed rather
// than falling through.
func (s *KubernetesService) ListVClusterPods(ctx context.Context, cloudSpaceID, tenantCRName string) ([]*corev1.Pod, error) {
	if cloudSpaceID == "" || s.tenantResolver == nil {
		return nil, fmt.Errorf("cloud space id and a tenant resolver are required")
	}
	clientset, err := s.tenantResolver.ResolveNamed(ctx, cloudSpaceID, tenantCRName)
	if err != nil {
		return nil, err
	}

	podList, err := clientset.CoreV1().Pods("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}

	pods := make([]*corev1.Pod, 0, len(podList.Items))
	for i := range podList.Items {
		p := &podList.Items[i]
		if systemNamespaces[p.Namespace] {
			continue
		}
		pods = append(pods, p)
	}
	return pods, nil
}

func (s *KubernetesService) ListVClusterEvents(ctx context.Context, cloudSpaceID, tenantCRName string) ([]corev1.Event, error) {
	if cloudSpaceID == "" || s.tenantResolver == nil {
		return nil, fmt.Errorf("cloud space id and a tenant resolver are required")
	}
	clientset, err := s.tenantResolver.ResolveNamed(ctx, cloudSpaceID, tenantCRName)
	if err != nil {
		return nil, err
	}

	eventList, err := clientset.CoreV1().Events("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}

	events := make([]corev1.Event, 0, len(eventList.Items))
	for _, e := range eventList.Items {
		if systemNamespaces[e.Namespace] {
			continue
		}
		events = append(events, e)
	}
	return events, nil
}

// ListVClusterDeployments/Services/Ingresses/PVCs/Jobs/CronJobs mirror
// ListVClusterPods/ListVClusterEvents exactly -- same fail-closed
// requirements, same systemNamespaces filter, same tenantCRName
// disambiguation. Only the k8s resource type and its typed clientset call
// differ.

func (s *KubernetesService) ListVClusterDeployments(ctx context.Context, cloudSpaceID, tenantCRName string) ([]*appsv1.Deployment, error) {
	if cloudSpaceID == "" || s.tenantResolver == nil {
		return nil, fmt.Errorf("cloud space id and a tenant resolver are required")
	}
	clientset, err := s.tenantResolver.ResolveNamed(ctx, cloudSpaceID, tenantCRName)
	if err != nil {
		return nil, err
	}

	list, err := clientset.AppsV1().Deployments("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	out := make([]*appsv1.Deployment, 0, len(list.Items))
	for i := range list.Items {
		d := &list.Items[i]
		if systemNamespaces[d.Namespace] {
			continue
		}
		out = append(out, d)
	}
	return out, nil
}

func (s *KubernetesService) ListVClusterServices(ctx context.Context, cloudSpaceID, tenantCRName string) ([]*corev1.Service, error) {
	if cloudSpaceID == "" || s.tenantResolver == nil {
		return nil, fmt.Errorf("cloud space id and a tenant resolver are required")
	}
	clientset, err := s.tenantResolver.ResolveNamed(ctx, cloudSpaceID, tenantCRName)
	if err != nil {
		return nil, err
	}

	list, err := clientset.CoreV1().Services("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	out := make([]*corev1.Service, 0, len(list.Items))
	for i := range list.Items {
		svc := &list.Items[i]
		if systemNamespaces[svc.Namespace] {
			continue
		}
		out = append(out, svc)
	}
	return out, nil
}

func (s *KubernetesService) ListVClusterIngresses(ctx context.Context, cloudSpaceID, tenantCRName string) ([]*networkingv1.Ingress, error) {
	if cloudSpaceID == "" || s.tenantResolver == nil {
		return nil, fmt.Errorf("cloud space id and a tenant resolver are required")
	}
	clientset, err := s.tenantResolver.ResolveNamed(ctx, cloudSpaceID, tenantCRName)
	if err != nil {
		return nil, err
	}

	list, err := clientset.NetworkingV1().Ingresses("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	out := make([]*networkingv1.Ingress, 0, len(list.Items))
	for i := range list.Items {
		ing := &list.Items[i]
		if systemNamespaces[ing.Namespace] {
			continue
		}
		out = append(out, ing)
	}
	return out, nil
}

func (s *KubernetesService) ListVClusterPVCs(ctx context.Context, cloudSpaceID, tenantCRName string) ([]*corev1.PersistentVolumeClaim, error) {
	if cloudSpaceID == "" || s.tenantResolver == nil {
		return nil, fmt.Errorf("cloud space id and a tenant resolver are required")
	}
	clientset, err := s.tenantResolver.ResolveNamed(ctx, cloudSpaceID, tenantCRName)
	if err != nil {
		return nil, err
	}

	list, err := clientset.CoreV1().PersistentVolumeClaims("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	out := make([]*corev1.PersistentVolumeClaim, 0, len(list.Items))
	for i := range list.Items {
		pvc := &list.Items[i]
		if systemNamespaces[pvc.Namespace] {
			continue
		}
		out = append(out, pvc)
	}
	return out, nil
}

func (s *KubernetesService) ListVClusterJobs(ctx context.Context, cloudSpaceID, tenantCRName string) ([]*batchv1.Job, error) {
	if cloudSpaceID == "" || s.tenantResolver == nil {
		return nil, fmt.Errorf("cloud space id and a tenant resolver are required")
	}
	clientset, err := s.tenantResolver.ResolveNamed(ctx, cloudSpaceID, tenantCRName)
	if err != nil {
		return nil, err
	}

	list, err := clientset.BatchV1().Jobs("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	out := make([]*batchv1.Job, 0, len(list.Items))
	for i := range list.Items {
		j := &list.Items[i]
		if systemNamespaces[j.Namespace] {
			continue
		}
		out = append(out, j)
	}
	return out, nil
}

func (s *KubernetesService) ListVClusterCronJobs(ctx context.Context, cloudSpaceID, tenantCRName string) ([]*batchv1.CronJob, error) {
	if cloudSpaceID == "" || s.tenantResolver == nil {
		return nil, fmt.Errorf("cloud space id and a tenant resolver are required")
	}
	clientset, err := s.tenantResolver.ResolveNamed(ctx, cloudSpaceID, tenantCRName)
	if err != nil {
		return nil, err
	}

	list, err := clientset.BatchV1().CronJobs("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	out := make([]*batchv1.CronJob, 0, len(list.Items))
	for i := range list.Items {
		cj := &list.Items[i]
		if systemNamespaces[cj.Namespace] {
			continue
		}
		out = append(out, cj)
	}
	return out, nil
}

// ListDeploymentRevisions reads one app's rollout history straight from its
// tenant vCluster's ReplicaSets -- the same objects "kubectl rollout
// history" reads, filtered to those owned (via ControllerRef) by the app's
// own Deployment. Unlike ListVClusterPods/Events above, this targets one
// specific app (namespace == appName, per this platform's convention), so
// it uses resolveClientset (the per-app resolver) rather than the
// vCluster-wide fail-closed pattern.
func (s *KubernetesService) ListDeploymentRevisions(ctx context.Context, cloudSpaceID, tenantCRName, namespace, appName string) ([]ports.DeploymentRevision, error) {
	clientset, err := s.resolveClientset(ctx, cloudSpaceID, tenantCRName)
	if err != nil {
		return nil, err
	}

	rsList, err := clientset.AppsV1().ReplicaSets(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}

	revisions := make([]ports.DeploymentRevision, 0, len(rsList.Items))
	for i := range rsList.Items {
		rs := &rsList.Items[i]
		if !isControlledByDeployment(rs, appName) {
			continue
		}

		revision, _ := strconv.Atoi(rs.Annotations["deployment.kubernetes.io/revision"])
		rev := ports.DeploymentRevision{
			Revision:    revision,
			Replicas:    rs.Status.Replicas,
			CreatedAt:   rs.CreationTimestamp.Time,
			IsCurrent:   rs.Status.Replicas > 0,
			ChangeCause: rs.Annotations["kubernetes.io/change-cause"],
		}

		if len(rs.Spec.Template.Spec.Containers) > 0 {
			c := rs.Spec.Template.Spec.Containers[0]
			rev.Image = c.Image
			if len(c.Ports) > 0 {
				rev.Port = int(c.Ports[0].ContainerPort)
			}
			for _, e := range c.Env {
				if e.ValueFrom != nil && e.ValueFrom.SecretKeyRef != nil {
					// A sealed variable: its value isn't in the Deployment.
					// Marked secret with no value, so a rollback keeps the
					// app's current value (AppService.prepareEnvVars).
					rev.EnvVars = append(rev.EnvVars, models.EnvVar{Key: e.Name, IsSecret: true})
					continue
				}
				rev.EnvVars = append(rev.EnvVars, models.EnvVar{Key: e.Name, Value: e.Value})
			}
			rev.Resources = models.Resources{
				Requests: models.ResourceSpec{
					CPU:    c.Resources.Requests.Cpu().String(),
					Memory: c.Resources.Requests.Memory().String(),
				},
				Limits: models.ResourceSpec{
					CPU:    c.Resources.Limits.Cpu().String(),
					Memory: c.Resources.Limits.Memory().String(),
				},
			}
		}

		revisions = append(revisions, rev)
	}

	sort.Slice(revisions, func(i, j int) bool { return revisions[i].Revision > revisions[j].Revision })

	// Steady state has exactly one ReplicaSet with Replicas > 0 (marked
	// IsCurrent above). Mid-rollout, or if a scale-to-zero has left none
	// with live replicas, fall back to the highest revision number so the
	// UI still has exactly one "current" row instead of none.
	hasCurrent := false
	for _, r := range revisions {
		if r.IsCurrent {
			hasCurrent = true
			break
		}
	}
	if !hasCurrent && len(revisions) > 0 {
		revisions[0].IsCurrent = true
	}

	return revisions, nil
}

// isControlledByDeployment reports whether rs is owned (as controller) by
// the Deployment named deploymentName -- the same ControllerRef check
// "kubectl rollout history" relies on.
func isControlledByDeployment(rs *appsv1.ReplicaSet, deploymentName string) bool {
	for _, ref := range rs.OwnerReferences {
		if ref.Kind == "Deployment" && ref.Name == deploymentName && ref.Controller != nil && *ref.Controller {
			return true
		}
	}
	return false
}

func buildDeploymentSpec(app *models.App) *appsv1.Deployment {
	replicas := int32(app.Replicas.Desired)
	if replicas == 0 {
		replicas = 1
	}

	labels := map[string]string{
		"app": app.Name,
	}

	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      app.Name,
			Namespace: app.Namespace,
			Labels:    labels,
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{
				MatchLabels: labels,
			},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels: labels,
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name:  app.Name,
							Image: app.Image,
							Ports: []corev1.ContainerPort{
								{
									ContainerPort: int32(app.Configuration.Port),
								},
							},
							LivenessProbe:  buildProbe(app.Configuration.HealthChecks.Liveness, app.Configuration.Port),
							ReadinessProbe: buildProbe(app.Configuration.HealthChecks.Readiness, app.Configuration.Port),
						},
					},
				},
			},
		},
	}
}

func mapDeploymentToApp(deploy *appsv1.Deployment) *models.App {
	replicas := int32(0)
	available := int32(0)
	ready := int32(0)
	if deploy.Spec.Replicas != nil {
		replicas = *deploy.Spec.Replicas
	}
	if deploy.Status.AvailableReplicas > 0 {
		available = deploy.Status.AvailableReplicas
	}
	if deploy.Status.ReadyReplicas > 0 {
		ready = deploy.Status.ReadyReplicas
	}

	return &models.App{
		Name:      deploy.Name,
		Namespace: deploy.Namespace,
		Replicas: models.Replicas{
			Desired:   int(replicas),
			Available: int(available),
			Ready:     int(ready),
		},
		Status: deploymentStatus(deploy, replicas, available),
		Health: deploymentHealth(replicas, ready),
	}
}

// deploymentStatus/deploymentHealth derive App.Status/Health from live
// replica counts -- this function previously left both as the zero value
// on every call, silently discarding whatever GetApp/CreateApp had set
// them to, since GetApp always overwrites with this function's result
// once s.k8sService is configured.
//
// available < desired alone used to map straight to AppStatusError --
// every normal rollout passes through exactly this state for a few seconds
// (image pull, readiness probe warmup), so that flashed a false "error" on
// every single deploy. Now only the Deployment's own ReplicaFailure
// condition (set by the Deployment controller for genuine problems: quota
// exceeded, persistent CrashLoopBackOff, etc.) reports Error; a merely
// still-converging Deployment reports AppStatusDeploying instead.
func deploymentStatus(deploy *appsv1.Deployment, desired, available int32) models.AppStatus {
	if desired == 0 {
		return models.AppStatusStopped
	}
	for _, c := range deploy.Status.Conditions {
		if c.Type == appsv1.DeploymentReplicaFailure && c.Status == corev1.ConditionTrue {
			return models.AppStatusError
		}
	}
	if available < desired {
		return models.AppStatusDeploying
	}
	return models.AppStatusRunning
}

func deploymentHealth(desired, ready int32) models.HealthStatus {
	if desired == 0 {
		return models.HealthHealthy
	}
	switch {
	case ready == 0:
		return models.HealthUnhealthy
	case ready < desired:
		return models.HealthDegraded
	default:
		return models.HealthHealthy
	}
}

func buildProbe(h models.HealthCheck, port int) *corev1.Probe {
	if h.Path == "" {
		return nil
	}

	return &corev1.Probe{
		ProbeHandler: corev1.ProbeHandler{
			HTTPGet: &corev1.HTTPGetAction{
				Path: h.Path,
				Port: intstr.FromInt(port),
			},
		},
		InitialDelaySeconds: int32(h.InitialDelay),
		PeriodSeconds:       int32(h.Period),
	}
}

func int64Ptr(i int64) *int64 {
	return &i
}
