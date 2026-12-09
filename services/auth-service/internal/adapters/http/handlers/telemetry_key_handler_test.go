package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/adapters/http/middleware"
	telemetrykeyapp "github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/application/telemetrykey"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/telemetrykey"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/user"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
)

type memTelemetryKeys struct{ keys []*telemetrykey.Key }

func (m *memTelemetryKeys) Create(_ context.Context, k *telemetrykey.Key) error {
	k.ID = uuid.New()
	k.CreatedAt = time.Now()
	m.keys = append(m.keys, k)
	return nil
}

func (m *memTelemetryKeys) ListByTenant(_ context.Context, t uuid.UUID) ([]*telemetrykey.Key, error) {
	var out []*telemetrykey.Key
	for _, k := range m.keys {
		if k.TenantID == t && k.Active() {
			out = append(out, k)
		}
	}
	return out, nil
}

func (m *memTelemetryKeys) GetActiveByHash(_ context.Context, h string) (*telemetrykey.Key, error) {
	for _, k := range m.keys {
		if k.KeyHash == h && k.Active() {
			return k, nil
		}
	}
	return nil, ports.ErrTelemetryKeyNotFound
}

func (m *memTelemetryKeys) Revoke(_ context.Context, t, id uuid.UUID) error {
	for _, k := range m.keys {
		if k.ID == id && k.TenantID == t && k.Active() {
			now := time.Now()
			k.RevokedAt = &now
			return nil
		}
	}
	return ports.ErrTelemetryKeyNotFound
}

func (m *memTelemetryKeys) TouchLastUsed(_ context.Context, id uuid.UUID, at time.Time) error {
	for _, k := range m.keys {
		if k.ID == id {
			k.LastUsedAt = &at
		}
	}
	return nil
}

type tkUsers struct {
	ports.UserRepository
	users map[uuid.UUID]*user.User
}

func (f *tkUsers) GetByID(_ context.Context, id uuid.UUID) (*user.User, error) {
	if u, ok := f.users[id]; ok {
		return u, nil
	}
	return nil, ports.ErrUserNotFound
}

func tkRequest(method, target, body string, userID uuid.UUID, roles []string) *http.Request {
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	ctx := context.WithValue(r.Context(), middleware.ContextKeyUserID, userID.String())
	ctx = context.WithValue(ctx, middleware.ContextKeyRoles, roles)
	return r.WithContext(ctx)
}

func tkRouter(h *TelemetryKeyHandler) http.Handler {
	r := chi.NewRouter()
	r.Get("/keys", h.List)
	r.Post("/keys", h.Create)
	r.Delete("/keys/{id}", h.Revoke)
	r.Post("/introspect", h.Introspect)
	return r
}

func TestTelemetryKeysLifecycle(t *testing.T) {
	tenantA, tenantB := uuid.New(), uuid.New()
	admin, member, otherAdmin := uuid.New(), uuid.New(), uuid.New()
	users := &tkUsers{users: map[uuid.UUID]*user.User{
		admin:      {ID: admin, TenantID: &tenantA},
		member:     {ID: member, TenantID: &tenantA},
		otherAdmin: {ID: otherAdmin, TenantID: &tenantB},
	}}
	repo := &memTelemetryKeys{}
	h := tkRouter(NewTelemetryKeyHandler(telemetrykeyapp.NewService(repo), users))

	// A member who isn't Tenant Admin can't create.
	w := httptest.NewRecorder()
	h.ServeHTTP(w, tkRequest("POST", "/keys", `{"name":"web"}`, member, []string{"Customer"}))
	if w.Code != http.StatusForbidden {
		t.Fatalf("member create: %d", w.Code)
	}

	// The Tenant Admin can, and sees the plaintext once, never the hash.
	w = httptest.NewRecorder()
	h.ServeHTTP(w, tkRequest("POST", "/keys", `{"name":"web"}`, admin, []string{"Tenant Admin"}))
	if w.Code != http.StatusCreated {
		t.Fatalf("admin create: %d %s", w.Code, w.Body)
	}
	var created struct {
		Key       string                 `json:"key"`
		IngestKey map[string]interface{} `json:"ingest_key"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &created)
	if !strings.HasPrefix(created.Key, "tti_") || created.IngestKey["key_hash"] != nil || strings.Contains(w.Body.String(), repo.keys[0].KeyHash) {
		t.Fatalf("create response: %s", w.Body)
	}

	// Members list their tenant's keys; another tenant sees none.
	w = httptest.NewRecorder()
	h.ServeHTTP(w, tkRequest("GET", "/keys", "", member, []string{"Customer"}))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"name":"web"`) {
		t.Fatalf("member list: %d %s", w.Code, w.Body)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, tkRequest("GET", "/keys", "", otherAdmin, []string{"Tenant Admin"}))
	if strings.Contains(w.Body.String(), "web") {
		t.Fatalf("other tenant sees the key: %s", w.Body)
	}

	// Introspect returns the tenant.
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/introspect", strings.NewReader(`{"key":"`+created.Key+`"}`)))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), tenantA.String()) {
		t.Fatalf("introspect: %d %s", w.Code, w.Body)
	}

	// Another tenant's admin can't revoke it.
	id := repo.keys[0].ID.String()
	w = httptest.NewRecorder()
	h.ServeHTTP(w, tkRequest("DELETE", "/keys/"+id, "", otherAdmin, []string{"Tenant Admin"}))
	if w.Code != http.StatusNotFound {
		t.Fatalf("cross-tenant revoke: %d", w.Code)
	}

	// Its own admin can, and then the key stops working.
	w = httptest.NewRecorder()
	h.ServeHTTP(w, tkRequest("DELETE", "/keys/"+id, "", admin, []string{"Tenant Admin"}))
	if w.Code != http.StatusNoContent {
		t.Fatalf("revoke: %d", w.Code)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/introspect", strings.NewReader(`{"key":"`+created.Key+`"}`)))
	if w.Code != http.StatusNotFound {
		t.Fatalf("revoked key introspect: %d", w.Code)
	}
}

func TestTelemetryKeysSuperAdminNamesTenant(t *testing.T) {
	tenant := uuid.New()
	sa := uuid.New()
	repo := &memTelemetryKeys{}
	h := tkRouter(NewTelemetryKeyHandler(telemetrykeyapp.NewService(repo), &tkUsers{users: map[uuid.UUID]*user.User{sa: {ID: sa}}}))

	w := httptest.NewRecorder()
	h.ServeHTTP(w, tkRequest("POST", "/keys", `{"name":"x"}`, sa, []string{"Super Admin"}))
	if w.Code != http.StatusForbidden {
		t.Fatalf("super admin without tenant_id: %d", w.Code)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, tkRequest("POST", "/keys?tenant_id="+tenant.String(), `{"name":"x"}`, sa, []string{"Super Admin"}))
	if w.Code != http.StatusCreated || repo.keys[0].TenantID != tenant {
		t.Fatalf("super admin with tenant_id: %d", w.Code)
	}
}

func TestTelemetryKeyIntrospectRejectsOtherStrings(t *testing.T) {
	h := tkRouter(NewTelemetryKeyHandler(telemetrykeyapp.NewService(&memTelemetryKeys{}), &tkUsers{}))
	for _, k := range []string{"", "not-a-key", "tti_unknown"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("POST", "/introspect", strings.NewReader(`{"key":"`+k+`"}`)))
		if w.Code != http.StatusNotFound {
			t.Fatalf("%q: %d", k, w.Code)
		}
	}
}
