package aicredential

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	domainai "github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/aicredential"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
)

// fakeRepo is a minimal in-memory ports.AICredentialRepository, mirroring
// the registry package's own fakeRepo test pattern.
type fakeRepo struct {
	platform map[string]*domainai.Credential               // keyed by provider
	tenant   map[uuid.UUID]map[string]*domainai.Credential // tenantID -> provider -> cred
	usage    []*domainai.UsageEvent
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{
		platform: map[string]*domainai.Credential{},
		tenant:   map[uuid.UUID]map[string]*domainai.Credential{},
	}
}

func (r *fakeRepo) GetPlatform(ctx context.Context, provider string) (*domainai.Credential, error) {
	cred, ok := r.platform[provider]
	if !ok {
		return nil, ports.ErrAICredentialNotFound
	}
	return cred, nil
}

func (r *fakeRepo) GetByTenantID(ctx context.Context, tenantID uuid.UUID, provider string) (*domainai.Credential, error) {
	byProvider, ok := r.tenant[tenantID]
	if !ok {
		return nil, ports.ErrAICredentialNotFound
	}
	cred, ok := byProvider[provider]
	if !ok {
		return nil, ports.ErrAICredentialNotFound
	}
	return cred, nil
}

func (r *fakeRepo) Upsert(ctx context.Context, cred *domainai.Credential) error {
	if cred.ID == uuid.Nil {
		cred.ID = uuid.New()
	}
	if cred.Scope == domainai.ScopePlatform {
		r.platform[cred.Provider] = cred
		return nil
	}
	if r.tenant[*cred.TenantID] == nil {
		r.tenant[*cred.TenantID] = map[string]*domainai.Credential{}
	}
	r.tenant[*cred.TenantID][cred.Provider] = cred
	return nil
}

func (r *fakeRepo) Delete(ctx context.Context, id uuid.UUID) error {
	for _, byProvider := range r.tenant {
		for provider, cred := range byProvider {
			if cred.ID == id {
				delete(byProvider, provider)
				return nil
			}
		}
	}
	return nil
}

func (r *fakeRepo) RecordUsage(ctx context.Context, event *domainai.UsageEvent) error {
	r.usage = append(r.usage, event)
	return nil
}

func (r *fakeRepo) SumUsageSince(ctx context.Context, tenantID uuid.UUID, provider string, since time.Time) (int, int64, error) {
	requests := 0
	var tokens int64
	for _, e := range r.usage {
		if e.TenantID == tenantID && e.Provider == provider && !e.CreatedAt.Before(since) {
			requests++
			tokens += int64(e.InputTokens + e.OutputTokens)
		}
	}
	return requests, tokens, nil
}

// fakeCrypto is a trivial reversible "encryption" (prefix marker, no real
// cipher) -- sufficient for testing the resolution policy, which doesn't
// care about the actual bytes, only that encrypt-then-decrypt round-trips
// to the original plaintext. Real AES-GCM correctness is covered by
// crypto.CryptoService living outside this package's test scope.
type fakeCrypto struct{}

func (fakeCrypto) Encrypt(ctx context.Context, plaintext []byte, keyID uuid.UUID) ([]byte, error) {
	out := make([]byte, len(plaintext))
	copy(out, plaintext)
	return out, nil
}

func (fakeCrypto) Decrypt(ctx context.Context, ciphertext []byte, keyID uuid.UUID) ([]byte, error) {
	out := make([]byte, len(ciphertext))
	copy(out, ciphertext)
	return out, nil
}

func (fakeCrypto) Hash(ctx context.Context, data string) (string, error) { return data, nil }

func (fakeCrypto) GenerateAPIKey(ctx context.Context) (string, string, error) {
	return "fake-key", "fake-hash", nil
}

func (fakeCrypto) VerifyCertificate(ctx context.Context, certPEM []byte) (bool, error) {
	return true, nil
}

func newTestService() (*Service, *fakeRepo) {
	repo := newFakeRepo()
	return NewService(repo, fakeCrypto{}), repo
}

func TestResolve_TenantKeyWinsOverHostKey(t *testing.T) {
	svc, repo := newTestService()
	tenantID := uuid.New()

	// Host key is configured and shared, but the tenant has their own --
	// the tenant's own key must win regardless.
	if err := svc.SetHostKey(context.Background(), domainai.ProviderAnthropic, "sk-host-key", true, nil, nil); err != nil {
		t.Fatalf("SetHostKey: %v", err)
	}
	if err := svc.SetTenantKey(context.Background(), tenantID, domainai.ProviderAnthropic, "sk-tenant-key"); err != nil {
		t.Fatalf("SetTenantKey: %v", err)
	}

	result, err := svc.Resolve(context.Background(), tenantID, domainai.ProviderAnthropic)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if result.Source != domainai.ScopeTenant || result.APIKey != "sk-tenant-key" {
		t.Fatalf("expected tenant key to win, got source=%q key=%q", result.Source, result.APIKey)
	}
	if len(repo.usage) != 0 {
		t.Fatalf("tenant-key-sourced call must not record usage, got %d events", len(repo.usage))
	}
}

func TestResolve_FallsBackToHostKeyWhenSharingEnabled(t *testing.T) {
	svc, _ := newTestService()
	tenantID := uuid.New()

	if err := svc.SetHostKey(context.Background(), domainai.ProviderAnthropic, "sk-host-key", true, nil, nil); err != nil {
		t.Fatalf("SetHostKey: %v", err)
	}

	result, err := svc.Resolve(context.Background(), tenantID, domainai.ProviderAnthropic)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if result.Source != "host" || result.APIKey != "sk-host-key" {
		t.Fatalf("expected host key fallback, got source=%q key=%q", result.Source, result.APIKey)
	}
}

// TestResolve_NilTenantIDResolvesToHostKey locks in the semantics platform-
// scoped callers (kubeopera-ai's cluster-wide monitoring, a super_admin-
// triggered agent-runtime run) depend on: uuid.Nil -- what the HTTP handler
// passes for an omitted tenant_id query param -- never matches a real
// tenant row and falls straight through to the platform key, exactly like
// any other tenant with no key of their own configured.
func TestResolve_NilTenantIDResolvesToHostKey(t *testing.T) {
	svc, _ := newTestService()

	if err := svc.SetHostKey(context.Background(), domainai.ProviderAnthropic, "sk-host-key", true, nil, nil); err != nil {
		t.Fatalf("SetHostKey: %v", err)
	}

	result, err := svc.Resolve(context.Background(), uuid.Nil, domainai.ProviderAnthropic)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if result.Source != "host" || result.APIKey != "sk-host-key" {
		t.Fatalf("expected host key for uuid.Nil tenant, got source=%q key=%q", result.Source, result.APIKey)
	}
}

func TestResolve_NotConfiguredWhenSharingDisabled(t *testing.T) {
	svc, _ := newTestService()
	tenantID := uuid.New()

	if err := svc.SetHostKey(context.Background(), domainai.ProviderAnthropic, "sk-host-key", false, nil, nil); err != nil {
		t.Fatalf("SetHostKey: %v", err)
	}

	result, err := svc.Resolve(context.Background(), tenantID, domainai.ProviderAnthropic)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if !result.NotConfigured {
		t.Fatalf("expected NotConfigured=true when sharing disabled and no tenant key, got %+v", result)
	}
}

func TestResolve_NotConfiguredWhenNothingSet(t *testing.T) {
	svc, _ := newTestService()
	result, err := svc.Resolve(context.Background(), uuid.New(), domainai.ProviderAnthropic)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if !result.NotConfigured {
		t.Fatalf("expected NotConfigured=true, got %+v", result)
	}
}

func TestResolve_QuotaExceededBlocksHostKeyFallback(t *testing.T) {
	svc, repo := newTestService()
	tenantID := uuid.New()

	quota := 2
	if err := svc.SetHostKey(context.Background(), domainai.ProviderAnthropic, "sk-host-key", true, &quota, nil); err != nil {
		t.Fatalf("SetHostKey: %v", err)
	}

	// Record 2 usage events -- at the quota already.
	for i := 0; i < 2; i++ {
		if err := repo.RecordUsage(context.Background(), &domainai.UsageEvent{
			TenantID: tenantID, Provider: domainai.ProviderAnthropic, InputTokens: 10, OutputTokens: 10, CreatedAt: time.Now().UTC(),
		}); err != nil {
			t.Fatalf("RecordUsage: %v", err)
		}
	}

	result, err := svc.Resolve(context.Background(), tenantID, domainai.ProviderAnthropic)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if !result.QuotaExceeded {
		t.Fatalf("expected QuotaExceeded=true at the request quota, got %+v", result)
	}

	// A different tenant, sharing the same host key, is unaffected.
	other, err := svc.Resolve(context.Background(), uuid.New(), domainai.ProviderAnthropic)
	if err != nil {
		t.Fatalf("Resolve (other tenant): %v", err)
	}
	if other.QuotaExceeded || other.Source != "host" {
		t.Fatalf("expected an unaffected tenant to still get the host key, got %+v", other)
	}
}

func TestTenantSelfService_SetGetDeleteRoundTrip(t *testing.T) {
	svc, _ := newTestService()
	tenantID := uuid.New()

	status, err := svc.GetTenantStatus(context.Background(), tenantID, domainai.ProviderAnthropic)
	if err != nil {
		t.Fatalf("GetTenantStatus (before set): %v", err)
	}
	if status.Configured {
		t.Fatalf("expected not configured before any key is set")
	}

	if err := svc.SetTenantKey(context.Background(), tenantID, domainai.ProviderAnthropic, "sk-abcd1234wxyz"); err != nil {
		t.Fatalf("SetTenantKey: %v", err)
	}
	status, err = svc.GetTenantStatus(context.Background(), tenantID, domainai.ProviderAnthropic)
	if err != nil {
		t.Fatalf("GetTenantStatus (after set): %v", err)
	}
	if !status.Configured || status.KeyLast4 != "wxyz" {
		t.Fatalf("expected configured=true key_last4=wxyz, got %+v", status)
	}

	if err := svc.DeleteTenantKey(context.Background(), tenantID, domainai.ProviderAnthropic); err != nil {
		t.Fatalf("DeleteTenantKey: %v", err)
	}
	status, err = svc.GetTenantStatus(context.Background(), tenantID, domainai.ProviderAnthropic)
	if err != nil {
		t.Fatalf("GetTenantStatus (after delete): %v", err)
	}
	if status.Configured {
		t.Fatalf("expected not configured after delete")
	}

	// Deleting again must be idempotent, not an error.
	if err := svc.DeleteTenantKey(context.Background(), tenantID, domainai.ProviderAnthropic); err != nil {
		t.Fatalf("DeleteTenantKey (idempotent second call): %v", err)
	}
}
