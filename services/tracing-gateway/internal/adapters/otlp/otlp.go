// Package otlp reads an OTLP/HTTP trace export, stamps it with the sender's
// tenant and writes it on to the collector as protobuf.
package otlp

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"time"

	coltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	common "go.opentelemetry.io/proto/otlp/common/v1"
	resource "go.opentelemetry.io/proto/otlp/resource/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/tantiliumlabs/cloudrunner/services/tracing-gateway/internal/core/tenancy"
)

// Encoding is how a request body is written.
type Encoding int

const (
	Protobuf Encoding = iota
	JSON
)

// Limits on one export: the body as sent, and once unzipped.
const (
	MaxBodyBytes     = 8 << 20
	MaxDecodedBytes  = 32 << 20
	serviceNameAttr  = "service.name"
	contentTypeProto = "application/x-protobuf"
	contentTypeJSON  = "application/json"
)

// ErrUnsupportedMediaType is returned for a body that is neither protobuf nor JSON.
var ErrUnsupportedMediaType = errors.New("content type must be application/x-protobuf or application/json")

// EncodingOf reads the request's Content-Type.
func EncodingOf(contentType string) (Encoding, error) {
	mt, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return 0, ErrUnsupportedMediaType
	}
	switch mt {
	case contentTypeProto:
		return Protobuf, nil
	case contentTypeJSON:
		return JSON, nil
	}
	return 0, ErrUnsupportedMediaType
}

// ContentType is the media type for enc.
func ContentType(enc Encoding) string {
	if enc == JSON {
		return contentTypeJSON
	}
	return contentTypeProto
}

// Decode reads one export. body has already been limited to MaxBodyBytes;
// gzip says whether it is gzip-compressed.
func Decode(body []byte, gzipped bool, enc Encoding) (*coltrace.ExportTraceServiceRequest, error) {
	if gzipped {
		zr, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			return nil, fmt.Errorf("gzip: %w", err)
		}
		raw, err := io.ReadAll(io.LimitReader(zr, MaxDecodedBytes+1))
		if err != nil {
			return nil, fmt.Errorf("gzip: %w", err)
		}
		if len(raw) > MaxDecodedBytes {
			return nil, fmt.Errorf("export is larger than %d bytes unzipped", MaxDecodedBytes)
		}
		body = raw
	}
	req := &coltrace.ExportTraceServiceRequest{}
	var err error
	if enc == JSON {
		err = protojson.UnmarshalOptions{DiscardUnknown: true}.Unmarshal(body, req)
	} else {
		err = proto.Unmarshal(body, req)
	}
	if err != nil {
		return nil, fmt.Errorf("decode export: %w", err)
	}
	return req, nil
}

// Stamp marks every resource and span in req as tenantID's, and qualifies
// every service name with the tenant. Whatever the sender put in
// tantilium.tenant_id is replaced. It returns the number of spans.
func Stamp(req *coltrace.ExportTraceServiceRequest, tenantID string) int {
	spans := 0
	for _, rs := range req.GetResourceSpans() {
		if rs.Resource == nil {
			rs.Resource = &resource.Resource{}
		}
		service := ""
		attrs := rs.Resource.Attributes[:0]
		for _, kv := range rs.Resource.Attributes {
			switch kv.GetKey() {
			case tenancy.Attribute:
				continue
			case serviceNameAttr:
				service = kv.GetValue().GetStringValue()
				continue
			}
			attrs = append(attrs, kv)
		}
		rs.Resource.Attributes = append(attrs,
			stringKV(serviceNameAttr, tenancy.Qualify(tenantID, service)),
			stringKV(tenancy.Attribute, tenantID))
		for _, ss := range rs.GetScopeSpans() {
			for _, sp := range ss.GetSpans() {
				kept := sp.Attributes[:0]
				for _, kv := range sp.Attributes {
					if kv.GetKey() != tenancy.Attribute {
						kept = append(kept, kv)
					}
				}
				sp.Attributes = append(kept, stringKV(tenancy.Attribute, tenantID))
				spans++
			}
		}
	}
	return spans
}

func stringKV(k, v string) *common.KeyValue {
	return &common.KeyValue{Key: k, Value: &common.AnyValue{Value: &common.AnyValue_StringValue{StringValue: v}}}
}

// Response is the OTLP success body in the caller's encoding.
func Response(enc Encoding) []byte {
	resp := &coltrace.ExportTraceServiceResponse{}
	if enc == JSON {
		b, _ := protojson.Marshal(resp)
		return b
	}
	b, _ := proto.Marshal(resp)
	return b
}

// Forwarder sends stamped exports to the collector's OTLP/HTTP endpoint.
type Forwarder struct {
	URL  string // e.g. http://jaeger-collector.monitoring:4318/v1/traces
	HTTP *http.Client
}

// NewForwarder posts to baseURL + /v1/traces.
func NewForwarder(baseURL string) *Forwarder {
	return &Forwarder{URL: baseURL + "/v1/traces", HTTP: &http.Client{Timeout: 10 * time.Second}}
}

// ErrCollector means the collector refused or could not be reached; the
// sender should retry.
var ErrCollector = errors.New("trace collector unavailable")

// Send forwards req as protobuf.
func (f *Forwarder) Send(ctx context.Context, req *coltrace.ExportTraceServiceRequest) error {
	body, err := proto.Marshal(req)
	if err != nil {
		return err
	}
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, f.URL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	hreq.Header.Set("Content-Type", contentTypeProto)
	resp, err := f.HTTP.Do(hreq)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrCollector, err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("%w: status %d", ErrCollector, resp.StatusCode)
	}
	return nil
}
