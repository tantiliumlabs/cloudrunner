package handlers

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/google/uuid"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/role"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/tenant"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/user"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
)

type oauthTenantRepo struct {
	ports.TenantRepository
	created []*tenant.Tenant
}

func (f *oauthTenantRepo) Create(_ context.Context, t *tenant.Tenant) error {
	t.ID = uuid.New()
	f.created = append(f.created, t)
	return nil
}

type oauthRoleRepo struct {
	ports.RoleRepository
	roles map[string]*role.Role
}

func (f *oauthRoleRepo) GetByName(_ context.Context, name string) (*role.Role, error) {
	if r, ok := f.roles[name]; ok {
		return r, nil
	}
	return nil, errors.New("role not found")
}

type oauthUserRepo struct {
	ports.UserRepository
	users       map[uuid.UUID]*user.User
	roleNames   map[uuid.UUID]string
	assigned    []string
	alreadyHave map[string]bool
}

func (f *oauthUserRepo) Update(_ context.Context, u *user.User) error {
	cp := *u
	f.users[u.ID] = &cp
	return nil
}

func (f *oauthUserRepo) AssignRole(_ context.Context, userID, roleID uuid.UUID) error {
	name := f.roleNames[roleID]
	if f.alreadyHave[name] {
		return ports.ErrAlreadyExists
	}
	f.assigned = append(f.assigned, name)
	u := f.users[userID]
	u.Roles = append(u.Roles, role.Role{ID: roleID, Name: name})
	return nil
}

func (f *oauthUserRepo) GetByID(_ context.Context, id uuid.UUID) (*user.User, error) {
	return f.users[id], nil
}

func newOAuthTenantEnv(roles ...string) (*OAuthHandler, *oauthTenantRepo, *oauthUserRepo) {
	rr := &oauthRoleRepo{roles: map[string]*role.Role{}}
	ur := &oauthUserRepo{users: map[uuid.UUID]*user.User{}, roleNames: map[uuid.UUID]string{}, alreadyHave: map[string]bool{}}
	for _, name := range roles {
		id := uuid.New()
		rr.roles[name] = &role.Role{ID: id, Name: name}
		ur.roleNames[id] = name
	}
	tr := &oauthTenantRepo{}
	h := (&OAuthHandler{userRepo: ur}).WithTenantProvisioning(tr, rr)
	return h, tr, ur
}

func TestOAuthSignupGetsTenantAndAdminRole(t *testing.T) {
	h, tenants, users := newOAuthTenantEnv("Customer", "Tenant Admin")
	u := &user.User{ID: uuid.New(), Email: "ada@acme.test", Username: "ada", FirstName: "Ada", LastName: "Lovelace"}
	users.users[u.ID] = u

	got, err := h.ensureTenant(context.Background(), u)
	if err != nil {
		t.Fatal(err)
	}
	if len(tenants.created) != 1 || tenants.created[0].TenantName != "Ada Lovelace's Tenant" {
		t.Fatalf("tenants: %+v", tenants.created)
	}
	if got.TenantID == nil || *got.TenantID != tenants.created[0].ID {
		t.Fatalf("user not attached to tenant: %+v", got.TenantID)
	}
	if !reflect.DeepEqual(users.assigned, []string{"Customer", "Tenant Admin"}) {
		t.Fatalf("roles: %v", users.assigned)
	}
	if len(got.Roles) != 2 {
		t.Fatalf("returned user must carry the new roles for the token: %v", got.Roles)
	}
}

func TestOAuthTenantProvisioningNoOps(t *testing.T) {
	existing := uuid.New()
	tests := []struct {
		name string
		user *user.User
	}{
		{"already has a tenant", &user.User{ID: uuid.New(), Username: "bob", TenantID: &existing}},
		{"super admin stays platform-wide", &user.User{ID: uuid.New(), Username: "root", Roles: []role.Role{{Name: "Super Admin"}}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h, tenants, users := newOAuthTenantEnv("Customer", "Tenant Admin")
			users.users[tc.user.ID] = tc.user
			got, err := h.ensureTenant(context.Background(), tc.user)
			if err != nil || got != tc.user || len(tenants.created) != 0 || len(users.assigned) != 0 {
				t.Fatalf("expected no change: err=%v tenants=%d roles=%v", err, len(tenants.created), users.assigned)
			}
		})
	}
	t.Run("not configured", func(t *testing.T) {
		u := &user.User{ID: uuid.New(), Username: "carol"}
		got, err := (&OAuthHandler{}).ensureTenant(context.Background(), u)
		if err != nil || got != u {
			t.Fatalf("got %v %v", got, err)
		}
	})
}

func TestOAuthTenantProvisioningEdgeCases(t *testing.T) {
	t.Run("existing Customer role is tolerated", func(t *testing.T) {
		h, _, users := newOAuthTenantEnv("Customer", "Tenant Admin")
		users.alreadyHave["Customer"] = true
		u := &user.User{ID: uuid.New(), Username: "dan"}
		users.users[u.ID] = u
		if _, err := h.ensureTenant(context.Background(), u); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(users.assigned, []string{"Tenant Admin"}) {
			t.Fatalf("roles: %v", users.assigned)
		}
	})
	t.Run("missing role fails the sign-in", func(t *testing.T) {
		h, _, users := newOAuthTenantEnv("Customer") // no Tenant Admin role seeded
		u := &user.User{ID: uuid.New(), Username: "eve"}
		users.users[u.ID] = u
		if _, err := h.ensureTenant(context.Background(), u); err == nil {
			t.Fatal("want error")
		}
	})
	t.Run("username fallback for the tenant name", func(t *testing.T) {
		if got := oauthTenantName(&user.User{Username: "frank"}); got != "frank's Tenant" {
			t.Fatal(got)
		}
	})
}
