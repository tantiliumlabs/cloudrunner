package traces

import (
	"context"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/services/tracing-gateway/internal/adapters/jaeger"
	"github.com/tantiliumlabs/cloudrunner/services/tracing-gateway/internal/core/tenancy"
)

type fakeStore struct {
	traces   map[string]jaeger.RawTrace
	searched []jaeger.FindParams
}

func (f *fakeStore) Services(context.Context) ([]string, error) {
	return []string{"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime", "t1/checkout", "t1/payments", "t2/checkout"}, nil
}

func (f *fakeStore) Operations(context.Context, string) ([]string, error) {
	return []string{"GET"}, nil
}

func (f *fakeStore) Find(_ context.Context, p jaeger.FindParams) ([]jaeger.RawTrace, error) {
	f.searched = append(f.searched, p)
	var out []jaeger.RawTrace
	for _, t := range f.traces {
		for _, pr := range t.Processes {
			if pr.ServiceName == p.Service {
				out = append(out, t)
				break
			}
		}
	}
	return out, nil
}

func (f *fakeStore) Trace(_ context.Context, id string) (*jaeger.RawTrace, error) {
	t, ok := f.traces[id]
	if !ok {
		return nil, jaeger.ErrNotFound
	}
	return &t, nil
}

func tag(k, v string) jaeger.KeyValue { return jaeger.KeyValue{Key: k, Type: "string", Value: v} }

func store() *fakeStore {
	return &fakeStore{traces: map[string]jaeger.RawTrace{
		// t1's trace, with one span from another tenant mixed in.
		"a": {TraceID: "a", Processes: map[string]jaeger.Process{
			"p1": {ServiceName: "t1/checkout", Tags: []jaeger.KeyValue{tag(tenancy.Attribute, "t1")}},
			"p2": {ServiceName: "t1/payments", Tags: []jaeger.KeyValue{tag(tenancy.Attribute, "t1")}},
			"p3": {ServiceName: "t2/checkout", Tags: []jaeger.KeyValue{tag(tenancy.Attribute, "t2")}},
		}, Spans: []jaeger.RawSpan{
			{SpanID: "s1", OperationName: "GET /cart", ProcessID: "p1", StartTime: 1_000_000, Duration: 50_000, Tags: []jaeger.KeyValue{tag(tenancy.Attribute, "t1")}},
			{SpanID: "s2", OperationName: "charge", ProcessID: "p2", StartTime: 1_010_000, Duration: 20_000,
				References: []jaeger.Reference{{RefType: "CHILD_OF", SpanID: "s1"}},
				Tags:       []jaeger.KeyValue{tag(tenancy.Attribute, "t1"), {Key: "error", Type: "bool", Value: true}}},
			{SpanID: "s3", OperationName: "secret", ProcessID: "p3", StartTime: 1_020_000, Duration: 5_000, Tags: []jaeger.KeyValue{tag(tenancy.Attribute, "t2")}},
		}},
		// A platform trace.
		"b": {TraceID: "b", Processes: map[string]jaeger.Process{"p1": {ServiceName: "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime"}},
			Spans: []jaeger.RawSpan{{SpanID: "x", OperationName: "invoke_agent", ProcessID: "p1", StartTime: 2_000_000, Duration: 1000}}},
	}}
}

func TestTenantSeesOnlyItsOwnServices(t *testing.T) {
	svc := New(store())
	got, _ := svc.Services(context.Background(), tenancy.Scope{TenantID: "t1"})
	if len(got) != 2 || got[0] != "checkout" || got[1] != "payments" {
		t.Fatalf("t1 services: %v", got)
	}
	all, _ := svc.Services(context.Background(), tenancy.Scope{})
	if len(all) != 4 {
		t.Fatalf("staff services: %v", all)
	}
}

func TestSearchAsksJaegerOnlyForTheTenant(t *testing.T) {
	st := store()
	svc := New(st)
	ts, err := svc.Search(context.Background(), tenancy.Scope{TenantID: "t1"}, Query{Service: "checkout", ErrorsOnly: true})
	if err != nil || len(ts) != 1 {
		t.Fatalf("search: %v %v", ts, err)
	}
	p := st.searched[0]
	if p.Service != "t1/checkout" || p.Tags[tenancy.Attribute] != "t1" || p.Tags["error"] != "true" {
		t.Fatalf("jaeger params: %+v", p)
	}
	tr := ts[0]
	if tr.SpanCount != 2 || !tr.Error || tr.RootService != "checkout" || len(tr.Services) != 2 {
		t.Fatalf("summary: %+v", tr)
	}
}

func TestGetDropsOtherTenantsSpans(t *testing.T) {
	svc := New(store())
	tr, err := svc.Get(context.Background(), tenancy.Scope{TenantID: "t1"}, "a")
	if err != nil {
		t.Fatal(err)
	}
	for _, sp := range tr.Spans {
		if sp.Operation == "secret" || sp.Tags[tenancy.Attribute] != "" {
			t.Fatalf("leaked span or tenant tag: %+v", sp)
		}
	}
	if len(tr.Spans) != 2 || tr.Spans[1].ParentSpanID != "s1" || tr.DurationMs != 50 {
		t.Fatalf("trace: %+v", tr)
	}
	// t2 only gets its own span; a tenant can't read a platform trace.
	if tr2, _ := svc.Get(context.Background(), tenancy.Scope{TenantID: "t2"}, "a"); len(tr2.Spans) != 1 {
		t.Fatalf("t2: %+v", tr2)
	}
	if _, err := svc.Get(context.Background(), tenancy.Scope{TenantID: "t1"}, "b"); err != ErrNotFound {
		t.Fatalf("platform trace as tenant: %v", err)
	}
	if staff, _ := svc.Get(context.Background(), tenancy.Scope{}, "a"); len(staff.Spans) != 3 {
		t.Fatalf("staff: %d spans", len(staff.Spans))
	}
}

func TestMapEdges(t *testing.T) {
	m, err := New(store()).Map(context.Background(), tenancy.Scope{TenantID: "t1"})
	if err != nil || len(m.Edges) != 1 || m.Edges[0].Source != "checkout" || m.Edges[0].Target != "payments" || m.Edges[0].Errors != 1 {
		t.Fatalf("map: %+v %v", m, err)
	}
}
