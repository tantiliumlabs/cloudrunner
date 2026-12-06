package domain

import "time"

type Span struct {
	TraceID   string            `json:"trace_id"`
	SpanID    string            `json:"span_id"`
	Operation string            `json:"operation"`
	Service   string            `json:"service"`
	StartTime time.Time         `json:"start_time"`
	DurationMs float64          `json:"duration_ms"`
	Tags      map[string]string `json:"tags,omitempty"`
	Error     bool              `json:"error"`
}

type Trace struct {
	TraceID    string  `json:"trace_id"`
	Spans      []Span  `json:"spans"`
	DurationMs float64 `json:"duration_ms"`
	Services   []string `json:"services"`
	Error      bool    `json:"error"`
}

type ServiceEdge struct {
	Source string `json:"source"`
	Target string `json:"target"`
	CallsPerMin float64 `json:"calls_per_min"`
	ErrorRate   float64 `json:"error_rate"`
}

type ServiceMap struct {
	Services []string      `json:"services"`
	Edges    []ServiceEdge `json:"edges"`
}
