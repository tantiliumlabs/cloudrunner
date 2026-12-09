package otlp

import (
	"bytes"
	"compress/gzip"
	"testing"

	coltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	common "go.opentelemetry.io/proto/otlp/common/v1"
	resource "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

func attr(kvs []*common.KeyValue, k string) []string {
	var out []string
	for _, kv := range kvs {
		if kv.GetKey() == k {
			out = append(out, kv.GetValue().GetStringValue())
		}
	}
	return out
}

func sample() *coltrace.ExportTraceServiceRequest {
	return &coltrace.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{
		{
			Resource: &resource.Resource{Attributes: []*common.KeyValue{
				stringKV("service.name", "checkout"),
				stringKV("tantilium.tenant_id", "someone-else"), // forged
			}},
			ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{
				{Name: "GET /cart", Attributes: []*common.KeyValue{stringKV("tantilium.tenant_id", "forged")}},
				{Name: "SELECT"},
			}}},
		},
		{ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{{Name: "no resource"}}}}},
	}}
}

func TestStampOverwritesTenantAndQualifiesServices(t *testing.T) {
	req := sample()
	if n := Stamp(req, "t1"); n != 3 {
		t.Fatalf("spans: %d", n)
	}
	r0 := req.ResourceSpans[0].Resource.Attributes
	if got := attr(r0, "tantilium.tenant_id"); len(got) != 1 || got[0] != "t1" {
		t.Fatalf("resource tenant: %v", got)
	}
	if got := attr(r0, "service.name"); len(got) != 1 || got[0] != "t1/checkout" {
		t.Fatalf("service: %v", got)
	}
	for _, sp := range req.ResourceSpans[0].ScopeSpans[0].Spans {
		if got := attr(sp.Attributes, "tantilium.tenant_id"); len(got) != 1 || got[0] != "t1" {
			t.Fatalf("span %s tenant: %v", sp.Name, got)
		}
	}
	if got := attr(req.ResourceSpans[1].Resource.Attributes, "service.name"); got[0] != "t1/unknown_service" {
		t.Fatalf("missing resource: %v", got)
	}
}

func TestDecodeProtobufJSONAndGzip(t *testing.T) {
	pb, _ := proto.Marshal(sample())
	js, _ := protojson.Marshal(sample())
	var zipped bytes.Buffer
	zw := gzip.NewWriter(&zipped)
	_, _ = zw.Write(pb)
	_ = zw.Close()
	for name, tc := range map[string]struct {
		body []byte
		gz   bool
		enc  Encoding
	}{
		"proto": {pb, false, Protobuf}, "json": {js, false, JSON}, "gzip": {zipped.Bytes(), true, Protobuf},
	} {
		req, err := Decode(tc.body, tc.gz, tc.enc)
		if err != nil || len(req.ResourceSpans) != 2 {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if _, err := Decode([]byte("nope"), false, Protobuf); err == nil {
		t.Fatal("garbage decoded")
	}
}

func TestEncodingOf(t *testing.T) {
	if e, err := EncodingOf("application/json; charset=utf-8"); err != nil || e != JSON {
		t.Fatal("json")
	}
	if e, err := EncodingOf("application/x-protobuf"); err != nil || e != Protobuf {
		t.Fatal("proto")
	}
	if _, err := EncodingOf("text/plain"); err == nil {
		t.Fatal("text accepted")
	}
}
