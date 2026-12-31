package domain

import "testing"

func TestMatchPath(t *testing.T) {
	cases := []struct {
		pattern, file string
		want          bool
	}{
		{"auth-service/**", "auth-service/cmd/server/main.go", true},
		{"auth-service/**", "auth-service", true},
		{"auth-service/**", "auth-service-v2/main.go", false},
		{"pkg/entitlements/**", "pkg/entitlements/client.go", true},
		{"pkg/entitlements/**", "pkg/httpmetrics/metrics.go", false},
		{".github/workflows/auth-service-ci.yml", ".github/workflows/auth-service-ci.yml", true},
		{"**/*.go", "a/b/c.go", true},
		{"**/*.go", "c.go", true},
		{"**/*.go", "a/b/c.md", false},
		{"docs/*.md", "docs/a/b.md", false},
		{"docs/*.md", "docs/b.md", true},
	}
	for _, c := range cases {
		if got := MatchPath(c.pattern, c.file); got != c.want {
			t.Errorf("MatchPath(%q, %q) = %v, want %v", c.pattern, c.file, got, c.want)
		}
	}
}

func TestMatchesChanges(t *testing.T) {
	p := &Pipeline{Paths: []string{"auth-service/**", "pkg/entitlements/**"}}
	if !p.MatchesChanges(ChangeSet{Known: true, Files: []string{"README.md", "pkg/entitlements/client.go"}}) {
		t.Error("a change under a listed path must trigger")
	}
	if p.MatchesChanges(ChangeSet{Known: true, Files: []string{"job-service/main.go"}}) {
		t.Error("a change only to another service must not trigger")
	}
	if !p.MatchesChanges(ChangeSet{Known: false}) {
		t.Error("unknown changes must trigger (fail open)")
	}
	if !(&Pipeline{}).MatchesChanges(ChangeSet{Known: true, Files: []string{"x"}}) {
		t.Error("a pipeline without paths triggers on every push")
	}
}

func TestValidPathPattern(t *testing.T) {
	for _, ok := range []string{"a/**", "**/*.go", "svc/Dockerfile"} {
		if !ValidPathPattern(ok) {
			t.Errorf("%q should be valid", ok)
		}
	}
	for _, bad := range []string{"", "/abs/**", "a/[/b"} {
		if ValidPathPattern(bad) {
			t.Errorf("%q should be invalid", bad)
		}
	}
}
