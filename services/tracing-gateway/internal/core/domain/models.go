package domain

import "time"

// Span is one span as a caller sees it.
type Span struct {
	TraceID      string            `json:"trace_id"`
	SpanID       string            `json:"span_id"`
	ParentSpanID string            `json:"parent_span_id,omitempty"`
	Operation    string            `json:"operation"`
	Service      string            `json:"service"`
	StartTime    time.Time         `json:"start_time"`
	DurationMs   float64           `json:"duration_ms"`
	Tags         map[string]string `json:"tags,omitempty"`
	Error        bool              `json:"error"`
}

// Trace is a trace summary; Spans is filled only when one trace is fetched.
type Trace struct {
	TraceID       string    `json:"trace_id"`
	StartTime     time.Time `json:"start_time"`
	DurationMs    float64   `json:"duration_ms"`
	Services      []string  `json:"services"`
	Error         bool      `json:"error"`
	SpanCount     int       `json:"span_count"`
	RootService   string    `json:"root_service,omitempty"`
	RootOperation string    `json:"root_operation,omitempty"`
	Spans         []Span    `json:"spans,omitempty"`
}

// ServiceEdge is calls from one service to another seen in recent traces.
type ServiceEdge struct {
	Source string `json:"source"`
	Target string `json:"target"`
	Calls  int    `json:"calls"`
	Errors int    `json:"errors"`
}

// ServiceMap is the services a caller may see and the calls between them.
type ServiceMap struct {
	Services []string      `json:"services"`
	Edges    []ServiceEdge `json:"edges"`
}
