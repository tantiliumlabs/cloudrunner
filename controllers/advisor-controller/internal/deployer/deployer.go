// Package deployer renders and applies the app-advisor-srv Deployment and RBAC
// manifests into a target vCluster using the provided client.
package deployer

import (
	"context"
	"fmt"
	"os"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	v1alpha1 "github.com/tantiliumlabs/cloudrunner/controllers/advisor-controller/api/v1alpha1"
)

const (
	advisorNamespace = "kubeopera-system"
	advisorPort      = 8105
)

// Deploy creates or updates the app-advisor-srv Deployment and required RBAC
// in the target vCluster. It uses the kubeconfig stored in the referenced Secret.
func Deploy(ctx context.Context, hostClient kubernetes.Interface, agent *v1alpha1.AdvisorAgent) error {
	// Load vCluster kubeconfig from the referenced Secret.
	secret, err := hostClient.CoreV1().Secrets(agent.Namespace).Get(ctx, agent.Spec.KubeconfigSecretRef, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("get kubeconfig secret %s: %w", agent.Spec.KubeconfigSecretRef, err)
	}
	kubeconfigData, ok := secret.Data["kubeconfig"]
	if !ok {
		return fmt.Errorf("secret %s has no 'kubeconfig' key", agent.Spec.KubeconfigSecretRef)
	}

	// Build a rest.Config for the vCluster.
	cfg, err := clientcmd.RESTConfigFromKubeConfig(kubeconfigData)
	if err != nil {
		return fmt.Errorf("parse vCluster kubeconfig: %w", err)
	}
	vClient, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return fmt.Errorf("vCluster client: %w", err)
	}

	// Load DATABASE_URL from its secret.
	dbURL := ""
	if agent.Spec.DatabaseURLSecretRef != "" {
		dbSecret, err := hostClient.CoreV1().Secrets(agent.Namespace).Get(ctx, agent.Spec.DatabaseURLSecretRef, metav1.GetOptions{})
		if err == nil {
			dbURL = string(dbSecret.Data["url"])
		}
	}

	// Load Anthropic API key from its secret.
	apiKey := ""
	if agent.Spec.AnthropicAPIKeySecretRef != "" {
		keySecret, err := hostClient.CoreV1().Secrets(agent.Namespace).Get(ctx, agent.Spec.AnthropicAPIKeySecretRef, metav1.GetOptions{})
		if err == nil {
			apiKey = string(keySecret.Data["api-key"])
		}
	}

	image := agent.Spec.AdvisorImage
	if image == "" {
		image = defaultAdvisorImage()
	}

	if err := ensureNamespace(ctx, vClient); err != nil {
		return err
	}
	if err := ensureRBAC(ctx, vClient); err != nil {
		return err
	}
	return ensureDeployment(ctx, vClient, agent, image, dbURL, apiKey, cfg)
}

func ensureNamespace(ctx context.Context, c kubernetes.Interface) error {
	_, err := c.CoreV1().Namespaces().Get(ctx, advisorNamespace, metav1.GetOptions{})
	if errors.IsNotFound(err) {
		_, err = c.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{Name: advisorNamespace},
		}, metav1.CreateOptions{})
	}
	return err
}

func ensureRBAC(ctx context.Context, c kubernetes.Interface) error {
	sa := &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{Name: "app-advisor-srv", Namespace: advisorNamespace},
	}
	if _, err := c.CoreV1().ServiceAccounts(advisorNamespace).Create(ctx, sa, metav1.CreateOptions{}); err != nil && !errors.IsAlreadyExists(err) {
		return fmt.Errorf("create service account: %w", err)
	}

	cr := &rbacv1.ClusterRole{
		ObjectMeta: metav1.ObjectMeta{Name: "app-advisor-srv"},
		Rules: []rbacv1.PolicyRule{
			{
				APIGroups: []string{"", "apps", "batch"},
				Resources: []string{"pods", "deployments", "statefulsets", "replicasets", "jobs", "cronjobs", "services", "configmaps", "events"},
				Verbs:     []string{"list", "get", "watch"},
			},
			{
				APIGroups: []string{"metrics.k8s.io"},
				Resources: []string{"pods", "nodes"},
				Verbs:     []string{"list", "get"},
			},
		},
	}
	if _, err := c.RbacV1().ClusterRoles().Create(ctx, cr, metav1.CreateOptions{}); err != nil && !errors.IsAlreadyExists(err) {
		return fmt.Errorf("create cluster role: %w", err)
	}

	crb := &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "app-advisor-srv"},
		Subjects:   []rbacv1.Subject{{Kind: "ServiceAccount", Name: "app-advisor-srv", Namespace: advisorNamespace}},
		RoleRef:    rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: "app-advisor-srv"},
	}
	if _, err := c.RbacV1().ClusterRoleBindings().Create(ctx, crb, metav1.CreateOptions{}); err != nil && !errors.IsAlreadyExists(err) {
		return fmt.Errorf("create cluster role binding: %w", err)
	}
	return nil
}

func ensureDeployment(ctx context.Context, vClient kubernetes.Interface, agent *v1alpha1.AdvisorAgent, image, dbURL, apiKey string, _ *rest.Config) error { //nolint:unparam
	replicas := int32(1)
	port := int32(advisorPort)

	env := []corev1.EnvVar{
		{Name: "TENANT_ID", Value: agent.Spec.TenantID},
		{Name: "VCLUSTER_ID", Value: agent.Spec.VClusterID},
		{Name: "PORT", Value: fmt.Sprintf("%d", advisorPort)},
	}
	if dbURL != "" {
		env = append(env, corev1.EnvVar{Name: "DATABASE_URL", Value: dbURL})
	}
	if apiKey != "" {
		env = append(env, corev1.EnvVar{Name: "ANTHROPIC_API_KEY", Value: apiKey})
	}

	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "app-advisor-srv",
			Namespace: advisorNamespace,
			Labels:    map[string]string{"app": "app-advisor-srv", "tenant": agent.Spec.TenantID},
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{
				MatchLabels: map[string]string{"app": "app-advisor-srv"},
			},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "app-advisor-srv"}},
				Spec: corev1.PodSpec{
					ServiceAccountName: "app-advisor-srv",
					Containers: []corev1.Container{
						{
							Name:  "advisor",
							Image: image,
							Ports: []corev1.ContainerPort{{ContainerPort: port}},
							Env:   env,
							LivenessProbe: &corev1.Probe{
								ProbeHandler: corev1.ProbeHandler{
									HTTPGet: &corev1.HTTPGetAction{
										Path: "/healthz",
										Port: intstr.FromInt32(port),
									},
								},
								InitialDelaySeconds: 15,
								PeriodSeconds:       30,
							},
							Resources: corev1.ResourceRequirements{
								Requests: corev1.ResourceList{
									corev1.ResourceCPU:    mustParseQuantity("100m"),
									corev1.ResourceMemory: mustParseQuantity("128Mi"),
								},
								Limits: corev1.ResourceList{
									corev1.ResourceCPU:    mustParseQuantity("500m"),
									corev1.ResourceMemory: mustParseQuantity("512Mi"),
								},
							},
						},
					},
				},
			},
		},
	}

	_, err := vClient.AppsV1().Deployments(advisorNamespace).Get(ctx, "app-advisor-srv", metav1.GetOptions{})
	if errors.IsNotFound(err) {
		_, err = vClient.AppsV1().Deployments(advisorNamespace).Create(ctx, dep, metav1.CreateOptions{})
		return err
	}
	if err != nil {
		return err
	}
	_, err = vClient.AppsV1().Deployments(advisorNamespace).Update(ctx, dep, metav1.UpdateOptions{})
	return err
}

func mustParseQuantity(s string) resource.Quantity {
	return resource.MustParse(s)
}

// defaultAdvisorImage is the advisor image used when the AppAdvisor doesn't
// name one: ADVISOR_IMAGE, or the project's published image.
func defaultAdvisorImage() string {
	if v := os.Getenv("ADVISOR_IMAGE"); v != "" {
		return v
	}
	return "ghcr.io/tantiliumlabs/cloudrunner/app-advisor-srv:latest"
}
