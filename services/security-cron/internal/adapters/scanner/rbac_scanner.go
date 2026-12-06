package scanner

import (
	"context"
	"fmt"
	"time"

	rbacv1 "k8s.io/api/rbac/v1"

	"github.com/tantiliumlabs/cloudrunner/services/security-cron/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/security-cron/internal/core/ports"
)

type RBACScanner struct {
	k8sClient ports.KubernetesClient
}

func NewRBACScanner(k8sClient ports.KubernetesClient) *RBACScanner {
	return &RBACScanner{k8sClient: k8sClient}
}

// evaluatePrivilege applies the same privileged-permission heuristic to
// both cluster-scoped (ClusterRole) and namespaced (Role) rule sets --
// rbacv1.ClusterRole and rbacv1.Role share the same []PolicyRule shape.
func evaluatePrivilege(rules []rbacv1.PolicyRule) (isPrivileged bool, permissions []string, riskLevel string) {
	permissions = []string{}
	for _, rule := range rules {
		for _, verb := range rule.Verbs {
			if verb == "*" || verb == "create" || verb == "delete" || verb == "escalate" {
				for _, resource := range rule.Resources {
					if resource == "*" || resource == "pods" || resource == "secrets" || resource == "serviceaccounts" {
						isPrivileged = true
						permissions = append(permissions, fmt.Sprintf("%s:%s", verb, resource))
					}
				}
			}
		}
	}
	riskLevel = "medium"
	if len(permissions) > 5 {
		riskLevel = "high"
	}
	return isPrivileged, permissions, riskLevel
}

// evaluateBindingRisk applies the same risk heuristic to both cluster-scoped
// (ClusterRoleBinding) and namespaced (RoleBinding) bindings -- both share
// the same RoleRef/Subjects shape.
func evaluateBindingRisk(roleRefName string, boundSubjects []rbacv1.Subject) (riskScore float64, subjects []string, riskReasons []string) {
	subjects = []string{}
	for _, subject := range boundSubjects {
		subjects = append(subjects, fmt.Sprintf("%s:%s", subject.Kind, subject.Name))
	}

	if roleRefName == "cluster-admin" {
		riskScore += 50.0
		riskReasons = append(riskReasons, "Grants cluster-admin role")
	}
	for _, subject := range boundSubjects {
		if subject.Name == "*" || subject.Name == "system:authenticated" {
			riskScore += 30.0
			riskReasons = append(riskReasons, "Uses wildcard or broad subject")
		}
	}
	return riskScore, subjects, riskReasons
}

func (s *RBACScanner) Scan(ctx context.Context) (*domain.RBACReport, error) {
	report := &domain.RBACReport{
		Timestamp:            time.Now().UTC(),
		PrivilegedRoles:      []domain.PrivilegedRoleInfo{},
		RiskyBindings:        []domain.RiskyBindingInfo{},
		StaleServiceAccounts: []domain.StaleServiceAccountInfo{},
	}

	clusterRoles, err := s.k8sClient.GetClusterRoles(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get cluster roles: %w", err)
	}
	for _, role := range clusterRoles.Items {
		if isPrivileged, permissions, riskLevel := evaluatePrivilege(role.Rules); isPrivileged {
			report.PrivilegedRoles = append(report.PrivilegedRoles, domain.PrivilegedRoleInfo{
				Name:        role.Name,
				Namespace:   role.Namespace, // always "" -- ClusterRole is non-namespaced
				Permissions: permissions,
				RiskLevel:   riskLevel,
			})
		}
	}

	clusterRoleBindings, err := s.k8sClient.GetClusterRoleBindings(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get cluster role bindings: %w", err)
	}
	for _, binding := range clusterRoleBindings.Items {
		if riskScore, subjects, riskReasons := evaluateBindingRisk(binding.RoleRef.Name, binding.Subjects); riskScore > 0 {
			report.RiskyBindings = append(report.RiskyBindings, domain.RiskyBindingInfo{
				Name:        binding.Name,
				Namespace:   binding.Namespace, // always "" -- ClusterRoleBinding is non-namespaced
				RoleName:    binding.RoleRef.Name,
				Subjects:    subjects,
				RiskScore:   riskScore,
				RiskReasons: riskReasons,
			})
		}
	}

	namespaces, err := s.k8sClient.GetNamespaces(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get namespaces: %w", err)
	}

	// Namespaced Role/RoleBinding scan -- ClusterRole/ClusterRoleBinding
	// above only cover cluster-scoped RBAC objects, which are always
	// non-namespaced, so every finding from them structurally has
	// Namespace == "" and can never match a tenant's own namespace filter.
	// This is the actual per-tenant RBAC surface.
	for _, ns := range namespaces.Items {
		roles, err := s.k8sClient.GetRoles(ctx, ns.Name)
		if err != nil {
			continue
		}
		for _, role := range roles.Items {
			if isPrivileged, permissions, riskLevel := evaluatePrivilege(role.Rules); isPrivileged {
				report.PrivilegedRoles = append(report.PrivilegedRoles, domain.PrivilegedRoleInfo{
					Name:        role.Name,
					Namespace:   role.Namespace,
					Permissions: permissions,
					RiskLevel:   riskLevel,
				})
			}
		}

		roleBindings, err := s.k8sClient.GetRoleBindings(ctx, ns.Name)
		if err != nil {
			continue
		}
		for _, binding := range roleBindings.Items {
			if riskScore, subjects, riskReasons := evaluateBindingRisk(binding.RoleRef.Name, binding.Subjects); riskScore > 0 {
				report.RiskyBindings = append(report.RiskyBindings, domain.RiskyBindingInfo{
					Name:        binding.Name,
					Namespace:   binding.Namespace,
					RoleName:    binding.RoleRef.Name,
					Subjects:    subjects,
					RiskScore:   riskScore,
					RiskReasons: riskReasons,
				})
			}
		}

		serviceAccounts, err := s.k8sClient.GetServiceAccounts(ctx, ns.Name)
		if err != nil {
			continue
		}
		for _, sa := range serviceAccounts.Items {
			if time.Since(sa.CreationTimestamp.Time) > 90*24*time.Hour {
				hasActiveTokens := false
				for _, secret := range sa.Secrets {
					if secret.Name != "" {
						hasActiveTokens = true
						break
					}
				}

				if !hasActiveTokens {
					report.StaleServiceAccounts = append(report.StaleServiceAccounts, domain.StaleServiceAccountInfo{
						Name:      sa.Name,
						Namespace: sa.Namespace,
						AgeDays:   int(time.Since(sa.CreationTimestamp.Time).Hours() / 24),
						LastUsed:  sa.CreationTimestamp.Time,
					})
				}
			}
		}
	}

	return report, nil
}
