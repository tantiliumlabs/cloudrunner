package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/application/apikey"
	domain "github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/apikey"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
)

type memAPIKeys struct {
	ports.APIKeyRepository
	keys    []*domain.APIKey
	revoked []uuid.UUID
}

func (m *memAPIKeys) GetByUserID(_ context.Context, u uuid.UUID) ([]*domain.APIKey, error) {
	var out []*domain.APIKey
	for _, k := range m.keys {
		if k.UserID == u {
			out = append(out, k)
		}
	}
	return out, nil
}

func (m *memAPIKeys) Revoke(_ context.Context, id uuid.UUID) error {
	m.revoked = append(m.revoked, id)
	return nil
}

func TestAPIKeysListHidesHashAndRevokeChecksOwner(t *testing.T) {
	alice, bob := uuid.New(), uuid.New()
	exp := time.Now().Add(time.Hour)
	key := &domain.APIKey{ID: uuid.New(), UserID: alice, Name: "ci", KeyHash: "deadbeefhash", Prefix: "abcd1234", ExpiresAt: &exp}
	repo := &memAPIKeys{keys: []*domain.APIKey{key}}
	h := NewAPIKeyHandler(apikey.NewService(repo, nil))
	r := chi.NewRouter()
	r.Get("/apikeys", h.ListAPIKeys)
	r.Delete("/apikeys/{id}", h.RevokeAPIKey)
	as := func(method, path string, u uuid.UUID) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		req = req.WithContext(context.WithValue(req.Context(), middleware.ContextKeyUserID, u.String()))
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	w := as("GET", "/apikeys", alice)
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "deadbeefhash") || !strings.Contains(w.Body.String(), `"name":"ci"`) {
		t.Fatalf("list: %d %s", w.Code, w.Body)
	}
	if w := as("DELETE", "/apikeys/"+key.ID.String(), bob); w.Code != http.StatusNotFound || len(repo.revoked) != 0 {
		t.Fatalf("bob revoked alice's key: %d %v", w.Code, repo.revoked)
	}
	if w := as("DELETE", "/apikeys/"+key.ID.String(), alice); w.Code != http.StatusOK || len(repo.revoked) != 1 {
		t.Fatalf("alice revoke: %d", w.Code)
	}
}
