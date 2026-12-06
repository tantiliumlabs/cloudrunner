package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/cloudspace"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/user"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
)

type settingsCloudRepo struct {
	ports.CloudSpaceRepository
	spaces  map[uuid.UUID]*cloudspace.CloudSpace
	updates int
}

func (f *settingsCloudRepo) Create(_ context.Context, cs *cloudspace.CloudSpace) error {
	cs.ApplyDefaults() // mirrors the postgres repository
	cs.ID = uuid.New()
	cp := *cs
	f.spaces[cs.ID] = &cp
	return nil
}

func (f *settingsCloudRepo) GetByID(_ context.Context, id uuid.UUID) (*cloudspace.CloudSpace, error) {
	cs, ok := f.spaces[id]
	if !ok {
		return nil, ports.ErrCloudNotFound
	}
	cp := *cs
	return &cp, nil
}

func (f *settingsCloudRepo) CountByTenantID(context.Context, uuid.UUID) (int, error) { return 0, nil }

func (f *settingsCloudRepo) Update(_ context.Context, cs *cloudspace.CloudSpace) error {
	cs.ApplyDefaults()
	f.updates++
	cp := *cs
	f.spaces[cs.ID] = &cp
	return nil
}

type settingsUserRepo struct {
	ports.UserRepository
	users map[uuid.UUID]*user.User
}

func (f *settingsUserRepo) GetByID(_ context.Context, id uuid.UUID) (*user.User, error) {
	u, ok := f.users[id]
	if !ok {
		return nil, ports.ErrUserNotFound
	}
	return u, nil
}

type settingsFixture struct {
	handler *CloudSpaceHandler
	cloud   *settingsCloudRepo
	userID  uuid.UUID
	tenant  uuid.UUID
}

func newSettingsFixture() *settingsFixture {
	tenant, userID := uuid.New(), uuid.New()
	cloud := &settingsCloudRepo{spaces: map[uuid.UUID]*cloudspace.CloudSpace{}}
	users := &settingsUserRepo{users: map[uuid.UUID]*user.User{userID: {ID: userID, TenantID: &tenant}}}
	return &settingsFixture{
		handler: NewCloudSpaceHandler(cloud, nil, users, ""),
		cloud:   cloud,
		userID:  userID,
		tenant:  tenant,
	}
}

func (f *settingsFixture) request(method, id, body string) *http.Request {
	r := httptest.NewRequest(method, "/", strings.NewReader(body))
	ctx := context.WithValue(r.Context(), middleware.ContextKeyRoles, []string{"Tenant Admin"})
	ctx = context.WithValue(ctx, middleware.ContextKeyUserID, f.userID.String())
	if id != "" {
		rc := chi.NewRouteContext()
		rc.URLParams.Add("id", id)
		ctx = context.WithValue(ctx, chi.RouteCtxKey, rc)
	}
	return r.WithContext(ctx)
}

func decodeSpace(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v (%s)", err, rec.Body.String())
	}
	return body.Data
}

// A client that only knows the pre-settings fields gets exactly what it got
// before, plus the new fields at their defaults.
func TestCreateWithLegacyBodyUsesDefaults(t *testing.T) {
	f := newSettingsFixture()
	rec := httptest.NewRecorder()
	f.handler.Create(rec, f.request(http.MethodPost, "", `{"space_name":"prod","cpu":0,"memory":0}`))
	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	got := decodeSpace(t, rec)
	if got["space_name"] != "prod" || got["provider"] != "aws" || got["region"] != "" ||
		got["budget_mode"] != "alert" || got["budget_currency"] != "GBP" || got["budget_cap_cents"] != nil {
		t.Fatalf("unexpected cloudspace: %v", got)
	}
}

func TestCreateWithSettings(t *testing.T) {
	f := newSettingsFixture()
	rec := httptest.NewRecorder()
	f.handler.Create(rec, f.request(http.MethodPost, "",
		`{"space_name":"acme-prod","region":"eu-west-2","budget_cap_cents":60000,"budget_alert_pcts":[100,80]}`))
	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	got := decodeSpace(t, rec)
	if got["region"] != "eu-west-2" || got["budget_cap_cents"] != float64(60000) {
		t.Fatalf("settings not stored: %v", got)
	}
	if !reflect.DeepEqual(got["budget_alert_pcts"], []any{float64(80), float64(100)}) {
		t.Fatalf("alert pcts = %v", got["budget_alert_pcts"])
	}
}

func TestCreateRejectsInvalidSettings(t *testing.T) {
	f := newSettingsFixture()
	rec := httptest.NewRecorder()
	f.handler.Create(rec, f.request(http.MethodPost, "", `{"space_name":"prod","budget_mode":"delete_everything"}`))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", rec.Code)
	}
	if len(f.cloud.spaces) != 0 {
		t.Fatal("nothing should be created for an invalid request")
	}
}

func (f *settingsFixture) seed(t *testing.T) uuid.UUID {
	t.Helper()
	cap := int64(50000)
	cs := &cloudspace.CloudSpace{SpaceName: "prod", CPU: 4, TenantID: &f.tenant, Region: "eu-west-2", BudgetCapCents: &cap}
	if err := f.cloud.Create(context.Background(), cs); err != nil {
		t.Fatal(err)
	}
	return cs.ID
}

func TestUpdateWithLegacyBodyKeepsSettings(t *testing.T) {
	f := newSettingsFixture()
	id := f.seed(t)
	rec := httptest.NewRecorder()
	f.handler.Update(rec, f.request(http.MethodPut, id.String(), `{"space_name":"prod-renamed"}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	stored := f.cloud.spaces[id]
	if stored.SpaceName != "prod-renamed" || stored.Region != "eu-west-2" || *stored.BudgetCapCents != 50000 || stored.CPU != 4 {
		t.Fatalf("rename must not touch other fields: %+v", stored)
	}
}

func TestUpdateSettingsAndClearCap(t *testing.T) {
	f := newSettingsFixture()
	id := f.seed(t)
	rec := httptest.NewRecorder()
	f.handler.Update(rec, f.request(http.MethodPut, id.String(), `{"clear_budget_cap":true,"budget_mode":"pause_previews"}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	stored := f.cloud.spaces[id]
	if stored.BudgetCapCents != nil || stored.BudgetMode != "pause_previews" || stored.SpaceName != "prod" {
		t.Fatalf("unexpected cloudspace: %+v", stored)
	}
}

func TestUpdateRejectsInvalidSettingsWithoutWriting(t *testing.T) {
	f := newSettingsFixture()
	id := f.seed(t)
	rec := httptest.NewRecorder()
	f.handler.Update(rec, f.request(http.MethodPut, id.String(), `{"space_name":"new","provider":"oracle"}`))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", rec.Code)
	}
	if f.cloud.updates != 0 || f.cloud.spaces[id].SpaceName != "prod" {
		t.Fatal("an invalid update must not be written")
	}
}
