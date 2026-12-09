// Package traces answers trace queries within a caller's scope. A tenant
// only ever sees services stored under its own name and spans stamped with
// its tenant id; staff see everything.
package traces

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/tracing-gateway/internal/adapters/jaeger"
	"github.com/tantiliumlabs/cloudrunner/services/tracing-gateway/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/tracing-gateway/internal/core/tenancy"
)

// ErrNotFound is returned for a trace that doesn't exist or isn't the caller's.
var ErrNotFound = errors.New("trace not found")

// Store is the part of Jaeger this package reads.
type Store interface {
	Services(ctx context.Context) ([]string, error)
	Operations(ctx context.Context, service string) ([]string, error)
	Find(ctx context.Context, p jaeger.FindParams) ([]jaeger.RawTrace, error)
	Trace(ctx context.Context, id string) (*jaeger.RawTrace, error)
}

// Query is one trace search.
type Query struct {
	Service    string
	Operation  string
	MinMs      float64
	Limit      int
	Lookback   time.Duration
	ErrorsOnly bool
}

// Limits on what one search may cost.
const (
	DefaultLimit      = 20
	MaxLimit          = 100
	DefaultLookback   = time.Hour
	MaxLookback       = 7 * 24 * time.Hour
	maxServicesFanOut = 15
	mapSampleTraces   = 50
	errorTag          = "error"
	maxTagsPerSpan    = 64
	maxTagValueLength = 1024
)

type Service struct {
	store Store
	now   func() time.Time
}

func New(store Store) *Service { return &Service{store: store, now: time.Now} }

// Services lists the services the scope may see, by the names the caller knows.
func (s *Service) Services(ctx context.Context, scope tenancy.Scope) ([]string, error) {
	stored, err := s.store.Services(ctx)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, name := range stored {
		if v, ok := scope.VisibleName(name); ok {
			out = append(out, v)
		}
	}
	sort.Strings(out)
	return out, nil
}

// Operations lists a visible service's operations.
func (s *Service) Operations(ctx context.Context, scope tenancy.Scope, service string) ([]string, error) {
	if service == "" {
		return []string{}, nil
	}
	ops, err := s.store.Operations(ctx, scope.StoredName(service))
	if errors.Is(err, jaeger.ErrNotFound) {
		return []string{}, nil
	}
	if ops == nil {
		ops = []string{}
	}
	sort.Strings(ops)
	return ops, err
}

// Search returns trace summaries, newest first. With no service it searches
// each visible service (up to maxServicesFanOut) and merges the results.
func (s *Service) Search(ctx context.Context, scope tenancy.Scope, q Query) ([]domain.Trace, error) {
	if q.Limit <= 0 {
		q.Limit = DefaultLimit
	}
	if q.Limit > MaxLimit {
		q.Limit = MaxLimit
	}
	if q.Lookback <= 0 {
		q.Lookback = DefaultLookback
	}
	if q.Lookback > MaxLookback {
		q.Lookback = MaxLookback
	}
	services := []string{q.Service}
	if q.Service == "" {
		visible, err := s.Services(ctx, scope)
		if err != nil {
			return nil, err
		}
		if len(visible) > maxServicesFanOut {
			visible = visible[:maxServicesFanOut]
		}
		services = visible
	}
	tags := map[string]string{}
	if !scope.All() {
		tags[tenancy.Attribute] = scope.TenantID
	}
	if q.ErrorsOnly {
		tags[errorTag] = "true"
	}
	end := s.now()
	seen := map[string]bool{}
	var out []domain.Trace
	for _, svc := range services {
		raws, err := s.store.Find(ctx, jaeger.FindParams{
			Service: scope.StoredName(svc), Operation: q.Operation, Tags: tags,
			MinDuration: time.Duration(q.MinMs * float64(time.Millisecond)),
			Limit:       q.Limit, Start: end.Add(-q.Lookback), End: end,
		})
		if err != nil {
			return nil, err
		}
		for i := range raws {
			if seen[raws[i].TraceID] {
				continue
			}
			t, ok := convert(&raws[i], scope, false)
			if !ok || (q.ErrorsOnly && !t.Error) {
				continue
			}
			seen[t.TraceID] = true
			out = append(out, t)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].StartTime.After(out[j].StartTime) })
	if len(out) > q.Limit {
		out = out[:q.Limit]
	}
	if out == nil {
		out = []domain.Trace{}
	}
	return out, nil
}

// Get returns one trace with its spans. Spans that aren't the scope's are
// left out; a trace with none of the scope's spans is ErrNotFound.
func (s *Service) Get(ctx context.Context, scope tenancy.Scope, id string) (*domain.Trace, error) {
	raw, err := s.store.Trace(ctx, id)
	if errors.Is(err, jaeger.ErrNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	t, ok := convert(raw, scope, true)
	if !ok {
		return nil, ErrNotFound
	}
	return &t, nil
}

// Map lists visible services and the calls between them in recent traces.
func (s *Service) Map(ctx context.Context, scope tenancy.Scope) (*domain.ServiceMap, error) {
	services, err := s.Services(ctx, scope)
	if err != nil {
		return nil, err
	}
	sample, err := s.Search(ctx, scope, Query{Limit: mapSampleTraces})
	if err != nil {
		return nil, err
	}
	type pair struct{ a, b string }
	calls := map[pair]*domain.ServiceEdge{}
	for _, summary := range sample {
		t, err := s.Get(ctx, scope, summary.TraceID)
		if err != nil {
			continue
		}
		byID := map[string]domain.Span{}
		for _, sp := range t.Spans {
			byID[sp.SpanID] = sp
		}
		for _, sp := range t.Spans {
			parent, ok := byID[sp.ParentSpanID]
			if !ok || parent.Service == sp.Service {
				continue
			}
			k := pair{parent.Service, sp.Service}
			e := calls[k]
			if e == nil {
				e = &domain.ServiceEdge{Source: k.a, Target: k.b}
				calls[k] = e
			}
			e.Calls++
			if sp.Error {
				e.Errors++
			}
		}
	}
	edges := []domain.ServiceEdge{}
	for _, e := range calls {
		edges = append(edges, *e)
	}
	sort.Slice(edges, func(i, j int) bool {
		if edges[i].Source != edges[j].Source {
			return edges[i].Source < edges[j].Source
		}
		return edges[i].Target < edges[j].Target
	})
	return &domain.ServiceMap{Services: services, Edges: edges}, nil
}

// convert turns a Jaeger trace into what the scope may see. ok is false when
// no span belongs to the scope.
func convert(raw *jaeger.RawTrace, scope tenancy.Scope, withSpans bool) (domain.Trace, bool) {
	t := domain.Trace{TraceID: raw.TraceID}
	services := map[string]bool{}
	var first, last int64
	ids := map[string]bool{}
	for _, rs := range raw.Spans {
		ids[rs.SpanID] = true
	}
	for _, rs := range raw.Spans {
		proc := raw.Processes[rs.ProcessID]
		if !scope.All() && !belongsTo(rs, proc, scope.TenantID) {
			continue
		}
		service, ok := scope.VisibleName(proc.ServiceName)
		if !ok {
			continue
		}
		sp := domain.Span{
			TraceID: raw.TraceID, SpanID: rs.SpanID, Operation: rs.OperationName, Service: service,
			StartTime:  time.UnixMicro(rs.StartTime).UTC(),
			DurationMs: float64(rs.Duration) / 1000.0,
		}
		for _, ref := range rs.References {
			if ref.RefType == "CHILD_OF" && ids[ref.SpanID] {
				sp.ParentSpanID = ref.SpanID
				break
			}
		}
		sp.Tags = map[string]string{}
		for _, kv := range rs.Tags {
			if kv.Key == errorTag && kv.String() == "true" {
				sp.Error = true
			}
			if kv.Key == tenancy.Attribute && !scope.All() {
				continue
			}
			if len(sp.Tags) < maxTagsPerSpan {
				v := kv.String()
				if len(v) > maxTagValueLength {
					v = v[:maxTagValueLength]
				}
				sp.Tags[kv.Key] = v
			}
		}
		if len(sp.Tags) == 0 {
			sp.Tags = nil
		}
		t.SpanCount++
		services[service] = true
		if sp.Error {
			t.Error = true
		}
		end := rs.StartTime + rs.Duration
		if first == 0 || rs.StartTime < first {
			first = rs.StartTime
		}
		if end > last {
			last = end
		}
		if sp.ParentSpanID == "" && (t.RootService == "" || sp.StartTime.Before(t.StartTime)) {
			t.RootService, t.RootOperation, t.StartTime = service, sp.Operation, sp.StartTime
		}
		if withSpans {
			t.Spans = append(t.Spans, sp)
		}
	}
	if t.SpanCount == 0 {
		return t, false
	}
	if t.StartTime.IsZero() {
		t.StartTime = time.UnixMicro(first).UTC()
	}
	t.DurationMs = float64(last-first) / 1000.0
	for s := range services {
		t.Services = append(t.Services, s)
	}
	sort.Strings(t.Services)
	if withSpans {
		sort.SliceStable(t.Spans, func(i, j int) bool { return t.Spans[i].StartTime.Before(t.Spans[j].StartTime) })
	}
	return t, true
}

// belongsTo reports whether ingest stamped the span with tenantID, on the
// span or on its process (resource).
func belongsTo(sp jaeger.RawSpan, proc jaeger.Process, tenantID string) bool {
	for _, kv := range sp.Tags {
		if kv.Key == tenancy.Attribute {
			return kv.String() == tenantID
		}
	}
	for _, kv := range proc.Tags {
		if kv.Key == tenancy.Attribute {
			return kv.String() == tenantID
		}
	}
	return false
}
