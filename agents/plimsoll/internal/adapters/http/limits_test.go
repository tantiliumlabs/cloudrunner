package http

import (
	"testing"
)

func field(t *testing.T, body map[string]any, path ...string) any {
	t.Helper()
	var v any = body
	for _, p := range path {
		m, ok := v.(map[string]any)
		if !ok {
			t.Fatalf("%v: no %s in %v", path, p, v)
		}
		v = m[p]
	}
	return v
}

func pool(t *testing.T, body map[string]any, name string) map[string]any {
	t.Helper()
	ps, _ := body["pools"].([]any)
	for _, p := range ps {
		if m, _ := p.(map[string]any); m["pool"] == name {
			return m
		}
	}
	t.Fatalf("no pool %s in %v", name, body["pools"])
	return nil
}

func TestLimitsShowWhereEachValueComesFrom(t *testing.T) {
	reset()
	code, body := as(t, "admin", "GET", "/api/v1/clusters/host/limits", "")
	if code != 200 {
		t.Fatalf("%d %v", code, body)
	}
	for f, want := range map[string]any{"max_nodes": "git", "max_nodes_per_hour": "default", "max_hourly_cost": "git"} {
		if got := field(t, body, f, "source"); got != want {
			t.Errorf("%s from %v, want %v", f, got, want)
		}
	}
	if got := field(t, pool(t, body, "general"), "node_hourly_cost", "source"); got != "git" {
		t.Errorf("price from %v", got)
	}

	// The page wins: a cap of 5 and no git price, so the list price.
	code, body = as(t, "admin", "PUT", "/api/v1/clusters/host/limits", `{"max_hourly_cost": 5, "max_nodes_per_hour": 3}`)
	if code != 200 {
		t.Fatalf("%d %v", code, body)
	}
	if field(t, body, "max_hourly_cost", "value") != 5.0 || field(t, body, "max_hourly_cost", "source") != "page" ||
		field(t, body, "max_nodes", "source") != "git" || field(t, body, "max_nodes_per_hour", "value") != 3.0 {
		t.Errorf("after the page set the cap: %v", body)
	}
	code, body = as(t, "admin", "PUT", "/api/v1/clusters/host/pools/general/limits", `{"min_nodes": 3, "node_hourly_cost": 0}`)
	if code != 200 {
		t.Fatalf("%d %v", code, body)
	}
	g := pool(t, body, "general")
	if field(t, g, "min_nodes", "value") != 3.0 || field(t, g, "min_nodes", "source") != "page" ||
		field(t, g, "node_hourly_cost", "source") != "none" {
		t.Errorf("pool after the page: %v", g)
	}

	// Leaving a field out gives it back to git.
	if code, body = as(t, "admin", "PUT", "/api/v1/clusters/host/limits", `{}`); code != 200 || field(t, body, "max_hourly_cost", "source") != "git" {
		t.Errorf("cleared: %d %v", code, body)
	}
	if len(people.limits) != 1 { // the pool's row is left
		t.Errorf("rows %v", people.limits)
	}
}

func TestLimitsAreValidated(t *testing.T) {
	reset()
	for _, c := range []struct{ path, body string }{
		{"/api/v1/clusters/host/limits", `{"max_nodes": -1}`},
		{"/api/v1/clusters/host/limits", `{"max_nodes": 5000}`},
		{"/api/v1/clusters/host/limits", `{"max_nodes_per_hour": 0}`},
		{"/api/v1/clusters/host/limits", `{"min_nodes": 1}`},
		{"/api/v1/clusters/host/limits", `{"mode": "Auto"}`},
		{"/api/v1/clusters/host/limits", `not json`},
		{"/api/v1/clusters/host/pools/general/limits", `{"max_hourly_cost": 1}`},
		{"/api/v1/clusters/host/pools/general/limits", `{"node_hourly_cost": -0.1}`},
		{"/api/v1/clusters/host/pools/bad%20name/limits", `{"min_nodes": 1}`},
	} {
		if code, body := as(t, "admin", "PUT", c.path, c.body); code != 400 {
			t.Errorf("%s %s: %d %v", c.path, c.body, code, body)
		}
	}
	if len(people.changes) != 0 {
		t.Errorf("changes recorded: %v", people.changes)
	}
}

func TestATenantSetsLimitsOnlyOnItsOwnClusters(t *testing.T) {
	reset()
	if code, _ := as(t, "acme", "PUT", "/api/v1/clusters/host/limits", `{"max_nodes": 1}`); code != 404 {
		t.Errorf("acme on host: %d", code)
	}
	if code, _ := as(t, "other", "GET", "/api/v1/clusters/t1/limits", ""); code != 404 {
		t.Errorf("other on t1: %d", code)
	}
	if code, _ := as(t, "other", "GET", "/api/v1/clusters/t1/limits/history", ""); code != 404 {
		t.Errorf("other on t1's history: %d", code)
	}
	if code, body := as(t, "acme", "PUT", "/api/v1/clusters/t1/limits", `{"max_nodes": 4}`); code != 200 || field(t, body, "max_nodes", "source") != "page" {
		t.Errorf("acme on t1: %d %v", code, body)
	}
	// Staff change it too; acme then doesn't see who did.
	if code, _ := as(t, "admin", "PUT", "/api/v1/clusters/t1/limits", `{"max_nodes": 2}`); code != 200 {
		t.Fatal(code)
	}
	code, body := as(t, "acme", "GET", "/api/v1/clusters/t1/limits", "")
	if code != 200 || field(t, body, "page", "by") != nil {
		t.Errorf("acme sees the setter: %v", body["page"])
	}
	if len(people.changes) != 2 || people.changes[0].By != "admin@example.test" || !people.changes[0].Staff ||
		*people.changes[0].Old.MaxNodes != 4 || *people.changes[0].New.MaxNodes != 2 {
		t.Errorf("history %+v", people.changes)
	}
}
