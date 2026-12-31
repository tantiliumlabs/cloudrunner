package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5/middleware"
)

var okHandler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })

func hit(h http.Handler, user string) int {
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	r.RemoteAddr = "192.168.1.1:1234" // everyone arrives from one ingress pod
	if user != "" {
		r = r.WithContext(context.WithValue(r.Context(), ctxKeyUserID, user))
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec.Code
}

func TestLimitByUser_SeparateAllowances(t *testing.T) {
	h := middleware.ClientIPFromRemoteAddr(LimitByUser(2)(okHandler))
	for i, want := range []int{200, 200, 429} {
		if got := hit(h, "alice"); got != want {
			t.Fatalf("alice request %d = %d, want %d", i+1, got, want)
		}
	}
	if got := hit(h, "bob"); got != 200 {
		t.Fatalf("bob = %d, want 200: alice's requests used bob's allowance", got)
	}
	// No user id: limited by address rather than unlimited.
	for i, want := range []int{200, 200, 429} {
		if got := hit(h, ""); got != want {
			t.Fatalf("no-user request %d = %d, want %d", i+1, got, want)
		}
	}
}

func TestLimitByAddress_SharedAcrossUsers(t *testing.T) {
	h := middleware.ClientIPFromRemoteAddr(LimitByAddress(2)(okHandler))
	for i, u := range []string{"alice", "bob", "carol"} {
		want := 200
		if i == 2 {
			want = 429
		}
		if got := hit(h, u); got != want {
			t.Fatalf("%s = %d, want %d", u, got, want)
		}
	}
}
