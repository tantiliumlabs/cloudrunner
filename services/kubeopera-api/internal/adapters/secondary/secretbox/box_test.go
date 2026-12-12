package secretbox

import (
	"bytes"
	"encoding/base64"
	"testing"
)

func TestBox(t *testing.T) {
	b, err := New(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := b.Seal([]byte("https://hooks.example"), "c1")
	if err != nil || bytes.Contains(sealed, []byte("hooks")) {
		t.Fatalf("sealed %q %v", sealed, err)
	}
	if got, err := b.Open(sealed, "c1"); err != nil || string(got) != "https://hooks.example" {
		t.Fatalf("opened %q %v", got, err)
	}
	if _, err := b.Open(sealed, "c2"); err == nil {
		t.Fatal("another row's value opened")
	}
	if _, err := b.Open([]byte("x"), "c1"); err == nil {
		t.Fatal("a short value opened")
	}
	for _, key := range []string{"", "short", base64.StdEncoding.EncodeToString([]byte("sixteen bytes ok"))} {
		if _, err := New(key); err == nil {
			t.Errorf("key %q accepted", key)
		}
	}
}
