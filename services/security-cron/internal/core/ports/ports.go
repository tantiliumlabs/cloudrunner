package ports

import (
	"context"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"

	"github.com/tantiliumlabs/cloudrunner/services/security-cron/internal/core/domain"
)

type CollectorClient interface {
	SendKubeBenchReport(ctx context.Context, clusterID string, report []byte) error
	SendTrivyReport(ctx context.Context, clusterID string, report []byte) error
	SendKyvernoReport(ctx context.Context, clusterID string, report []byte) error
	SendFalcoEvent(ctx context.Context, clusterID string, event []byte) error
	SendGenericReport(ctx context.Context, clusterID, reportType string, report []byte) error
}

type KubernetesClient interface {
	GetClusterRoles(ctx context.Context) (*rbacv1.ClusterRoleList, error)
	GetClusterRoleBindings(ctx context.Context) (*rbacv1.ClusterRoleBindingList, error)
	GetRoles(ctx context.Context, namespace string) (*rbacv1.RoleList, error)
	GetRoleBindings(ctx context.Context, namespace string) (*rbacv1.RoleBindingList, error)
	GetNamespaces(ctx context.Context) (*corev1.NamespaceList, error)
	GetServiceAccounts(ctx context.Context, namespace string) (*corev1.ServiceAccountList, error)
	GetSecrets(ctx context.Context, namespace string) (*corev1.SecretList, error)
	GetNetworkPolicies(ctx context.Context, namespace string) (*networkingv1.NetworkPolicyList, error)
	GetPods(ctx context.Context, namespace string) (*corev1.PodList, error)
	GetServices(ctx context.Context, namespace string) (*corev1.ServiceList, error)
}

type KubeBenchScanner interface {
	Scan(ctx context.Context) (*domain.KubeBenchReport, error)
}

type KubeAuditScanner interface {
	Scan(ctx context.Context) (*domain.KubeAuditReport, error)
}

type RBACScanner interface {
	Scan(ctx context.Context) (*domain.RBACReport, error)
}

type SecretsScanner interface {
	Scan(ctx context.Context) (*domain.SecretsReport, error)
}

type NetworkScanner interface {
	Scan(ctx context.Context) (*domain.NetworkReport, error)
}

type SupplyChainScanner interface {
	Scan(ctx context.Context) (*domain.SupplyChainReport, error)
}

type TrivyScanner interface {
	Scan(ctx context.Context) ([]*domain.TrivyReport, error)
}

type KyvernoScanner interface {
	Scan(ctx context.Context) ([]*domain.KyvernoReport, error)
}

type FalcoScanner interface {
	Scan(ctx context.Context) ([]*domain.FalcoEvent, error)
}
