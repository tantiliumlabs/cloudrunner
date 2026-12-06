package scanner

import (
	"context"
	"fmt"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/security-cron/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/security-cron/internal/core/ports"
)

type NetworkScanner struct {
	k8sClient ports.KubernetesClient
}

func NewNetworkScanner(k8sClient ports.KubernetesClient) *NetworkScanner {
	return &NetworkScanner{k8sClient: k8sClient}
}

func (s *NetworkScanner) Scan(ctx context.Context) (*domain.NetworkReport, error) {
	report := &domain.NetworkReport{
		Timestamp:                 time.Now().UTC(),
		NamespacesWithoutPolicies: []string{},
		NetworkPolicies:           []domain.NetworkPolicyInfo{},
	}

	namespaces, err := s.k8sClient.GetNamespaces(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get namespaces: %w", err)
	}

	for _, ns := range namespaces.Items {
		if ns.Name == "kube-system" || ns.Name == "kube-public" || ns.Name == "kube-node-lease" {
			continue
		}

		networkPolicies, err := s.k8sClient.GetNetworkPolicies(ctx, ns.Name)
		if err != nil {
			continue
		}

		if len(networkPolicies.Items) == 0 {
			report.NamespacesWithoutPolicies = append(report.NamespacesWithoutPolicies, ns.Name)
			continue
		}

		for _, policy := range networkPolicies.Items {
			report.NetworkPolicies = append(report.NetworkPolicies, domain.NetworkPolicyInfo{
				Name:         policy.Name,
				Namespace:    policy.Namespace,
				PodSelector:  fmt.Sprintf("%v", policy.Spec.PodSelector.MatchLabels),
				IngressRules: len(policy.Spec.Ingress),
				EgressRules:  len(policy.Spec.Egress),
			})
		}
	}

	return report, nil
}
