package tools

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"time"

	svcauth "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/adapters/auth"
)

var httpClient = &http.Client{Timeout: 15 * time.Second}

type ServiceURLs struct {
	K8sMonitor          string
	SecurityAPI         string
	CicdGateway         string
	KubeOperaAPI        string
	AnomalyDetector     string
	PredictiveScaler    string
	IncidentManager     string
	ObservabilityAgent  string
	AnalysisAgent       string
	ActionAgent         string
	FeedbackAgent       string
	RecommendationAgent string
	NodesManager        string
	LogGateway          string
	SloManager          string
	ApmGateway          string
	TracingGateway      string
	RcaEngine           string
	KubeOperaAI         string
	AppAdvisor          string
	K8sOptimizer        string

	// API keys for downstream services whose apiKeyAuth middleware is
	// actually enforced (i.e. has a provisioned API_KEY). Empty means no
	// key is sent, matching those services' fail-open-when-unset behavior.
	CicdGatewayKey string

	// tokenIssuer mints short-lived JWTs for the downstream services that
	// require RequireAuth/JWTMiddleware (action-agent-srv, kubeopera-api,
	// anomaly-detector, slo-manager, incident-manager, nodes-manager).
	tokenIssuer *svcauth.ServiceTokenIssuer
}

// ServiceToken mints a fresh bearer token for calling a JWT-protected
// downstream service. Returns svcauth.ErrNoServiceSecret if
// AUTH_JWT_ACCESS_SECRET isn't configured, so callers can surface a clear
// error instead of letting the call 401 unexplained.
func (u *ServiceURLs) ServiceToken() (string, error) {
	return u.tokenIssuer.Mint()
}

func NewServiceURLs() *ServiceURLs {
	return &ServiceURLs{
		K8sMonitor:          envOrDefault("K8S_MONITOR_BASE_URL", "http://localhost:8085"),
		SecurityAPI:         envOrDefault("SECURITY_API_BASE_URL", "http://localhost:8086"),
		CicdGateway:         envOrDefault("CICD_GATEWAY_BASE_URL", "http://localhost:8087"),
		KubeOperaAPI:        envOrDefault("KUBEOPERA_API_BASE_URL", "http://localhost:8080"),
		AnomalyDetector:     envOrDefault("ANOMALY_DETECTOR_BASE_URL", "http://localhost:8088"),
		PredictiveScaler:    envOrDefault("PREDICTIVE_SCALER_BASE_URL", "http://localhost:8089"),
		IncidentManager:     envOrDefault("INCIDENT_MANAGER_BASE_URL", "http://localhost:8090"),
		ObservabilityAgent:  envOrDefault("OBSERVABILITY_AGENT_SRV_BASE_URL", "http://localhost:8092"),
		AnalysisAgent:       envOrDefault("ANALYSIS_AGENT_SRV_BASE_URL", "http://localhost:8093"),
		ActionAgent:         envOrDefault("ACTION_AGENT_SRV_BASE_URL", "http://localhost:8094"),
		FeedbackAgent:       envOrDefault("FEEDBACK_AGENT_SRV_BASE_URL", "http://localhost:8095"),
		RecommendationAgent: envOrDefault("RECOMMENDATION_AGENT_SRV_BASE_URL", "http://localhost:8096"),
		NodesManager:        envOrDefault("NODES_MANAGER_BASE_URL", "http://localhost:8098"),
		LogGateway:          envOrDefault("LOG_GATEWAY_BASE_URL", "http://localhost:8099"),
		SloManager:          envOrDefault("SLO_MANAGER_BASE_URL", "http://localhost:8100"),
		ApmGateway:          envOrDefault("APM_GATEWAY_BASE_URL", "http://localhost:8101"),
		TracingGateway:      envOrDefault("TRACING_GATEWAY_BASE_URL", "http://localhost:8102"),
		RcaEngine:           envOrDefault("RCA_ENGINE_BASE_URL", "http://localhost:8103"),
		KubeOperaAI:         envOrDefault("KUBEOPERA_AI_BASE_URL", "http://localhost:8104"),
		AppAdvisor:          envOrDefault("APP_ADVISOR_BASE_URL", "http://localhost:8105"),
		K8sOptimizer:        envOrDefault("K8S_OPTIMIZER_BASE_URL", "http://localhost:8106"),

		CicdGatewayKey: os.Getenv("CICD_GATEWAY_API_KEY"),

		tokenIssuer: svcauth.NewServiceTokenIssuer(os.Getenv("AUTH_JWT_ACCESS_SECRET")),
	}
}

func envOrDefault(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func fetchJSON(url string) ([]byte, error) {
	return fetchJSONWithKey(url, "")
}

func fetchJSONWithKey(url, apiKey string) ([]byte, error) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", url, err)
	}
	if apiKey != "" {
		req.Header.Set("X-Api-Key", apiKey)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("GET %s: status %d", url, resp.StatusCode)
	}
	return io.ReadAll(resp.Body)
}

func postJSONWithKey(url, apiKey string, body []byte) ([]byte, error) {
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("POST %s: %w", url, err)
	}
	req.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		req.Header.Set("X-Api-Key", apiKey)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("POST %s: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("POST %s: status %d", url, resp.StatusCode)
	}
	return io.ReadAll(resp.Body)
}

func fetchJSONWithBearer(url, token string) ([]byte, error) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", url, err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("GET %s: status %d", url, resp.StatusCode)
	}
	return io.ReadAll(resp.Body)
}

func postJSONWithBearer(url, token string, body []byte) ([]byte, error) {
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("POST %s: %w", url, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("POST %s: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("POST %s: status %d", url, resp.StatusCode)
	}
	return io.ReadAll(resp.Body)
}

// buildQuery encodes non-empty params as a query string. Values come from
// the model, so they must be escaped: an unescaped "high&cluster_id=x" would
// smuggle a second cluster_id past tenant injection.
func buildQuery(params map[string]string) string {
	v := url.Values{}
	for k, val := range params {
		if val != "" {
			v.Set(k, val)
		}
	}
	if len(v) == 0 {
		return ""
	}
	return "?" + v.Encode()
}
