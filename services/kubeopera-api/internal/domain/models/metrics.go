package models

import "time"

// Metrics is one app's resource use and traffic for its Metrics tab. With
// Prometheus behind it, Timestamps holds one point per StepSecs over the
// last half hour and each History lines up with it; a nil point is a step
// with no data (a gap, never a zero).
type Metrics struct {
	Timestamp time.Time      `json:"timestamp"`
	CPU       MetricData     `json:"cpu"`
	Memory    MetricData     `json:"memory"`
	Requests  RequestMetrics `json:"requests"`
	Errors    ErrorMetrics   `json:"errors"`
	Latency   LatencyMetrics `json:"latency"`

	// Available is false when there is no metrics backend or a query
	// failed; Reason says why, for the tenant.
	Available  bool    `json:"available"`
	Reason     string  `json:"reason,omitempty"`
	StepSecs   int     `json:"step_secs,omitempty"`
	Timestamps []int64 `json:"timestamps,omitempty"`
}

// MetricData: CPU is a percentage of the pods' CPU requests (as the HPA
// counts it), with Request/Limit in cores; memory is working set in MiB,
// with Request/Limit in MiB.
type MetricData struct {
	Current float64    `json:"current"`
	Average float64    `json:"average"`
	Max     float64    `json:"max"`
	Request float64    `json:"request,omitempty"`
	Limit   float64    `json:"limit,omitempty"`
	History []*float64 `json:"history,omitempty"`
}

type RequestMetrics struct {
	Total   int64      `json:"total"`
	Success int64      `json:"success"`
	Failure int64      `json:"failure"`
	Rate    float64    `json:"rate"`
	History []*float64 `json:"history,omitempty"`
}

// ErrorMetrics.Rate is the share of requests answered 5xx, in percent.
type ErrorMetrics struct {
	Total   int64      `json:"total"`
	Rate    float64    `json:"rate"`
	History []*float64 `json:"history,omitempty"`
}

// LatencyMetrics are milliseconds; History is p95.
type LatencyMetrics struct {
	P50     int        `json:"p50"`
	P90     int        `json:"p90"`
	P95     int        `json:"p95"`
	P99     int        `json:"p99"`
	History []*float64 `json:"history,omitempty"`
}
