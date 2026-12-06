package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/ports"
)

type fakeApprovals struct {
	err      error
	gotHash  string
	gotWho   domain.Approver
	approved bool
}

func (f *fakeApprovals) ListApprovals(_ context.Context, who domain.Approver, _ ports.ApprovalFilter) ([]*domain.Approval, error) {
	f.gotWho = who
	return nil, f.err
}
func (f *fakeApprovals) GetApproval(context.Context, domain.Approver, string) (*domain.Approval, error) {
	return &domain.Approval{ID: "a1"}, f.err
}
func (f *fakeApprovals) Approve(_ context.Context, _ domain.Approver, _, hash, _ string) (*domain.Approval, error) {
	f.gotHash, f.approved = hash, true
	return &domain.Approval{ID: "a1", Status: domain.ApprovalExecuted}, f.err
}
func (f *fakeApprovals) Reject(context.Context, domain.Approver, string, string) (*domain.Approval, error) {
	return &domain.Approval{ID: "a1", Status: domain.ApprovalRejected}, f.err
}

func serve(f *fakeApprovals, method, path, body string) *httptest.ResponseRecorder {
	h := &Handler{approvals: f}
	r := chi.NewRouter()
	r.Get("/approvals", h.listApprovals)
	r.Post("/approvals/{id}/approve", h.approve)
	r.Post("/approvals/{id}/reject", h.reject)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
	return w
}

func TestApproveNeedsTheReviewedHash(t *testing.T) {
	f := &fakeApprovals{}
	if w := serve(f, http.MethodPost, "/approvals/a1/approve", `{}`); w.Code != http.StatusBadRequest || f.approved {
		t.Fatalf("status %d approved %v", w.Code, f.approved)
	}
	if w := serve(f, http.MethodPost, "/approvals/a1/approve", `{"payload_hash":"abc"}`); w.Code != http.StatusOK || f.gotHash != "abc" {
		t.Fatalf("status %d hash %q", w.Code, f.gotHash)
	}
}

func TestApprovalErrorCodes(t *testing.T) {
	cases := map[error]int{
		domain.ErrApprovalNotFound:     http.StatusNotFound,
		domain.ErrApprovalNotPending:   http.StatusConflict,
		domain.ErrApprovalHashMismatch: http.StatusConflict,
		domain.ErrDeniedByPolicy:       http.StatusForbidden,
	}
	for err, want := range cases {
		if w := serve(&fakeApprovals{err: err}, http.MethodPost, "/approvals/a1/approve", `{"payload_hash":"x"}`); w.Code != want {
			t.Errorf("%v: got %d want %d", err, w.Code, want)
		}
	}
}

// With no validated claims the caller is treated as a customer with no
// tenant, which sees nothing.
func TestUnauthenticatedCallerSeesNothing(t *testing.T) {
	f := &fakeApprovals{}
	if w := serve(f, http.MethodGet, "/approvals", ""); w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != "[]" {
		t.Fatalf("status %d body %s", w.Code, w.Body.String())
	}
	if !f.gotWho.Customer || f.gotWho.TenantID != "" {
		t.Fatalf("who %+v", f.gotWho)
	}
}
