package helm

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"
)

// valuesFingerprints pins DefaultValues to the ValuesRevision that shipped it.
// Existing vClusters are upgraded only when ValuesRevision changes, so editing
// DefaultValues without raising it reaches new vClusters only (this happened
// with the metrics-server egress rule in #183).
//
// When this test fails: raise ValuesRevision, note why in its comment, and add
// the new revision's fingerprint here (the failure message prints it).
var valuesFingerprints = map[string]string{
	"6": "59aea95ba0333471d1a7497e9a74a06b5543410208a45668931902d96c9a0e27",
}

func TestValuesRevisionTracksDefaultValues(t *testing.T) {
	// json.Marshal sorts map keys, so the fingerprint is stable.
	raw, err := json.Marshal(DefaultValues("1", "2Gi"))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	got := hex.EncodeToString(sum[:])
	want, ok := valuesFingerprints[ValuesRevision]
	if !ok {
		t.Fatalf("no fingerprint for ValuesRevision %q; add %q: %q", ValuesRevision, ValuesRevision, got)
	}
	if got != want {
		t.Fatalf("DefaultValues changed but ValuesRevision is still %q, so existing vClusters won't get the change. Raise ValuesRevision and add its fingerprint: %q", ValuesRevision, got)
	}
}
