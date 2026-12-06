package kube

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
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

var inferenceServiceGVR = schema.GroupVersionResource{Group: "serving.kserve.io", Version: "v1beta1", Resource: "inferenceservices"}

// LabelServeNamespace marks tenant model-serving namespaces.
const LabelServeNamespace = "kubeopera.io/serve-namespace"

// Names in every serving namespace.
const (
	ModelServingSA     = "model-serving"
	modelStorageSecret = "model-storage"
	servingQuotaName   = "serving-quota"
	servingPolicyName  = "model-serving"
)

// ServingPlane implements ports.ServingPlane. Like DataPlane, every write
// is confined to kubeopera-serve-* namespaces this service manages.
type ServingPlane struct {
	core kubernetes.Interface
	dyn  dynamic.Interface
}

func NewServingPlane(cfg *rest.Config) (*ServingPlane, error) {
	core, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	return &ServingPlane{core: core, dyn: dyn}, nil
}

func checkServeNamespace(ns string) error {
	if !strings.HasPrefix(ns, domain.ServeNamespacePrefix) || len(ns) <= len(domain.ServeNamespacePrefix) {
		return fmt.Errorf("%w: refusing to touch namespace %q", domain.ErrForbidden, ns)
	}
	return nil
}

// EnsureServingNamespace reconciles a tenant's serving namespace: Pod
// Security baseline, a quota, the model-serving identity with the storage
// credentials KServe downloads models with, and a NetworkPolicy that lets
// in only the Knative data path (and Prometheus) and lets out only DNS and
// public HTTPS -- never other tenants' or the tenant's own training pods.
func (p *ServingPlane) EnsureServingNamespace(ctx context.Context, s ports.ServingNamespaceSpec) error {
	if err := checkServeNamespace(s.Name); err != nil {
		return err
	}
	labels := managedLabels(s.TenantID)
	nsLabels := map[string]string{
		labelManagedBy: managedByValue, labelTenantID: s.TenantID, LabelServeNamespace: "true",
		"pod-security.kubernetes.io/enforce": "baseline",
		"pod-security.kubernetes.io/warn":    "restricted",
	}
	ns, err := p.core.CoreV1().Namespaces().Get(ctx, s.Name, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		if _, err := p.core.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: s.Name, Labels: nsLabels}}, metav1.CreateOptions{}); err != nil {
			return fmt.Errorf("create namespace: %w", err)
		}
	case err != nil:
		return fmt.Errorf("get namespace: %w", err)
	default:
		if ns.Labels[labelManagedBy] != managedByValue || ns.Labels[labelTenantID] != s.TenantID {
			return fmt.Errorf("%w: namespace %s exists but isn't this tenant's serving namespace", domain.ErrConflict, s.Name)
		}
		for k, v := range nsLabels {
			ns.Labels[k] = v
		}
		if _, err := p.core.CoreV1().Namespaces().Update(ctx, ns, metav1.UpdateOptions{}); err != nil {
			return fmt.Errorf("update namespace: %w", err)
		}
	}

	gpu := s.QuotaGPU
	if gpu == "" {
		gpu = "0"
	}
	quota := &corev1.ResourceQuota{
		ObjectMeta: metav1.ObjectMeta{Name: servingQuotaName, Namespace: s.Name, Labels: labels},
		Spec: corev1.ResourceQuotaSpec{Hard: corev1.ResourceList{
			corev1.ResourceRequestsCPU:                     resource.MustParse(s.QuotaCPU),
			corev1.ResourceRequestsMemory:                  resource.MustParse(s.QuotaMemory),
			corev1.ResourceLimitsCPU:                       resource.MustParse(s.QuotaCPU),
			corev1.ResourceLimitsMemory:                    resource.MustParse(s.QuotaMemory),
			corev1.ResourceName("requests.nvidia.com/gpu"): resource.MustParse(gpu),
		}},
	}
	if err := upsert(ctx, p.core.CoreV1().ResourceQuotas(s.Name), quota); err != nil {
		return fmt.Errorf("resource quota: %w", err)
	}
	// Knative's queue-proxy sidecar and KServe's storage initializer don't
	// always set limits; the quota needs every container to have them.
	lr := &corev1.LimitRange{
		ObjectMeta: metav1.ObjectMeta{Name: "serving-limits", Namespace: s.Name, Labels: labels},
		Spec: corev1.LimitRangeSpec{Limits: []corev1.LimitRangeItem{{
			Type:           corev1.LimitTypeContainer,
			Default:        corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1"), corev1.ResourceMemory: resource.MustParse("1Gi")},
			DefaultRequest: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m"), corev1.ResourceMemory: resource.MustParse("128Mi")},
		}}},
	}
	if err := upsert(ctx, p.core.CoreV1().LimitRanges(s.Name), lr); err != nil {
		return fmt.Errorf("limit range: %w", err)
	}

	region := s.StorageRegion
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: modelStorageSecret, Namespace: s.Name, Labels: labels, Annotations: map[string]string{
			// KServe's storage initializer reads these off the Secret of
			// the predictor's ServiceAccount.
			"serving.kserve.io/s3-endpoint": "s3." + region + ".amazonaws.com",
			"serving.kserve.io/s3-region":   region,
			"serving.kserve.io/s3-usehttps": "1",
		}},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{"AWS_ACCESS_KEY_ID": []byte(s.StorageAccessKey), "AWS_SECRET_ACCESS_KEY": []byte(s.StorageSecretKey)},
	}
	if err := upsert(ctx, p.core.CoreV1().Secrets(s.Name), sec); err != nil {
		return fmt.Errorf("model storage secret: %w", err)
	}
	no := false
	sa := &corev1.ServiceAccount{
		ObjectMeta:                   metav1.ObjectMeta{Name: ModelServingSA, Namespace: s.Name, Labels: labels},
		AutomountServiceAccountToken: &no,
		Secrets:                      []corev1.ObjectReference{{Name: modelStorageSecret}},
	}
	if err := upsert(ctx, p.core.CoreV1().ServiceAccounts(s.Name), sa); err != nil {
		return fmt.Errorf("service account: %w", err)
	}
	if err := upsert(ctx, p.core.NetworkingV1().NetworkPolicies(s.Name), servingPolicy(s, labels)); err != nil {
		return fmt.Errorf("network policy: %w", err)
	}
	return nil
}

func servingPolicy(s ports.ServingNamespaceSpec, labels map[string]string) *networkingv1.NetworkPolicy {
	udp, tcp := corev1.ProtocolUDP, corev1.ProtocolTCP
	dns, https := intstr.FromInt(53), intstr.FromInt(443)
	nsPeer := func(name string) networkingv1.NetworkPolicyPeer {
		return networkingv1.NetworkPolicyPeer{NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": name}}}
	}
	from := []networkingv1.NetworkPolicyPeer{{PodSelector: &metav1.LabelSelector{}}}
	for _, n := range s.IngressNamespaces {
		from = append(from, nsPeer(n))
	}
	return &networkingv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: servingPolicyName, Namespace: s.Name, Labels: labels},
		Spec: networkingv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{},
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress, networkingv1.PolicyTypeEgress},
			Ingress:     []networkingv1.NetworkPolicyIngressRule{{From: from}},
			Egress: []networkingv1.NetworkPolicyEgressRule{
				{To: []networkingv1.NetworkPolicyPeer{nsPeer("kube-system")}, Ports: []networkingv1.NetworkPolicyPort{{Protocol: &udp, Port: &dns}, {Protocol: &tcp, Port: &dns}}},
				{To: []networkingv1.NetworkPolicyPeer{{PodSelector: &metav1.LabelSelector{}}}},
				// Model downloads (S3, Hugging Face): public HTTPS only.
				{To: []networkingv1.NetworkPolicyPeer{{IPBlock: &networkingv1.IPBlock{CIDR: "0.0.0.0/0",
					Except: []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16"}}}},
					Ports: []networkingv1.NetworkPolicyPort{{Protocol: &tcp, Port: &https}}},
			},
		},
	}
}

func (p *ServingPlane) isvc(ns string) dynamic.ResourceInterface {
	return p.dyn.Resource(inferenceServiceGVR).Namespace(ns)
}

func (p *ServingPlane) ApplyInferenceService(ctx context.Context, obj map[string]interface{}) error {
	u := &unstructured.Unstructured{Object: obj}
	if err := checkServeNamespace(u.GetNamespace()); err != nil {
		return err
	}
	existing, err := p.isvc(u.GetNamespace()).Get(ctx, u.GetName(), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err = p.isvc(u.GetNamespace()).Create(ctx, u, metav1.CreateOptions{})
		return argo.MapKubeErr(err)
	}
	if err != nil {
		return argo.MapKubeErr(err)
	}
	existing.Object["spec"] = obj["spec"]
	existing.SetLabels(u.GetLabels())
	existing.SetAnnotations(u.GetAnnotations())
	_, err = p.isvc(u.GetNamespace()).Update(ctx, existing, metav1.UpdateOptions{})
	return argo.MapKubeErr(err)
}

func (p *ServingPlane) GetInferenceService(ctx context.Context, ns, name string) (map[string]interface{}, error) {
	if err := checkServeNamespace(ns); err != nil {
		return nil, err
	}
	u, err := p.isvc(ns).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, argo.MapKubeErr(err)
	}
	return u.Object, nil
}

func (p *ServingPlane) PatchInferenceService(ctx context.Context, ns, name string, patch map[string]interface{}) error {
	if err := checkServeNamespace(ns); err != nil {
		return err
	}
	b, err := json.Marshal(patch)
	if err != nil {
		return err
	}
	_, err = p.isvc(ns).Patch(ctx, name, types.MergePatchType, b, metav1.PatchOptions{})
	return argo.MapKubeErr(err)
}

func (p *ServingPlane) DeleteInferenceService(ctx context.Context, ns, name string) error {
	if err := checkServeNamespace(ns); err != nil {
		return err
	}
	err := p.isvc(ns).Delete(ctx, name, metav1.DeleteOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return argo.MapKubeErr(err)
}

// EnsureEndpoint publishes a deployment: an ExternalName Service pointing
// at the Knative gateway (an Ingress can only reach Services in its own
// namespace), and an Ingress on the public host that checks the bearer
// token with workflow-manager before forwarding, rewriting Host to the
// InferenceService's cluster-local name. TLS comes from cert-manager.
func (p *ServingPlane) EnsureEndpoint(ctx context.Context, e ports.Endpoint) error {
	if err := checkServeNamespace(e.Namespace); err != nil {
		return err
	}
	gwHost, gwPort, err := splitGateway(e.Gateway)
	if err != nil {
		return err
	}
	labels := e.Labels
	svcName := e.Name + "-gateway"
	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: svcName, Namespace: e.Namespace, Labels: labels},
		Spec: corev1.ServiceSpec{
			Type:         corev1.ServiceTypeExternalName,
			ExternalName: gwHost,
			Ports:        []corev1.ServicePort{{Name: "http", Port: gwPort, Protocol: corev1.ProtocolTCP}},
		},
	}
	if err := upsert(ctx, p.core.CoreV1().Services(e.Namespace), svc); err != nil {
		return fmt.Errorf("gateway service: %w", argo.MapKubeErr(err))
	}
	className := "nginx"
	prefix := networkingv1.PathTypePrefix
	ing := &networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{Name: e.Name, Namespace: e.Namespace, Labels: labels, Annotations: map[string]string{
			"cert-manager.io/cluster-issuer":                 "letsencrypt-prod",
			"nginx.ingress.kubernetes.io/upstream-vhost":     e.UpstreamHost,
			"nginx.ingress.kubernetes.io/auth-url":           e.AuthURL,
			"nginx.ingress.kubernetes.io/proxy-body-size":    "64m",
			"nginx.ingress.kubernetes.io/proxy-read-timeout": "300",
			"nginx.ingress.kubernetes.io/proxy-send-timeout": "300",
		}},
		Spec: networkingv1.IngressSpec{
			IngressClassName: &className,
			TLS:              []networkingv1.IngressTLS{{Hosts: []string{e.Host}, SecretName: e.TLSSecret}},
			Rules: []networkingv1.IngressRule{{
				Host: e.Host,
				IngressRuleValue: networkingv1.IngressRuleValue{HTTP: &networkingv1.HTTPIngressRuleValue{Paths: []networkingv1.HTTPIngressPath{{
					Path: "/", PathType: &prefix,
					Backend: networkingv1.IngressBackend{Service: &networkingv1.IngressServiceBackend{
						Name: svcName, Port: networkingv1.ServiceBackendPort{Number: gwPort},
					}},
				}}}},
			}},
		},
	}
	if err := upsert(ctx, p.core.NetworkingV1().Ingresses(e.Namespace), ing); err != nil {
		return fmt.Errorf("ingress: %w", argo.MapKubeErr(err))
	}
	return nil
}

// splitGateway parses "host:port".
func splitGateway(g string) (string, int32, error) {
	host, port, ok := strings.Cut(g, ":")
	n, err := strconv.Atoi(port)
	if !ok || host == "" || err != nil || n <= 0 || n > 65535 {
		return "", 0, fmt.Errorf("%w: invalid Knative gateway %q (want host:port)", domain.ErrNotConfigured, g)
	}
	return host, int32(n), nil
}

func (p *ServingPlane) ReadSecret(ctx context.Context, ns, name string) (map[string][]byte, bool, error) {
	if err := checkServeNamespace(ns); err != nil {
		return nil, false, err
	}
	sec, err := p.core.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return sec.Data, true, nil
}

func (p *ServingPlane) UpsertSecret(ctx context.Context, ns, name string, labels map[string]string, data map[string][]byte) error {
	if err := checkServeNamespace(ns); err != nil {
		return err
	}
	sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: labels}, Type: corev1.SecretTypeOpaque, Data: data}
	return argo.MapKubeErr(upsert(ctx, p.core.CoreV1().Secrets(ns), sec))
}
