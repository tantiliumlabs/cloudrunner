package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/llm"
)

// --- Zero-param tools ---

type emptyParams struct{}

// emptyTool builds a tool that takes no input.
func emptyTool(name, description string, fn func(ctx context.Context, _ emptyParams) (string, error)) llm.Tool {
	return llm.NewRawTool(name, description, llm.EmptySchema, func(ctx context.Context, _ json.RawMessage) (string, error) {
		return fn(ctx, emptyParams{})
	})
}

func NewClusterHealthTool(urls *ServiceURLs) llm.Tool {
	return emptyTool(
		"get_cluster_health",
		"Get current cluster health score, node status, pod counts, and API server latency",
		func(ctx context.Context, _ emptyParams) (string, error) {
			data, err := fetchJSON(urls.K8sMonitor + "/api/health")
			if err != nil {
				return "", err
			}
			return string(data), nil
		},
	)
}

func NewClusterCostTool(urls *ServiceURLs) llm.Tool {
	return emptyTool(
		"get_cluster_cost",
		"Get current cluster cost breakdown by namespace, workload, and resource type",
		func(ctx context.Context, _ emptyParams) (string, error) {
			data, err := fetchJSON(urls.K8sMonitor + "/api/cost")
			if err != nil {
				return "", err
			}
			return string(data), nil
		},
	)
}

func NewNodeMetricsTool(urls *ServiceURLs) llm.Tool {
	return emptyTool(
		"get_node_metrics",
		"Get CPU, memory, and disk metrics for all cluster nodes",
		func(ctx context.Context, _ emptyParams) (string, error) {
			data, err := fetchJSON(urls.K8sMonitor + "/api/metrics/nodes")
			if err != nil {
				return "", err
			}
			return string(data), nil
		},
	)
}

func NewClusterListTool(urls *ServiceURLs) llm.Tool {
	return emptyTool(
		"get_cluster_list",
		"List all provisioned clusters with health status, node count, and resource summary",
		func(ctx context.Context, _ emptyParams) (string, error) {
			token, err := urls.tokenFor(ctx)
			if err != nil {
				return "", err
			}
			data, err := fetchJSONWithBearer(urls.KubeOperaAPI+"/api/v1/clusters", token)
			if err != nil {
				return "", err
			}
			return string(data), nil
		},
	)
}

func NewMultiClusterOverviewTool(urls *ServiceURLs) llm.Tool {
	return emptyTool(
		"get_multi_cluster_overview",
		"Get aggregated health, cost, and incident count across all clusters",
		func(ctx context.Context, _ emptyParams) (string, error) {
			token, err := urls.tokenFor(ctx)
			if err != nil {
				return "", err
			}
			clusterData, err := fetchJSONWithBearer(urls.KubeOperaAPI+"/api/v1/clusters", token)
			if err != nil {
				return "", err
			}
			healthData, _ := fetchJSON(urls.K8sMonitor + "/api/health")
			return fmt.Sprintf(`{"clusters":%s,"health":%s}`, string(clusterData), string(healthData)), nil
		},
	)
}

// --- Parameterized tools ---

type OptimizationParams struct {
	Namespace string `json:"namespace,omitempty" jsonschema:"description=Filter by namespace"`
	View      string `json:"view,omitempty"     jsonschema:"description=View type: summary or detailed"`
}

func NewOptimizationTool(urls *ServiceURLs) (llm.Tool, error) {
	return llm.NewTool[OptimizationParams](
		"get_optimization_report",
		"Get resource optimization recommendations including over-provisioned and under-utilized workloads",
		func(ctx context.Context, p OptimizationParams) (string, error) {
			q := buildQuery(map[string]string{"namespace": p.Namespace, "view": p.View})
			data, err := fetchJSON(urls.K8sMonitor + "/api/optimizer" + q)
			if err != nil {
				return "", err
			}
			return string(data), nil
		},
	)
}

type PodMetricsParams struct {
	Namespace string `json:"namespace,omitempty" jsonschema:"description=Filter by namespace"`
}

func NewPodMetricsTool(urls *ServiceURLs) (llm.Tool, error) {
	return llm.NewTool[PodMetricsParams](
		"get_pod_metrics",
		"Get CPU and memory metrics for pods, optionally filtered by namespace",
		func(ctx context.Context, p PodMetricsParams) (string, error) {
			q := buildQuery(map[string]string{"namespace": p.Namespace})
			data, err := fetchJSON(urls.K8sMonitor + "/api/metrics/pods" + q)
			if err != nil {
				return "", err
			}
			return string(data), nil
		},
	)
}

type SecurityPostureParams struct {
	ClusterID string `json:"cluster_id,omitempty" jsonschema:"description=Cluster ID (platform staff only; defaults to the host cluster)"`
	Namespace string `json:"namespace,omitempty"  jsonschema:"description=Environment namespace; required when asking for a tenant, who only sees their own"`
}

// defaultSecurityCluster is the cluster ID security-cron reports the host
// cluster under.
const defaultSecurityCluster = "default"

func NewSecurityPostureTool(urls *ServiceURLs) (llm.Tool, error) {
	return llm.NewTool[SecurityPostureParams](
		"get_security_posture",
		"Get security posture summary including vulnerabilities, misconfigurations, and compliance score. Tenants get only their own environment's findings and must give its namespace.",
		func(ctx context.Context, p SecurityPostureParams) (string, error) {
			// Called as the person asking, so security-api scopes a tenant to
			// their own namespaces; never with a platform-wide key.
			token, err := urls.tokenFor(ctx)
			if err != nil {
				return "", err
			}
			cluster := p.ClusterID
			if cluster == "" {
				cluster = defaultSecurityCluster
			}
			q := buildQuery(map[string]string{"clusterId": cluster, "namespace": p.Namespace})
			data, err := fetchJSONWithBearer(urls.SecurityAPI+"/api/v1/posture/summary"+q, token)
			if err != nil {
				return "", err
			}
			return string(data), nil
		},
	)
}

type PipelineStatusParams struct {
	ClusterID string `json:"cluster_id,omitempty" jsonschema:"description=Filter by cluster ID"`
	Limit     int    `json:"limit,omitempty"      jsonschema:"description=Max results,default=20"`
}

func NewPipelineStatusTool(urls *ServiceURLs) (llm.Tool, error) {
	return llm.NewTool[PipelineStatusParams](
		"get_pipeline_status",
		"Get recent CI/CD pipeline runs with success rate, duration, and failed stages",
		func(ctx context.Context, p PipelineStatusParams) (string, error) {
			limitStr := ""
			if p.Limit > 0 {
				limitStr = strconv.Itoa(p.Limit)
			}
			q := buildQuery(map[string]string{"cluster_id": p.ClusterID, "limit": limitStr})
			data, err := fetchJSONWithKey(urls.CicdGateway+"/api/v1/pipelines"+q, urls.CicdGatewayKey)
			if err != nil {
				return "", err
			}
			return string(data), nil
		},
	)
}

type AnomalyEventsParams struct {
	ClusterID string `json:"cluster_id,omitempty" jsonschema:"description=Filter by cluster ID"`
	Severity  string `json:"severity,omitempty"   jsonschema:"description=Filter: low|medium|high|critical"`
	Limit     int    `json:"limit,omitempty"      jsonschema:"description=Max results,default=20"`
}

func NewAnomalyEventsTool(urls *ServiceURLs) (llm.Tool, error) {
	return llm.NewTool[AnomalyEventsParams](
		"get_anomaly_events",
		"Fetch anomaly events with metric, Z-score, severity, and auto-remediation status",
		func(ctx context.Context, p AnomalyEventsParams) (string, error) {
			limitStr := ""
			if p.Limit > 0 {
				limitStr = strconv.Itoa(p.Limit)
			}
			q := buildQuery(map[string]string{"cluster_id": p.ClusterID, "severity": p.Severity, "limit": limitStr})
			token, err := urls.tokenFor(ctx)
			if err != nil {
				return "", err
			}
			data, err := fetchJSONWithBearer(urls.AnomalyDetector+"/api/v1/anomalies"+q, token)
			if err != nil {
				return "", err
			}
			return string(data), nil
		},
	)
}

type ScalingForecastsParams struct {
	ClusterID string `json:"cluster_id,omitempty" jsonschema:"description=Filter by cluster ID"`
	Status    string `json:"status,omitempty"     jsonschema:"description=Filter: pending|approved|applied|rejected"`
}

func NewScalingForecastsTool(urls *ServiceURLs) (llm.Tool, error) {
	return llm.NewTool[ScalingForecastsParams](
		"get_scaling_forecasts",
		"Get Holt-Winters load forecasts and proactive scaling recommendations",
		func(ctx context.Context, p ScalingForecastsParams) (string, error) {
			q := buildQuery(map[string]string{"cluster_id": p.ClusterID, "status": p.Status})
			token, err := urls.tokenFor(ctx)
			if err != nil {
				return "", err
			}
			data, err := fetchJSONWithBearer(urls.PredictiveScaler+"/api/v1/scaling-decisions"+q, token)
			if err != nil {
				return "", err
			}
			return string(data), nil
		},
	)
}

type IncidentsParams struct {
	ClusterID string `json:"cluster_id,omitempty" jsonschema:"description=Filter by cluster ID"`
	Status    string `json:"status,omitempty"     jsonschema:"description=Filter: open|investigating|mitigating|resolved"`
}

func NewIncidentsTool(urls *ServiceURLs) (llm.Tool, error) {
	return llm.NewTool[IncidentsParams](
		"get_incidents",
		"Get active and recent incidents with severity, MTTR, and runbook execution status",
		func(ctx context.Context, p IncidentsParams) (string, error) {
			q := buildQuery(map[string]string{"cluster_id": p.ClusterID, "status": p.Status})
			token, err := urls.tokenFor(ctx)
			if err != nil {
				return "", err
			}
			data, err := fetchJSONWithBearer(urls.IncidentManager+"/api/v1/incidents"+q, token)
			if err != nil {
				return "", err
			}
			return string(data), nil
		},
	)
}

type AgentTelemetryParams struct {
	ClusterID string `json:"cluster_id,omitempty" jsonschema:"description=Filter by cluster ID"`
	Limit     int    `json:"limit,omitempty"      jsonschema:"description=Max results,default=10"`
}

func NewAgentTelemetryTool(urls *ServiceURLs) (llm.Tool, error) {
	return llm.NewTool[AgentTelemetryParams](
		"get_agent_telemetry",
		"Get recent telemetry snapshots collected by the observability agent",
		func(ctx context.Context, p AgentTelemetryParams) (string, error) {
			limitStr := ""
			if p.Limit > 0 {
				limitStr = strconv.Itoa(p.Limit)
			}
			q := buildQuery(map[string]string{"cluster_id": p.ClusterID, "limit": limitStr})
			token, err := urls.tokenFor(ctx)
			if err != nil {
				return "", err
			}
			data, err := fetchJSONWithBearer(urls.ObservabilityAgent+"/api/v1/telemetry"+q, token)
			if err != nil {
				return "", err
			}
			return string(data), nil
		},
	)
}

type AnalysisResultsParams struct {
	ClusterID string `json:"cluster_id,omitempty" jsonschema:"description=Filter by cluster ID"`
	Limit     int    `json:"limit,omitempty"      jsonschema:"description=Max results,default=10"`
}

func NewAnalysisResultsTool(urls *ServiceURLs) (llm.Tool, error) {
	return llm.NewTool[AnalysisResultsParams](
		"get_analysis_results",
		"Get statistical analysis results including anomaly decisions and risk scores",
		func(ctx context.Context, p AnalysisResultsParams) (string, error) {
			limitStr := ""
			if p.Limit > 0 {
				limitStr = strconv.Itoa(p.Limit)
			}
			q := buildQuery(map[string]string{"cluster_id": p.ClusterID, "limit": limitStr})
			token, err := urls.tokenFor(ctx)
			if err != nil {
				return "", err
			}
			data, err := fetchJSONWithBearer(urls.AnalysisAgent+"/api/v1/results"+q, token)
			if err != nil {
				return "", err
			}
			return string(data), nil
		},
	)
}

type ActionLogParams struct {
	ClusterID string `json:"cluster_id,omitempty" jsonschema:"description=Filter by cluster ID"`
	Limit     int    `json:"limit,omitempty"      jsonschema:"description=Max results,default=20"`
}

func NewActionLogTool(urls *ServiceURLs) (llm.Tool, error) {
	return llm.NewTool[ActionLogParams](
		"get_action_log",
		"Get log of automated Kubernetes actions (restarts, cordons, scale-outs) with outcomes",
		func(ctx context.Context, p ActionLogParams) (string, error) {
			limitStr := ""
			if p.Limit > 0 {
				limitStr = strconv.Itoa(p.Limit)
			}
			q := buildQuery(map[string]string{"cluster_id": p.ClusterID, "limit": limitStr})
			token, err := urls.tokenFor(ctx)
			if err != nil {
				return "", err
			}
			data, err := fetchJSONWithBearer(urls.ActionAgent+"/api/v1/actions"+q, token)
			if err != nil {
				return "", err
			}
			return string(data), nil
		},
	)
}

type FeedbackOutcomesParams struct {
	ClusterID string `json:"cluster_id,omitempty" jsonschema:"description=Filter by cluster ID"`
	Limit     int    `json:"limit,omitempty"      jsonschema:"description=Max results,default=20"`
}

func NewFeedbackOutcomesTool(urls *ServiceURLs) (llm.Tool, error) {
	return llm.NewTool[FeedbackOutcomesParams](
		"get_feedback_outcomes",
		"Get action feedback signals showing whether automated actions improved cluster state",
		func(ctx context.Context, p FeedbackOutcomesParams) (string, error) {
			limitStr := ""
			if p.Limit > 0 {
				limitStr = strconv.Itoa(p.Limit)
			}
			q := buildQuery(map[string]string{"cluster_id": p.ClusterID, "limit": limitStr})
			data, err := fetchJSON(urls.FeedbackAgent + "/api/v1/feedback" + q)
			if err != nil {
				return "", err
			}
			return string(data), nil
		},
	)
}

type RecommendationsParams struct {
	ClusterID string `json:"cluster_id,omitempty" jsonschema:"description=Filter by cluster ID"`
	Limit     int    `json:"limit,omitempty"      jsonschema:"description=Max results,default=10"`
}

func NewRecommendationsTool(urls *ServiceURLs) (llm.Tool, error) {
	return llm.NewTool[RecommendationsParams](
		"get_recommendations",
		"Get AI-generated recommendations for cluster optimization, security, and reliability",
		func(ctx context.Context, p RecommendationsParams) (string, error) {
			limitStr := ""
			if p.Limit > 0 {
				limitStr = strconv.Itoa(p.Limit)
			}
			q := buildQuery(map[string]string{"cluster_id": p.ClusterID, "limit": limitStr})
			token, err := urls.tokenFor(ctx)
			if err != nil {
				return "", err
			}
			data, err := fetchJSONWithBearer(urls.RecommendationAgent+"/api/v1/recommendations"+q, token)
			if err != nil {
				return "", err
			}
			return string(data), nil
		},
	)
}

// ─── nodes-manager tools ──────────────────────────────────────────────────────

func NewNodePoolsTool(urls *ServiceURLs) llm.Tool {
	return emptyTool(
		"get_node_pools",
		"List Karpenter NodePools with resource limits, consolidation policy, and node counts",
		func(ctx context.Context, _ emptyParams) (string, error) {
			token, err := urls.tokenFor(ctx)
			if err != nil {
				return "", err
			}
			data, err := fetchJSONWithBearer(urls.NodesManager+"/api/v1/nodepools", token)
			if err != nil {
				return "", err
			}
			return string(data), nil
		},
	)
}

func NewWorkloadPlacementTool(urls *ServiceURLs) llm.Tool {
	return emptyTool(
		"get_workload_placement",
		"Get all workloads with their scheduled node, workload class, AI score, and placement rationale",
		func(ctx context.Context, _ emptyParams) (string, error) {
			token, err := urls.tokenFor(ctx)
			if err != nil {
				return "", err
			}
			data, err := fetchJSONWithBearer(urls.NodesManager+"/api/v1/workloads/placement", token)
			if err != nil {
				return "", err
			}
			return string(data), nil
		},
	)
}

func NewConsolidationPlanTool(urls *ServiceURLs) llm.Tool {
	return emptyTool(
		"get_consolidation_plan",
		"Get node consolidation plan showing projected savings and PDB impact analysis",
		func(ctx context.Context, _ emptyParams) (string, error) {
			token, err := urls.tokenFor(ctx)
			if err != nil {
				return "", err
			}
			data, err := fetchJSONWithBearer(urls.NodesManager+"/api/v1/optimize/plan", token)
			if err != nil {
				return "", err
			}
			return string(data), nil
		},
	)
}

type NodeClaimsParams struct {
	PoolName string `json:"pool_name" jsonschema:"description=Karpenter NodePool name,required"`
}

func NewNodeClaimsTool(urls *ServiceURLs) (llm.Tool, error) {
	return llm.NewTool[NodeClaimsParams](
		"get_node_claims",
		"List NodeClaims for a Karpenter NodePool with phase, instance type, and zone",
		func(ctx context.Context, p NodeClaimsParams) (string, error) {
			token, err := urls.tokenFor(ctx)
			if err != nil {
				return "", err
			}
			data, err := fetchJSONWithBearer(urls.NodesManager+"/api/v1/nodepools/"+url.PathEscape(p.PoolName)+"/nodeclaims", token)
			if err != nil {
				return "", err
			}
			return string(data), nil
		},
	)
}

type SchedulingDecisionsParams struct {
	ClusterID string `json:"cluster_id,omitempty" jsonschema:"description=Filter by cluster ID"`
	Limit     int    `json:"limit,omitempty"      jsonschema:"description=Max results,default=20"`
}

func NewSchedulingDecisionsTool(urls *ServiceURLs) (llm.Tool, error) {
	return llm.NewTool[SchedulingDecisionsParams](
		"get_scheduling_decisions",
		"Get AI scheduling decision log with workload class, score dimensions, and placement rationale",
		func(ctx context.Context, p SchedulingDecisionsParams) (string, error) {
			limitStr := ""
			if p.Limit > 0 {
				limitStr = strconv.Itoa(p.Limit)
			}
			q := buildQuery(map[string]string{"cluster_id": p.ClusterID, "limit": limitStr})
			token, err := urls.tokenFor(ctx)
			if err != nil {
				return "", err
			}
			data, err := fetchJSONWithBearer(urls.NodesManager+"/api/v1/decisions"+q, token)
			if err != nil {
				return "", err
			}
			return string(data), nil
		},
	)
}

type SpotMarketParams struct {
	Region string `json:"region,omitempty" jsonschema:"description=AWS region, e.g. us-east-1"`
}

func NewSpotMarketTool(urls *ServiceURLs) (llm.Tool, error) {
	return llm.NewTool[SpotMarketParams](
		"get_spot_market",
		"Get spot instance pricing, savings percentage, and interruption frequency by zone",
		func(ctx context.Context, p SpotMarketParams) (string, error) {
			q := buildQuery(map[string]string{"region": p.Region})
			token, err := urls.tokenFor(ctx)
			if err != nil {
				return "", err
			}
			data, err := fetchJSONWithBearer(urls.NodesManager+"/api/v1/spot/market"+q, token)
			if err != nil {
				return "", err
			}
			return string(data), nil
		},
	)
}

// ─── Alert rule tools ─────────────────────────────────────────────────────────

type AlertRulesParams struct {
	ClusterID string `json:"cluster_id,omitempty" jsonschema:"description=Filter by cluster ID"`
}

func NewAlertRulesTool(urls *ServiceURLs) (llm.Tool, error) {
	return llm.NewTool[AlertRulesParams](
		"get_alert_rules",
		"List anomaly alert rules with metric, threshold, severity, and auto-heal action",
		func(ctx context.Context, p AlertRulesParams) (string, error) {
			q := buildQuery(map[string]string{"cluster_id": p.ClusterID})
			token, err := urls.tokenFor(ctx)
			if err != nil {
				return "", err
			}
			data, err := fetchJSONWithBearer(urls.AnomalyDetector+"/api/v1/alert-rules"+q, token)
			if err != nil {
				return "", err
			}
			return string(data), nil
		},
	)
}

// ─── Runbook + PIR tools ──────────────────────────────────────────────────────

type ExecuteRunbookParams struct {
	IncidentID string `json:"incident_id" jsonschema:"description=Incident ID,required"`
	RunbookID  string `json:"runbook_id"  jsonschema:"description=Runbook ID to execute,required"`
	StartedBy  string `json:"started_by,omitempty" jsonschema:"description=Operator email or 'system'"`
}

func NewExecuteRunbookTool(urls *ServiceURLs) (llm.Tool, error) {
	return llm.NewTool[ExecuteRunbookParams](
		"execute_runbook",
		"Trigger execution of an automated remediation runbook against an incident",
		func(ctx context.Context, p ExecuteRunbookParams) (string, error) {
			by := p.StartedBy
			if by == "" {
				by = "agent"
			}
			body := []byte(fmt.Sprintf(`{"started_by":%q}`, by))
			token, err := urls.tokenFor(ctx)
			if err != nil {
				return "", err
			}
			data, err := postJSONWithBearer(urls.IncidentManager+"/api/v1/incidents/"+url.PathEscape(p.IncidentID)+"/runbooks/"+url.PathEscape(p.RunbookID)+"/execute", token, body)
			if err != nil {
				return "", err
			}
			return string(data), nil
		},
	)
}

type RunbookExecutionParams struct {
	ExecutionID string `json:"execution_id" jsonschema:"description=Runbook execution ID,required"`
}

func NewRunbookExecutionTool(urls *ServiceURLs) (llm.Tool, error) {
	return llm.NewTool[RunbookExecutionParams](
		"get_runbook_execution",
		"Get status and per-step results of a runbook execution",
		func(ctx context.Context, p RunbookExecutionParams) (string, error) {
			token, err := urls.tokenFor(ctx)
			if err != nil {
				return "", err
			}
			data, err := fetchJSONWithBearer(urls.IncidentManager+"/api/v1/executions/"+url.PathEscape(p.ExecutionID), token)
			if err != nil {
				return "", err
			}
			return string(data), nil
		},
	)
}

type GeneratePIRParams struct {
	IncidentID string `json:"incident_id" jsonschema:"description=Incident ID to generate report for,required"`
}

func NewGeneratePIRTool(urls *ServiceURLs) (llm.Tool, error) {
	return llm.NewTool[GeneratePIRParams](
		"generate_post_incident_report",
		"Generate an AI-powered post-incident report with root cause, impact, and action items",
		func(ctx context.Context, p GeneratePIRParams) (string, error) {
			token, err := urls.tokenFor(ctx)
			if err != nil {
				return "", err
			}
			data, err := postJSONWithBearer(urls.IncidentManager+"/api/v1/incidents/"+url.PathEscape(p.IncidentID)+"/pir", token, []byte(`{}`))
			if err != nil {
				return "", err
			}
			return string(data), nil
		},
	)
}

// ─── Write action tools ───────────────────────────────────────────────────────

type DrainNodeParams struct {
	NodeName string `json:"node_name" jsonschema:"description=Kubernetes node name to drain,required"`
}

func NewDrainNodeTool(urls *ServiceURLs) (llm.Tool, error) {
	return llm.NewTool[DrainNodeParams](
		"drain_node_action",
		"Gracefully drain a Kubernetes node: cordon then evict all non-DaemonSet pods",
		func(ctx context.Context, p DrainNodeParams) (string, error) {
			body := []byte(fmt.Sprintf(`{"node_name":%q}`, p.NodeName))
			token, err := urls.tokenFor(ctx)
			if err != nil {
				return "", err
			}
			data, err := postJSONWithBearer(urls.ActionAgent+"/api/v1/actions/drain", token, body)
			if err != nil {
				return "", err
			}
			return string(data), nil
		},
	)
}

type RollbackDeploymentParams struct {
	Namespace      string `json:"namespace"       jsonschema:"description=Kubernetes namespace,required"`
	DeploymentName string `json:"deployment_name" jsonschema:"description=Deployment name to restart,required"`
}

func NewRollbackDeploymentTool(urls *ServiceURLs) (llm.Tool, error) {
	return llm.NewTool[RollbackDeploymentParams](
		"rollback_deployment",
		"Restart a Kubernetes deployment's rollout: its pods are replaced one by one with the same spec and images. Use it to recover pods stuck in a bad state; it does NOT revert to an older image or revision",
		func(ctx context.Context, p RollbackDeploymentParams) (string, error) {
			body := []byte(fmt.Sprintf(`{"namespace":%q,"deployment_name":%q}`, p.Namespace, p.DeploymentName))
			token, err := urls.tokenFor(ctx)
			if err != nil {
				return "", err
			}
			data, err := postJSONWithBearer(urls.ActionAgent+"/api/v1/actions/rollback", token, body)
			if err != nil {
				return "", err
			}
			return string(data), nil
		},
	)
}

// ─── kubeopera-ai tools ───────────────────────────────────────────────────────

func NewOptimizationStatusTool(urls *ServiceURLs) llm.Tool {
	return emptyTool(
		"get_optimization_status",
		"Get the latest AI-generated cluster health score, resource optimization recommendations, and service uptime from the Tantilium AI continuous monitoring agent",
		func(ctx context.Context, _ emptyParams) (string, error) {
			token, err := urls.tokenFor(ctx)
			if err != nil {
				return "", err
			}
			data, err := fetchJSONWithBearer(urls.KubeOperaAI+"/api/v1/status", token)
			if err != nil {
				return "", err
			}
			return string(data), nil
		},
	)
}

type LoadTestParams struct {
	ResultsPath string `json:"results_path,omitempty" jsonschema:"description=Path to load test results directory (optional - uses latest if omitted)"`
}

func NewLoadTestAnalysisTool(urls *ServiceURLs) (llm.Tool, error) {
	return llm.NewTool[LoadTestParams](
		"get_load_test_analysis",
		"Trigger an AI-powered load test analysis via Tantilium AI. Returns p95/p99 latency assessment, resource utilisation before/after, bottleneck identification, and a numbered remediation action list",
		func(ctx context.Context, p LoadTestParams) (string, error) {
			body := []byte(fmt.Sprintf(`{"results_path":%q}`, p.ResultsPath))
			token, err := urls.tokenFor(ctx)
			if err != nil {
				return "", err
			}
			data, err := postJSONWithBearer(urls.KubeOperaAI+"/api/v1/analyze/load-test", token, body)
			if err != nil {
				return "", err
			}
			return string(data), nil
		},
	)
}

// ─── app-advisor tools ────────────────────────────────────────────────────────

type AppProfileParams struct {
	AppID string `json:"app_id" jsonschema:"description=Tantilium application ID (namespace/name),required"`
}

func NewGetAppProfileTool(urls *ServiceURLs) (llm.Tool, error) {
	return llm.NewTool[AppProfileParams](
		"get_app_profile",
		"Get the domain profile for a Tantilium application: domain type (ecommerce/ml_training/api_service/data_pipeline/auth/analytics), business description, SLA target, priorities, and classification source (auto-detected or user-defined)",
		func(ctx context.Context, p AppProfileParams) (string, error) {
			token, err := urls.tokenFor(ctx)
			if err != nil {
				return "", err
			}
			data, err := fetchJSONWithBearer(urls.AppAdvisor+"/api/v1/apps/"+url.PathEscape(p.AppID)+"/profile", token)
			if err != nil {
				return "", err
			}
			return string(data), nil
		},
	)
}

type AppAdviceParams struct {
	AppID  string `json:"app_id"            jsonschema:"description=Tantilium application ID (namespace/name),required"`
	Status string `json:"status,omitempty"  jsonschema:"description=Filter: active|dismissed|implemented"`
	Limit  int    `json:"limit,omitempty"   jsonschema:"description=Max results,default=10"`
}

func NewGetAppAdviceTool(urls *ServiceURLs) (llm.Tool, error) {
	return llm.NewTool[AppAdviceParams](
		"get_app_advice",
		"Get AI-generated domain-aware advice items for a specific Tantilium application, including business domain context explaining why each recommendation matters for that specific app type",
		func(ctx context.Context, p AppAdviceParams) (string, error) {
			limitStr := ""
			if p.Limit > 0 {
				limitStr = strconv.Itoa(p.Limit)
			}
			q := buildQuery(map[string]string{"status": p.Status, "limit": limitStr})
			token, err := urls.tokenFor(ctx)
			if err != nil {
				return "", err
			}
			data, err := fetchJSONWithBearer(urls.AppAdvisor+"/api/v1/apps/"+url.PathEscape(p.AppID)+"/advice"+q, token)
			if err != nil {
				return "", err
			}
			return string(data), nil
		},
	)
}

type AppLiveMetricsParams struct {
	AppID string `json:"app_id" jsonschema:"description=Tantilium application ID (namespace/name),required"`
}

func NewGetAppLiveMetricsTool(urls *ServiceURLs) (llm.Tool, error) {
	return llm.NewTool[AppLiveMetricsParams](
		"get_app_live_metrics",
		"Fetch a real-time snapshot of an application's live metrics directly from the vCluster: pod status, restart counts, CPU/memory usage, and recent warning events",
		func(ctx context.Context, p AppLiveMetricsParams) (string, error) {
			token, err := urls.tokenFor(ctx)
			if err != nil {
				return "", err
			}
			data, err := fetchJSONWithBearer(urls.AppAdvisor+"/api/v1/apps/"+url.PathEscape(p.AppID)+"/live", token)
			if err != nil {
				return "", err
			}
			return string(data), nil
		},
	)
}

// BuildAllTools creates every tool; the write tools are marked EffectWrite. Returns error if any schema reflection fails.
func BuildAllTools(urls *ServiceURLs) ([]llm.Tool, error) {
	parameterized := []func(*ServiceURLs) (llm.Tool, error){
		NewOptimizationTool,
		NewPodMetricsTool,
		NewSecurityPostureTool,
		NewPipelineStatusTool,
		NewAnomalyEventsTool,
		NewScalingForecastsTool,
		NewIncidentsTool,
		NewAgentTelemetryTool,
		NewAnalysisResultsTool,
		NewActionLogTool,
		NewFeedbackOutcomesTool,
		NewRecommendationsTool,
		NewNodeClaimsTool,
		NewSchedulingDecisionsTool,
		NewSpotMarketTool,
		NewAlertRulesTool,
		NewExecuteRunbookTool,
		NewRunbookExecutionTool,
		NewGeneratePIRTool,
		NewDrainNodeTool,
		NewRollbackDeploymentTool,
		NewLoadTestAnalysisTool,
		NewGetAppProfileTool,
		NewGetAppAdviceTool,
		NewGetAppLiveMetricsTool,
		NewResourceOptimizerRecommendationsTool,
		NewPendingApprovalsTool,
	}

	result := []llm.Tool{
		NewClusterHealthTool(urls),
		NewClusterCostTool(urls),
		NewNodeMetricsTool(urls),
		NewClusterListTool(urls),
		NewMultiClusterOverviewTool(urls),
		NewNodePoolsTool(urls),
		NewWorkloadPlacementTool(urls),
		NewConsolidationPlanTool(urls),
		NewOptimizationStatusTool(urls),
		NewResourceOptimizerStatusTool(urls),
	}

	for _, fn := range parameterized {
		t, err := fn(urls)
		if err != nil {
			return nil, fmt.Errorf("build tool: %w", err)
		}
		result = append(result, t)
	}
	for i, t := range result {
		if IsWriteTool(t.Spec().Name) {
			result[i] = llm.WithEffect(t, llm.EffectWrite)
		}
	}
	return result, nil
}
