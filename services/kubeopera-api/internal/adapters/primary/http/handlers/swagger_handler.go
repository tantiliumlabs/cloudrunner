package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

func SwaggerUIHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = fmt.Fprint(w, `<!doctype html>
<html lang="en">
  <head>
    <meta charset="utf-8" />
    <meta name="viewport" content="width=device-width, initial-scale=1" />
    <title>Kubeopera API Docs</title>
    <link rel="stylesheet" href="https://unpkg.com/swagger-ui-dist@5/swagger-ui.css" />
    <style>
      html { box-sizing: border-box; overflow-y: scroll; }
      *, *:before, *:after { box-sizing: inherit; }
      body { margin: 0; background: #fafafa; }
    </style>
  </head>
  <body>
    <div id="swagger-ui"></div>
    <script src="https://unpkg.com/swagger-ui-dist@5/swagger-ui-bundle.js"></script>
    <script>
      window.ui = SwaggerUIBundle({
        url: '/openapi.json',
        dom_id: '#swagger-ui',
        deepLinking: true,
        presets: [SwaggerUIBundle.presets.apis],
        layout: 'BaseLayout'
      });
    </script>
  </body>
</html>`)
}

func OpenAPISpecHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(buildOpenAPISpec(r))
}

func buildOpenAPISpec(r *http.Request) map[string]any {
	scheme := "https"
	if r.TLS == nil {
		scheme = forwardedProto(r)
	}

	return map[string]any{
		"openapi": "3.0.3",
		"info": map[string]any{
			"title":       "Kubeopera Backend API",
			"version":     "2.0.0",
			"description": "Operational API for Kubeopera application, deployment, cluster, auth, and observability endpoints.",
		},
		"servers": []map[string]any{{
			"url": fmt.Sprintf("%s://%s", scheme, r.Host),
		}},
		"components": map[string]any{
			"securitySchemes": map[string]any{
				"bearerAuth": map[string]any{
					"type":         "http",
					"scheme":       "bearer",
					"bearerFormat": "JWT",
				},
			},
			"schemas": componentSchemas(),
		},
		"tags": []map[string]any{
			{"name": "System"},
			{"name": "Apps"},
			{"name": "Deployments"},
			{"name": "Strategies"},
			{"name": "Clusters"},
		},
		"paths": buildOpenAPIPaths(),
	}
}

func buildOpenAPIPaths() map[string]any {
	appIDParam := pathParam("appId", "Application identifier")
	deploymentIDParam := pathParam("deploymentId", "Deployment identifier")
	clusterIDParam := pathParam("clusterId", "Cluster identifier")

	return map[string]any{
		"/health": map[string]any{
			"get": publicOperation("System", "Health check", "Service health status", responseJSON("200", "Healthy service state", "HealthResponse")),
		},
		"/ready": map[string]any{
			"get": publicOperation("System", "Readiness check", "Dependency readiness status", responseJSON("200", "Ready state", "ReadinessResponse")),
		},
		"/metrics": map[string]any{
			"get": publicOperation("System", "Prometheus metrics", "Prometheus exposition format output", textResponse("200", "Metrics stream")),
		},
		"/api/v1/apps/": map[string]any{
			"get": securedOperation(
				"Apps",
				"List apps",
				"List applications with optional filtering and pagination.",
				withParameters(
					queryParam("page", "integer", "Page number"),
					queryParam("per_page", "integer", "Items per page"),
					queryParam("status", "string", "Filter by status"),
					queryParam("cluster", "string", "Filter by cluster"),
					queryParam("search", "string", "Free-text search"),
					queryParam("kind", "string", "Only apps of this kind: web, worker, cron, job or job-on-deploy"),
				),
				responseJSON("200", "App list", "AppsListResponse"),
			),
			"post": securedOperation(
				"Apps",
				"Create app",
				"Create a new application definition.",
				withRequestBody(refSchema("CreateAppRequest"), true),
				responseJSON("201", "Created app", "AppEnvelope"),
				errorResponses("400", "500"),
			),
		},
		"/api/v1/apps/{appId}/": map[string]any{
			"get":    securedOperation("Apps", "Get app", "Get a single application.", withParameters(appIDParam), responseJSON("200", "App details", "AppEnvelope"), errorResponses("404", "500")),
			"put":    securedOperation("Apps", "Update app", "Update an existing application.", withParameters(appIDParam), withRequestBody(refSchema("CreateAppRequest"), true), responseJSON("200", "Updated app", "SuccessResponse"), errorResponses("400", "404", "500")),
			"delete": securedOperation("Apps", "Delete app", "Delete an application.", withParameters(appIDParam), responseJSON("200", "Deletion accepted", "SuccessResponse"), errorResponses("404", "500")),
		},
		"/api/v1/apps/{appId}/restart": map[string]any{
			"post": securedOperation("Apps", "Restart app", "Restart an application.", withParameters(appIDParam), responseJSON("200", "Restart accepted", "SuccessResponse"), errorResponses("404", "500")),
		},
		"/api/v1/apps/{appId}/scale": map[string]any{
			"post": securedOperation("Apps", "Scale app", "Scale an application to a target replica count.", withParameters(appIDParam), withRequestBody(refSchema("ScaleRequest"), true), responseJSON("200", "Scaling accepted", "SuccessResponse"), errorResponses("400", "500")),
		},
		"/api/v1/apps/{appId}/stop": map[string]any{
			"post": securedOperation("Apps", "Stop app", "Scale an application down to zero replicas.", withParameters(appIDParam), responseJSON("200", "Stop accepted", "SuccessResponse"), errorResponses("404", "500")),
		},
		"/api/v1/apps/{appId}/start": map[string]any{
			"post": securedOperation("Apps", "Start app", "Start an application with one replica.", withParameters(appIDParam), responseJSON("200", "Start accepted", "SuccessResponse"), errorResponses("404", "500")),
		},
		"/api/v1/apps/{appId}/metrics": map[string]any{
			"get": securedOperation("Apps", "App metrics", "Get application metrics.", withParameters(appIDParam), responseJSON("200", "Metrics payload", "MetricsEnvelope"), errorResponses("404", "500")),
		},
		"/api/v1/apps/{appId}/pods": map[string]any{
			"get": securedOperation("Apps", "App pods", "List pods for an application.", withParameters(appIDParam), responseJSON("200", "Pod list", "PodsEnvelope"), errorResponses("404", "500")),
		},
		"/api/v1/apps/{appId}/events": map[string]any{
			"get": securedOperation("Apps", "App events", "List application events.", withParameters(appIDParam), responseJSON("200", "Event list", "EventsEnvelope"), errorResponses("404", "500")),
		},
		"/api/v1/apps/{appId}/logs": map[string]any{
			"get": securedOperation("Apps", "App logs", "Get application log output.", withParameters(appIDParam), responseJSON("200", "Log output", "LogsEnvelope"), errorResponses("404", "500")),
		},
		"/api/v1/apps/{appId}/runs": map[string]any{
			"get":  securedOperation("Apps", "List runs", "A job's runs, newest first. Filter with ?status= and ?limit=."),
			"post": securedOperation("Apps", "Run now", "Start a run from the job's live template. 409 while another run is going, unless its schedule allows overlap."),
		},
		"/api/v1/apps/{appId}/runs/{runId}": map[string]any{
			"get": securedOperation("Apps", "Get a run", "One run of a job."),
		},
		"/api/v1/apps/{appId}/runs/{runId}/cancel": map[string]any{
			"post": securedOperation("Apps", "Cancel a run", "Stop a run that's still going. 409 once it has finished."),
		},
		"/api/v1/apps/{appId}/runs/{runId}/logs": map[string]any{
			"get": securedOperation("Apps", "Run logs", "A run's logs: the newest attempt unless ?pod= names another. expired is true once Kubernetes has cleaned up the finished run."),
		},
		"/api/v1/apps/{appId}/pause": map[string]any{
			"post": securedOperation("Apps", "Pause a schedule", "Stop a scheduled job's runs, through git."),
		},
		"/api/v1/apps/{appId}/resume": map[string]any{
			"post": securedOperation("Apps", "Resume a schedule", "Start a paused scheduled job's runs again, through git."),
		},
		"/api/v1/schedule/preview": map[string]any{
			"get": securedOperation("Apps", "Preview a schedule", "The next run times for ?cron= in the time zone ?tz= (UTC if empty); ?n= sets how many (default 5, at most 20)."),
		},
		"/api/v1/apps/{appId}/workload": map[string]any{
			"put": securedOperation("Apps", "Update workload", "Replace a background service's run settings: schedule, pause, command and limits. Not for web apps.", withParameters(appIDParam), withRequestBody(refSchema("Workload"), true), responseJSON("200", "Stored workload, with defaults filled", "WorkloadEnvelope"), errorResponses("400", "404", "500")),
		},
		"/api/v1/apps/{appId}/config/": map[string]any{
			"get": securedOperation("Apps", "Get config", "Get application configuration.", withParameters(appIDParam), responseJSON("200", "Configuration", "ConfigEnvelope"), errorResponses("404", "500")),
			"put": securedOperation("Apps", "Update config", "Update application configuration.", withParameters(appIDParam), withRequestBody(refSchema("Configuration"), true), responseJSON("200", "Updated configuration", "SuccessResponse"), errorResponses("400", "404", "500")),
		},
		"/api/v1/apps/{appId}/config/env-vars": map[string]any{
			"get": securedOperation("Apps", "Get env vars", "Get application environment variables.", withParameters(appIDParam), responseJSON("200", "Environment variables", "EnvVarsEnvelope"), errorResponses("404", "500")),
			"put": securedOperation("Apps", "Update env vars", "Update application environment variables.", withParameters(appIDParam), withRequestBody(arraySchema(refSchema("EnvVar")), true), responseJSON("200", "Updated env vars", "SuccessResponse"), errorResponses("400", "404", "500")),
		},
		"/api/v1/apps/{appId}/deployment-strategy/": map[string]any{
			"get": securedOperation("Strategies", "Get strategy", "Get the deployment strategy for an application.", withParameters(appIDParam), responseJSON("200", "Deployment strategy", "StrategyEnvelope"), errorResponses("500")),
			"put": securedOperation("Strategies", "Update strategy", "Update the deployment strategy for an application.", withParameters(appIDParam), withRequestBody(refSchema("UpdateStrategyRequest"), true), responseJSON("200", "Strategy updated", "SuccessResponse"), errorResponses("400", "500")),
		},
		"/api/v1/apps/{appId}/canary/": map[string]any{
			"get": securedOperation("Strategies", "Canary status", "Get canary deployment status.", withParameters(appIDParam), responseJSON("200", "Canary status", "CanaryEnvelope"), errorResponses("404", "500")),
		},
		"/api/v1/apps/{appId}/canary/promote": map[string]any{
			"post": securedOperation("Strategies", "Promote canary", "Promote an active canary deployment.", withParameters(appIDParam), responseJSON("200", "Canary promoted", "SuccessResponse"), errorResponses("404", "500")),
		},
		"/api/v1/apps/{appId}/canary/abort": map[string]any{
			"post": securedOperation("Strategies", "Abort canary", "Abort an active canary deployment.", withParameters(appIDParam), responseJSON("200", "Canary aborted", "SuccessResponse"), errorResponses("404", "500")),
		},
		"/api/v1/apps/{appId}/canary/pause": map[string]any{
			"post": securedOperation("Strategies", "Pause canary", "Pause an active canary deployment.", withParameters(appIDParam), responseJSON("200", "Canary paused", "SuccessResponse"), errorResponses("404", "500")),
		},
		"/api/v1/apps/{appId}/canary/resume": map[string]any{
			"post": securedOperation("Strategies", "Resume canary", "Resume an active canary deployment.", withParameters(appIDParam), responseJSON("200", "Canary resumed", "SuccessResponse"), errorResponses("404", "500")),
		},
		"/api/v1/apps/{appId}/bluegreen/": map[string]any{
			"get": securedOperation("Strategies", "Blue-green status", "Get blue-green deployment status.", withParameters(appIDParam), responseJSON("200", "Blue-green status", "BlueGreenEnvelope"), errorResponses("500")),
		},
		"/api/v1/apps/{appId}/bluegreen/switch": map[string]any{
			"post": securedOperation("Strategies", "Switch blue-green", "Switch blue-green traffic.", withParameters(appIDParam), responseJSON("200", "Traffic switched", "SuccessResponse"), errorResponses("500")),
		},
		"/api/v1/apps/{appId}/bluegreen/rollback": map[string]any{
			"post": securedOperation("Strategies", "Rollback blue-green", "Rollback blue-green deployment.", withParameters(appIDParam), responseJSON("200", "Rollback complete", "SuccessResponse")),
		},
		"/api/v1/apps/{appId}/deployments/": map[string]any{
			"get": securedOperation("Deployments", "List deployments", "List deployments for an application.", withParameters(appIDParam, queryParam("status", "string", "Filter by deployment status"), queryParam("strategy", "string", "Filter by deployment strategy"), queryParam("search", "string", "Free-text search"), queryParam("limit", "integer", "Maximum records"), queryParam("offset", "integer", "Pagination offset")), responseJSON("200", "Deployment list", "DeploymentListResponse"), errorResponses("500")),
		},
		"/api/v1/apps/{appId}/deployments/compare": map[string]any{
			"get": securedOperation("Deployments", "Compare deployments", "Compare deployment revisions for an application.", withParameters(appIDParam), responseJSON("200", "Comparison result", "ComparisonEnvelope")),
		},
		"/api/v1/apps/{appId}/deployments/{deploymentId}/": map[string]any{
			"get": securedOperation("Deployments", "Get deployment", "Get deployment details.", withParameters(appIDParam, deploymentIDParam), responseJSON("200", "Deployment details", "DeploymentEnvelope"), errorResponses("404", "500")),
		},
		"/api/v1/apps/{appId}/deployments/{deploymentId}/export": map[string]any{
			"get": securedOperation("Deployments", "Export deployment", "Export a deployment manifest or serialized form.", withParameters(appIDParam, deploymentIDParam), responseJSON("200", "Export payload", "ExportEnvelope")),
		},
		"/api/v1/apps/{appId}/deployments/{deploymentId}/tags": map[string]any{
			"post": securedOperation("Deployments", "Update deployment tags", "Replace deployment tags.", withParameters(appIDParam, deploymentIDParam), withRequestBody(refSchema("TagsRequest"), true), responseJSON("200", "Tags updated", "SuccessResponse"), errorResponses("400", "500")),
		},
		"/api/v1/apps/{appId}/deployments/{deploymentId}/notes": map[string]any{
			"put": securedOperation("Deployments", "Update deployment notes", "Update deployment notes.", withParameters(appIDParam, deploymentIDParam), withRequestBody(refSchema("NotesRequest"), true), responseJSON("200", "Notes updated", "SuccessResponse"), errorResponses("400", "500")),
		},
		"/api/v1/apps/{appId}/rollback": map[string]any{
			"post": securedOperation("Deployments", "Rollback app", "Rollback an application to a prior revision.", withParameters(appIDParam), withRequestBody(refSchema("RollbackRequest"), true), responseJSON("200", "Rollback initiated", "SuccessResponse"), errorResponses("400", "500")),
		},
		"/api/v1/apps/{appId}/clone": map[string]any{
			"post": securedOperation("Deployments", "Clone app", "Clone an existing application deployment.", withParameters(appIDParam), responseJSON("200", "Clone initiated", "SuccessResponse")),
		},
		"/api/v1/apps/{appId}/promote": map[string]any{
			"post": securedOperation("Deployments", "Promote app", "Promote an application deployment.", withParameters(appIDParam), responseJSON("200", "Promote initiated", "SuccessResponse")),
		},
		"/api/v1/clusters/": map[string]any{
			"get": securedOperation("Clusters", "List clusters", "List connected clusters.", responseJSON("200", "Cluster list", "ClustersEnvelope")),
		},
		"/api/v1/clusters/{clusterId}": map[string]any{
			"get": securedOperation("Clusters", "Get cluster", "Get cluster details.", withParameters(clusterIDParam), responseJSON("200", "Cluster details", "ClusterEnvelope")),
		},
	}
}

func componentSchemas() map[string]any {
	return map[string]any{
		"ErrorResponse": schemaObject(
			prop("error", typeString("High-level error label")),
			prop("message", typeString("Detailed error message")),
			prop("code", typeInteger("HTTP status code")),
		),
		"SuccessResponse": schemaObject(
			prop("message", typeString("Operation result message")),
			prop("data", map[string]any{"description": "Optional response payload", "nullable": true}),
		),
		"HealthResponse": schemaObject(
			prop("status", enumString("Health status", "healthy", "degraded", "unhealthy")),
			prop("timestamp", dateTimeString("Response timestamp")),
			prop("version", typeString("Application version")),
		),
		"ReadinessChecks": schemaObject(
			prop("database", enumString("Database readiness", "ok", "error")),
			prop("redis", enumString("Redis readiness", "ok", "error")),
		),
		"ReadinessResponse": schemaObject(
			prop("status", enumString("Readiness state", "ready", "not_ready")),
			prop("checks", refSchema("ReadinessChecks")),
		),
		"CreateAppRequest": schemaObjectRequired([]string{"name", "cluster"},
			prop("name", typeString("Application name")),
			prop("cluster", typeString("Target cluster")),
			prop("source_type", enumString("Source type", "github", "registry", "app")),
			prop("repository", typeString("Source repository URL or reference")),
			prop("branch", typeString("Git branch")),
			prop("deployment_strategy", enumString("Deployment strategy", "rolling", "canary", "bluegreen")),
			prop("kind", enumString("What the app runs as; empty means web. Background kinds need BACKGROUND_SERVICES=on", "web", "worker", "queue-worker", "managed-queue", "cron", "job", "job-on-deploy")),
			prop("workload", refSchema("Workload")),
		),
		"Workload": schemaObject(
			prop("command", arraySchema(typeString("Entrypoint override"))),
			prop("args", arraySchema(typeString("Argument"))),
			prop("schedule", typeString("Cron only: 5-field schedule, e.g. 0 2 * * *")),
			prop("time_zone", typeString("Cron only: IANA time zone, default UTC")),
			prop("concurrency_policy", enumString("Jobs: when a run is due while the last one is still going", "Forbid", "Replace", "Allow")),
			prop("suspended", typeBoolean("Cron only: schedule paused")),
			prop("retries", typeInteger("Jobs: retries after a failed attempt (default 2)")),
			prop("source_app_id", typeString("App in the same environment to take the image from; replaces the image fields")),
			prop("keep_in_step", typeBoolean("Move to each new image of source_app_id (default true)")),
			prop("queue", refSchema("QueueTrigger")),
			prop("timeout_seconds", typeInteger("Jobs: time limit for a run (default 3600)")),
			prop("keep_succeeded", typeInteger("Jobs: succeeded runs kept (default 3)")),
			prop("keep_failed", typeInteger("Jobs: failed runs kept (default 5)")),
			prop("ttl_seconds", typeInteger("Jobs: how long a finished run's pods and logs are kept (default 86400)")),
			prop("parallelism", typeInteger("Jobs: pods run at once")),
			prop("completions", typeInteger("Jobs: successful pods needed")),
			prop("graceful_shutdown_seconds", typeInteger("Workers: time to finish current work on shutdown (default 30)")),
			prop("health_check", refSchema("WorkloadHealthCheck")),
		),
		"QueueTrigger": schemaObject(
			prop("type", enumString("The broker", "rabbitmq", "redis")),
			prop("name", typeString("The queue, or for Redis the list")),
			prop("connection_env_key", typeString("The app's secret variable with the connection: RabbitMQ's URL, or Redis's host:port")),
			prop("managed_queue_id", typeString("A managed queue in the same environment to use; the connection is filled in")),
			prop("password_env_key", typeString("Redis: the app's secret variable with the password, if any")),
			prop("tls", typeBoolean("Redis: connect with TLS")),
			prop("database", typeInteger("Redis: the database the list is in (default 0)")),
			prop("target_per_instance", typeInteger("Waiting messages one instance keeps up with (default 20)")),
			prop("min_instances", typeInteger("Fewest instances; 0 scales to nothing when idle (default 0)")),
			prop("max_instances", typeInteger("Most instances (default 5)")),
		),
		"WorkloadHealthCheck": schemaObject(
			prop("type", enumString("How a worker's liveness is checked", "none", "exec", "tcp")),
			prop("command", arraySchema(typeString("Command for exec"))),
			prop("port", typeInteger("Port for tcp")),
		),
		"WorkloadEnvelope": envelopeSchema("workload", refSchema("Workload")),
		"ScaleRequest": schemaObjectRequired([]string{"replicas"},
			prop("replicas", map[string]any{"type": "integer", "minimum": 0, "description": "Desired replica count"}),
		),
		"RollbackRequest": schemaObjectRequired([]string{"revision"},
			prop("revision", typeInteger("Deployment revision to restore")),
			prop("notes", typeString("Optional rollback notes")),
		),
		"UpdateStrategyRequest": schemaObject(
			prop("type", enumString("Deployment strategy type", "rolling", "canary", "bluegreen")),
			prop("config", map[string]any{"type": "object", "additionalProperties": true, "description": "Strategy-specific configuration"}),
		),
		"TagsRequest": schemaObject(
			prop("tags", arraySchema(typeString("Deployment tags"))),
		),
		"NotesRequest": schemaObject(
			prop("notes", typeString("Deployment notes")),
		),
		"Replicas": schemaObject(
			prop("current", typeInteger("Current replicas")),
			prop("desired", typeInteger("Desired replicas")),
			prop("available", typeInteger("Available replicas")),
			prop("ready", typeInteger("Ready replicas")),
		),
		"Source": schemaObject(
			prop("type", enumString("Source type", "github", "registry")),
			prop("repository", typeString("Repository URL")),
			prop("branch", typeString("Git branch")),
			prop("commit", typeString("Source commit SHA")),
			prop("registry", typeString("Container registry")),
			prop("image_name", typeString("Container image name")),
			prop("image_tag", typeString("Container image tag")),
		),
		"ResourceSpec": schemaObject(
			prop("cpu", typeString("CPU request or limit")),
			prop("memory", typeString("Memory request or limit")),
		),
		"Resources": schemaObject(
			prop("requests", refSchema("ResourceSpec")),
			prop("limits", refSchema("ResourceSpec")),
		),
		"Autoscaling": schemaObject(
			prop("enabled", typeBoolean("Whether autoscaling is enabled")),
			prop("min", typeInteger("Minimum replicas")),
			prop("max", typeInteger("Maximum replicas")),
			prop("cpu_target", typeInteger("CPU utilization target")),
			prop("memory_target", typeInteger("Memory utilization target")),
		),
		"EnvVar": schemaObject(
			prop("key", typeString("Environment variable key")),
			prop("value", typeString("Environment variable value")),
			prop("is_secret", typeBoolean("Whether the variable is secret-backed")),
		),
		"HealthCheck": schemaObject(
			prop("path", typeString("Probe path")),
			prop("initial_delay", typeInteger("Initial delay in seconds")),
			prop("period", typeInteger("Probe period in seconds")),
		),
		"HealthChecks": schemaObject(
			prop("liveness", refSchema("HealthCheck")),
			prop("readiness", refSchema("HealthCheck")),
		),
		"Configuration": schemaObject(
			prop("port", typeInteger("Service port")),
			prop("protocol", typeString("Service protocol")),
			prop("domain", typeString("Public domain")),
			prop("tls", typeBoolean("Whether TLS is enabled")),
			prop("resources", refSchema("Resources")),
			prop("autoscaling", refSchema("Autoscaling")),
			prop("env_vars", arraySchema(refSchema("EnvVar"))),
			prop("health_checks", refSchema("HealthChecks")),
		),
		"RollingConfig": schemaObject(
			prop("max_surge", typeString("Maximum surge during rolling updates")),
			prop("max_unavailable", typeString("Maximum unavailable replicas during rolling updates")),
		),
		"CanaryStage": schemaObject(
			prop("weight", typeInteger("Traffic weight percentage")),
			prop("duration", typeString("Stage duration")),
		),
		"SuccessRateThreshold": schemaObject(prop("min", typeNumber("Minimum accepted success rate"))),
		"LatencyThreshold":     schemaObject(prop("max", typeInteger("Maximum accepted latency"))),
		"ErrorRateThreshold":   schemaObject(prop("max", typeNumber("Maximum accepted error rate"))),
		"AnalysisCriteria": schemaObject(
			prop("success_rate", refSchema("SuccessRateThreshold")),
			prop("latency", refSchema("LatencyThreshold")),
			prop("error_rate", refSchema("ErrorRateThreshold")),
		),
		"CanaryConfig": schemaObject(
			prop("stages", arraySchema(refSchema("CanaryStage"))),
			prop("analysis", refSchema("AnalysisCriteria")),
			prop("auto_promote", typeBoolean("Whether promotion is automatic")),
		),
		"BlueGreenConfig": schemaObject(
			prop("auto_switch", typeBoolean("Whether switch is automatic")),
			prop("test_duration", typeString("Duration of the test phase")),
			prop("rollback_window", typeString("Rollback window duration")),
			prop("require_approval", typeBoolean("Whether approval is required")),
		),
		"StrategyConfig": schemaObject(
			prop("rolling", refSchema("RollingConfig")),
			prop("canary", refSchema("CanaryConfig")),
			prop("bluegreen", refSchema("BlueGreenConfig")),
		),
		"TrafficSplit": schemaObject(
			prop("stable", typeInteger("Stable traffic percentage")),
			prop("canary", typeInteger("Canary traffic percentage")),
		),
		"MetricComparison": schemaObject(
			prop("stable", typeNumber("Stable version metric")),
			prop("canary", typeNumber("Canary version metric")),
			prop("threshold", typeNumber("Passing threshold")),
			prop("passing", typeBoolean("Whether the comparison passes")),
		),
		"MetricsComparison": schemaObject(
			prop("success_rate", refSchema("MetricComparison")),
			prop("latency_p95", refSchema("MetricComparison")),
			prop("error_rate", refSchema("MetricComparison")),
		),
		"StageStatus": schemaObject(
			prop("stage", typeInteger("Stage index")),
			prop("weight", typeInteger("Stage traffic weight")),
			prop("status", typeString("Stage status")),
			prop("duration", typeString("Stage duration")),
			prop("result", typeString("Stage result")),
		),
		"ActiveCanary": schemaObject(
			prop("active", typeBoolean("Whether canary is active")),
			prop("status", typeString("Canary status")),
			prop("current_stage", typeInteger("Current stage index")),
			prop("total_stages", typeInteger("Total number of stages")),
			prop("progress", typeInteger("Overall progress percentage")),
			prop("stable_version", typeString("Stable version")),
			prop("canary_version", typeString("Canary version")),
			prop("traffic_split", refSchema("TrafficSplit")),
			prop("metrics_comparison", refSchema("MetricsComparison")),
			prop("stage_history", arraySchema(refSchema("StageStatus"))),
			prop("time_in_current_stage", typeString("Time spent in current stage")),
			prop("can_promote", typeBoolean("Whether the canary can be promoted")),
			prop("can_abort", typeBoolean("Whether the canary can be aborted")),
		),
		"EnvironmentStatus": schemaObject(
			prop("version", typeString("Environment version")),
			prop("replicas", typeInteger("Replica count")),
			prop("status", typeString("Environment status")),
			prop("traffic", typeInteger("Traffic percentage")),
		),
		"BlueGreenStatus": schemaObject(
			prop("blue_version", typeString("Blue environment version")),
			prop("green_version", typeString("Green environment version")),
			prop("active_environment", typeString("Currently active environment")),
			prop("environments", map[string]any{"type": "object", "additionalProperties": refSchema("EnvironmentStatus")}),
		),
		"DeploymentStrategy": schemaObject(
			prop("type", enumString("Strategy type", "rolling", "canary", "bluegreen")),
			prop("config", refSchema("StrategyConfig")),
			prop("active_canary", refSchema("ActiveCanary")),
			prop("bluegreen", refSchema("BlueGreenStatus")),
		),
		"App": schemaObject(
			prop("id", typeString("Application identifier")),
			prop("name", typeString("Application name")),
			prop("status", enumString("Application status", "running", "stopped", "creating", "error", "deploying", "scheduled", "paused", "succeeded", "failed", "cancelled")),
			prop("health", enumString("Application health", "healthy", "degraded", "unhealthy")),
			prop("created_at", dateTimeString("Creation timestamp")),
			prop("updated_at", dateTimeString("Last update timestamp")),
			prop("cluster", typeString("Cluster name")),
			prop("namespace", typeString("Kubernetes namespace")),
			prop("version", typeString("Application version")),
			prop("image", typeString("Container image")),
			prop("replicas", refSchema("Replicas")),
			prop("source", refSchema("Source")),
			prop("configuration", refSchema("Configuration")),
			prop("deployment_strategy", refSchema("DeploymentStrategy")),
			prop("kind", enumString("What the app runs as", "web", "worker", "queue-worker", "managed-queue", "cron", "job", "job-on-deploy")),
			prop("workload", refSchema("Workload")),
		),
		"GitInfo": schemaObject(
			prop("commit", typeString("Git commit SHA")),
			prop("branch", typeString("Git branch")),
			prop("message", typeString("Commit message")),
		),
		"DeploymentMetrics": schemaObject(
			prop("success_rate", typeNumber("Success rate")),
			prop("avg_latency", typeInteger("Average latency in milliseconds")),
			prop("error_rate", typeNumber("Error rate")),
			prop("request_count", typeInteger("Request count")),
		),
		"AutoscalingInfo": schemaObject(
			prop("min", typeInteger("Minimum replicas")),
			prop("max", typeInteger("Maximum replicas")),
		),
		"DeploymentConfig": schemaObject(
			prop("cpu", refSchema("ResourceSpec")),
			prop("memory", refSchema("ResourceSpec")),
			prop("env_vars_count", typeInteger("Environment variable count")),
			prop("replicas", typeInteger("Replica count")),
			prop("autoscaling", refSchema("AutoscalingInfo")),
		),
		"Deployment": schemaObject(
			prop("id", typeString("Deployment identifier")),
			prop("app_id", typeString("Application identifier")),
			prop("revision", typeInteger("Revision number")),
			prop("version", typeString("Application version")),
			prop("status", enumString("Deployment status", "running", "superseded", "rolled_back", "archived", "failed", "progressing")),
			prop("strategy", enumString("Deployment strategy", "rolling", "canary", "bluegreen")),
			prop("deployed_at", dateTimeString("Deployment timestamp")),
			prop("deployed_by", typeString("Actor that initiated the deployment")),
			prop("duration", typeString("Deployment duration")),
			prop("image", typeString("Container image")),
			prop("git", refSchema("GitInfo")),
			prop("environment", typeString("Environment name")),
			prop("cluster", typeString("Cluster name")),
			prop("namespace", typeString("Kubernetes namespace")),
			prop("tags", arraySchema(typeString("Deployment tag"))),
			prop("notes", typeString("Deployment notes")),
			prop("is_current", typeBoolean("Whether the deployment is current")),
			prop("rollback_reason", typeString("Rollback reason")),
			prop("metrics", refSchema("DeploymentMetrics")),
			prop("config", refSchema("DeploymentConfig")),
		),
		"AppEnvelope": envelopeSchema("app", refSchema("App")),
		"AppsListResponse": schemaObject(
			prop("apps", arraySchema(refSchema("App"))),
			prop("total", typeInteger("Total matching applications")),
		),
		"DeploymentEnvelope": envelopeSchema("deployment", refSchema("Deployment")),
		"DeploymentListResponse": schemaObject(
			prop("deployments", arraySchema(refSchema("Deployment"))),
			prop("total", typeInteger("Total matching deployments")),
		),
		"StrategyEnvelope":   envelopeSchema("strategy", refSchema("DeploymentStrategy")),
		"CanaryEnvelope":     envelopeSchema("canary", refSchema("ActiveCanary")),
		"BlueGreenEnvelope":  envelopeSchema("bluegreen", refSchema("BlueGreenStatus")),
		"MetricsEnvelope":    envelopeSchema("metrics", map[string]any{"type": "object", "additionalProperties": true}),
		"PodsEnvelope":       envelopeSchema("pods", arraySchema(map[string]any{"type": "object", "additionalProperties": true})),
		"EventsEnvelope":     envelopeSchema("events", arraySchema(map[string]any{"type": "object", "additionalProperties": true})),
		"LogsEnvelope":       envelopeSchema("logs", typeString("Log output")),
		"ConfigEnvelope":     envelopeSchema("config", refSchema("Configuration")),
		"EnvVarsEnvelope":    envelopeSchema("env_vars", arraySchema(refSchema("EnvVar"))),
		"ComparisonEnvelope": envelopeSchema("comparison", typeString("Comparison result payload")),
		"ExportEnvelope": schemaObject(
			prop("deployment_id", typeString("Deployment identifier")),
			prop("export", typeString("Serialized export payload")),
		),
		"ClusterSummary": schemaObject(
			prop("id", typeString("Cluster identifier")),
			prop("name", typeString("Cluster name")),
			prop("status", typeString("Cluster status")),
		),
		"ClustersEnvelope": envelopeSchema("clusters", arraySchema(refSchema("ClusterSummary"))),
		"ClusterEnvelope":  envelopeSchema("cluster", map[string]any{"type": "object", "additionalProperties": true}),
	}
}

func publicOperation(tag, summary, description string, options ...func(map[string]any)) map[string]any {
	operation := map[string]any{
		"tags":        []string{tag},
		"summary":     summary,
		"description": description,
	}
	for _, option := range options {
		option(operation)
	}
	return operation
}

func securedOperation(tag, summary, description string, options ...func(map[string]any)) map[string]any {
	operation := publicOperation(tag, summary, description, options...)
	operation["security"] = []map[string][]string{{"bearerAuth": {}}}
	return operation
}

func withParameters(parameters ...map[string]any) func(map[string]any) {
	return func(operation map[string]any) {
		operation["parameters"] = parameters
	}
}

func withRequestBody(schema map[string]any, required bool) func(map[string]any) {
	return func(operation map[string]any) {
		operation["requestBody"] = map[string]any{
			"required": required,
			"content": map[string]any{
				"application/json": map[string]any{
					"schema": schema,
				},
			},
		}
	}
}

func responseJSON(statusCode, description, schemaName string) func(map[string]any) {
	return func(operation map[string]any) {
		responses := ensureResponses(operation)
		responses[statusCode] = map[string]any{
			"description": description,
			"content": map[string]any{
				"application/json": map[string]any{
					"schema": refSchema(schemaName),
				},
			},
		}
	}
}

func textResponse(statusCode, description string) func(map[string]any) {
	return func(operation map[string]any) {
		responses := ensureResponses(operation)
		responses[statusCode] = map[string]any{
			"description": description,
			"content": map[string]any{
				"text/plain": map[string]any{
					"schema": map[string]any{"type": "string"},
				},
			},
		}
	}
}

func errorResponses(statusCodes ...string) func(map[string]any) {
	return func(operation map[string]any) {
		responses := ensureResponses(operation)
		for _, statusCode := range statusCodes {
			responses[statusCode] = map[string]any{
				"description": httpStatusDescription(statusCode),
				"content": map[string]any{
					"application/json": map[string]any{
						"schema": refSchema("ErrorResponse"),
					},
				},
			}
		}
	}
}

func ensureResponses(operation map[string]any) map[string]any {
	responses, ok := operation["responses"].(map[string]any)
	if !ok {
		responses = map[string]any{}
		operation["responses"] = responses
	}
	return responses
}

func refSchema(name string) map[string]any {
	return map[string]any{"$ref": "#/components/schemas/" + name}
}

func arraySchema(items map[string]any) map[string]any {
	return map[string]any{"type": "array", "items": items}
}

func envelopeSchema(field string, value map[string]any) map[string]any {
	return schemaObject(prop(field, value))
}

func schemaObject(properties ...schemaProp) map[string]any {
	return schemaObjectRequired(nil, properties...)
}

func schemaObjectRequired(required []string, properties ...schemaProp) map[string]any {
	props := map[string]any{}
	for _, property := range properties {
		props[property.name] = property.schema
	}
	schema := map[string]any{
		"type":       "object",
		"properties": props,
	}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

type schemaProp struct {
	name   string
	schema map[string]any
}

func prop(name string, schema map[string]any) schemaProp {
	return schemaProp{name: name, schema: schema}
}

func typeString(description string) map[string]any {
	return map[string]any{"type": "string", "description": description}
}

func dateTimeString(description string) map[string]any {
	return map[string]any{"type": "string", "format": "date-time", "description": description}
}

func typeInteger(description string) map[string]any {
	return map[string]any{"type": "integer", "description": description}
}

func typeNumber(description string) map[string]any {
	return map[string]any{"type": "number", "description": description}
}

func typeBoolean(description string) map[string]any {
	return map[string]any{"type": "boolean", "description": description}
}

func enumString(description string, values ...string) map[string]any {
	return map[string]any{"type": "string", "description": description, "enum": values}
}

func pathParam(name, description string) map[string]any {
	return map[string]any{
		"name":        name,
		"in":          "path",
		"required":    true,
		"description": description,
		"schema":      map[string]any{"type": "string"},
	}
}

func queryParam(name, schemaType, description string) map[string]any {
	return map[string]any{
		"name":        name,
		"in":          "query",
		"required":    false,
		"description": description,
		"schema":      map[string]any{"type": schemaType},
	}
}

func httpStatusDescription(statusCode string) string {
	switch statusCode {
	case "400":
		return "Bad Request"
	case "401":
		return "Unauthorized"
	case "404":
		return "Not Found"
	case "500":
		return "Internal Server Error"
	default:
		return "Error"
	}
}

func forwardedProto(r *http.Request) string {
	proto := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto"))
	if proto == "http" || proto == "https" {
		return proto
	}
	return "http"
}
