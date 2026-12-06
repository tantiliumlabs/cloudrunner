package services

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/ports"
)

// ServingConfig is the installation's model-serving setup.
type ServingConfig struct {
	// Domain public model endpoints live under:
	// <service>.<tenant>.<Domain>.
	Domain string
	// Gateway is Knative's cluster-local gateway (host:port), e.g.
	// kourier-internal.kourier-system.svc.cluster.local:80.
	Gateway string
	// AuthURL is workflow-manager's inference-auth endpoint as
	// ingress-nginx reaches it.
	AuthURL string
	// IngressNamespaces may reach model servers (Knative's data path,
	// Prometheus).
	IngressNamespaces               []string
	QuotaCPU, QuotaMemory, QuotaGPU string
	// Canary analysis metrics (Knative queue-proxy).
	RequestsMetric, LatencyMetric string
	// ReadyTimeout bounds how long a deployment may take to become ready.
	ReadyTimeout time.Duration
}

func (c ServingConfig) Enabled() bool { return c.Domain != "" && c.Gateway != "" }

// ServingService deploys registered model versions as KServe
// InferenceServices (Knative: revisions, canary traffic splits, scale to
// zero) in the tenant's serving namespace, publishes them behind a
// per-deployment bearer token, and runs canary analysis on Knative's
// request metrics. Every call is non-blocking: the stage controller polls.
type ServingService struct {
	repo    ports.MLRepository
	plane   ports.ServingPlane
	data    ports.DataPlane
	store   ports.ArtifactStore
	metrics ports.Metrics
	cfg     ServingConfig
}

func NewServingService(repo ports.MLRepository, plane ports.ServingPlane, data ports.DataPlane, store ports.ArtifactStore,
	metrics ports.Metrics, cfg ServingConfig) *ServingService {
	if cfg.RequestsMetric == "" {
		cfg.RequestsMetric = "revision_request_count"
	}
	if cfg.LatencyMetric == "" {
		cfg.LatencyMetric = "revision_request_latencies_bucket"
	}
	if cfg.ReadyTimeout == 0 {
		cfg.ReadyTimeout = 20 * time.Minute
	}
	if cfg.QuotaCPU == "" {
		cfg.QuotaCPU, cfg.QuotaMemory = "8", "16Gi"
	}
	return &ServingService{repo: repo, plane: plane, data: data, store: store, metrics: metrics, cfg: cfg}
}

// ServiceName is a model's InferenceService name in an environment.
func ServiceName(model, env string) string {
	if env == domain.EnvStaging {
		return model + "-staging"
	}
	return model
}

// EndpointHost is the public hostname of a deployment.
func (s *ServingService) EndpointHost(dataNS, service string) string {
	return fmt.Sprintf("%s.%s.%s", service, domain.TenantKey(dataNS), s.cfg.Domain)
}

func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func endpointSecret(service string) string { return "endpoint-" + service }

// DeployTarget is one deployment request.
type DeployTarget struct {
	Model   *domain.MLModel
	Version *domain.MLModelVersion
	DataNS  string
	Env     string
	Spec    domain.DeploySpec
	RunUID  string
	// Canary splits traffic (CanaryPercent to the new version); false
	// replaces the serving version outright.
	Canary bool
}

// Apply ensures the namespace, the InferenceService (pointing at the
// version) and the public endpoint, and records the deployment. It
// returns the deployment; readiness is checked with Ready.
func (s *ServingService) Apply(ctx context.Context, t DeployTarget) (*domain.MLDeployment, error) {
	if !s.cfg.Enabled() {
		return nil, fmt.Errorf("%w: model serving isn't enabled on this installation", domain.ErrNotConfigured)
	}
	serveNS := domain.ServeNamespace(t.DataNS)
	creds, ok, err := s.data.ReadSecret(ctx, t.DataNS, ArtifactSecretName)
	if err != nil || !ok {
		return nil, fmt.Errorf("%w: reading the tenant's storage credentials: %v", domain.ErrUnavailable, err)
	}
	if err := s.plane.EnsureServingNamespace(ctx, ports.ServingNamespaceSpec{
		Name: serveNS, TenantID: t.Model.TenantID,
		QuotaCPU: s.cfg.QuotaCPU, QuotaMemory: s.cfg.QuotaMemory, QuotaGPU: s.cfg.QuotaGPU,
		StorageAccessKey: string(creds["accessKey"]), StorageSecretKey: string(creds["secretKey"]), StorageRegion: s.store.Region(),
		IngressNamespaces: s.cfg.IngressNamespaces,
	}); err != nil {
		return nil, fmt.Errorf("%w: serving namespace: %v", domain.ErrUnavailable, err)
	}

	service := ServiceName(t.Model.Name, t.Env)
	dep, err := s.repo.GetDeployment(ctx, t.Model.ID, t.Env)
	if err != nil {
		return nil, err
	}
	if dep == nil {
		dep = &domain.MLDeployment{ModelID: t.Model.ID, TenantID: t.Model.TenantID, Env: t.Env, Namespace: serveNS, Service: service}
	}
	token, err := s.ensureToken(ctx, serveNS, service, dep)
	if err != nil {
		return nil, err
	}
	if t.Env == domain.EnvStaging {
		// The smoke test reads the staging token from the data namespace.
		if err := s.data.UpsertSecret(ctx, t.DataNS, StagingEndpointSecret(t.Model.Name),
			map[string]string{LabelManagedBy: ManagedByValue, LabelTenantID: t.Model.TenantID},
			map[string][]byte{"KUBEOPERA_STAGING_TOKEN": []byte(token)}); err != nil {
			return nil, fmt.Errorf("%w: staging token: %v", domain.ErrUnavailable, err)
		}
	}

	canary := t.Canary && dep.Version != nil && *dep.Version != t.Version.Version
	isvc := s.inferenceService(serveNS, service, t, canary)
	if err := s.plane.ApplyInferenceService(ctx, isvc); err != nil {
		return nil, fmt.Errorf("%w: applying the InferenceService: %v", domain.ErrUnavailable, err)
	}
	host := s.EndpointHost(t.DataNS, service)
	if err := s.plane.EnsureEndpoint(ctx, ports.Endpoint{
		Namespace: serveNS, Name: service, Host: host,
		UpstreamHost: fmt.Sprintf("%s-predictor.%s.svc.cluster.local", service, serveNS),
		Gateway:      s.cfg.Gateway, TLSSecret: service + "-tls", AuthURL: s.cfg.AuthURL,
		Labels: map[string]string{LabelManagedBy: ManagedByValue, LabelTenantID: t.Model.TenantID, "kubeopera.io/model": t.Model.Name},
	}); err != nil {
		return nil, fmt.Errorf("%w: publishing the endpoint: %v", domain.ErrUnavailable, err)
	}

	v := t.Version.Version
	dep.Host, dep.RunUID, dep.Message = host, t.RunUID, ""
	if canary {
		dep.CanaryVersion, dep.CanaryPercent, dep.Status = &v, canaryPercent(t.Spec), domain.DeployCanary
	} else {
		dep.Version, dep.CanaryVersion, dep.CanaryPercent, dep.Status = &v, nil, 0, domain.DeployProgressing
	}
	if err := s.repo.SaveDeployment(ctx, dep); err != nil {
		return nil, err
	}
	return dep, nil
}

func canaryPercent(d domain.DeploySpec) int {
	if d.CanaryPercent <= 0 {
		return 10
	}
	return d.CanaryPercent
}

// ensureToken keeps a deployment's bearer token: the one in its Secret, or
// a new one. The Secret is the only place the token itself is stored.
func (s *ServingService) ensureToken(ctx context.Context, ns, service string, dep *domain.MLDeployment) (string, error) {
	data, ok, err := s.plane.ReadSecret(ctx, ns, endpointSecret(service))
	if err != nil {
		return "", fmt.Errorf("%w: reading endpoint token: %v", domain.ErrUnavailable, err)
	}
	if ok && len(data["token"]) > 0 {
		dep.TokenHash = tokenHash(string(data["token"]))
		return string(data["token"]), nil
	}
	token := randomToken(32)
	if err := s.plane.UpsertSecret(ctx, ns, endpointSecret(service),
		map[string]string{LabelManagedBy: ManagedByValue, "kubeopera.io/endpoint": service},
		map[string][]byte{"token": []byte(token)}); err != nil {
		return "", fmt.Errorf("%w: writing endpoint token: %v", domain.ErrUnavailable, err)
	}
	dep.TokenHash = tokenHash(token)
	return token, nil
}

// inferenceService is the KServe object for a target.
func (s *ServingService) inferenceService(ns, name string, t DeployTarget, canary bool) map[string]interface{} {
	d := t.Spec
	model := map[string]interface{}{
		"modelFormat": map[string]interface{}{"name": MLServingRuntime(t.Model.Framework)},
		"storageUri":  strings.TrimSuffix(t.Version.URI, "/") + "/model",
	}
	if d.RuntimeVersion != "" {
		model["runtimeVersion"] = d.RuntimeVersion
	}
	if t.Model.Framework == domain.FrameworkHuggingFace {
		model["args"] = []interface{}{"--model_name=" + t.Model.Name}
	}
	if r := compileResources(d.Resources); r != nil {
		model["resources"] = r
	}
	predictor := map[string]interface{}{
		"serviceAccountName": "model-serving",
		"minReplicas":        int64(d.MinReplicas),
		"model":              model,
	}
	if d.MaxReplicas > 0 {
		predictor["maxReplicas"] = int64(d.MaxReplicas)
	}
	if d.Resources.GPU > 0 {
		predictor["tolerations"] = []interface{}{GPUToleration()}
		predictor["nodeSelector"] = GPUNodeSelector()
	}
	if canary {
		predictor["canaryTrafficPercent"] = int64(canaryPercent(d))
	}
	return map[string]interface{}{
		"apiVersion": "serving.kserve.io/v1beta1",
		"kind":       "InferenceService",
		"metadata": map[string]interface{}{
			"name":      name,
			"namespace": ns,
			"labels": map[string]interface{}{
				LabelManagedBy: ManagedByValue, LabelTenantID: t.Model.TenantID,
				"kubeopera.io/model": t.Model.Name, "kubeopera.io/model-version": strconv.Itoa(t.Version.Version),
				// Reachable only through the gateway our Ingress points at.
				"networking.knative.dev/visibility": "cluster-local",
			},
			"annotations": map[string]interface{}{"serving.kserve.io/deploymentMode": "Serverless"},
		},
		"spec": map[string]interface{}{"predictor": predictor},
	}
}

// ServiceState is what Ready reads off an InferenceService.
type ServiceState struct {
	Ready            bool
	Failed           bool
	Message          string
	LatestRevision   string
	PreviousRevision string
}

// State reads a deployment's InferenceService: ready once the latest
// revision is ready and reflects the current spec.
func (s *ServingService) State(ctx context.Context, dep *domain.MLDeployment) (ServiceState, error) {
	obj, err := s.plane.GetInferenceService(ctx, dep.Namespace, dep.Service)
	if err != nil {
		return ServiceState{}, err
	}
	if obj == nil {
		return ServiceState{Failed: true, Message: "the InferenceService is gone"}, nil
	}
	return isvcState(obj), nil
}

func isvcState(obj map[string]interface{}) ServiceState {
	var st ServiceState
	md, _ := obj["metadata"].(map[string]interface{})
	status, _ := obj["status"].(map[string]interface{})
	gen := toInt64(md["generation"])
	observed := toInt64(status["observedGeneration"])
	pred, _ := nested(status, "components", "predictor").(map[string]interface{})
	st.LatestRevision, _ = pred["latestCreatedRevision"].(string)
	st.PreviousRevision, _ = pred["previousRolledoutRevision"].(string)
	latestReady, _ := pred["latestReadyRevision"].(string)
	conds, _ := status["conditions"].([]interface{})
	for _, raw := range conds {
		c, _ := raw.(map[string]interface{})
		if c["type"] != "Ready" {
			continue
		}
		if msg, _ := c["message"].(string); msg != "" {
			st.Message = msg
		}
		if c["status"] == "True" && observed >= gen && st.LatestRevision != "" && latestReady == st.LatestRevision {
			st.Ready = true
		}
		if reason, _ := c["reason"].(string); c["status"] == "False" && strings.Contains(reason, "Failed") {
			st.Failed = true
		}
	}
	return st
}

func nested(m map[string]interface{}, path ...string) interface{} {
	var cur interface{} = m
	for _, p := range path {
		mm, ok := cur.(map[string]interface{})
		if !ok {
			return nil
		}
		cur = mm[p]
	}
	return cur
}

func toInt64(v interface{}) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case float64:
		return int64(n)
	case int:
		return int64(n)
	}
	return 0
}

// Promote sends all traffic to the canary version.
func (s *ServingService) Promote(ctx context.Context, dep *domain.MLDeployment) error {
	if err := s.plane.PatchInferenceService(ctx, dep.Namespace, dep.Service,
		map[string]interface{}{"spec": map[string]interface{}{"predictor": map[string]interface{}{"canaryTrafficPercent": nil}}}); err != nil {
		return fmt.Errorf("%w: promoting: %v", domain.ErrUnavailable, err)
	}
	if dep.CanaryVersion != nil {
		dep.Version = dep.CanaryVersion
	}
	dep.CanaryVersion, dep.CanaryPercent, dep.Status, dep.Message = nil, 0, domain.DeployReady, ""
	return s.repo.SaveDeployment(ctx, dep)
}

// RollbackCanary sends all traffic back to the stable version (KServe
// keeps the previous rolled-out revision serving at canaryTrafficPercent
// 0); the next deploy replaces the failed spec.
func (s *ServingService) RollbackCanary(ctx context.Context, dep *domain.MLDeployment, reason string) error {
	if err := s.plane.PatchInferenceService(ctx, dep.Namespace, dep.Service,
		map[string]interface{}{"spec": map[string]interface{}{"predictor": map[string]interface{}{"canaryTrafficPercent": int64(0)}}}); err != nil {
		return fmt.Errorf("%w: rolling back: %v", domain.ErrUnavailable, err)
	}
	dep.CanaryVersion, dep.CanaryPercent, dep.Status, dep.Message = nil, 0, domain.DeployRolledBack, truncate(reason, 500)
	return s.repo.SaveDeployment(ctx, dep)
}

// CanaryVerdict is the outcome of a canary analysis.
type CanaryVerdict struct {
	Passed    bool     `json:"passed"`
	Requests  float64  `json:"requests"`
	ErrorRate *float64 `json:"error_rate,omitempty"`
	P95Ms     *float64 `json:"p95_ms,omitempty"`
	Reason    string   `json:"reason"`
}

// AnalyzeCanary compares the canary revision's 5xx share and p95 latency
// over the window with the deployment's limits. No traffic is a pass (with
// a note): there's nothing to say the version is worse.
func (s *ServingService) AnalyzeCanary(ctx context.Context, ns, revision string, window time.Duration, d domain.DeploySpec) (CanaryVerdict, error) {
	if s.metrics == nil {
		return CanaryVerdict{Passed: true, Reason: "no metrics source configured -- promoted without analysis"}, nil
	}
	rng := fmt.Sprintf("%dm", int(window.Minutes()+0.5))
	sel := fmt.Sprintf(`namespace_name=%q,revision_name=%q`, ns, revision)
	total, ok, err := s.metrics.Query(ctx, fmt.Sprintf(`sum(increase(%s{%s}[%s]))`, s.cfg.RequestsMetric, sel, rng))
	if err != nil {
		return CanaryVerdict{}, err
	}
	v := CanaryVerdict{Passed: true}
	if !ok || total < 1 {
		v.Reason = "the canary got no traffic during the analysis window"
		return v, nil
	}
	v.Requests = total
	errors, _, err := s.metrics.Query(ctx, fmt.Sprintf(`sum(increase(%s{%s,response_code_class="5xx"}[%s]))`, s.cfg.RequestsMetric, sel, rng))
	if err != nil {
		return CanaryVerdict{}, err
	}
	rate := errors / total
	v.ErrorRate = &rate
	var reasons []string
	maxRate := d.MaxErrorRate
	if maxRate == 0 {
		maxRate = 0.01
	}
	if rate > maxRate {
		v.Passed = false
		reasons = append(reasons, fmt.Sprintf("error rate %.2f%% > %.2f%%", rate*100, maxRate*100))
	}
	if d.MaxP95Ms > 0 {
		p95, ok, err := s.metrics.Query(ctx, fmt.Sprintf(`histogram_quantile(0.95, sum by (le) (rate(%s{%s}[%s])))`, s.cfg.LatencyMetric, sel, rng))
		if err != nil {
			return CanaryVerdict{}, err
		}
		if ok {
			v.P95Ms = &p95
			if p95 > d.MaxP95Ms {
				v.Passed = false
				reasons = append(reasons, fmt.Sprintf("p95 latency %.0fms > %.0fms", p95, d.MaxP95Ms))
			}
		}
	}
	if v.Passed {
		v.Reason = fmt.Sprintf("%.0f requests, error rate %.2f%%", total, rate*100)
		if v.P95Ms != nil {
			v.Reason += fmt.Sprintf(", p95 %.0fms", *v.P95Ms)
		}
	} else {
		v.Reason = strings.Join(reasons, "; ")
	}
	return v, nil
}

// Token returns a deployment's endpoint token (tenant admins).
func (s *ServingService) Token(ctx context.Context, dep *domain.MLDeployment) (string, error) {
	data, ok, err := s.plane.ReadSecret(ctx, dep.Namespace, endpointSecret(dep.Service))
	if err != nil {
		return "", fmt.Errorf("%w: %v", domain.ErrUnavailable, err)
	}
	if !ok {
		return "", fmt.Errorf("%w: the endpoint isn't provisioned yet", domain.ErrConflict)
	}
	return string(data["token"]), nil
}

// Authorize answers ingress-nginx's auth subrequest for a model endpoint:
// the request's host must be a known deployment and its bearer token that
// deployment's.
func (s *ServingService) Authorize(ctx context.Context, host, authorization string) bool {
	token := strings.TrimSpace(strings.TrimPrefix(authorization, "Bearer "))
	host = strings.ToLower(strings.TrimSpace(host))
	if i := strings.IndexByte(host, ':'); i >= 0 {
		host = host[:i]
	}
	if token == "" || host == "" {
		return false
	}
	dep, err := s.repo.DeploymentByHost(ctx, host)
	if err != nil || dep == nil || dep.TokenHash == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(tokenHash(token)), []byte(dep.TokenHash)) == 1
}
