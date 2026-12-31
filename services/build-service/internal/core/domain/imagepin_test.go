package domain

import (
	"strings"
	"testing"
)

const d1 = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
const d2 = "sha256:2222222222222222222222222222222222222222222222222222222222222222"

const overlay = `apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources:
  - sealed-secrets.yaml
  - ../../base
patches:
  - target:
      kind: Secret
      name: x
    patch: |-
      $patch: delete
      metadata:
        name: x
images:
  # pinned by CI
  - name: ghcr.io/example/other
    newTag: zzz
  - name: ghcr.io/example/auth-service
    newTag: 2aa443c
    digest: ` + d1 + `
`

func TestSetImagePin_ReplacesOnlyThePinLines(t *testing.T) {
	out, prev, err := SetImagePin(overlay, "ghcr.io/example/auth-service", ImagePin{Tag: "bbbbbbb", Digest: d2})
	if err != nil {
		t.Fatal(err)
	}
	if prev != (ImagePin{Tag: "2aa443c", Digest: d1}) {
		t.Fatalf("prev = %+v", prev)
	}
	want := strings.Replace(strings.Replace(overlay, "2aa443c", "bbbbbbb", 1), d1, d2, 1)
	if out != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out, want)
	}
}

func TestSetImagePin_RoundTripRestores(t *testing.T) {
	out, prev, _ := SetImagePin(overlay, "ghcr.io/example/auth-service", ImagePin{Tag: "bbbbbbb", Digest: d2})
	back, _, err := SetImagePin(out, "ghcr.io/example/auth-service", prev)
	if err != nil || back != overlay {
		t.Fatalf("restore changed the file (err %v):\n%s", err, back)
	}
}

func TestSetImagePin_AddsMissingDigestAndLeavesOtherEntries(t *testing.T) {
	out, prev, err := SetImagePin(overlay, "ghcr.io/example/other", ImagePin{Tag: "abc1234", Digest: d2})
	if err != nil {
		t.Fatal(err)
	}
	if prev != (ImagePin{Tag: "zzz"}) {
		t.Fatalf("prev = %+v", prev)
	}
	if !strings.Contains(out, "  - name: ghcr.io/example/other\n    newTag: abc1234\n    digest: "+d2+"\n  - name: ghcr.io/example/auth-service\n    newTag: 2aa443c\n") {
		t.Fatalf("unexpected:\n%s", out)
	}
}

func TestSetImagePin_EmptyDigestRemovesStaleDigest(t *testing.T) {
	out, _, err := SetImagePin(overlay, "ghcr.io/example/auth-service", ImagePin{Tag: "ccccccc"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, d1) {
		t.Fatal("the old digest would still win over the new tag")
	}
}

func TestSetImagePin_AppendsEntryToExistingBlock(t *testing.T) {
	out, prev, err := SetImagePin(overlay, "ghcr.io/example/new-svc", ImagePin{Tag: "abc1234", Digest: d2})
	if err != nil {
		t.Fatal(err)
	}
	if prev != (ImagePin{}) {
		t.Fatalf("prev = %+v, want empty", prev)
	}
	if !strings.HasSuffix(out, "digest: "+d1+"\n  - name: ghcr.io/example/new-svc\n    newTag: abc1234\n    digest: "+d2+"\n") {
		t.Fatalf("unexpected:\n%s", out)
	}
	if got, _ := CurrentImagePin(out, "ghcr.io/example/new-svc"); got.Tag != "abc1234" {
		t.Fatalf("read back %+v", got)
	}
}

func TestSetImagePin_CreatesImagesBlock(t *testing.T) {
	in := "apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nresources:\n  - ../../base\n"
	out, _, err := SetImagePin(in, "ghcr.io/example/x", ImagePin{Tag: "abc1234", Digest: d2})
	if err != nil {
		t.Fatal(err)
	}
	want := in + "images:\n  - name: ghcr.io/example/x\n    newTag: abc1234\n    digest: " + d2 + "\n"
	if out != want {
		t.Fatalf("got:\n%q\nwant:\n%q", out, want)
	}
}

func TestSetImagePin_ImagesBlockFollowedByOtherKey(t *testing.T) {
	in := "images:\n  - name: a\n    newTag: old\nreplicas:\n  - name: web\n    count: 2\n"
	out, _, err := SetImagePin(in, "b", ImagePin{Tag: "new"})
	if err != nil {
		t.Fatal(err)
	}
	want := "images:\n  - name: a\n    newTag: old\n  - name: b\n    newTag: new\nreplicas:\n  - name: web\n    count: 2\n"
	if out != want {
		t.Fatalf("got:\n%s", out)
	}
	// "web" under replicas must never be taken for an image entry.
	if _, err := CurrentImagePin(in, "web"); err == nil {
		t.Fatal("matched an entry outside images:")
	}
}

func TestSetImagePin_RejectsBadInput(t *testing.T) {
	for _, pin := range []ImagePin{{Tag: ""}, {Tag: "bad tag"}, {Tag: "ok", Digest: "sha256:short"}, {Tag: "x\ninjected: true"}} {
		if _, _, err := SetImagePin(overlay, "ghcr.io/example/auth-service", pin); err == nil {
			t.Errorf("pin %+v accepted", pin)
		}
	}
}

func TestSetImagePin_KeepsFieldOrderWithNewName(t *testing.T) {
	in := "images:\n  - name: ghcr.io/example/auth-service\n    newName: ghcr.io/example/auth-service\n    newTag: latest\n\n# trailing comment\npatches: []\n"
	out, prev, err := SetImagePin(in, "ghcr.io/example/auth-service", ImagePin{Tag: "abc1234", Digest: d2})
	if err != nil {
		t.Fatal(err)
	}
	want := "images:\n  - name: ghcr.io/example/auth-service\n    newName: ghcr.io/example/auth-service\n    newTag: abc1234\n    digest: " + d2 + "\n\n# trailing comment\npatches: []\n"
	if out != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out, want)
	}
	back, _, _ := SetImagePin(out, "ghcr.io/example/auth-service", prev)
	if back != in {
		t.Fatalf("restore differs:\n%s", back)
	}
}
