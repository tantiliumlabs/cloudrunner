package domain

// ServiceMetrics are one ingress's request figures, from ingress-nginx.
type ServiceMetrics struct {
	Service      string   `json:"service"` // the ingress name
	Namespace    string   `json:"namespace"`
	RequestRate  float64  `json:"request_rate"`   // requests per second
	ErrorRate    float64  `json:"error_rate"`     // % of requests that were 5xx
	P50LatencyMs *float64 `json:"p50_latency_ms"` // null when unknown
	P99LatencyMs *float64 `json:"p99_latency_ms"`
	Availability float64  `json:"availability"` // % of requests that weren't 5xx
}

// EndpointMetrics are one ingress rule path's figures.
type EndpointMetrics struct {
	Service   string  `json:"service"`
	Namespace string  `json:"namespace"`
	Endpoint  string  `json:"endpoint"` // the ingress rule path
	Method    string  `json:"method"`
	P99Ms     float64 `json:"p99_ms"`
	ErrorRate float64 `json:"error_rate"` // 5xx per second
	RPS       float64 `json:"rps"`
}
