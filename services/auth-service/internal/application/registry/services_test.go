package registry

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"testing"
	"time"

	"github.com/google/uuid"

	domainregistry "github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/registry"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
)

type fakeRepo struct {
	byTenant map[uuid.UUID]*domainregistry.RegistryCredential
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{byTenant: map[uuid.UUID]*domainregistry.RegistryCredential{}}
}

func (r *fakeRepo) Create(ctx context.Context, cred *domainregistry.RegistryCredential) error {
	r.byTenant[cred.TenantID] = cred
	return nil
}

func (r *fakeRepo) GetByTenantID(ctx context.Context, tenantID uuid.UUID) (*domainregistry.RegistryCredential, error) {
	cred, ok := r.byTenant[tenantID]
	if !ok {
		return nil, ports.ErrRegistryCredentialNotFound
	}
	return cred, nil
}

func (r *fakeRepo) GetByUsername(ctx context.Context, username string) (*domainregistry.RegistryCredential, error) {
	for _, cred := range r.byTenant {
		if cred.PushUsername == username || cred.PullUsername == username {
			return cred, nil
		}
	}
	return nil, ports.ErrRegistryCredentialNotFound
}

// fakeTokenService just records what it was asked to grant, so tests can
// assert on the access list the application service decided to pass down
// -- the actual signing mechanics are covered separately in
// adapters/jwt's own tests.
type fakeTokenService struct {
	lastAccess []ports.RegistryAccessEntry
}

func (f *fakeTokenService) IssueToken(subject, service string, access []ports.RegistryAccessEntry) (string, time.Time, error) {
	f.lastAccess = access
	return "fake-token", time.Now().Add(time.Minute), nil
}

func setupTestService(t *testing.T) (*Service, *fakeTokenService, uuid.UUID, *ProvisionedCredentials) {
	t.Helper()
	repo := newFakeRepo()
	tokens := &fakeTokenService{}
	svc := NewService(repo, tokens)

	tenantID := uuid.New()
	result, err := svc.ProvisionCredentials(context.Background(), tenantID)
	if err != nil {
		t.Fatalf("ProvisionCredentials: %v", err)
	}
	if result.AlreadyExisted {
		t.Fatal("fresh tenant should not report AlreadyExisted")
	}
	return svc, tokens, tenantID, result
}

func TestProvisionCredentials_Idempotent(t *testing.T) {
	svc, _, tenantID, first := setupTestService(t)

	second, err := svc.ProvisionCredentials(context.Background(), tenantID)
	if err != nil {
		t.Fatalf("second ProvisionCredentials: %v", err)
	}
	if !second.AlreadyExisted {
		t.Fatal("second call for the same tenant should report AlreadyExisted")
	}
	if second.PushPassword != "" || second.PullPassword != "" {
		t.Fatal("second call must never return plaintext again")
	}
	if first.PushPassword == "" || first.PullPassword == "" {
		t.Fatal("first call must return plaintext")
	}
}

func TestIssueToken_GrantsOwnPrefix(t *testing.T) {
	svc, tokens, tenantID, creds := setupTestService(t)
	repoPrefix := "tenant-" + tenantID.String()

	_, _, err := svc.IssueToken(context.Background(), creds.PullUsername, creds.PullPassword, "kubeopera-registry", []string{"repository:" + repoPrefix + "/app1:pull"})
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}
	if len(tokens.lastAccess) != 1 {
		t.Fatalf("expected exactly one access grant, got %d", len(tokens.lastAccess))
	}
	if tokens.lastAccess[0].Name != repoPrefix+"/app1" {
		t.Fatalf("granted name = %q, want exact match %q (not a wildcard -- see Stage 0's empirical finding)", tokens.lastAccess[0].Name, repoPrefix+"/app1")
	}
}

// TestIssueToken_DeniesOtherTenant is the actual point of this whole
// feature: a credential authenticated as one tenant must never be granted
// access to a different tenant's repository path, regardless of what
// scope it asks for.
func TestIssueToken_DeniesOtherTenant(t *testing.T) {
	svc, tokens, _, creds := setupTestService(t)

	otherTenantID := uuid.New()
	if _, err := svc.ProvisionCredentials(context.Background(), otherTenantID); err != nil {
		t.Fatalf("provision second tenant: %v", err)
	}
	otherPrefix := "tenant-" + otherTenantID.String()

	_, _, err := svc.IssueToken(context.Background(), creds.PullUsername, creds.PullPassword, "kubeopera-registry", []string{"repository:" + otherPrefix + "/app1:pull"})
	if err != nil {
		t.Fatalf("IssueToken should still succeed (auth is valid) even though nothing is granted: %v", err)
	}
	if len(tokens.lastAccess) != 0 {
		t.Fatalf("expected NO access granted for another tenant's repository, got %+v", tokens.lastAccess)
	}
}

// TestIssueToken_MultipleScopeEntries reproduces the exact shape of
// request a real `crane copy` sent live against the deployed registry: a
// cross-repository mount attempt carries the SOURCE repo's pull scope
// alongside the DESTINATION repo's own push+pull scope, split across
// several repeated "scope" query params, each of which may itself hold
// multiple space-separated entries. An earlier version of IssueToken took
// a single string and silently mishandled this -- confirmed live (every
// request came back "insufficient scope", including ones that should
// have been granted) before this test existed.
func TestIssueToken_MultipleScopeEntries(t *testing.T) {
	svc, tokens, tenantID, creds := setupTestService(t)
	repoPrefix := "tenant-" + tenantID.String()

	scopes := []string{
		"repository:library/alpine:pull repository:" + repoPrefix + "/app1:pull,push",
		"repository:" + repoPrefix + "/app1:push,pull repository:library/alpine:pull",
	}

	_, _, err := svc.IssueToken(context.Background(), creds.PushUsername, creds.PushPassword, "kubeopera-registry", scopes)
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}

	// The library/alpine scope must be omitted (outside this credential's
	// prefix), and the tenant's own repo -- requested twice, with actions
	// in a different order each time -- must merge into exactly one
	// grant, not two redundant ones.
	if len(tokens.lastAccess) != 1 {
		t.Fatalf("expected exactly one access grant (library/alpine excluded, duplicate merged), got %d: %+v", len(tokens.lastAccess), tokens.lastAccess)
	}
	if tokens.lastAccess[0].Name != repoPrefix+"/app1" {
		t.Fatalf("granted name = %q, want %q", tokens.lastAccess[0].Name, repoPrefix+"/app1")
	}
	if len(tokens.lastAccess[0].Actions) != 2 {
		t.Fatalf("expected exactly 2 merged actions (pull, push), got %+v", tokens.lastAccess[0].Actions)
	}
}

func TestIssueToken_RejectsWrongPassword(t *testing.T) {
	svc, _, _, creds := setupTestService(t)

	_, _, err := svc.IssueToken(context.Background(), creds.PullUsername, "wrong-password", "kubeopera-registry", nil)
	if err == nil {
		t.Fatal("expected an error for a wrong password")
	}
}

func TestIssueToken_PushCredentialCannotAuthenticateAsPullUsername(t *testing.T) {
	svc, _, _, creds := setupTestService(t)

	// The push credential's password should never work for the pull
	// username, and vice versa -- they're independent secrets.
	_, _, err := svc.IssueToken(context.Background(), creds.PullUsername, creds.PushPassword, "kubeopera-registry", nil)
	if err == nil {
		t.Fatal("expected an error: pull username with the push password must not authenticate")
	}
}

// sanity check that the hashing scheme this test file assumes matches
// generateSecret's own -- guards against the two silently drifting apart.
func TestGenerateSecret_HashMatchesPlaintext(t *testing.T) {
	plain, hash, err := generateSecret()
	if err != nil {
		t.Fatalf("generateSecret: %v", err)
	}
	sum := sha256.Sum256([]byte(plain))
	if hex.EncodeToString(sum[:]) != hash {
		t.Fatal("hash does not match sha256(plaintext)")
	}
}
