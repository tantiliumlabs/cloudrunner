package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
)

type deleteUserRepo struct {
	ports.UserRepository
	existing map[uuid.UUID]bool
	deleted  []uuid.UUID
}

func (r *deleteUserRepo) Delete(_ context.Context, id uuid.UUID) error {
	if !r.existing[id] {
		return ports.ErrUserNotFound
	}
	delete(r.existing, id)
	r.deleted = append(r.deleted, id)
	return nil
}

func deleteUser(t *testing.T, h *UserHandler, caller, target string) int {
	t.Helper()
	req := httptest.NewRequest(http.MethodDelete, "/users/"+target, nil)
	rc := chi.NewRouteContext()
	rc.URLParams.Add("id", target)
	ctx := context.WithValue(req.Context(), chi.RouteCtxKey, rc)
	ctx = context.WithValue(ctx, middleware.ContextKeyUserID, caller)
	rec := httptest.NewRecorder()
	h.DeleteUser(rec, req.WithContext(ctx))
	return rec.Code
}

func TestDeleteUser(t *testing.T) {
	admin, target := uuid.New(), uuid.New()
	repo := &deleteUserRepo{existing: map[uuid.UUID]bool{admin: true, target: true}}
	h := NewUserHandler(repo)

	if code := deleteUser(t, h, admin.String(), admin.String()); code != http.StatusBadRequest {
		t.Fatalf("self delete: got %d, want 400", code)
	}
	if !repo.existing[admin] {
		t.Fatal("self delete removed the caller")
	}
	if code := deleteUser(t, h, admin.String(), target.String()); code != http.StatusOK {
		t.Fatalf("delete: got %d, want 200", code)
	}
	if code := deleteUser(t, h, admin.String(), target.String()); code != http.StatusNotFound {
		t.Fatalf("delete again: got %d, want 404", code)
	}
	if code := deleteUser(t, h, admin.String(), "not-a-uuid"); code != http.StatusBadRequest {
		t.Fatalf("bad id: got %d, want 400", code)
	}
	if len(repo.deleted) != 1 || repo.deleted[0] != target {
		t.Fatalf("deleted = %v, want only %v", repo.deleted, target)
	}
}
