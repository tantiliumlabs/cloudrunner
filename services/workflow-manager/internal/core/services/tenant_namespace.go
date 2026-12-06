package services

import (
	"context"
	"fmt"
	"sync"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/ports"
)

// NamespaceSpecVersion is the revision of what EnsureNamespace provisions.
// Bump it when that changes (v2: Spark identities, API-server egress; v3:
// ML -- GPU quota, ml-trainer, ml-storage, MLflow credentials and egress,
// the storage policy's ml/ and models/ prefixes), so existing tenant
// namespaces are reconciled on their next use.
const NamespaceSpecVersion = 3

// ArtifactSecretName holds a tenant namespace's S3 credentials. Argo
// mounts it into its own executor containers only; templates can't
// reference it (the validator allows ds-* Secrets only).
const ArtifactSecretName = "artifact-creds"

// NamespaceConfig is the quota/egress/artifact setup every tenant data
// namespace gets (env-configured in main).
type NamespaceConfig struct {
	QuotaCPU, QuotaMemory, QuotaPods string
	MaxCPU, MaxMemory                string
	DefaultCPU, DefaultMemory        string
	EgressPorts                      []int
	EgressExceptCIDRs                []string

	// ML: the GPU quota ("0" = no GPUs), and the shared MLflow server's
	// namespace and port (empty = tracking off).
	QuotaGPU        string
	MLflowNamespace string
	MLflowPort      int
}

// TenantNamespaceService provisions kubeopera-data-<tenant> on first use:
// namespace (Pod Security baseline), quota, limit range, executor
// ServiceAccount, egress NetworkPolicy, S3 credentials confined to the
// tenant's prefix, and the namespace's default artifact repository.
type TenantNamespaceService struct {
	plane    ports.DataPlane
	store    ports.ArtifactStore
	repo     ports.NamespaceRepository
	cfg      NamespaceConfig
	tracking ports.Tracking // nil: no MLflow

	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

func NewTenantNamespaceService(plane ports.DataPlane, store ports.ArtifactStore, repo ports.NamespaceRepository, cfg NamespaceConfig) *TenantNamespaceService {
	return &TenantNamespaceService{plane: plane, store: store, repo: repo, cfg: cfg, locks: map[string]*sync.Mutex{}}
}

// WithTracking enables per-tenant MLflow accounts.
func (s *TenantNamespaceService) WithTracking(t ports.Tracking) *TenantNamespaceService {
	s.tracking = t
	return s
}

// MLflowSecret is the namespace Secret holding the tenant's MLflow login.
const MLflowSecret = "mlflow-creds"

// MLflowUser is the tenant's MLflow account name.
func MLflowUser(namespace string) string { return "kubeopera-" + domain.TenantKey(namespace) }

func (s *TenantNamespaceService) tenantLock(tenantID string) *sync.Mutex {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, ok := s.locks[tenantID]
	if !ok {
		l = &sync.Mutex{}
		s.locks[tenantID] = l
	}
	return l
}

// Ensure provisions (or confirms) the tenant's data namespace and returns
// its name. Idempotent; a namespace already marked ready is returned as-is.
func (s *TenantNamespaceService) Ensure(ctx context.Context, tenantID string) (string, error) {
	if s.plane == nil || s.store == nil {
		return "", fmt.Errorf("%w: data pipelines aren't enabled on this installation", domain.ErrNotConfigured)
	}
	l := s.tenantLock(tenantID)
	l.Lock()
	defer l.Unlock()

	ns := domain.TenantNamespace(tenantID)
	if existing, err := s.repo.GetTenantNamespace(ctx, tenantID); err != nil {
		return "", err
	} else if existing != nil && existing.Status == "ready" && existing.SpecVersion >= NamespaceSpecVersion {
		return existing.Namespace, nil
	}

	record := &domain.TenantDataNamespace{TenantID: tenantID, Namespace: ns, Status: "provisioning"}
	fail := func(err error) (string, error) {
		record.Status, record.Error = "failed", truncate(err.Error(), 500)
		_ = s.repo.UpsertTenantNamespace(ctx, record)
		return "", fmt.Errorf("%w: provisioning data namespace: %v", domain.ErrUnavailable, err)
	}

	prefix := domain.ArtifactPrefix(ns)
	existing, err := s.existingCredentials(ctx, ns)
	if err != nil {
		return fail(err)
	}
	creds, err := s.store.EnsureTenantCredentials(ctx, tenantID, ns, prefix, existing)
	if err != nil {
		return fail(err)
	}
	record.StorageKeyID = creds.AccessKey
	spec := ports.NamespaceSpec{
		Name: ns, TenantID: tenantID,
		QuotaCPU: s.cfg.QuotaCPU, QuotaMemory: s.cfg.QuotaMemory, QuotaPods: s.cfg.QuotaPods,
		MaxCPU: s.cfg.MaxCPU, MaxMemory: s.cfg.MaxMemory,
		DefaultCPU: s.cfg.DefaultCPU, DefaultMemory: s.cfg.DefaultMemory,
		EgressPorts: s.cfg.EgressPorts, EgressExceptCIDRs: s.cfg.EgressExceptCIDRs,
		ArtifactEndpoint: s.store.Endpoint(), ArtifactRegion: s.store.Region(), ArtifactBucket: s.store.Bucket(), ArtifactInsecure: s.store.Insecure(),
		ArtifactKeyFormat: prefix + "{{workflow.name}}/{{pod.name}}",
		ArtifactAccessKey: creds.AccessKey, ArtifactSecretKey: creds.SecretKey,
		QuotaGPU: s.cfg.QuotaGPU, MLflowNamespace: s.cfg.MLflowNamespace, MLflowPort: s.cfg.MLflowPort,
	}
	if s.tracking != nil {
		user, password, err := s.mlflowAccount(ctx, ns)
		if err != nil {
			return fail(err)
		}
		spec.MLflowUser, spec.MLflowPassword = user, password
	}
	if err := s.plane.EnsureNamespace(ctx, spec); err != nil {
		return fail(err)
	}
	record.Status, record.Error, record.SpecVersion = "ready", "", NamespaceSpecVersion
	if err := s.repo.UpsertTenantNamespace(ctx, record); err != nil {
		return "", err
	}
	return ns, nil
}

// existingCredentials reads the namespace's current storage credentials,
// so re-provisioning keeps them (running Workflows hold them) unless the
// store says they're no longer valid.
func (s *TenantNamespaceService) existingCredentials(ctx context.Context, ns string) (*ports.ArtifactCredentials, error) {
	data, ok, err := s.plane.ReadSecret(ctx, ns, ArtifactSecretName)
	if err != nil {
		return nil, err
	}
	if ok && len(data["accessKey"]) > 0 && len(data["secretKey"]) > 0 {
		return &ports.ArtifactCredentials{AccessKey: string(data["accessKey"]), SecretKey: string(data["secretKey"])}, nil
	}
	return nil, nil
}

// mlflowAccount keeps the tenant's MLflow login: the one in the namespace's
// Secret when there is one, otherwise a new password (resetting the user's
// if MLflow already knows it).
func (s *TenantNamespaceService) mlflowAccount(ctx context.Context, ns string) (string, string, error) {
	user := MLflowUser(ns)
	data, ok, err := s.plane.ReadSecret(ctx, ns, MLflowSecret)
	if err != nil {
		return "", "", err
	}
	if ok && string(data["MLFLOW_TRACKING_USERNAME"]) == user && len(data["MLFLOW_TRACKING_PASSWORD"]) > 0 {
		return user, string(data["MLFLOW_TRACKING_PASSWORD"]), nil
	}
	password := randomToken(24)
	if err := s.tracking.EnsureUser(ctx, user, password); err != nil {
		return "", "", fmt.Errorf("MLflow account: %w", err)
	}
	return user, password, nil
}
