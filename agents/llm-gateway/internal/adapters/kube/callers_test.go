package kube

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCallers(t *testing.T) {
	reviews := 0
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reviews++
		var in tokenReview
		_ = json.NewDecoder(r.Body).Decode(&in)
		var out tokenReview
		out.Status.Audiences = in.Spec.Audiences
		switch in.Spec.Token {
		case "runtime":
			out.Status.Authenticated = true
			out.Status.User.Username = "system:serviceaccount:kubeopera-core:agent-runtime"
		case "other":
			out.Status.Authenticated = true
			out.Status.User.Username = "system:serviceaccount:default:nosy"
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(out)
	}))
	defer api.Close()
	c := New(api.URL, api.Client(), func() (string, error) { return "own", nil }, Config{Audience: "llm-gateway", Allowed: []string{"kubeopera-core/agent-runtime"}})
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if who, err := c.Authenticate(ctx, "runtime"); err != nil || who != "kubeopera-core/agent-runtime" {
			t.Fatalf("allowed caller: %q %v", who, err)
		}
	}
	if reviews != 1 {
		t.Fatalf("accepted token not cached: %d reviews", reviews)
	}
	for _, tok := range []string{"other", "forged", ""} {
		if _, err := c.Authenticate(ctx, tok); err == nil {
			t.Fatalf("%q accepted", tok)
		}
	}
}
