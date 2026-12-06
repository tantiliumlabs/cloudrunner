package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/cloudspace"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/user"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
)

type budgetCloudRepo struct {
	ports.CloudSpaceRepository
	spaces []*cloudspace.CloudSpace
}

func (f *budgetCloudRepo) ListWithBudget(_ context.Context, limit, offset int) ([]*cloudspace.CloudSpace, error) {
	if offset >= len(f.spaces) {
		return nil, nil
	}
	end := min(offset+limit, len(f.spaces))
	return f.spaces[offset:end], nil
}

type budgetUserRepo struct {
	ports.UserRepository
	users []*user.User
}

func (f *budgetUserRepo) GetByID(_ context.Context, id uuid.UUID) (*user.User, error) {
	for _, u := range f.users {
		if u.ID == id {
			return u, nil
		}
	}
	return nil, ports.ErrUserNotFound
}

func (f *budgetUserRepo) ListByTenant(_ context.Context, tenantID uuid.UUID, _, _ int) ([]*user.User, error) {
	var out []*user.User
	for _, u := range f.users {
		if u.TenantID != nil && *u.TenantID == tenantID {
			out = append(out, u)
		}
	}
	return out, nil
}

func TestListBudgetsPicksARecipient(t *testing.T) {
	tenant, otherTenant, emptyTenant := uuid.New(), uuid.New(), uuid.New()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	member := func(email string, tid uuid.UUID, active bool, age int) *user.User {
		return &user.User{ID: uuid.New(), Email: email, TenantID: &tid, IsActive: active, CreatedAt: base.AddDate(0, 0, age)}
	}
	creator := member("creator@a.test", tenant, true, 5)
	oldest := member("oldest@a.test", tenant, true, 1)
	gone := member("gone@a.test", tenant, false, 0)
	stranger := member("stranger@b.test", otherTenant, true, 0)
	cap := int64(50000)
	space := func(name string, tid uuid.UUID, by *uuid.UUID) *cloudspace.CloudSpace {
		return &cloudspace.CloudSpace{ID: uuid.New(), SpaceName: name, TenantID: &tid, CreatedByUserID: by,
			BudgetCapCents: &cap, BudgetCurrency: "GBP", BudgetAlertPcts: []int{80, 100}, Region: "eu-west-2"}
	}
	h := &CloudSpaceHandler{
		cloudRepo: &budgetCloudRepo{spaces: []*cloudspace.CloudSpace{
			space("by-creator", tenant, &creator.ID),
			space("creator-inactive", tenant, &gone.ID),
			space("creator-elsewhere", tenant, &stranger.ID),
			space("creator-deleted", tenant, func() *uuid.UUID { id := uuid.New(); return &id }()),
			space("nobody-to-tell", emptyTenant, nil),
		}},
		userRepo: &budgetUserRepo{users: []*user.User{creator, oldest, gone, stranger}},
	}

	rec := httptest.NewRecorder()
	h.ListBudgets(rec, httptest.NewRequest(http.MethodGet, "/internal/cloudspace-budgets/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	var got struct {
		Budgets []cloudSpaceBudget `json:"budgets"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"by-creator":        "creator@a.test",
		"creator-inactive":  "oldest@a.test",
		"creator-elsewhere": "oldest@a.test",
		"creator-deleted":   "oldest@a.test",
	}
	if len(got.Budgets) != len(want) {
		t.Fatalf("budgets = %+v", got.Budgets)
	}
	for _, b := range got.Budgets {
		if b.Recipient != want[b.Name] {
			t.Errorf("%s recipient = %q, want %q", b.Name, b.Recipient, want[b.Name])
		}
		if b.CapCents != cap || b.Currency != "GBP" || b.TenantID != tenant.String() || b.Region != "eu-west-2" {
			t.Errorf("%s = %+v", b.Name, b)
		}
	}
}
