package agentdefs

import (
	"bytes"
	"os"
	"testing"
)

// The committed lock matches the agent folders, so an agent can't change
// without a higher version. This runs wherever go test does; it needs no git
// history, which the platform's pipelines don't check out.
func TestAgentVersionsAreLocked(t *testing.T) {
	data, err := os.ReadFile(LockFile)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := ParseLock(data)
	if err != nil {
		t.Fatal(err)
	}
	defs, err := All()
	if err != nil {
		t.Fatal(err)
	}
	next, err := lock.Next(defs)
	if err != nil {
		t.Fatalf("%v\nthen run: go run ./cmd/agentlock", err)
	}
	want, err := next.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, want) {
		t.Fatalf("agents/%s is out of date; run: go run ./cmd/agentlock", LockFile)
	}
}

func TestLockNext(t *testing.T) {
	lock := Lock{"a": {Version: "1.9.0", Digest: "x"}}
	cases := map[string]struct {
		version, digest string
		ok              bool
	}{
		"unchanged":            {"1.9.0", "x", true},
		"changed, same number": {"1.9.0", "y", false},
		"changed, higher":      {"1.10.0", "y", true},
		"changed, lower":       {"1.8.9", "y", false},
		"only lowered":         {"1.8.0", "x", false},
	}
	for name, c := range cases {
		_, err := lock.Next([]*Definition{{ID: "a", Version: c.version, Digest: c.digest}})
		if (err == nil) != c.ok {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	next, err := lock.Next([]*Definition{{ID: "b", Version: "1.0.0", Digest: "z"}})
	if err != nil || len(next) != 1 || next["b"].Digest != "z" {
		t.Errorf("new agent in, removed agent out: %v, %v", next, err)
	}
}
