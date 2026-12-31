package domain

import (
	"testing"

	"sigs.k8s.io/yaml"
)

// Kustomize decodes newTag as a string: a tag YAML reads as a number (a
// short commit of only digits, or one like 1234e56) must be quoted.
func TestSetImagePin_TagsReadBackAsStrings(t *testing.T) {
	const name = "ghcr.io/example/auth-service"
	for _, tag := range []string{
		"0477393", "1234567", "1234e56", "12e4567", "1_000", "abc1234", "2aa443c", "e123456",
		"true", "no", "1.5", "pr-0477393", "v1.2.3", "0x12345", "inf",
	} {
		out, _, err := SetImagePin(overlay, name, ImagePin{Tag: tag, Digest: d2})
		if err != nil {
			t.Fatalf("%s: %v", tag, err)
		}
		var k struct {
			Images []struct {
				Name   string `json:"name"`
				NewTag string `json:"newTag"`
			} `json:"images"`
		}
		if err := yaml.Unmarshal([]byte(out), &k); err != nil {
			t.Fatalf("tag %s: kustomization no longer decodes: %v", tag, err)
		}
		if got := k.Images[1].NewTag; got != tag {
			t.Fatalf("tag %s read back as %q", tag, got)
		}
		if pin, _ := CurrentImagePin(out, name); pin.Tag != tag {
			t.Fatalf("CurrentImagePin(%s) = %q", tag, pin.Tag)
		}
	}
	// Ordinary short commits stay unquoted, so existing overlays don't churn.
	out, _, _ := SetImagePin(overlay, name, ImagePin{Tag: "2aa443c", Digest: d1})
	if out != overlay {
		t.Fatalf("re-pinning the same value changed the file:\n%s", out)
	}
}
