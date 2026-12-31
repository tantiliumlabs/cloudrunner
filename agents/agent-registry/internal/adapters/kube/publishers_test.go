package kube

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func reviewServer(t *testing.T, user string, authenticated bool, audiences []string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/apis/authentication.k8s.io/v1/tokenreviews" || r.Header.Get("Authorization") != "Bearer own" {
			t.Errorf("unexpected call %s %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		var in tokenReview
		_ = json.NewDecoder(r.Body).Decode(&in)
		if in.Spec.Token != "theirs" || len(in.Spec.Audiences) != 1 || in.Spec.Audiences[0] != "agent-registry" {
			t.Errorf("review spec %+v", in.Spec)
		}
		in.Status.Authenticated = authenticated
		in.Status.Audiences = audiences
		in.Status.User.Username = user
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(in)
	}))
}

func TestAuthenticate(t *testing.T) {
	cfg := Config{Audience: "agent-registry", Allowed: []string{"kubeopera-core/agent-runtime"}}
	own := func() (string, error) { return "own", nil }
	cases := []struct {
		name, user string
		auth       bool
		aud        []string
		want       string
	}{
		{"allowed", "system:serviceaccount:kubeopera-core:agent-runtime", true, []string{"agent-registry"}, "kubeopera-core/agent-runtime"},
		{"other account", "system:serviceaccount:kubeopera-core:kubeopera-web", true, []string{"agent-registry"}, ""},
		{"not authenticated", "system:serviceaccount:kubeopera-core:agent-runtime", false, []string{"agent-registry"}, ""},
		{"wrong audience", "system:serviceaccount:kubeopera-core:agent-runtime", true, []string{"https://kubernetes.default.svc"}, ""},
		{"a person", "alice", true, []string{"agent-registry"}, ""},
	}
	for _, c := range cases {
		srv := reviewServer(t, c.user, c.auth, c.aud)
		got, err := New(srv.URL, srv.Client(), own, cfg).Authenticate(context.Background(), "theirs")
		srv.Close()
		if c.want == "" {
			if !errors.Is(err, ErrUnauthorized) {
				t.Errorf("%s: got %q, %v; want unauthorized", c.name, got, err)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("%s: got %q, %v", c.name, got, err)
		}
	}
	if _, err := New("http://unused", http.DefaultClient, own, cfg).Authenticate(context.Background(), ""); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("empty token: %v", err)
	}
}
