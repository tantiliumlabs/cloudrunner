package handler

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/security-api/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/security-api/internal/core/services"

	"github.com/go-chi/chi/v5"
)

// maxWindowDuration caps the ?window parameter to 1 year to prevent runaway queries.
const maxWindowDuration = 365 * 24 * time.Hour

// clusterIDRegexp accepts alphanumeric, hyphens, and underscores, 1–255 chars.
var clusterIDRegexp = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,255}$`)

type HTTPHandler struct {
	service *services.SecurityService
}

func NewHTTPHandler(service *services.SecurityService) *HTTPHandler {
	return &HTTPHandler{service: service}
}

// RegisterRoutes serves posture under /api/v1 to the callers auth allows
// (see AuthConfig).
func RegisterRoutes(router chi.Router, service *services.SecurityService, auth *AuthConfig, opts ...RouteOption) {
	handler := NewHTTPHandler(service)
	var o routeOptions
	for _, opt := range opts {
		opt(&o)
	}
	scanners := &scannerHandler{service: o.scanners}

	router.Get("/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/swagger/index.html", http.StatusFound)
	})
	router.Get("/health", handler.HealthCheck)

	router.Route("/api/v1", func(r chi.Router) {
		r.Use(requireCaller(auth))
		r.Get("/posture/latest", handler.GetLatestPosture)
		r.Get("/posture/history", handler.GetHistoricalPosture)
		r.Get("/posture/trend", handler.GetPostureTrend)
		r.Get("/posture/summary", handler.GetDashboardSummary)
		r.Get("/posture/vulnerabilities", handler.GetVulnerabilities)
		r.Get("/posture/compliance", handler.GetCompliance)
		r.Get("/posture/rbac", handler.GetRBAC)
		r.Get("/posture/recommendations", handler.GetRecommendations)
		r.Get("/posture/risks", handler.GetRiskPriorities)

		r.Get("/scanners", scanners.status)
		r.Put("/scanners/schedule", scanners.updateSchedule)
		r.Post("/scanners/start", scanners.start)
		r.Post("/scanners/stop", scanners.stop)
	})
}

// HealthCheck godoc
// @Summary Health check
// @Description Returns service health status
// @Tags health
// @Produce json
// @Success 200 {object} map[string]string
// @Router /health [get]
func (h *HTTPHandler) HealthCheck(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(map[string]string{"status": "healthy"}); err != nil {
		slog.Error("health check encode failed", "error", err)
	}
}

// GetLatestPosture godoc
// @Summary Get latest security posture report
// @Tags posture
// @Produce json
// @Param clusterId query string false "Cluster ID"
// @Param X-Cluster-ID header string false "Cluster ID"
// @Success 200 {object} domain.SecurityPostureReport
// @Failure 400 {string} string
// @Failure 404 {string} string
// @Router /api/v1/posture/latest [get]
func (h *HTTPHandler) GetLatestPosture(w http.ResponseWriter, r *http.Request) {
	clusterID, ok := extractValidClusterID(w, r)
	if !ok {
		return
	}

	report, err := h.service.GetLatest(r.Context(), clusterID)
	if err != nil {
		http.Error(w, "report not found", http.StatusNotFound)
		return
	}

	respondJSON(w, report)
}

// GetHistoricalPosture godoc
// @Summary Get historical posture reports
// @Tags posture
// @Produce json
// @Param clusterId query string false "Cluster ID"
// @Param startTime query string false "Start time RFC3339"
// @Param endTime query string false "End time RFC3339"
// @Param limit query int false "Max results"
// @Success 200 {array} domain.SecurityPostureReport
// @Failure 400 {string} string
// @Failure 500 {string} string
// @Router /api/v1/posture/history [get]
func (h *HTTPHandler) GetHistoricalPosture(w http.ResponseWriter, r *http.Request) {
	clusterID, ok := extractValidClusterID(w, r)
	if !ok {
		return
	}

	start, end, err := parseWindow(r.URL.Query().Get("window"), r.URL.Query().Get("startTime"), r.URL.Query().Get("endTime"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	limit := parseLimit(r.URL.Query().Get("limit"))
	reports, err := h.service.GetHistorical(r.Context(), clusterID, start, end, limit)
	if err != nil {
		slog.Error("failed to retrieve historical reports", "cluster_id", clusterID, "error", err)
		http.Error(w, "failed to retrieve historical reports", http.StatusInternalServerError)
		return
	}

	if c := callerFrom(r.Context()); !c.platform {
		respondJSON(w, domain.HistoryForNamespace(reports, c.namespace))
		return
	}
	respondJSON(w, reports)
}

// GetPostureTrend godoc
// @Summary Get posture trend points
// @Tags posture
// @Produce json
// @Param clusterId query string false "Cluster ID"
// @Param window query string false "Window duration (e.g. 7d, 30d)"
// @Param startTime query string false "Start time RFC3339"
// @Param endTime query string false "End time RFC3339"
// @Success 200 {object} map[string]interface{}
// @Failure 400 {string} string
// @Failure 500 {string} string
// @Router /api/v1/posture/trend [get]
func (h *HTTPHandler) GetPostureTrend(w http.ResponseWriter, r *http.Request) {
	clusterID, ok := extractValidClusterID(w, r)
	if !ok {
		return
	}

	window := r.URL.Query().Get("window")
	start, end, err := parseWindow(window, r.URL.Query().Get("startTime"), r.URL.Query().Get("endTime"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	points, err := h.service.GetTrend(r.Context(), clusterID, start, end)
	if err != nil {
		slog.Error("failed to retrieve trend data", "cluster_id", clusterID, "error", err)
		http.Error(w, "failed to retrieve trend data", http.StatusInternalServerError)
		return
	}

	respondJSON(w, map[string]interface{}{
		"clusterId": clusterID,
		"window":    windowOrDefault(window),
		"startTime": start.Format(time.RFC3339),
		"endTime":   end.Format(time.RFC3339),
		"points":    points,
	})
}

// GetDashboardSummary godoc
// @Summary Get security dashboard summary
// @Tags summary
// @Produce json
// @Param clusterId query string false "Cluster ID"
// @Success 200 {object} domain.DashboardSummary
// @Failure 400 {string} string
// @Failure 500 {string} string
// @Router /api/v1/posture/summary [get]
func (h *HTTPHandler) GetDashboardSummary(w http.ResponseWriter, r *http.Request) {
	clusterID, ok := extractValidClusterID(w, r)
	if !ok {
		return
	}

	summary, err := h.service.GetSummary(r.Context(), clusterID)
	if err != nil {
		slog.Error("failed to retrieve dashboard summary", "cluster_id", clusterID, "error", err)
		http.Error(w, "failed to retrieve dashboard summary", http.StatusInternalServerError)
		return
	}

	if c := callerFrom(r.Context()); !c.platform {
		respondJSON(w, domain.SummaryForNamespace(summary, c.namespace))
		return
	}
	respondJSON(w, summary)
}

// GetVulnerabilities godoc
// @Summary Get vulnerability analytics
// @Tags analytics
// @Produce json
// @Param clusterId query string false "Cluster ID"
// @Success 200 {object} domain.VulnerabilitySummary
// @Failure 400 {string} string
// @Failure 500 {string} string
// @Router /api/v1/posture/vulnerabilities [get]
func (h *HTTPHandler) GetVulnerabilities(w http.ResponseWriter, r *http.Request) {
	clusterID, ok := extractValidClusterID(w, r)
	if !ok {
		return
	}

	analytics, err := h.service.GetVulnerabilityAnalytics(r.Context(), clusterID)
	if err != nil {
		slog.Error("failed to retrieve vulnerability analytics", "cluster_id", clusterID, "error", err)
		http.Error(w, "failed to retrieve vulnerability analytics", http.StatusInternalServerError)
		return
	}

	respondJSON(w, analytics)
}

// GetCompliance godoc
// @Summary Get compliance analytics
// @Tags analytics
// @Produce json
// @Param clusterId query string false "Cluster ID"
// @Success 200 {object} domain.ComplianceSummary
// @Failure 400 {string} string
// @Failure 500 {string} string
// @Router /api/v1/posture/compliance [get]
func (h *HTTPHandler) GetCompliance(w http.ResponseWriter, r *http.Request) {
	clusterID, ok := extractValidClusterID(w, r)
	if !ok {
		return
	}

	analytics, err := h.service.GetComplianceAnalytics(r.Context(), clusterID)
	if err != nil {
		slog.Error("failed to retrieve compliance analytics", "cluster_id", clusterID, "error", err)
		http.Error(w, "failed to retrieve compliance analytics", http.StatusInternalServerError)
		return
	}

	respondJSON(w, analytics)
}

// GetRBAC godoc
// @Summary Get RBAC analytics
// @Tags analytics
// @Produce json
// @Param clusterId query string false "Cluster ID"
// @Success 200 {object} domain.RBACSummary
// @Failure 400 {string} string
// @Failure 500 {string} string
// @Router /api/v1/posture/rbac [get]
func (h *HTTPHandler) GetRBAC(w http.ResponseWriter, r *http.Request) {
	clusterID, ok := extractValidClusterID(w, r)
	if !ok {
		return
	}

	analytics, err := h.service.GetRBACAnalytics(r.Context(), clusterID)
	if err != nil {
		slog.Error("failed to retrieve RBAC analytics", "cluster_id", clusterID, "error", err)
		http.Error(w, "failed to retrieve RBAC analytics", http.StatusInternalServerError)
		return
	}

	respondJSON(w, analytics)
}

// GetRecommendations godoc
// @Summary Get recommendations
// @Tags recommendations
// @Produce json
// @Param clusterId query string false "Cluster ID"
// @Success 200 {array} domain.Recommendation
// @Failure 400 {string} string
// @Failure 500 {string} string
// @Router /api/v1/posture/recommendations [get]
func (h *HTTPHandler) GetRecommendations(w http.ResponseWriter, r *http.Request) {
	clusterID, ok := extractValidClusterID(w, r)
	if !ok {
		return
	}

	recommendations, err := h.service.GetRecommendations(r.Context(), clusterID)
	if err != nil {
		slog.Error("failed to retrieve recommendations", "cluster_id", clusterID, "error", err)
		http.Error(w, "failed to retrieve recommendations", http.StatusInternalServerError)
		return
	}

	respondJSON(w, recommendations)
}

// GetRiskPriorities godoc
// @Summary Get risk priorities
// @Tags recommendations
// @Produce json
// @Param clusterId query string false "Cluster ID"
// @Success 200 {array} domain.RiskPriority
// @Failure 400 {string} string
// @Failure 500 {string} string
// @Router /api/v1/posture/risks [get]
func (h *HTTPHandler) GetRiskPriorities(w http.ResponseWriter, r *http.Request) {
	clusterID, ok := extractValidClusterID(w, r)
	if !ok {
		return
	}

	priorities, err := h.service.CalculateRiskPriorities(r.Context(), clusterID)
	if err != nil {
		slog.Error("failed to calculate risk priorities", "cluster_id", clusterID, "error", err)
		http.Error(w, "failed to calculate risk priorities", http.StatusInternalServerError)
		return
	}

	respondJSON(w, priorities)
}

// extractValidClusterID reads the cluster ID from the request, validates its
// format, and writes an appropriate error response if invalid.
// Returns the cluster ID and true on success; ("", false) on error.
func extractValidClusterID(w http.ResponseWriter, r *http.Request) (string, bool) {
	clusterID := strings.TrimSpace(r.URL.Query().Get("clusterId"))
	if clusterID == "" {
		clusterID = strings.TrimSpace(r.Header.Get("X-Cluster-ID"))
	}
	if clusterID == "" {
		http.Error(w, "clusterId query param or X-Cluster-ID header required", http.StatusBadRequest)
		return "", false
	}
	if !clusterIDRegexp.MatchString(clusterID) {
		http.Error(w, "clusterId contains invalid characters (allowed: a-z A-Z 0-9 _ -)", http.StatusBadRequest)
		return "", false
	}
	return clusterID, true
}

func parseWindow(window, startTime, endTime string) (time.Time, time.Time, error) {
	end := time.Now().UTC()
	if strings.TrimSpace(endTime) != "" {
		parsedEnd, err := time.Parse(time.RFC3339, endTime)
		if err != nil {
			return time.Time{}, time.Time{}, err
		}
		end = parsedEnd.UTC()
	}

	if strings.TrimSpace(startTime) != "" {
		parsedStart, err := time.Parse(time.RFC3339, startTime)
		if err != nil {
			return time.Time{}, time.Time{}, err
		}
		start := parsedStart.UTC()
		if start.After(end) {
			return time.Time{}, time.Time{}, fmt.Errorf("startTime must be before endTime")
		}
		if end.Sub(start) > maxWindowDuration {
			return time.Time{}, time.Time{}, fmt.Errorf("time range exceeds maximum of 365 days")
		}
		return start, end, nil
	}

	if window == "" {
		window = "30d"
	}

	var dur time.Duration
	if strings.HasSuffix(window, "d") {
		days, err := time.ParseDuration(strings.TrimSuffix(window, "d") + "24h")
		if err != nil {
			return time.Time{}, time.Time{}, err
		}
		dur = days
	} else {
		var err error
		dur, err = time.ParseDuration(window)
		if err != nil {
			return time.Time{}, time.Time{}, err
		}
	}

	if dur > maxWindowDuration {
		return time.Time{}, time.Time{}, fmt.Errorf("window exceeds maximum of 365 days")
	}
	return end.Add(-dur), end, nil
}

func parseLimit(value string) int {
	if strings.TrimSpace(value) == "" {
		return 0
	}
	parsed, err := strconv.Atoi(value)
	if err != nil || parsed < 0 {
		return 0
	}
	return parsed
}

func windowOrDefault(window string) string {
	if window == "" {
		return "30d"
	}
	return window
}

func respondJSON(w http.ResponseWriter, payload interface{}) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(payload); err != nil {
		slog.Error("failed to encode JSON response", "error", err)
	}
}
