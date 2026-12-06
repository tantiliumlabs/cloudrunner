package registry

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	domainregistry "github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/registry"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
)

type Service struct {
	repo         ports.RegistryCredentialRepository
	tokenService ports.RegistryTokenService
}

func NewService(repo ports.RegistryCredentialRepository, tokenService ports.RegistryTokenService) *Service {
	return &Service{repo: repo, tokenService: tokenService}
}

// ProvisionedCredentials is returned in full only on the call that
// actually creates the row -- see ProvisionCredentials.
type ProvisionedCredentials struct {
	AlreadyExisted bool
	PushUsername   string
	PushPassword   string
	PullUsername   string
	PullPassword   string
}

func generateSecret() (plaintext, hash string, err error) {
	randomBytes := make([]byte, 32)
	if _, err := rand.Read(randomBytes); err != nil {
		return "", "", err
	}
	plaintext = base64.URLEncoding.EncodeToString(randomBytes)
	sum := sha256.Sum256([]byte(plaintext))
	hash = hex.EncodeToString(sum[:])
	return plaintext, hash, nil
}

// ProvisionCredentials is idempotent: a tenant's registry credentials are
// generated exactly once, the first time build-service needs to push an
// image for them (via kubeopera-api). A second call for an
// already-provisioned tenant returns AlreadyExisted=true and no
// plaintext -- the same "return a generated secret once, never again"
// shape as this codebase's own CryptoService.GenerateAPIKey and
// cicd-gateway's Phase 6 pipeline reporting tokens.
func (s *Service) ProvisionCredentials(ctx context.Context, tenantID uuid.UUID) (*ProvisionedCredentials, error) {
	existing, err := s.repo.GetByTenantID(ctx, tenantID)
	if err != nil && !errors.Is(err, ports.ErrRegistryCredentialNotFound) {
		return nil, fmt.Errorf("check existing registry credentials: %w", err)
	}
	if existing != nil {
		return &ProvisionedCredentials{AlreadyExisted: true}, nil
	}

	pushPlain, pushHash, err := generateSecret()
	if err != nil {
		return nil, fmt.Errorf("generate push credential: %w", err)
	}
	pullPlain, pullHash, err := generateSecret()
	if err != nil {
		return nil, fmt.Errorf("generate pull credential: %w", err)
	}

	cred := &domainregistry.RegistryCredential{
		TenantID:         tenantID,
		PushUsername:     "tenant-" + tenantID.String() + "-push",
		PushPasswordHash: pushHash,
		PullUsername:     "tenant-" + tenantID.String() + "-pull",
		PullPasswordHash: pullHash,
	}
	if err := s.repo.Create(ctx, cred); err != nil {
		return nil, fmt.Errorf("store registry credentials: %w", err)
	}

	return &ProvisionedCredentials{
		PushUsername: cred.PushUsername,
		PushPassword: pushPlain,
		PullUsername: cred.PullUsername,
		PullPassword: pullPlain,
	}, nil
}

// authenticate identifies which tenant a Basic-auth username/password pair
// belongs to, returning that credential's own repository prefix (e.g.
// "tenant-<id>") -- the ONLY input IssueToken's scope decision trusts.
// What scope the request itself asked for is advisory at best; see
// IssueToken.
func (s *Service) authenticate(ctx context.Context, username, password string) (repoPrefix string, ok bool, err error) {
	cred, err := s.repo.GetByUsername(ctx, username)
	if err != nil {
		if errors.Is(err, ports.ErrRegistryCredentialNotFound) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("look up registry credential: %w", err)
	}

	sum := sha256.Sum256([]byte(password))
	presentedHash := hex.EncodeToString(sum[:])

	var storedHash string
	switch username {
	case cred.PushUsername:
		storedHash = cred.PushPasswordHash
	case cred.PullUsername:
		storedHash = cred.PullPasswordHash
	default:
		// GetByUsername matched on push OR pull, but a defensive check
		// costs nothing.
		return "", false, nil
	}

	if subtle.ConstantTimeCompare([]byte(presentedHash), []byte(storedHash)) != 1 {
		return "", false, nil
	}
	return cred.RepoPrefix(), true, nil
}

// IssueToken validates the Basic-auth credential and mints a JWT scoped to
// EXACTLY the requested repository -- but only when that repository falls
// under the authenticated credential's own prefix. Per the Stage 0
// prototype's empirical finding, distribution/distribution does NOT treat
// "prefix/*" as a wildcard in a token's access claim; the prefix check has
// to happen here, in code, echoing back the literal matched repository
// name in the grant. A request for a repository outside the credential's
// prefix isn't an error -- it's a successfully-authenticated request that
// simply gets an empty access grant, which the registry then denies on
// its own when the actual pull/push is attempted (mirrors the real Docker
// Registry v2 token-auth flow: the token endpoint doesn't itself decide
// pass/fail for a resource operation, it just declares what the bearer
// may do).
// IssueToken's requestedScopes is every raw "scope" query parameter value
// from the request, verbatim -- callers must not pre-split or dedupe.
// Per the Docker Registry v2 token-auth spec, a request can legally carry
// MULTIPLE scope entries two different ways at once: the "scope" query
// parameter can be repeated, AND a single occurrence's value can itself be
// a space-separated list of "repository:name:actions" strings. Both
// happen together in practice -- confirmed live via a real `crane copy`,
// which requests cross-repository mount access (source repo's pull scope
// alongside the destination repo's own push+pull scope) in exactly this
// shape. An earlier version of this method only ever read a single scope
// value and silently mishandled every multi-scope request -- undetected
// until a real multi-scope client exercised it, since every earlier test
// (this package's own unit tests and the Stage 0 prototype) only ever
// sent one scope at a time.
func (s *Service) IssueToken(ctx context.Context, username, password, service string, requestedScopes []string) (string, time.Time, error) {
	repoPrefix, ok, err := s.authenticate(ctx, username, password)
	if err != nil {
		return "", time.Time{}, err
	}
	if !ok {
		return "", time.Time{}, ports.ErrInvalidToken
	}

	// A real client can (and does -- see doc comment above) request the
	// same repository more than once across several scope entries, with
	// actions listed in a different order each time. Merge into one
	// grant per repository name rather than emitting duplicates.
	actionsByName := map[string]map[string]bool{}
	var order []string
	for _, raw := range requestedScopes {
		for _, entry := range strings.Fields(raw) {
			parts := strings.SplitN(entry, ":", 3)
			if len(parts) != 3 || parts[0] != "repository" {
				continue
			}
			requestedName := parts[1]
			if requestedName != repoPrefix && !strings.HasPrefix(requestedName, repoPrefix+"/") {
				continue // outside this credential's own prefix -- omit, not an error
			}
			if actionsByName[requestedName] == nil {
				actionsByName[requestedName] = map[string]bool{}
				order = append(order, requestedName)
			}
			for _, action := range strings.Split(parts[2], ",") {
				actionsByName[requestedName][action] = true
			}
		}
	}

	var access []ports.RegistryAccessEntry
	for _, name := range order {
		var actions []string
		for action := range actionsByName[name] {
			actions = append(actions, action)
		}
		sort.Strings(actions)
		access = append(access, ports.RegistryAccessEntry{
			Type:    "repository",
			Name:    name,
			Actions: actions,
		})
	}

	return s.tokenService.IssueToken(username, service, access)
}
