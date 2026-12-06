package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/security-collector/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/security-collector/internal/core/services"

	"github.com/go-chi/chi/v5"
)

// maxBodyBytes caps ingest request bodies at 10 MiB to prevent OOM attacks.
const maxBodyBytes int64 = 10 * 1024 * 1024

// clusterIDRegexp accepts alphanumeric, hyphens, and underscores, 1–255 chars.
var clusterIDRegexp = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,255}$`)

type HTTPHandler struct {
	service *services.CollectorService
}

func NewHTTPHandler(service *services.CollectorService) *HTTPHandler {
	return &HTTPHandler{service: service}
}

type TrendResponse struct {
	ClusterID string                   `json:"clusterId"`
	Window    string                   `json:"window"`
	StartTime string                   `json:"startTime"`
	EndTime   string                   `json:"endTime"`
	Points    []domain.ScoreTrendPoint `json:"points"`
}

type AcceptedResponse struct {
	Status string `json:"status"`
}

func RegisterRoutes(router chi.Router, service *services.CollectorService) {
	handler := NewHTTPHandler(service)

	// Health endpoints are unauthenticated — used by Kubernetes liveness probes.
	router.Get("/health", handler.HealthCheck)
	router.Get("/healthz", handler.HealthCheck)

	// All data endpoints require a valid API key.
	router.Group(func(r chi.Router) {
		r.Use(apiKeyAuth)
		r.Get("/api/v1/posture/latest", handler.GetLatestPosture)
		r.Get("/api/v1/posture/trend", handler.GetPostureTrend)
		r.Post("/api/v1/ingest/trivy", handler.IngestTrivyReport)
		r.Post("/api/v1/ingest/kyverno", handler.IngestKyvernoReport)
		r.Post("/api/v1/ingest/falco", handler.IngestFalcoEvent)
		r.Post("/api/v1/ingest/kubebench", handler.IngestKubeBenchReport)
		r.Post("/api/v1/ingest/{reportType}", handler.IngestGenericReport)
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
// @Description Returns the most recent posture report for a cluster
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

	report, err := h.service.GetLatestPostureReport(r.Context(), clusterID)
	if err != nil {
		http.Error(w, "report not found", http.StatusNotFound)
		return
	}

	respondJSON(w, report)
}

// GetPostureTrend godoc
// @Summary Get posture score trend
// @Description Returns posture score trend points over a time window
// @Tags posture
// @Produce json
// @Param clusterId query string false "Cluster ID"
// @Param X-Cluster-ID header string false "Cluster ID"
// @Param window query string false "Window duration (e.g. 24h, 7d)"
// @Param startTime query string false "Start time RFC3339"
// @Param endTime query string false "End time RFC3339"
// @Success 200 {object} TrendResponse
// @Failure 400 {string} string
// @Failure 500 {string} string
// @Router /api/v1/posture/trend [get]
func (h *HTTPHandler) GetPostureTrend(w http.ResponseWriter, r *http.Request) {
	clusterID, ok := extractValidClusterID(w, r)
	if !ok {
		return
	}

	window := r.URL.Query().Get("window")
	startTime := r.URL.Query().Get("startTime")
	endTime := r.URL.Query().Get("endTime")
	start, end, err := parseWindow(window, startTime, endTime)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	points, err := h.service.GetPostureTrend(r.Context(), clusterID, start, end)
	if err != nil {
		http.Error(w, "failed to retrieve trend data", http.StatusInternalServerError)
		return
	}

	respondJSON(w, TrendResponse{
		ClusterID: clusterID,
		Window:    windowOrDefault(window),
		StartTime: start.Format(time.RFC3339),
		EndTime:   end.Format(time.RFC3339),
		Points:    points,
	})
}

// IngestTrivyReport godoc
// @Summary Ingest Trivy vulnerability report
// @Tags ingest
// @Accept json
// @Produce json
// @Param X-Cluster-ID header string true "Cluster ID"
// @Param body body domain.TrivyReport true "Trivy report"
// @Success 202 {object} AcceptedResponse
// @Failure 400 {string} string
// @Failure 500 {string} string
// @Router /api/v1/ingest/trivy [post]
func (h *HTTPHandler) IngestTrivyReport(w http.ResponseWriter, r *http.Request) {
	clusterID, ok := requireClusterIDHeader(w, r)
	if !ok {
		return
	}

	body, ok := readLimitedBody(w, r)
	if !ok {
		return
	}

	if err := h.service.IngestTrivyReport(r.Context(), clusterID, body); err != nil {
		slog.Error("failed to ingest trivy report", "cluster_id", clusterID, "error", err)
		http.Error(w, "failed to ingest report", http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusAccepted)
	respondJSON(w, map[string]string{"status": "accepted"})
}

// IngestKyvernoReport godoc
// @Summary Ingest Kyverno policy report
// @Tags ingest
// @Accept json
// @Produce json
// @Param X-Cluster-ID header string true "Cluster ID"
// @Param body body domain.KyvernoReport true "Kyverno report"
// @Success 202 {object} AcceptedResponse
// @Failure 400 {string} string
// @Failure 500 {string} string
// @Router /api/v1/ingest/kyverno [post]
func (h *HTTPHandler) IngestKyvernoReport(w http.ResponseWriter, r *http.Request) {
	clusterID, ok := requireClusterIDHeader(w, r)
	if !ok {
		return
	}

	body, ok := readLimitedBody(w, r)
	if !ok {
		return
	}

	if err := h.service.IngestKyvernoReport(r.Context(), clusterID, body); err != nil {
		slog.Error("failed to ingest kyverno report", "cluster_id", clusterID, "error", err)
		http.Error(w, "failed to ingest report", http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusAccepted)
	respondJSON(w, map[string]string{"status": "accepted"})
}

// IngestFalcoEvent godoc
// @Summary Ingest Falco runtime event
// @Tags ingest
// @Accept json
// @Produce json
// @Param X-Cluster-ID header string true "Cluster ID"
// @Param body body domain.FalcoEvent true "Falco event"
// @Success 202 {object} AcceptedResponse
// @Failure 400 {string} string
// @Failure 500 {string} string
// @Router /api/v1/ingest/falco [post]
func (h *HTTPHandler) IngestFalcoEvent(w http.ResponseWriter, r *http.Request) {
	clusterID, ok := requireClusterIDHeader(w, r)
	if !ok {
		return
	}

	body, ok := readLimitedBody(w, r)
	if !ok {
		return
	}

	if err := h.service.IngestFalcoEvent(r.Context(), clusterID, body); err != nil {
		slog.Error("failed to ingest falco event", "cluster_id", clusterID, "error", err)
		http.Error(w, "failed to ingest event", http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusAccepted)
	respondJSON(w, map[string]string{"status": "accepted"})
}

// IngestKubeBenchReport godoc
// @Summary Ingest KubeBench report
// @Tags ingest
// @Accept json
// @Produce json
// @Param X-Cluster-ID header string true "Cluster ID"
// @Param body body domain.KubeBenchReport true "KubeBench report"
// @Success 202 {object} AcceptedResponse
// @Failure 400 {string} string
// @Failure 500 {string} string
// @Router /api/v1/ingest/kubebench [post]
func (h *HTTPHandler) IngestKubeBenchReport(w http.ResponseWriter, r *http.Request) {
	clusterID, ok := requireClusterIDHeader(w, r)
	if !ok {
		return
	}

	body, ok := readLimitedBody(w, r)
	if !ok {
		return
	}

	if err := h.service.IngestKubeBenchReport(r.Context(), clusterID, body); err != nil {
		slog.Error("failed to ingest kube-bench report", "cluster_id", clusterID, "error", err)
		http.Error(w, "failed to ingest report", http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusAccepted)
	respondJSON(w, map[string]string{"status": "accepted"})
}

// IngestGenericReport godoc
// @Summary Ingest generic security report
// @Tags ingest
// @Accept json
// @Produce json
// @Param reportType path string true "Report type"
// @Param X-Cluster-ID header string true "Cluster ID"
// @Param body body map[string]interface{} true "Report payload"
// @Success 202 {object} AcceptedResponse
// @Failure 400 {string} string
// @Failure 500 {string} string
// @Router /api/v1/ingest/{reportType} [post]
func (h *HTTPHandler) IngestGenericReport(w http.ResponseWriter, r *http.Request) {
	reportType := chi.URLParam(r, "reportType")

	clusterID, ok := requireClusterIDHeader(w, r)
	if !ok {
		return
	}

	body, ok := readLimitedBody(w, r)
	if !ok {
		return
	}

	if err := h.service.IngestGenericReport(r.Context(), clusterID, reportType, body); err != nil {
		slog.Error("failed to ingest generic report", "cluster_id", clusterID, "report_type", reportType, "error", err)
		http.Error(w, "failed to ingest report", http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusAccepted)
	respondJSON(w, map[string]string{"status": "accepted"})
}

// requireClusterIDHeader reads and validates the X-Cluster-ID header.
// Writes a 400 response and returns ("", false) on failure.
func requireClusterIDHeader(w http.ResponseWriter, r *http.Request) (string, bool) {
	clusterID := strings.TrimSpace(r.Header.Get("X-Cluster-ID"))
	if clusterID == "" {
		http.Error(w, "X-Cluster-ID header required", http.StatusBadRequest)
		return "", false
	}
	if !clusterIDRegexp.MatchString(clusterID) {
		http.Error(w, "X-Cluster-ID contains invalid characters (allowed: a-z A-Z 0-9 _ -)", http.StatusBadRequest)
		return "", false
	}
	return clusterID, true
}

// extractValidClusterID reads the cluster ID from query param or header and validates it.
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

// readLimitedBody reads the request body up to maxBodyBytes.
// Writes the appropriate HTTP error and returns (nil, false) on failure.
func readLimitedBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	defer r.Body.Close()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			http.Error(w, "request body too large (max 10 MiB)", http.StatusRequestEntityTooLarge)
		} else {
			http.Error(w, "failed to read request body", http.StatusBadRequest)
		}
		return nil, false
	}
	return body, true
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
		return start, end, nil
	}

	if window == "" {
		window = "30d"
	}

	if strings.HasSuffix(window, "d") {
		days, err := time.ParseDuration(strings.TrimSuffix(window, "d") + "24h")
		if err != nil {
			return time.Time{}, time.Time{}, err
		}
		return end.Add(-days), end, nil
	}

	duration, err := time.ParseDuration(window)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	return end.Add(-duration), end, nil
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
