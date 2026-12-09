package tenants

import "testing"

func TestDecodeVClusterList(t *testing.T) {
	bare, err := decodeVClusterList([]byte(`[{"name":"sandbox","phase":"Ready","namespace":"vcluster-cs-1-sandbox"}]`))
	if err != nil || len(bare) != 1 || bare[0].Namespace != "vcluster-cs-1-sandbox" {
		t.Fatalf("bare array (kubeopera-api's real shape): got %v, %v", bare, err)
	}
	wrapped, err := decodeVClusterList([]byte(`{"data":[{"name":"a","phase":"Ready","namespace":"ns-a"}]}`))
	if err != nil || len(wrapped) != 1 {
		t.Fatalf("wrapped: got %v, %v", wrapped, err)
	}
	if _, err := decodeVClusterList([]byte(`not json`)); err == nil {
		t.Fatal("want an error for a malformed body")
	}
}
