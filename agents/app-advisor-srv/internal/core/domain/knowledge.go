package domain

import "strings"

// DomainKnowledge contains domain-specific SRE and product context
// injected into every Claude system prompt for that domain type.
// This is compile-time constant — no database, no retrieval.
type DomainKnowledge struct {
	Description         string
	ReliabilityConcerns []string
	K8sPatterns         []string
	SLOGuidance         string
	ScalingStrategy     string
	CostLevers          []string
	SecurityFocus       []string
}

// KnowledgeBase is the embedded domain knowledge map.
var KnowledgeBase = map[DomainType]DomainKnowledge{
	DomainEcommerce: {
		Description: "Customer-facing e-commerce application processing transactions, product catalog, and checkout flows",
		ReliabilityConcerns: []string{
			"Cart and checkout API downtime directly loses revenue — any outage is a P0",
			"Product catalog reads are 10-50x writes; cache invalidation is the #1 incident cause",
			"Payment processing requires strict idempotency — duplicate charges are catastrophic",
			"Flash sales and promotions create 5-20x traffic spikes within minutes",
			"Session store (Redis) failure causes immediate cart loss for all active users",
		},
		K8sPatterns: []string{
			"HPA scale-up cooldown ≤60s and scale-down ≥300s to survive burst events",
			"PodDisruptionBudget minAvailable=50% on checkout and payment deployments",
			"Readiness probes must test downstream DB/cache connectivity, not just HTTP 200",
			"Separate node pools for stateless web tier vs stateful services",
			"Redis/Memcached sidecar pattern for session state — avoid sticky sessions",
		},
		SLOGuidance:     "Checkout API: p95 < 500ms, p99 < 2s, error rate < 0.1%. Catalog reads: p95 < 200ms.",
		ScalingStrategy: "Pre-scale 30 min before scheduled promotions via KEDA CronTrigger. Predictive HPA during peak hours (noon-3pm, 8pm-11pm). Scale payment processor conservatively to avoid downstream rate limits.",
		CostLevers: []string{
			"Catalog read replicas can run on spot instances with pod anti-affinity + PDB",
			"Background jobs (email, recommendations) are ideal spot workloads",
			"Use VPA on catalog services to right-size based on actual usage patterns",
		},
		SecurityFocus: []string{
			"PCI-DSS compliance: payment pods must run in isolated namespace with NetworkPolicy",
			"Secrets for payment processors must use external-secrets-operator or Vault",
			"Audit all RBAC for payment namespace — zero broad ClusterRoles",
		},
	},

	DomainMLTraining: {
		Description: "Machine learning training or inference workload with GPU/CPU-intensive batch or streaming jobs",
		ReliabilityConcerns: []string{
			"Training jobs are long-running (hours/days); spot interruption without checkpointing loses all progress",
			"GPU OOM kills are silent — model must checkpoint every N steps to blob storage",
			"Distributed training (multi-node) has split-brain risk if one worker dies",
			"Data pipeline failures upstream silently produce corrupted training sets",
		},
		K8sPatterns: []string{
			"Jobs with restartPolicy=OnFailure and activeDeadlineSeconds; never Never for long training",
			"GPU resource requests must equal limits (NVIDIA device plugin requirement)",
			"Node affinity to GPU node pool with tolerations for nvidia.com/gpu taint",
			"InitContainer to validate dataset checksums before training starts",
			"Volcano or Kubeflow for gang scheduling in distributed training",
		},
		SLOGuidance:     "Training throughput: samples/sec within 10% of baseline. Inference latency: p95 < 100ms. GPU utilization > 70% (underutilised GPU is the #1 cost waste).",
		ScalingStrategy: "Scale to zero when no jobs queued using KEDA with job queue trigger. Use spot GPU nodes with 2-hour checkpointing for training. Keep at least 1 on-demand inference replica for latency SLO.",
		CostLevers: []string{
			"GPU spot nodes save 60-70% vs on-demand; acceptable for training with checkpointing",
			"Use time-slicing for small inference models to pack multiple pods per GPU",
			"Auto-pause training during off-peak if batch size allows",
		},
		SecurityFocus: []string{
			"Model artifacts must be signed and stored in private registry with RBAC",
			"Training data access via IAM role/SA binding — not hardcoded credentials in env vars",
			"Isolate model serving namespace with NetworkPolicy",
		},
	},

	DomainAPIService: {
		Description: "Backend API service consumed by other services or external clients — synchronous request/response",
		ReliabilityConcerns: []string{
			"Downstream dependency failures cascade — circuit breakers are mandatory",
			"Database connection pool exhaustion under load is the most common availability incident",
			"Slow queries degrade all consumers — per-endpoint timeouts and bulkheads required",
			"API versioning gaps cause breaking changes for consumers",
		},
		K8sPatterns: []string{
			"Liveness probe must not call downstream dependencies — only check internal health",
			"Readiness probe should validate DB connection before accepting traffic",
			"minReplicas ≥ 2 with hard anti-affinity across nodes for HA",
			"Connection pool sizing: maxConnections = (replicas × pool_size) must not exceed DB max_connections",
			"Use Istio/Linkerd for circuit breaking and mutual TLS between services",
		},
		SLOGuidance:     "P95 latency < 200ms, p99 < 500ms, error rate < 0.5%. Availability: 99.9% over 30-day window.",
		ScalingStrategy: "HPA on CPU and custom RPS metric via KEDA. Scale-up at 70% CPU or >1000 RPS. Keep 30% headroom above peak.",
		CostLevers: []string{
			"Right-size memory requests using VPA in recommendation mode for 30 days",
			"Enable HTTP/2 multiplexing to reduce connection overhead",
			"Shared ingress with path-based routing vs per-service load balancers",
		},
		SecurityFocus: []string{
			"Rate limiting at ingress per client_id/API key to prevent abuse",
			"mTLS between all service-to-service calls",
			"Rotate API keys and DB passwords via external-secrets with auto-reload",
		},
	},

	DomainDataPipeline: {
		Description: "Data processing pipeline — ETL, streaming, or batch data transformation workload",
		ReliabilityConcerns: []string{
			"Late data handling: pipeline must support watermarks or at-least-once delivery",
			"Backpressure from slow consumers causes unbounded queue growth and OOM",
			"Schema evolution in Kafka/schema registry breaks consumers silently",
			"Checkpoint corruption means re-processing from last good offset",
		},
		K8sPatterns: []string{
			"StatefulSets for stateful stream processors (Flink, Spark Structured Streaming)",
			"PodDisruptionBudget for Kafka consumer groups: minAvailable ≥ ceil(replicas/2)",
			"JVM-based processor limits: 3× heap as limit (heap + metaspace + overhead)",
			"KEDA ScaledObject with Kafka lag trigger for consumer auto-scaling",
			"Separate namespaces for ingestion, transformation, and serving layers",
		},
		SLOGuidance:     "End-to-end latency: p95 < 30s (streaming), < 4h (batch). Consumer lag: < 100k messages. Data freshness SLO must be defined and alerted on.",
		ScalingStrategy: "Scale consumers based on Kafka partition lag via KEDA KafkaTrigger. Batch workers on CronJob schedule matching data arrival. VPA for JVM workers due to memory unpredictability.",
		CostLevers: []string{
			"Batch ETL jobs are ideal spot workloads with checkpointing",
			"Compact Kafka topics aggressively to reduce storage costs",
			"Graviton/ARM nodes for Spark workers — 20% cheaper, same throughput",
		},
		SecurityFocus: []string{
			"Kafka ACLs per consumer group — no wildcard topic access",
			"Encrypt data at rest and in transit; PII fields tokenized before pipeline entry",
			"Audit log all schema registry changes",
		},
	},

	DomainAuth: {
		Description: "Authentication and authorization service — identity provider, token issuer, or session manager",
		ReliabilityConcerns: []string{
			"Auth service downtime = total platform outage — this is the highest availability target",
			"Token verification must be stateless or cache-backed — never a synchronous DB call per request",
			"Rate limiting on login endpoints to prevent credential stuffing",
			"Clock skew between nodes invalidates JWT tokens — NTP sync is mandatory",
		},
		K8sPatterns: []string{
			"minReplicas ≥ 3 across 3 AZs with hard anti-affinity (required for auth)",
			"PodDisruptionBudget maxUnavailable=0 during business hours maintenance",
			"Redis cluster (not standalone) for session store — single Redis is a SPOF",
			"HPA with stabilizationWindowSeconds=0 on scale-up, conservative scale-down",
			"Node affinity preferring on-demand nodes — spot interruption risks auth outage",
		},
		SLOGuidance:     "Token validation: p99 < 50ms. Login: p95 < 300ms. Availability: 99.99% (52 min downtime/year budget). Zero tolerance for data breach.",
		ScalingStrategy: "Pre-warm replicas before business hours (7am local). Scale based on active session count. Never scale below minReplicas during business hours. Spot nodes NOT recommended.",
		CostLevers: []string{
			"JWT verification is CPU-bound; C-based crypto libraries reduce compute cost",
			"Cache public keys aggressively — JWKS endpoint hit is often an unnecessary cost",
		},
		SecurityFocus: []string{
			"OWASP Top 10 for auth: brute force protection, account enumeration prevention",
			"Rotate signing keys quarterly with zero-downtime rollover (publish new key 24h early)",
			"Audit log every authentication event to immutable storage",
			"NetworkPolicy: auth service must not be reachable from internet — only via API gateway",
		},
	},

	DomainAnalytics: {
		Description: "Analytics or reporting service — OLAP queries, dashboards, metrics aggregation, or BI workload",
		ReliabilityConcerns: []string{
			"Long-running OLAP queries can OOM analytical workers — query timeouts are mandatory",
			"Cold-start latency for analytical pods can be 30-60s — pre-warm pool needed",
			"Cache invalidation strategy must be explicit — stale analytics data erodes user trust",
			"Data skew in distributed queries creates hot partitions and tail latency",
		},
		K8sPatterns: []string{
			"HPA on memory (OLAP is memory-heavy) and custom query-queue-depth metric via KEDA",
			"Query isolation: heavy ad-hoc queries in separate deployment from dashboard queries",
			"emptyDir with memory medium for temp sort buffers (faster than disk for sort-heavy queries)",
			"Separate node pool with high-memory instances for analytics workers",
			"PodDisruptionBudget to prevent all analytical replicas on same node",
		},
		SLOGuidance:     "Dashboard load: p95 < 2s (cached), < 10s (uncached). Ad-hoc query: p95 < 30s with timeout at 120s. Scheduled reports: 99% on-time delivery.",
		ScalingStrategy: "KEDA with query queue depth trigger. Pre-scale for scheduled report runs. Scale to near-zero overnight — analytics is often 9am-6pm.",
		CostLevers: []string{
			"Heavy aggregate jobs on spot nodes during off-peak (midnight)",
			"Materialize expensive aggregations with TTL matching SLO",
			"Columnar storage formats (Parquet) and predicate pushdown to reduce scan costs",
		},
		SecurityFocus: []string{
			"Row-level security: users see only their org/tenant data",
			"Query audit logging for compliance (SOC2, GDPR right-to-be-forgotten)",
			"Result set size limits and export rate limits per user to prevent data exfiltration",
		},
	},

	DomainGeneric: {
		Description: "General Kubernetes workload — domain classification not determined",
		ReliabilityConcerns: []string{
			"Ensure liveness and readiness probes are correctly configured",
			"Set appropriate resource requests and limits to prevent OOM and CPU throttling",
			"Configure HPA for traffic-responsive scaling",
		},
		K8sPatterns: []string{
			"minReplicas ≥ 2 for production workloads",
			"PodDisruptionBudget with maxUnavailable=1 for safe rolling updates",
			"Resource requests: CPU and memory must be set on all containers",
		},
		SLOGuidance:     "Define latency and availability SLOs based on business requirements.",
		ScalingStrategy: "HPA based on CPU utilization starting at 70% threshold.",
		CostLevers:      []string{"Right-size using VPA in recommendation mode"},
		SecurityFocus:   []string{"Review RBAC — apply least privilege principle", "Use NetworkPolicy to restrict ingress/egress"},
	},
}

// SystemPromptBlock returns the domain knowledge formatted for injection into a Claude system prompt.
func (dk DomainKnowledge) SystemPromptBlock() string {
	var sb strings.Builder
	sb.WriteString("Domain type: " + dk.Description + "\n\n")
	sb.WriteString("Key reliability concerns for this domain:\n")
	for _, c := range dk.ReliabilityConcerns {
		sb.WriteString("- " + c + "\n")
	}
	sb.WriteString("\nRecommended Kubernetes patterns:\n")
	for _, p := range dk.K8sPatterns {
		sb.WriteString("- " + p + "\n")
	}
	sb.WriteString("\nSLO guidance: " + dk.SLOGuidance + "\n")
	sb.WriteString("Scaling strategy: " + dk.ScalingStrategy + "\n")
	sb.WriteString("\nCost optimisation levers:\n")
	for _, l := range dk.CostLevers {
		sb.WriteString("- " + l + "\n")
	}
	sb.WriteString("\nSecurity focus areas:\n")
	for _, s := range dk.SecurityFocus {
		sb.WriteString("- " + s + "\n")
	}
	return sb.String()
}
