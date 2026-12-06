package handlers

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/render"
)

// ClusterEndpoint holds the registered address of a cluster's observability stack.
// Populated from the CLUSTER_REGISTRY env var (JSON array) or the cluster DB.
type ClusterEndpoint struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Region        string `json:"region,omitempty"`
	Provider      string `json:"provider,omitempty"`
	K8sMonitorURL string `json:"k8s_monitor_url"`
}

// federationClient is a shared HTTP client for all fan-out requests.
var federationClient = &http.Client{Timeout: 10 * time.Second}

// loadClusterRegistry returns the list of registered clusters.
// Priority: CLUSTER_REGISTRY env var (JSON array) → hard-coded localhost fallback.
func loadClusterRegistry() []ClusterEndpoint {
	raw := os.Getenv("CLUSTER_REGISTRY")
	if raw != "" {
		var clusters []ClusterEndpoint
		if err := json.Unmarshal([]byte(raw), &clusters); err == nil {
			return clusters
		}
	}
	// Fallback: single local cluster for development
	monitorURL := os.Getenv("K8S_MONITOR_BASE_URL")
	if monitorURL == "" {
		monitorURL = "http://localhost:8085"
	}
	return []ClusterEndpoint{
		{ID: "local", Name: "local-cluster", K8sMonitorURL: monitorURL},
	}
}

// fanOut concurrently GETs `path` from every cluster's k8s-monitor and returns
// a map of cluster ID → raw JSON response (or error string).
func fanOut(path string) map[string]json.RawMessage {
	clusters := loadClusterRegistry()
	results := make(map[string]json.RawMessage, len(clusters))
	var mu sync.Mutex
	var wg sync.WaitGroup

	for _, cl := range clusters {
		cl := cl
		wg.Add(1)
		go func() {
			defer wg.Done()
			url := strings.TrimRight(cl.K8sMonitorURL, "/") + path
			resp, err := federationClient.Get(url)
			var raw json.RawMessage
			if err != nil {
				raw = json.RawMessage(`{"error":"` + err.Error() + `"}`)
			} else {
				defer resp.Body.Close()
				body, readErr := io.ReadAll(resp.Body)
				if readErr != nil || resp.StatusCode >= 400 {
					msg := "upstream error"
					if readErr != nil {
						msg = readErr.Error()
					}
					raw = json.RawMessage(`{"error":"` + msg + `","status":` + itoa(resp.StatusCode) + `}`)
				} else {
					raw = body
				}
			}
			mu.Lock()
			results[cl.ID] = raw
			mu.Unlock()
		}()
	}
	wg.Wait()
	return results
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	return string(rune('0' + n/100)) // simplified, only for HTTP codes
}

// ─── Federation endpoints ─────────────────────────────────────────────────────

// FederationHealth returns aggregated cluster health across all registered clusters.
// GET /api/v1/federation/health
func FederationHealth(w http.ResponseWriter, r *http.Request) {
	results := fanOut("/api/health")
	clusters := loadClusterRegistry()

	// Compute aggregate score
	totalScore := 0.0
	counted := 0
	perCluster := make([]map[string]interface{}, 0, len(clusters))
	for _, cl := range clusters {
		raw, ok := results[cl.ID]
		entry := map[string]interface{}{
			"cluster_id":   cl.ID,
			"cluster_name": cl.Name,
			"region":       cl.Region,
			"provider":     cl.Provider,
		}
		if ok {
			var parsed map[string]interface{}
			if err := json.Unmarshal(raw, &parsed); err == nil {
				entry["data"] = parsed
				if hs, ok := parsed["healthScore"].(float64); ok {
					totalScore += hs
					counted++
					entry["health_score"] = hs
				}
			} else {
				entry["raw"] = string(raw)
			}
		}
		perCluster = append(perCluster, entry)
	}

	avgScore := 0.0
	if counted > 0 {
		avgScore = totalScore / float64(counted)
	}

	render.JSON(w, r, map[string]interface{}{
		"federation_health_score": avgScore,
		"cluster_count":           len(clusters),
		"clusters":                perCluster,
		"timestamp":               time.Now().UTC().Format(time.RFC3339),
	})
}

// FederationCost returns aggregated cost breakdown across all registered clusters.
// GET /api/v1/federation/cost
func FederationCost(w http.ResponseWriter, r *http.Request) {
	results := fanOut("/api/cost")
	clusters := loadClusterRegistry()

	totalCostPerHour := 0.0
	perCluster := make([]map[string]interface{}, 0, len(clusters))
	for _, cl := range clusters {
		raw, ok := results[cl.ID]
		entry := map[string]interface{}{
			"cluster_id":   cl.ID,
			"cluster_name": cl.Name,
		}
		if ok {
			var parsed map[string]interface{}
			if err := json.Unmarshal(raw, &parsed); err == nil {
				entry["data"] = parsed
				for _, key := range []string{"totalCostPerHour", "total_cost_per_hour"} {
					if v, ok := parsed[key].(float64); ok {
						totalCostPerHour += v
						entry["cost_per_hour"] = v
						break
					}
				}
			} else {
				entry["raw"] = string(raw)
			}
		}
		perCluster = append(perCluster, entry)
	}

	render.JSON(w, r, map[string]interface{}{
		"total_cost_per_hour":  totalCostPerHour,
		"total_cost_per_month": totalCostPerHour * 24 * 30,
		"cluster_count":        len(clusters),
		"clusters":             perCluster,
		"timestamp":            time.Now().UTC().Format(time.RFC3339),
	})
}

// FederationAnomalies returns all anomaly events across all registered clusters.
// GET /api/v1/federation/anomalies
func FederationAnomalies(w http.ResponseWriter, r *http.Request) {
	results := fanOut("/api/anomalies")
	clusters := loadClusterRegistry()

	type anomalyEntry struct {
		ClusterID   string      `json:"cluster_id"`
		ClusterName string      `json:"cluster_name"`
		Anomalies   interface{} `json:"anomalies"`
	}
	allAnomalies := make([]anomalyEntry, 0, len(clusters))
	totalCount := 0

	for _, cl := range clusters {
		raw, ok := results[cl.ID]
		entry := anomalyEntry{ClusterID: cl.ID, ClusterName: cl.Name}
		if ok {
			var parsed interface{}
			if err := json.Unmarshal(raw, &parsed); err == nil {
				entry.Anomalies = parsed
				// Try to count anomalies
				if m, ok := parsed.(map[string]interface{}); ok {
					if items, ok := m["anomalies"].([]interface{}); ok {
						totalCount += len(items)
					}
				} else if arr, ok := parsed.([]interface{}); ok {
					totalCount += len(arr)
				}
			}
		}
		allAnomalies = append(allAnomalies, entry)
	}

	render.JSON(w, r, map[string]interface{}{
		"total_anomaly_count": totalCount,
		"cluster_count":       len(clusters),
		"clusters":            allAnomalies,
		"timestamp":           time.Now().UTC().Format(time.RFC3339),
	})
}

// FederationOptimizer returns optimization recommendations aggregated across all clusters.
// GET /api/v1/federation/optimizer
func FederationOptimizer(w http.ResponseWriter, r *http.Request) {
	results := fanOut("/api/optimizer")
	clusters := loadClusterRegistry()

	perCluster := make([]map[string]interface{}, 0, len(clusters))
	for _, cl := range clusters {
		raw, ok := results[cl.ID]
		entry := map[string]interface{}{"cluster_id": cl.ID, "cluster_name": cl.Name}
		if ok {
			var parsed interface{}
			if err := json.Unmarshal(raw, &parsed); err == nil {
				entry["data"] = parsed
			} else {
				entry["raw"] = string(raw)
			}
		}
		perCluster = append(perCluster, entry)
	}

	render.JSON(w, r, map[string]interface{}{
		"cluster_count": len(clusters),
		"clusters":      perCluster,
		"timestamp":     time.Now().UTC().Format(time.RFC3339),
	})
}

// FederationOverview is the single-call endpoint for the multi-cluster dashboard.
// GET /api/v1/federation/overview
// Concurrently fetches health, cost, and anomalies from all clusters.
func FederationOverview(w http.ResponseWriter, r *http.Request) {
	var (
		healthResults  map[string]json.RawMessage
		costResults    map[string]json.RawMessage
		anomalyResults map[string]json.RawMessage
		wg             sync.WaitGroup
	)
	wg.Add(3)
	go func() { defer wg.Done(); healthResults = fanOut("/api/health") }()
	go func() { defer wg.Done(); costResults = fanOut("/api/cost") }()
	go func() { defer wg.Done(); anomalyResults = fanOut("/api/anomalies") }()
	wg.Wait()

	clusters := loadClusterRegistry()
	summary := make([]map[string]interface{}, 0, len(clusters))
	totalCost := 0.0
	totalHealthScore := 0.0
	scoredClusters := 0

	for _, cl := range clusters {
		entry := map[string]interface{}{
			"cluster_id":   cl.ID,
			"cluster_name": cl.Name,
			"region":       cl.Region,
			"provider":     cl.Provider,
		}

		if raw, ok := healthResults[cl.ID]; ok {
			var h map[string]interface{}
			if json.Unmarshal(raw, &h) == nil {
				if hs, ok := h["healthScore"].(float64); ok {
					entry["health_score"] = hs
					totalHealthScore += hs
					scoredClusters++
				}
				for _, key := range []string{"nodeCount", "node_count"} {
					if v, ok := h[key]; ok {
						entry["node_count"] = v
						break
					}
				}
			}
		}

		if raw, ok := costResults[cl.ID]; ok {
			var c map[string]interface{}
			if json.Unmarshal(raw, &c) == nil {
				for _, key := range []string{"totalCostPerHour", "total_cost_per_hour"} {
					if v, ok := c[key].(float64); ok {
						entry["cost_per_hour"] = v
						totalCost += v
						break
					}
				}
			}
		}

		if raw, ok := anomalyResults[cl.ID]; ok {
			var a interface{}
			if json.Unmarshal(raw, &a) == nil {
				anomalyCount := 0
				if m, ok := a.(map[string]interface{}); ok {
					if items, ok := m["anomalies"].([]interface{}); ok {
						anomalyCount = len(items)
					}
				} else if arr, ok := a.([]interface{}); ok {
					anomalyCount = len(arr)
				}
				entry["anomaly_count"] = anomalyCount
			}
		}

		summary = append(summary, entry)
	}

	avgHealth := 0.0
	if scoredClusters > 0 {
		avgHealth = totalHealthScore / float64(scoredClusters)
	}

	slog.Info("federation overview", "clusters", len(clusters), "avg_health", avgHealth, "total_cost_hr", totalCost)

	render.JSON(w, r, map[string]interface{}{
		"aggregate": map[string]interface{}{
			"cluster_count":        len(clusters),
			"avg_health_score":     avgHealth,
			"total_cost_per_hour":  totalCost,
			"total_cost_per_month": totalCost * 24 * 30,
		},
		"clusters":  summary,
		"timestamp": time.Now().UTC().Format(time.RFC3339),
	})
}
