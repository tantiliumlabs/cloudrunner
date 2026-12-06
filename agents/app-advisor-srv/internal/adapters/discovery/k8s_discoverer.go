// Package discovery provides K8s-native app discovery using the in-cluster API.
// The discoverer is intentionally scoped to the vCluster it is deployed in;
// rest.InClusterConfig() naturally limits access to that vCluster only.
package discovery

import (
	"context"
	"fmt"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/tantiliumlabs/cloudrunner/agents/app-advisor-srv/internal/core/domain"
)

// infraImages are workload images that should be skipped — they are infrastructure, not business apps.
var infraImages = []string{
	"postgres", "mysql", "mariadb", "redis", "kafka", "zookeeper",
	"elasticsearch", "kibana", "mongodb", "rabbitmq", "prometheus",
	"grafana", "nginx", "envoy", "istio", "jaeger", "fluentd",
}

// K8sDiscoverer discovers Deployments, StatefulSets, Jobs, and CronJobs
// using the Kubernetes API of the vCluster this service is deployed in.
type K8sDiscoverer struct {
	client     kubernetes.Interface
	classifier *HeuristicClassifier
}

// New creates a K8sDiscoverer using in-cluster config, falling back to kubeconfig for local dev.
func New(kubeconfig string) (*K8sDiscoverer, error) {
	var cfg *rest.Config
	var err error

	cfg, err = rest.InClusterConfig()
	if err != nil {
		if kubeconfig != "" {
			cfg, err = clientcmd.BuildConfigFromFlags("", kubeconfig)
		} else {
			cfg, err = clientcmd.BuildConfigFromFlags("", clientcmd.RecommendedHomeFile)
		}
		if err != nil {
			return nil, fmt.Errorf("k8s config: %w", err)
		}
	}

	client, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("k8s client: %w", err)
	}

	return &K8sDiscoverer{
		client:     client,
		classifier: &HeuristicClassifier{},
	}, nil
}

// DiscoverApps lists all non-infra workloads across all namespaces.
func (d *K8sDiscoverer) DiscoverApps(ctx context.Context) ([]*domain.DiscoveredApp, error) {
	var apps []*domain.DiscoveredApp

	deployments, err := d.client.AppsV1().Deployments("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list deployments: %w", err)
	}
	for _, dep := range deployments.Items {
		if app := d.fromDeployment(&dep); app != nil {
			apps = append(apps, app)
		}
	}

	statefulsets, err := d.client.AppsV1().StatefulSets("").List(ctx, metav1.ListOptions{})
	if err == nil {
		for _, ss := range statefulsets.Items {
			if app := d.fromStatefulSet(&ss); app != nil {
				apps = append(apps, app)
			}
		}
	}

	jobs, err := d.client.BatchV1().Jobs("").List(ctx, metav1.ListOptions{})
	if err == nil {
		for _, j := range jobs.Items {
			if app := d.fromJob(&j); app != nil {
				apps = append(apps, app)
			}
		}
	}

	cronJobs, err := d.client.BatchV1().CronJobs("").List(ctx, metav1.ListOptions{})
	if err == nil {
		for _, cj := range cronJobs.Items {
			if app := d.fromCronJob(&cj); app != nil {
				apps = append(apps, app)
			}
		}
	}

	return apps, nil
}

func (d *K8sDiscoverer) fromDeployment(dep *appsv1.Deployment) *domain.DiscoveredApp {
	image := primaryImage(dep.Spec.Template.Spec.Containers)
	if isInfra(image) {
		return nil
	}
	app := &domain.DiscoveredApp{
		Name:         dep.Name,
		Namespace:    dep.Namespace,
		Kind:         "Deployment",
		Image:        image,
		Labels:       dep.Labels,
		Annotations:  dep.Annotations,
		EnvVarKeys:   envVarKeys(dep.Spec.Template.Spec.Containers),
		ServicePorts: containerPorts(dep.Spec.Template.Spec.Containers),
	}
	if dep.Spec.Replicas != nil {
		app.Replicas = *dep.Spec.Replicas
	}
	d.classify(app)
	return app
}

func (d *K8sDiscoverer) fromStatefulSet(ss *appsv1.StatefulSet) *domain.DiscoveredApp {
	image := primaryImage(ss.Spec.Template.Spec.Containers)
	if isInfra(image) {
		return nil
	}
	app := &domain.DiscoveredApp{
		Name:         ss.Name,
		Namespace:    ss.Namespace,
		Kind:         "StatefulSet",
		Image:        image,
		Labels:       ss.Labels,
		Annotations:  ss.Annotations,
		EnvVarKeys:   envVarKeys(ss.Spec.Template.Spec.Containers),
		ServicePorts: containerPorts(ss.Spec.Template.Spec.Containers),
		HasPVC:       len(ss.Spec.VolumeClaimTemplates) > 0,
	}
	if ss.Spec.Replicas != nil {
		app.Replicas = *ss.Spec.Replicas
	}
	d.classify(app)
	return app
}

func (d *K8sDiscoverer) fromJob(j *batchv1.Job) *domain.DiscoveredApp {
	image := primaryImage(j.Spec.Template.Spec.Containers)
	if isInfra(image) {
		return nil
	}
	app := &domain.DiscoveredApp{
		Name:        j.Name,
		Namespace:   j.Namespace,
		Kind:        "Job",
		Image:       image,
		Labels:      j.Labels,
		Annotations: j.Annotations,
		EnvVarKeys:  envVarKeys(j.Spec.Template.Spec.Containers),
	}
	d.classify(app)
	return app
}

func (d *K8sDiscoverer) fromCronJob(cj *batchv1.CronJob) *domain.DiscoveredApp {
	image := primaryImage(cj.Spec.JobTemplate.Spec.Template.Spec.Containers)
	if isInfra(image) {
		return nil
	}
	app := &domain.DiscoveredApp{
		Name:        cj.Name,
		Namespace:   cj.Namespace,
		Kind:        "CronJob",
		Image:       image,
		Labels:      cj.Labels,
		Annotations: cj.Annotations,
		EnvVarKeys:  envVarKeys(cj.Spec.JobTemplate.Spec.Template.Spec.Containers),
	}
	d.classify(app)
	return app
}

func (d *K8sDiscoverer) classify(app *domain.DiscoveredApp) {
	dt, conf, by := d.classifier.Classify(app)
	app.ClassifiedDomain = dt
	app.ClassificationConf = conf
	app.ClassifiedBy = by
}

// ─── Helpers ──────────────────────────────────────────────────────────────────

func primaryImage(containers []corev1.Container) string {
	if len(containers) == 0 {
		return ""
	}
	return containers[0].Image
}

func envVarKeys(containers []corev1.Container) []string {
	seen := make(map[string]struct{})
	for _, c := range containers {
		for _, e := range c.Env {
			seen[e.Name] = struct{}{}
		}
	}
	keys := make([]string, 0, len(seen))
	for k := range seen {
		keys = append(keys, k)
	}
	return keys
}

func containerPorts(containers []corev1.Container) []int32 {
	var ports []int32
	for _, c := range containers {
		for _, p := range c.Ports {
			ports = append(ports, p.ContainerPort)
		}
	}
	return ports
}

func isInfra(image string) bool {
	lower := strings.ToLower(image)
	for _, infra := range infraImages {
		if strings.Contains(lower, infra) {
			return true
		}
	}
	return false
}
