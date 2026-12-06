package kube

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/adapters/argo"
	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/ports"
)

var (
	templateGVR = schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "workflowtemplates"}
	cronGVR     = schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "cronworkflows"}
)

const (
	labelManagedBy  = "app.kubernetes.io/managed-by"
	managedByValue  = "kubeopera-workflow-manager"
	labelTenantID   = "kubeopera.io/tenant-id"
	labelPipelineID = "kubeopera.io/data-pipeline-id"
	executorSA      = "data-executor"
	artifactSecret  = "artifact-creds"
)

// DataPlane implements ports.DataPlane on the host cluster. Every write is
// confined to kubeopera-data-* namespaces this service created (the
// ClusterRole is broad; this check is what narrows it).
type DataPlane struct {
	core      kubernetes.Interface
	dyn       dynamic.Interface
	cfg       *rest.Config
	serverURL string
	http      *http.Client
}

func NewDataPlane(cfg *rest.Config, argoServerURL string) (*DataPlane, error) {
	core, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	return &DataPlane{core: core, dyn: dyn, cfg: cfg, serverURL: strings.TrimRight(argoServerURL, "/"),
		http: &http.Client{Timeout: 20 * time.Second}}, nil
}

func checkNamespace(ns string) error {
	if !strings.HasPrefix(ns, domain.DataNamespacePrefix) || len(ns) <= len(domain.DataNamespacePrefix) {
		return fmt.Errorf("%w: refusing to touch namespace %q", domain.ErrForbidden, ns)
	}
	return nil
}

func managedLabels(tenantID string) map[string]string {
	return map[string]string{labelManagedBy: managedByValue, labelTenantID: tenantID}
}

// EnsureNamespace creates or updates everything a tenant data namespace
// needs. Every object is reconciled to the spec on each call.
func (d *DataPlane) EnsureNamespace(ctx context.Context, s ports.NamespaceSpec) error {
	if err := checkNamespace(s.Name); err != nil {
		return err
	}
	labels := managedLabels(s.TenantID)

	// Namespace: Pod Security baseline enforced (no privileged, hostPath,
	// host namespaces), restricted as a warning.
	nsLabels := map[string]string{
		labelManagedBy: managedByValue, labelTenantID: s.TenantID, argo.LabelDataNamespace: "true",
		"pod-security.kubernetes.io/enforce": "baseline",
		"pod-security.kubernetes.io/warn":    "restricted",
	}
	ns, err := d.core.CoreV1().Namespaces().Get(ctx, s.Name, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		_, err = d.core.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: s.Name, Labels: nsLabels}}, metav1.CreateOptions{})
		if err != nil {
			return fmt.Errorf("create namespace: %w", err)
		}
	case err != nil:
		return fmt.Errorf("get namespace: %w", err)
	default:
		if ns.Labels[labelManagedBy] != managedByValue || ns.Labels[labelTenantID] != s.TenantID {
			return fmt.Errorf("%w: namespace %s exists but isn't this tenant's managed data namespace", domain.ErrConflict, s.Name)
		}
		for k, v := range nsLabels {
			ns.Labels[k] = v
		}
		if _, err := d.core.CoreV1().Namespaces().Update(ctx, ns, metav1.UpdateOptions{}); err != nil {
			return fmt.Errorf("update namespace: %w", err)
		}
	}

	hard := corev1.ResourceList{
		corev1.ResourceRequestsCPU:    resource.MustParse(s.QuotaCPU),
		corev1.ResourceRequestsMemory: resource.MustParse(s.QuotaMemory),
		corev1.ResourceLimitsCPU:      resource.MustParse(s.QuotaCPU),
		corev1.ResourceLimitsMemory:   resource.MustParse(s.QuotaMemory),
		corev1.ResourcePods:           resource.MustParse(s.QuotaPods),
	}
	// GPUs are always capped, at 0 when the installation has none: an
	// absent quota key would mean "unlimited".
	gpu := s.QuotaGPU
	if gpu == "" {
		gpu = "0"
	}
	hard[corev1.ResourceName("requests.nvidia.com/gpu")] = resource.MustParse(gpu)
	quota := &corev1.ResourceQuota{
		ObjectMeta: metav1.ObjectMeta{Name: "data-quota", Namespace: s.Name, Labels: labels},
		Spec:       corev1.ResourceQuotaSpec{Hard: hard},
	}
	if err := upsert(ctx, d.core.CoreV1().ResourceQuotas(s.Name), quota); err != nil {
		return fmt.Errorf("resource quota: %w", err)
	}

	limitRange := &corev1.LimitRange{
		ObjectMeta: metav1.ObjectMeta{Name: "data-limits", Namespace: s.Name, Labels: labels},
		Spec: corev1.LimitRangeSpec{Limits: []corev1.LimitRangeItem{{
			Type:           corev1.LimitTypeContainer,
			Max:            corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(s.MaxCPU), corev1.ResourceMemory: resource.MustParse(s.MaxMemory)},
			Default:        corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(s.DefaultCPU), corev1.ResourceMemory: resource.MustParse(s.DefaultMemory)},
			DefaultRequest: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m"), corev1.ResourceMemory: resource.MustParse("128Mi")},
		}}},
	}
	if err := upsert(ctx, d.core.CoreV1().LimitRanges(s.Name), limitRange); err != nil {
		return fmt.Errorf("limit range: %w", err)
	}

	// The executor's ServiceAccount. No automount: Argo projects the token
	// into its own init/wait containers only.
	no := false
	sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: executorSA, Namespace: s.Name, Labels: labels}, AutomountServiceAccountToken: &no}
	if err := upsert(ctx, d.core.CoreV1().ServiceAccounts(s.Name), sa); err != nil {
		return fmt.Errorf("service account: %w", err)
	}
	role := &rbacv1.Role{
		ObjectMeta: metav1.ObjectMeta{Name: executorSA, Namespace: s.Name, Labels: labels},
		Rules: []rbacv1.PolicyRule{
			{APIGroups: []string{"argoproj.io"}, Resources: []string{"workflowtaskresults"}, Verbs: []string{"create", "patch"}},
			// Spark steps: the executor creates the SparkApplication and
			// watches it until the Spark Operator reports it done.
			{APIGroups: []string{"sparkoperator.k8s.io"}, Resources: []string{"sparkapplications"},
				Verbs: []string{"get", "list", "watch", "create", "patch", "delete"}},
			// ML distributed training: the same for PyTorchJobs.
			{APIGroups: []string{"kubeflow.org"}, Resources: []string{"pytorchjobs"},
				Verbs: []string{"get", "list", "watch", "create", "patch", "delete"}},
		},
	}
	if err := upsert(ctx, d.core.RbacV1().Roles(s.Name), role); err != nil {
		return fmt.Errorf("role: %w", err)
	}
	binding := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: executorSA, Namespace: s.Name, Labels: labels},
		Subjects:   []rbacv1.Subject{{Kind: "ServiceAccount", Name: executorSA, Namespace: s.Name}},
		RoleRef:    rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "Role", Name: executorSA},
	}
	if err := upsert(ctx, d.core.RbacV1().RoleBindings(s.Name), binding); err != nil {
		return fmt.Errorf("role binding: %w", err)
	}

	if err := d.ensureSpark(ctx, s.Name, labels); err != nil {
		return err
	}
	if err := d.ensureML(ctx, s, labels); err != nil {
		return err
	}

	if err := d.UpsertSecret(ctx, s.Name, artifactSecret, labels, map[string][]byte{
		"accessKey": []byte(s.ArtifactAccessKey), "secretKey": []byte(s.ArtifactSecretKey),
	}); err != nil {
		return fmt.Errorf("artifact credentials: %w", err)
	}

	repo := fmt.Sprintf(`archiveLogs: true
s3:
  bucket: %s
  endpoint: %s
  region: %s
  insecure: %t
  keyFormat: %q
  accessKeySecret:
    name: %s
    key: accessKey
  secretKeySecret:
    name: %s
    key: secretKey
`, s.ArtifactBucket, s.ArtifactEndpoint, s.ArtifactRegion, s.ArtifactInsecure, s.ArtifactKeyFormat, artifactSecret, artifactSecret)
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "artifact-repositories", Namespace: s.Name, Labels: labels,
			Annotations: map[string]string{"workflows.argoproj.io/default-artifact-repository": "default"}},
		Data: map[string]string{"default": repo},
	}
	if err := upsert(ctx, d.core.CoreV1().ConfigMaps(s.Name), cm); err != nil {
		return fmt.Errorf("artifact repository: %w", err)
	}

	apiServer, err := d.apiServerEndpoints(ctx)
	if err != nil {
		return fmt.Errorf("finding the API server: %w", err)
	}
	np, err := egressPolicy(s, labels, apiServer)
	if err != nil {
		return err
	}
	if err := upsert(ctx, d.core.NetworkingV1().NetworkPolicies(s.Name), np); err != nil {
		return fmt.Errorf("network policy: %w", err)
	}
	return nil
}

// ensureSpark provisions the namespace's Spark identities: spark-driver
// (Spark Operator and spark-submit drivers run as it and create their
// executors) and spark-submitter (a container step that calls
// spark-submit --deploy-mode cluster). Pods, services, config maps and
// PVCs in this namespace only -- what Spark on Kubernetes needs.
func (d *DataPlane) ensureSpark(ctx context.Context, ns string, labels map[string]string) error {
	for _, name := range []string{"spark-driver", "spark-submitter"} {
		sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: labels}}
		if err := upsert(ctx, d.core.CoreV1().ServiceAccounts(ns), sa); err != nil {
			return fmt.Errorf("service account %s: %w", name, err)
		}
	}
	all := []string{"get", "list", "watch", "create", "update", "patch", "delete", "deletecollection"}
	role := &rbacv1.Role{
		ObjectMeta: metav1.ObjectMeta{Name: "spark", Namespace: ns, Labels: labels},
		Rules: []rbacv1.PolicyRule{
			{APIGroups: []string{""}, Resources: []string{"pods", "services", "configmaps", "persistentvolumeclaims"}, Verbs: all},
			{APIGroups: []string{""}, Resources: []string{"pods/log"}, Verbs: []string{"get"}},
		},
	}
	if err := upsert(ctx, d.core.RbacV1().Roles(ns), role); err != nil {
		return fmt.Errorf("spark role: %w", err)
	}
	binding := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "spark", Namespace: ns, Labels: labels},
		Subjects: []rbacv1.Subject{
			{Kind: "ServiceAccount", Name: "spark-driver", Namespace: ns},
			{Kind: "ServiceAccount", Name: "spark-submitter", Namespace: ns},
		},
		RoleRef: rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "Role", Name: "spark"},
	}
	if err := upsert(ctx, d.core.RbacV1().RoleBindings(ns), binding); err != nil {
		return fmt.Errorf("spark role binding: %w", err)
	}
	return nil
}

// ensureML provisions what ML pipelines' steps use: ml-trainer (the
// identity of PyTorchJob replicas, no token), ml-storage (the tenant's
// storage credentials, for checkpointing steps; its IAM policy reaches only
// the tenant's prefixes, and models/ read-only), and mlflow-creds.
func (d *DataPlane) ensureML(ctx context.Context, s ports.NamespaceSpec, labels map[string]string) error {
	no := false
	sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "ml-trainer", Namespace: s.Name, Labels: labels}, AutomountServiceAccountToken: &no}
	if err := upsert(ctx, d.core.CoreV1().ServiceAccounts(s.Name), sa); err != nil {
		return fmt.Errorf("service account ml-trainer: %w", err)
	}
	if err := d.UpsertSecret(ctx, s.Name, "ml-storage", labels, map[string][]byte{
		"AWS_ACCESS_KEY_ID": []byte(s.ArtifactAccessKey), "AWS_SECRET_ACCESS_KEY": []byte(s.ArtifactSecretKey),
		"AWS_DEFAULT_REGION": []byte(s.ArtifactRegion), "AWS_REGION": []byte(s.ArtifactRegion),
	}); err != nil {
		return fmt.Errorf("ml storage credentials: %w", err)
	}
	if s.MLflowUser != "" {
		if err := d.UpsertSecret(ctx, s.Name, "mlflow-creds", labels, map[string][]byte{
			"MLFLOW_TRACKING_USERNAME": []byte(s.MLflowUser), "MLFLOW_TRACKING_PASSWORD": []byte(s.MLflowPassword),
		}); err != nil {
			return fmt.Errorf("mlflow credentials: %w", err)
		}
	}
	return nil
}

// apiServerEndpoint is one address:port the Kubernetes API answers on.
type apiServerEndpoint struct {
	IP   string
	Port int32
}

// apiServerEndpoints reads the API server's real addresses (the
// default/kubernetes Endpoints): NetworkPolicy sees traffic after the
// Service's DNAT, so the egress rule must name these, not the ClusterIP.
func (d *DataPlane) apiServerEndpoints(ctx context.Context) ([]apiServerEndpoint, error) {
	ep, err := d.core.CoreV1().Endpoints("default").Get(ctx, "kubernetes", metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	var out []apiServerEndpoint
	for _, sub := range ep.Subsets {
		for _, a := range sub.Addresses {
			for _, p := range sub.Ports {
				out = append(out, apiServerEndpoint{IP: a.IP, Port: p.Port})
			}
		}
	}
	return out, nil
}

// egressPolicy: ingress only from the namespace's own pods (Spark drivers
// and executors talk to each other); egress to cluster DNS, the API server
// (Argo's executor reports step results, Spark creates pods), pods in the
// same namespace, and the configured ports anywhere except the private
// ranges -- so a step reaches S3, external databases and APIs, never other
// tenants or platform services.
func egressPolicy(s ports.NamespaceSpec, labels map[string]string, apiServer []apiServerEndpoint) (*networkingv1.NetworkPolicy, error) {
	udp, tcp := corev1.ProtocolUDP, corev1.ProtocolTCP
	dns := intstr.FromInt(53)
	sameNamespace := []networkingv1.NetworkPolicyPeer{{PodSelector: &metav1.LabelSelector{}}}
	rules := []networkingv1.NetworkPolicyEgressRule{
		{
			To:    []networkingv1.NetworkPolicyPeer{{NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": "kube-system"}}}},
			Ports: []networkingv1.NetworkPolicyPort{{Protocol: &udp, Port: &dns}, {Protocol: &tcp, Port: &dns}},
		},
		{To: sameNamespace},
	}
	if s.MLflowNamespace != "" && s.MLflowPort > 0 {
		// The shared experiment-tracking server (ML pipelines).
		port := intstr.FromInt(s.MLflowPort)
		rules = append(rules, networkingv1.NetworkPolicyEgressRule{
			To:    []networkingv1.NetworkPolicyPeer{{NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": s.MLflowNamespace}}}},
			Ports: []networkingv1.NetworkPolicyPort{{Protocol: &tcp, Port: &port}},
		})
	}
	for _, ep := range apiServer {
		port := intstr.FromInt32(ep.Port)
		rules = append(rules, networkingv1.NetworkPolicyEgressRule{
			To:    []networkingv1.NetworkPolicyPeer{{IPBlock: &networkingv1.IPBlock{CIDR: ep.IP + "/32"}}},
			Ports: []networkingv1.NetworkPolicyPort{{Protocol: &tcp, Port: &port}},
		})
	}
	if len(s.EgressPorts) > 0 {
		for _, c := range s.EgressExceptCIDRs {
			if _, _, err := net.ParseCIDR(c); err != nil {
				return nil, fmt.Errorf("invalid egress exception CIDR %q", c)
			}
		}
		var ports []networkingv1.NetworkPolicyPort
		for _, p := range s.EgressPorts {
			port := intstr.FromInt(p)
			ports = append(ports, networkingv1.NetworkPolicyPort{Protocol: &tcp, Port: &port})
		}
		rules = append(rules, networkingv1.NetworkPolicyEgressRule{
			To:    []networkingv1.NetworkPolicyPeer{{IPBlock: &networkingv1.IPBlock{CIDR: "0.0.0.0/0", Except: s.EgressExceptCIDRs}}},
			Ports: ports,
		})
	}
	return &networkingv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: "data-pipeline-egress", Namespace: s.Name, Labels: labels},
		Spec: networkingv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{},
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress, networkingv1.PolicyTypeEgress},
			Ingress:     []networkingv1.NetworkPolicyIngressRule{{From: sameNamespace}},
			Egress:      rules,
		},
	}, nil
}

// typedClient is the subset of a typed client-go resource client upsert
// needs; every namespaced client satisfies it for its own type.
type typedClient[T metav1.Object] interface {
	Get(ctx context.Context, name string, opts metav1.GetOptions) (T, error)
	Create(ctx context.Context, obj T, opts metav1.CreateOptions) (T, error)
	Update(ctx context.Context, obj T, opts metav1.UpdateOptions) (T, error)
}

func upsert[T metav1.Object](ctx context.Context, c typedClient[T], obj T) error {
	existing, err := c.Get(ctx, obj.GetName(), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err = c.Create(ctx, obj, metav1.CreateOptions{})
		return err
	}
	if err != nil {
		return err
	}
	obj.SetResourceVersion(existing.GetResourceVersion())
	_, err = c.Update(ctx, obj, metav1.UpdateOptions{})
	return err
}

func (d *DataPlane) ReadSecret(ctx context.Context, namespace, name string) (map[string][]byte, bool, error) {
	if err := checkNamespace(namespace); err != nil {
		return nil, false, err
	}
	sec, err := d.core.CoreV1().Secrets(namespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return sec.Data, true, nil
}

func (d *DataPlane) UpsertSecret(ctx context.Context, namespace, name string, labels map[string]string, data map[string][]byte) error {
	if err := checkNamespace(namespace); err != nil {
		return err
	}
	sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, Labels: labels}, Type: corev1.SecretTypeOpaque, Data: data}
	return argo.MapKubeErr(upsert(ctx, d.core.CoreV1().Secrets(namespace), sec))
}

func (d *DataPlane) DeleteSecret(ctx context.Context, namespace, name string) error {
	if err := checkNamespace(namespace); err != nil {
		return err
	}
	return argo.MapKubeErr(d.core.CoreV1().Secrets(namespace).Delete(ctx, name, metav1.DeleteOptions{}))
}

func gvrFor(kind string) (schema.GroupVersionResource, error) {
	switch kind {
	case "WorkflowTemplate":
		return templateGVR, nil
	case "CronWorkflow":
		return cronGVR, nil
	}
	return schema.GroupVersionResource{}, fmt.Errorf("%w: unsupported kind %q", domain.ErrInvalid, kind)
}

func (d *DataPlane) Apply(ctx context.Context, obj map[string]interface{}) error {
	u := &unstructured.Unstructured{Object: obj}
	if err := checkNamespace(u.GetNamespace()); err != nil {
		return err
	}
	gvr, err := gvrFor(u.GetKind())
	if err != nil {
		return err
	}
	res := d.dyn.Resource(gvr).Namespace(u.GetNamespace())
	existing, err := res.Get(ctx, u.GetName(), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err = res.Create(ctx, u, metav1.CreateOptions{})
		return argo.MapKubeErr(err)
	}
	if err != nil {
		return argo.MapKubeErr(err)
	}
	u.SetResourceVersion(existing.GetResourceVersion())
	_, err = res.Update(ctx, u, metav1.UpdateOptions{})
	return argo.MapKubeErr(err)
}

func (d *DataPlane) Delete(ctx context.Context, kind, namespace, name string) error {
	if err := checkNamespace(namespace); err != nil {
		return err
	}
	gvr, err := gvrFor(kind)
	if err != nil {
		return err
	}
	return argo.MapKubeErr(d.dyn.Resource(gvr).Namespace(namespace).Delete(ctx, name, metav1.DeleteOptions{}))
}

func (d *DataPlane) DeleteTemplates(ctx context.Context, namespace, pipelineID string, keep map[string]bool) error {
	if err := checkNamespace(namespace); err != nil {
		return err
	}
	res := d.dyn.Resource(templateGVR).Namespace(namespace)
	list, err := res.List(ctx, metav1.ListOptions{LabelSelector: labelPipelineID + "=" + pipelineID})
	if err != nil {
		return argo.MapKubeErr(err)
	}
	var errs []error
	for _, t := range list.Items {
		if keep[t.GetName()] {
			continue
		}
		if err := res.Delete(ctx, t.GetName(), metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (d *DataPlane) SetCronSuspended(ctx context.Context, namespace, name string, suspended bool) error {
	if err := checkNamespace(namespace); err != nil {
		return err
	}
	patch := []byte(`{"spec":{"suspend":` + strconv.FormatBool(suspended) + `}}`)
	_, err := d.dyn.Resource(cronGVR).Namespace(namespace).Patch(ctx, name, types.MergePatchType, patch, metav1.PatchOptions{})
	return argo.MapKubeErr(err)
}

func (d *DataPlane) Submit(ctx context.Context, obj map[string]interface{}) (string, error) {
	u := &unstructured.Unstructured{Object: obj}
	if err := checkNamespace(u.GetNamespace()); err != nil {
		return "", err
	}
	created, err := d.dyn.Resource(argo.WorkflowGVR).Namespace(u.GetNamespace()).Create(ctx, u, metav1.CreateOptions{})
	if err != nil {
		return "", argo.MapKubeErr(err)
	}
	return created.GetName(), nil
}

// Lint is the spec's `argo lint`: argo-server's own validation of the
// template, after the allowlist has already passed it.
func (d *DataPlane) Lint(ctx context.Context, namespace string, template map[string]interface{}) error {
	if d.serverURL == "" {
		return domain.ErrNotConfigured
	}
	body, err := json.Marshal(map[string]interface{}{"namespace": namespace, "template": template})
	if err != nil {
		return err
	}
	_, err = argo.CallArgoServer(ctx, d.http, d.cfg, d.serverURL, http.MethodPost,
		"/api/v1/workflow-templates/"+namespace+"/lint", body)
	if errors.Is(err, domain.ErrConflict) {
		// argo-server answers 400 with the lint message.
		return fmt.Errorf("%w: %s", domain.ErrInvalid, strings.TrimPrefix(err.Error(), domain.ErrConflict.Error()+": "))
	}
	return err
}
