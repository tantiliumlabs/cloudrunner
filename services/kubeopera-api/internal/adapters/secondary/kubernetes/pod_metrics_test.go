package kubernetes

import "testing"

func TestParsePodMetrics(t *testing.T) {
	raw := []byte(`{"items":[
		{"metadata":{"name":"web-1"},"containers":[{"usage":{"cpu":"250m","memory":"512Mi"}},{"usage":{"cpu":"125000000n","memory":"256Mi"}}]},
		{"metadata":{"name":"idle"},"containers":[{"usage":{"cpu":"0","memory":"0"}}]}
	]}`)
	got, err := parsePodMetrics(raw)
	if err != nil {
		t.Fatal(err)
	}
	if u := got["web-1"]; u.CPUCores != 0.375 || u.MemGB != 0.75 {
		t.Errorf("web-1 = %+v, want 0.375 cores and 0.75 GB", u)
	}
	if u, ok := got["idle"]; !ok || u.CPUCores != 0 || u.MemGB != 0 {
		t.Errorf("idle = %+v, %v", u, ok)
	}
	if _, err := parsePodMetrics([]byte("not json")); err == nil {
		t.Error("want an error for bad JSON")
	}
}
