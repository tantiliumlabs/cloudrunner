package services

import "testing"

func TestVersionLabel(t *testing.T) {
	cases := map[string]string{
		"":                       "the previous version",
		"ghcr.io/example/app:v2": "v2",
		"ghcr.io/example/app:abc1234@sha256:0f1e2d": "abc1234",
		"registry:5000/app":                         "registry:5000/app",
		"ghcr.io/example/app@sha256:0f1e":           "ghcr.io/example/app",
	}
	for in, want := range cases {
		if got := versionLabel(in); got != want {
			t.Errorf("versionLabel(%q) = %q, want %q", in, got, want)
		}
	}
}
