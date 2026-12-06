package kubernetes

import (
	"context"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// SelfInspection describes the cluster kubeopera-api itself is running in,
// derived entirely from its own in-cluster ServiceAccount identity -- no
// kubeconfig or external credential is ever needed for this.
type SelfInspection struct {
	Provider          string // "aws" | "unknown" -- derived from a node's ProviderID; never guessed
	Region            string
	KubernetesVersion string
	NodeCount         int
	ReadyNodeCount    int
	ClusterUID        string // the kube-system namespace's own UID -- a stable, standard per-cluster fingerprint
}

// SelfInspector reads the cluster the passed-in clientset belongs to.
type SelfInspector struct {
	clientset *kubernetes.Clientset
}

func NewSelfInspector(clientset *kubernetes.Clientset) *SelfInspector {
	return &SelfInspector{clientset: clientset}
}

func (s *SelfInspector) Inspect(ctx context.Context) (*SelfInspection, error) {
	if s.clientset == nil {
		return nil, fmt.Errorf("kubernetes client not configured")
	}

	nodes, err := s.clientset.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list nodes: %w", err)
	}

	inspection := &SelfInspection{Provider: "unknown", NodeCount: len(nodes.Items)}
	for _, n := range nodes.Items {
		if isNodeReady(&n) {
			inspection.ReadyNodeCount++
		}
		// Only the first node with a recognizable ProviderID is used to
		// derive provider/region -- every node in a single cluster shares
		// the same provider by construction, so the first hit is enough.
		if inspection.Provider == "unknown" {
			if provider, region, ok := parseAWSProviderID(n.Spec.ProviderID); ok {
				inspection.Provider = provider
				inspection.Region = region
			}
		}
	}

	version, err := s.clientset.Discovery().ServerVersion()
	if err != nil {
		return nil, fmt.Errorf("get server version: %w", err)
	}
	inspection.KubernetesVersion = version.GitVersion

	kubeSystem, err := s.clientset.CoreV1().Namespaces().Get(ctx, "kube-system", metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("get kube-system namespace: %w", err)
	}
	inspection.ClusterUID = string(kubeSystem.UID)

	return inspection, nil
}

func isNodeReady(n *corev1.Node) bool {
	for _, c := range n.Status.Conditions {
		if c.Type == corev1.NodeReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

// parseAWSProviderID reads the AWS Cloud Controller Manager's ProviderID
// format, "aws:///<availability-zone>/<instance-id>" (the region segment of
// the URL authority is empty by convention, so this parses as an empty host
// followed by a two-segment path). Returns ok=false for anything else
// (empty ProviderID on a bare kubeadm cluster with no CCM, or a future
// gcp://.../azure://... prefix once those providers are supported) rather
// than guessing.
func parseAWSProviderID(providerID string) (provider, region string, ok bool) {
	const prefix = "aws://"
	if !strings.HasPrefix(providerID, prefix) {
		return "", "", false
	}
	rest := strings.TrimPrefix(providerID, prefix)
	parts := strings.Split(strings.TrimPrefix(rest, "/"), "/")
	if len(parts) < 1 || parts[0] == "" {
		return "", "", false
	}
	zone := parts[0]
	// Strip the trailing availability-zone letter, e.g. "eu-north-1a" -> "eu-north-1".
	region = strings.TrimRight(zone, "abcdefghijklmnopqrstuvwxyz")
	return "aws", region, true
}
