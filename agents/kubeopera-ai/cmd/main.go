// main.go - KubeOpera AI Agent Orchestrator
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"
	"github.com/tantiliumlabs/cloudrunner/agents/kubeopera-ai/internal/adapters/messaging/rabbitmq"

	"github.com/tantiliumlabs/cloudrunner/agents/kubeopera-ai/internal/adapters/aicredential"
	"github.com/tantiliumlabs/cloudrunner/agents/kubeopera-ai/internal/adapters/http/httpmetrics"
	authMiddleware "github.com/tantiliumlabs/cloudrunner/agents/kubeopera-ai/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/agents/kubeopera-ai/internal/llm"
)

// ─── Domain types ─────────────────────────────────────────────────────────────

type HealthAnalysis struct {
	HealthScore int           `json:"health_score"`
	Status      string        `json:"status"`
	Summary     string        `json:"summary"`
	Issues      []HealthIssue `json:"issues"`
	GeneratedAt time.Time     `json:"generated_at"`
}

type HealthIssue struct {
	Severity       string `json:"severity"`
	Component      string `json:"component"`
	Description    string `json:"description"`
	Recommendation string `json:"recommendation"`
	Command        string `json:"command,omitempty"`
}

type OptimizationResult struct {
	Recommendations string    `json:"recommendations"`
	GeneratedAt     time.Time `json:"generated_at"`
}

type LoadTestResult struct {
	Analysis    string    `json:"analysis"`
	ResultsPath string    `json:"results_path,omitempty"`
	GeneratedAt time.Time `json:"generated_at"`
}

type AnomalyMessage struct {
	ClusterID string  `json:"cluster_id"`
	Metric    string  `json:"metric"`
	Value     float64 `json:"value"`
	ZScore    float64 `json:"z_score"`
	Baseline  float64 `json:"baseline"`
	Severity  string  `json:"severity"`
	Message   string  `json:"message"`
}

type StatusResponse struct {
	LastHealth   *HealthAnalysis     `json:"last_health,omitempty"`
	LastOptimize *OptimizationResult `json:"last_optimize,omitempty"`
	Namespace    string              `json:"namespace"`
	Uptime       string              `json:"uptime"`
}

// ─── Agent ────────────────────────────────────────────────────────────────────

type Agent struct {
	// gateway is the model gateway: LLM_TIER_STANDARD picks the model
	// (default Claude Sonnet) with optional fallbacks, including local models.
	gateway   llm.Model
	aiCred    *aicredential.Client
	namespace string
	promURL   string

	mu           sync.RWMutex
	lastHealth   *HealthAnalysis
	lastOptimize *OptimizationResult
	startedAt    time.Time
}

func newAgent(gateway llm.Model, namespace, promURL string, aiCred *aicredential.Client) *Agent {
	return &Agent{
		gateway:   gateway,
		aiCred:    aiCred,
		namespace: namespace,
		promURL:   promURL,
		startedAt: time.Now().UTC(),
	}
}

// runKubectl executes kubectl with explicit argument list — no shell interpolation.
func (a *Agent) runKubectl(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "kubectl", args...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// queryPrometheus queries via the apm-gateway (or a direct Prometheus endpoint).
func (a *Agent) queryPrometheus(ctx context.Context, query string) (string, error) {
	reqURL := fmt.Sprintf("%s/api/v1/query?query=%s", a.promURL, query)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return "", err
	}
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b), nil
}

// request builds a gateway request carrying the platform's Anthropic key,
// resolved per call so a rotated key takes effect without a restart.
func (a *Agent) request(ctx context.Context, systemPrompt string, msgs []llm.Message) (llm.Request, error) {
	req := llm.Request{Tier: llm.TierStandard, System: systemPrompt, Messages: msgs, MaxTokens: 8000}
	if p, ok := a.gateway.(interface{ Providers(*llm.Request) []string }); ok && !slices.Contains(p.Providers(&req), "anthropic") {
		return req, nil
	}
	resolved, err := a.aiCred.Resolve(ctx)
	if err != nil {
		return req, fmt.Errorf("resolve ai credential: %w", err)
	}
	if resolved.NotConfigured {
		return req, fmt.Errorf("no Anthropic API key is configured on the platform host -- an admin needs to set one")
	}
	if resolved.QuotaExceeded {
		return req, fmt.Errorf("platform AI usage quota exceeded")
	}
	req.Keys = map[string]string{"anthropic": resolved.APIKey}
	return req, nil
}

// send makes a single model call with one user message and returns the text.
func (a *Agent) send(ctx context.Context, systemPrompt, userMsg string) (string, error) {
	req, err := a.request(ctx, systemPrompt, []llm.Message{llm.UserText(userMsg)})
	if err != nil {
		return "", err
	}
	resp, err := a.gateway.Generate(ctx, &req, nil)
	if err != nil {
		return "", err
	}
	if resp.Stop == llm.StopRefusal {
		return "", llm.ErrRefused
	}
	return resp.Message.Text(), nil
}

// ─── Analysis modes ───────────────────────────────────────────────────────────

func (a *Agent) AnalyzeHealth(ctx context.Context) (*HealthAnalysis, error) {
	slog.Info("gathering cluster data", "namespace", a.namespace)

	nodesOut, _ := a.runKubectl(ctx, "get", "nodes", "-o", "json")
	podsOut, _ := a.runKubectl(ctx, "get", "pods", "-n", a.namespace, "-o", "json")
	eventsOut, _ := a.runKubectl(ctx, "get", "events", "-n", a.namespace, "--sort-by=.lastTimestamp", "-o", "json")
	topOut, _ := a.runKubectl(ctx, "top", "pods", "-n", a.namespace)

	userMsg := fmt.Sprintf("Kubernetes Cluster State:\n\nNODES:\n%s\n\nPODS in %s:\n%s\n\nRECENT EVENTS:\n%s\n\nRESOURCE USAGE:\n%s",
		nodesOut, a.namespace, podsOut, eventsOut, topOut)

	system := `You are an expert Kubernetes SRE. Analyze the cluster data and respond ONLY with valid JSON:
{
  "health_score": 0-100,
  "status": "healthy|warning|critical",
  "summary": "brief overall assessment",
  "issues": [
    {
      "severity": "critical|warning|info",
      "component": "component name",
      "description": "issue description",
      "recommendation": "specific action",
      "command": "kubectl command if applicable"
    }
  ]
}`

	resp, err := a.send(ctx, system, userMsg)
	if err != nil {
		return nil, err
	}

	var result HealthAnalysis
	if err := extractJSON(resp, &result); err != nil {
		result = HealthAnalysis{HealthScore: 75, Status: "unknown", Summary: resp}
	}
	result.GeneratedAt = time.Now().UTC()

	a.mu.Lock()
	a.lastHealth = &result
	a.mu.Unlock()
	return &result, nil
}

func (a *Agent) OptimizeResources(ctx context.Context) (*OptimizationResult, error) {
	slog.Info("gathering resource data", "namespace", a.namespace)

	deploymentsOut, _ := a.runKubectl(ctx, "get", "deployment", "-n", a.namespace, "-o", "json")
	cpuMetrics, _ := a.queryPrometheus(ctx, fmt.Sprintf(
		`avg_over_time(rate(container_cpu_usage_seconds_total{namespace="%s"}[5m])[7d:])`, a.namespace))
	memMetrics, _ := a.queryPrometheus(ctx, fmt.Sprintf(
		`avg_over_time(container_memory_usage_bytes{namespace="%s"}[7d:])`, a.namespace))

	userMsg := fmt.Sprintf("Deployment Configuration:\n%s\n\nCPU Metrics (7-day avg):\n%s\n\nMemory Metrics (7-day avg):\n%s\n\nRules: actual 60-80%% of requests; limits 1.5-2x requests; +20%% buffer to avg.",
		deploymentsOut, cpuMetrics, memMetrics)

	system := `You are a Kubernetes FinOps expert. Analyze resource usage and provide:
1. Requests/limits vs actual usage comparison
2. Over/under-provisioned workloads with $$ estimates
3. Specific kubectl patch commands
Format as a clear Markdown report.`

	resp, err := a.send(ctx, system, userMsg)
	if err != nil {
		return nil, err
	}

	result := &OptimizationResult{Recommendations: resp, GeneratedAt: time.Now().UTC()}
	a.mu.Lock()
	a.lastOptimize = result
	a.mu.Unlock()
	return result, nil
}

func (a *Agent) AnalyzeLoadTest(ctx context.Context, resultsPath string) (*LoadTestResult, error) {
	if resultsPath == "" {
		out, err := a.runKubectl(ctx, "exec", "-n", a.namespace, "deploy/load-generator", "--", "ls", "-t", "/results")
		if err != nil || strings.TrimSpace(out) == "" {
			return nil, fmt.Errorf("no load test results found; pass results_path explicitly")
		}
		lines := strings.Split(strings.TrimSpace(out), "\n")
		resultsPath = "/results/" + lines[0]
	}

	outputLog, _ := a.runKubectl(ctx, "exec", "-n", a.namespace, "deploy/load-generator", "--", "cat", resultsPath+"/output.log")
	before, _ := a.runKubectl(ctx, "exec", "-n", a.namespace, "deploy/load-generator", "--", "cat", resultsPath+"/resources-before.txt")
	after, _ := a.runKubectl(ctx, "exec", "-n", a.namespace, "deploy/load-generator", "--", "cat", resultsPath+"/resources-after.txt")

	userMsg := fmt.Sprintf("Load Test Results:\n\nOUTPUT:\n%s\n\nRESOURCES BEFORE:\n%s\n\nRESOURCES AFTER:\n%s", outputLog, before, after)

	system := `You are a Kubernetes performance testing expert. Analyze load test results and provide:
1. Performance assessment (response times, throughput, errors)
2. Resource utilisation (before vs after)
3. Bottleneck identification
4. Scaling recommendations
5. Numbered action list

Thresholds: p95 < 500ms, p99 < 1000ms, error rate < 1%, resource usage 60-80% of limits at peak.
Format as Markdown.`

	resp, err := a.send(ctx, system, userMsg)
	if err != nil {
		return nil, err
	}
	return &LoadTestResult{Analysis: resp, ResultsPath: resultsPath, GeneratedAt: time.Now().UTC()}, nil
}

// InteractiveTroubleshoot runs a multi-turn conversation with kubectl + Prometheus tools.
func (a *Agent) InteractiveTroubleshoot(ctx context.Context, userQuery string) (string, error) {
	type kubectlInput struct {
		Args []string `json:"args" jsonschema:"description=kubectl arguments as an array of strings (no shell),required"`
	}
	type promInput struct {
		Query string `json:"query" jsonschema:"description=PromQL expression,required"`
	}
	kubectl, err := llm.NewTool("execute_kubectl", "Run a kubectl command. Pass args as an array — no shell interpolation.",
		func(ctx context.Context, in kubectlInput) (string, error) {
			out, err := a.runKubectl(ctx, in.Args...)
			if err != nil {
				return "", fmt.Errorf("%s\noutput: %s", err, out)
			}
			return out, nil
		})
	if err != nil {
		return "", err
	}
	prom, err := llm.NewTool("query_prometheus", "Run a PromQL instant query via the apm-gateway",
		func(ctx context.Context, in promInput) (string, error) {
			return a.queryPrometheus(ctx, in.Query)
		})
	if err != nil {
		return "", err
	}
	// kubectl takes arbitrary arguments, so it can change the cluster.
	tools := []llm.Tool{llm.WithEffect(kubectl, llm.EffectWrite), prom}

	system := `You are an expert Kubernetes SRE assistant. Use tools to gather data, then provide clear actionable advice with kubectl commands to fix issues. Be concise.`

	req, err := a.request(ctx, system, []llm.Message{llm.UserText(userQuery)})
	if err != nil {
		return "", err
	}
	res, err := llm.RunLoop(ctx, a.gateway, req, tools, llm.LoopConfig{MaxIterations: 10}, nil)
	if err != nil {
		return "", err
	}
	if res.Stop == llm.StopRefusal {
		return "", llm.ErrRefused
	}
	return res.Text(), nil
}

// ─── Continuous monitoring with RabbitMQ publishing ──────────────────────────

func (a *Agent) RunContinuousMonitoring(ctx context.Context, interval time.Duration, amqpURL string) {
	slog.Info("starting continuous monitoring", "interval", interval)

	var publisher *rabbitmq.AnomalyPublisher
	if amqpURL != "" {
		publisher = rabbitmq.NewAnomalyPublisher(amqpURL)
		defer publisher.Close()
	}

	tick := time.NewTicker(interval)
	defer tick.Stop()

	runCycle := func() {
		slog.Info("running monitoring cycle")
		result, err := a.AnalyzeHealth(ctx)
		if err != nil {
			slog.Error("health check failed", "err", err)
			return
		}
		slog.Info("health check complete", "score", result.HealthScore, "status", result.Status)

		// Publish critical/warning issues to k8s.anomalies to feed the existing
		// anomaly-detector → incident-manager → agent-runtime pipeline.
		if publisher != nil && result.HealthScore < 70 {
			published := 0
			for _, issue := range result.Issues {
				if issue.Severity == "info" {
					continue
				}
				msg := AnomalyMessage{
					ClusterID: a.namespace,
					Metric:    issue.Component,
					Value:     float64(100 - result.HealthScore),
					ZScore:    3.0,
					Baseline:  float64(result.HealthScore),
					Severity:  issue.Severity,
					Message:   issue.Description,
				}
				body, _ := json.Marshal(msg)
				if err := publisher.Publish(ctx, "kubeopera-ai."+issue.Severity, body); err != nil {
					slog.Warn("publish anomaly event", "err", err)
					continue
				}
				published++
			}
			slog.Info("published anomaly events", "count", published)
		}
	}

	runCycle()
	for {
		select {
		case <-ctx.Done():
			slog.Info("monitoring stopped")
			return
		case <-tick.C:
			runCycle()
		}
	}
}

// ─── HTTP API ─────────────────────────────────────────────────────────────────

func (a *Agent) router(jwtAuth *authMiddleware.JWTAuth) http.Handler {
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.Recoverer)
	r.Use(cors.Handler(cors.Options{
		AllowedOrigins: []string{"*"},
		AllowedMethods: []string{"GET", "POST", "OPTIONS"},
		AllowedHeaders: []string{"Accept", "Content-Type", "Authorization"},
	}))

	metrics := httpmetrics.New()
	r.Use(httpmetrics.Middleware(metrics))

	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	r.Handle("/metrics", httpmetrics.Handler())

	r.Group(func(r chi.Router) {
		r.Use(authMiddleware.RequireAuth(jwtAuth))

		r.Get("/api/v1/status", func(w http.ResponseWriter, r *http.Request) {
			a.mu.RLock()
			defer a.mu.RUnlock()
			writeJSON(w, http.StatusOK, StatusResponse{
				LastHealth:   a.lastHealth,
				LastOptimize: a.lastOptimize,
				Namespace:    a.namespace,
				Uptime:       time.Since(a.startedAt).Round(time.Second).String(),
			})
		})

		r.Post("/api/v1/analyze/health", func(w http.ResponseWriter, r *http.Request) {
			result, err := a.AnalyzeHealth(r.Context())
			if err != nil {
				writeError(w, http.StatusInternalServerError, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, result)
		})

		r.Post("/api/v1/analyze/optimize", func(w http.ResponseWriter, r *http.Request) {
			result, err := a.OptimizeResources(r.Context())
			if err != nil {
				writeError(w, http.StatusInternalServerError, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, result)
		})

		r.Post("/api/v1/analyze/load-test", func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				ResultsPath string `json:"results_path"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			result, err := a.AnalyzeLoadTest(r.Context(), body.ResultsPath)
			if err != nil {
				writeError(w, http.StatusInternalServerError, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, result)
		})

		r.Post("/api/v1/troubleshoot", func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				Query string `json:"query"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Query == "" {
				writeError(w, http.StatusBadRequest, "query required")
				return
			}
			answer, err := a.InteractiveTroubleshoot(r.Context(), body.Query)
			if err != nil {
				writeError(w, http.StatusInternalServerError, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]string{"answer": answer})
		})
	})

	return r
}

// ─── Helpers ──────────────────────────────────────────────────────────────────

func extractJSON(text string, v interface{}) error {
	re := regexp.MustCompile(`(?s)\{.*\}`)
	for _, m := range re.FindAllString(text, -1) {
		if err := json.Unmarshal([]byte(m), v); err == nil {
			return nil
		}
	}
	return fmt.Errorf("no parseable JSON found")
}

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// ─── Entry point ──────────────────────────────────────────────────────────────

func main() {
	ns := flag.String("namespace", "kubeopera-prod", "Kubernetes namespace")
	port := flag.String("port", "8104", "HTTP server port")
	interval := flag.Duration("interval", 5*time.Minute, "Monitoring cycle interval")
	promURL := flag.String("prometheus-url", envOr("APM_GATEWAY_BASE_URL", "http://localhost:8101"), "APM-gateway / Prometheus base URL")
	amqpURL := flag.String("rabbitmq-url", os.Getenv("RABBITMQ_URL"), "RabbitMQ URL for anomaly publishing")
	flag.Parse()

	aiCred := aicredential.New(
		strings.TrimSpace(os.Getenv("AUTH_SERVICE_BASE_URL")),
		strings.TrimSpace(os.Getenv("AI_CREDENTIAL_INTERNAL_API_KEY")),
	)
	if !aiCred.Configured() {
		slog.Error("AUTH_SERVICE_BASE_URL/AI_CREDENTIAL_INTERNAL_API_KEY not set")
		os.Exit(1)
	}

	jwtSecret := os.Getenv("AUTH_JWT_ACCESS_SECRET")
	if jwtSecret == "" {
		slog.Error("AUTH_JWT_ACCESS_SECRET not set")
		os.Exit(1)
	}
	jwtAuth := authMiddleware.NewJWTAuth(jwtSecret)

	gateway, err := llm.NewRouterFromEnv()
	if err != nil {
		slog.Error("init model gateway", "err", err)
		os.Exit(1)
	}
	agent := newAgent(gateway, *ns, *promURL, aiCred)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go agent.RunContinuousMonitoring(ctx, *interval, *amqpURL)

	srv := &http.Server{
		Addr:         ":" + *port,
		Handler:      agent.router(jwtAuth),
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 120 * time.Second,
	}

	go func() {
		slog.Info("kubeopera-ai listening", "port", *port, "namespace", *ns)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("server error", "err", err)
		}
	}()

	<-ctx.Done()
	slog.Info("shutting down")
	shutCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutCtx)
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
