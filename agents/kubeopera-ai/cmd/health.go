package main

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// healthyScore is the health score below which issues are published.
const healthyScore = 70

// clusterState gathers what the health check sends to the model. It fails
// when the pods can't be read or there are none: without them the model
// would be asked to judge an empty cluster, and paid to invent an answer.
func (a *Agent) clusterState(ctx context.Context) (string, error) {
	pods, err := a.runKubectl(ctx, "get", "pods", "-n", a.namespace, "-o", "wide")
	if err != nil {
		return "", fmt.Errorf("read pods in %s: %w: %s", a.namespace, err, clip(pods, 300))
	}
	if strings.HasPrefix(pods, "No resources found") {
		return "", fmt.Errorf("no pods in namespace %s: check -namespace", a.namespace)
	}
	// The rest is useful but optional.
	optional := func(args ...string) string {
		out, err := a.runKubectl(ctx, args...)
		if err != nil {
			return "not available"
		}
		return clip(out, 12000)
	}
	return fmt.Sprintf("Kubernetes Cluster State:\n\nNODES:\n%s\n\nPODS in %s:\n%s\n\nWARNING EVENTS:\n%s\n\nRESOURCE USAGE:\n%s",
		optional("get", "nodes", "-o", "wide"),
		a.namespace, clip(pods, 24000),
		optional("get", "events", "-n", a.namespace, "--field-selector", "type=Warning", "--sort-by=.lastTimestamp"),
		optional("top", "pods", "-n", a.namespace)), nil
}

// clip keeps the end of s, which for events is the most recent part.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return "...\n" + strings.ToValidUTF8(s[len(s)-n:], "")
}

// platformSeverity maps the model's severities to the platform's. Only
// "high" and "critical" start an automatic investigation, so a warning is
// recorded but costs nothing more. Anything else isn't published.
func platformSeverity(s string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "critical":
		return "critical", true
	case "high":
		return "high", true
	case "warning", "medium":
		return "medium", true
	}
	return "", false
}

// anomalies turns a health check's issues into k8s.anomalies messages.
func anomalies(h *HealthAnalysis, namespace string) []AnomalyMessage {
	var out []AnomalyMessage
	for _, issue := range h.Issues {
		sev, ok := platformSeverity(issue.Severity)
		if !ok {
			continue
		}
		out = append(out, AnomalyMessage{
			ClusterID: namespace,
			Metric:    "ai_health_score",
			Value:     float64(h.HealthScore),
			Baseline:  healthyScore,
			Severity:  sev,
			Namespace: namespace,
			Resource:  issue.Component,
			Message:   issue.Description,
		})
	}
	return out
}

// issueDedupe keeps a lasting problem from being published on every cycle:
// each one starts an investigation, which is paid for.
type issueDedupe struct {
	every time.Duration
	seen  map[string]time.Time
}

func (d *issueDedupe) key(m AnomalyMessage) string {
	return m.Severity + "/" + strings.ToLower(strings.TrimSpace(m.Resource))
}

func (d *issueDedupe) allow(m AnomalyMessage, now time.Time) bool {
	at, ok := d.seen[d.key(m)]
	return !ok || now.Sub(at) >= d.every
}

func (d *issueDedupe) mark(m AnomalyMessage, now time.Time) {
	for k, at := range d.seen {
		if now.Sub(at) >= d.every {
			delete(d.seen, k)
		}
	}
	if d.seen == nil {
		d.seen = map[string]time.Time{}
	}
	d.seen[d.key(m)] = now
}
