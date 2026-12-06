package discovery

import (
	"strings"

	"github.com/tantiliumlabs/cloudrunner/agents/app-advisor-srv/internal/core/domain"
)

// HeuristicClassifier classifies workloads into domain types using rule-based signals.
// When confidence is below 0.8, the caller should fall back to Claude classification.
type HeuristicClassifier struct{}

// Classify returns (domainType, confidence, classifiedBy).
func (h *HeuristicClassifier) Classify(app *domain.DiscoveredApp) (domain.DomainType, float32, string) {
	// Annotation takes absolute priority.
	if dt, ok := app.Annotations["kubeopera.io/domain-type"]; ok && dt != "" {
		return domain.DomainType(dt), 1.0, "annotation"
	}

	// Image-based signals.
	image := strings.ToLower(app.Image)
	switch {
	case containsAny(image, "pytorch", "tensorflow", "cuda", "nvidia/cuda", "transformers", "huggingface"):
		return domain.DomainMLTraining, 0.95, "heuristic"
	case containsAny(image, "spark", "flink", "airflow", "dagster", "prefect"):
		return domain.DomainDataPipeline, 0.90, "heuristic"
	}

	// Env var key signals (names only — never values).
	envKeys := strings.Join(app.EnvVarKeys, " ")
	switch {
	case containsAny(envKeys, "STRIPE", "PAYPAL", "SHOPIFY", "CART_", "ORDER_", "PAYMENT_", "CHECKOUT"):
		return domain.DomainEcommerce, 0.95, "heuristic"
	case containsAny(envKeys, "KAFKA_BOOTSTRAP", "KAFKA_BROKERS", "RABBITMQ", "SPARK_MASTER", "FLINK_", "AIRFLOW_"):
		return domain.DomainDataPipeline, 0.90, "heuristic"
	case containsAny(envKeys, "JWT_SECRET", "OAUTH_", "OIDC_", "SSO_", "AUTH_SECRET", "IDENTITY_"):
		return domain.DomainAuth, 0.88, "heuristic"
	}

	// Name / label signals.
	nameAndLabels := strings.ToLower(app.Name + " " + labelsString(app.Labels))
	switch {
	case containsAny(nameAndLabels, "auth", "oauth", "sso", "oidc", "identity", "keycloak"):
		return domain.DomainAuth, 0.85, "heuristic"
	case containsAny(nameAndLabels, "analytics", "reporting", "dashboard", "bi-", "metabase", "superset"):
		return domain.DomainAnalytics, 0.82, "heuristic"
	}

	// Kind-based signals.
	switch app.Kind {
	case "Job", "CronJob":
		return domain.DomainDataPipeline, 0.80, "heuristic"
	}

	// Port-based signal: web API pattern (no PVC, multiple replicas, HTTP port).
	if !app.HasPVC && app.Replicas > 1 && hasWebPort(app.ServicePorts) {
		return domain.DomainAPIService, 0.70, "heuristic"
	}

	return domain.DomainGeneric, 0.50, "heuristic"
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, strings.ToLower(sub)) {
			return true
		}
	}
	return false
}

func labelsString(labels map[string]string) string {
	var parts []string
	for k, v := range labels {
		parts = append(parts, k+"="+v)
	}
	return strings.Join(parts, " ")
}

func hasWebPort(ports []int32) bool {
	for _, p := range ports {
		if p == 80 || p == 443 || p == 8080 || p == 8443 || p == 3000 || p == 5000 {
			return true
		}
	}
	return false
}
