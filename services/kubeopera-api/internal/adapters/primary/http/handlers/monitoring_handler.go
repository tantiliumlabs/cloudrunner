package handlers

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/render"
	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/primary/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/services"
)

// cloudSpaceOwner confirms the caller owns a cloudspace (VClusterHandler asks
// auth-service with the caller's own token).
type cloudSpaceOwner interface {
	verifyCloudSpaceOwnership(authHeader, cloudSpaceID string) (int, *cloudSpaceQuota, error)
	respondUpstreamError(w http.ResponseWriter, upstreamStatus int, err error)
}

// MonitoringHandler serves tenant monitoring data built from named queries.
type MonitoringHandler struct {
	metrics *services.MonitoringMetricsService // nil without Prometheus
	slos    *services.SLOService               // nil when SLOs are off
	logs    *services.TenantLogsService        // nil without Loki
	alerts  *services.AlertService             // nil when alerts are off
	owner   cloudSpaceOwner
	logger  *zap.Logger
}

func NewMonitoringHandler(metrics *services.MonitoringMetricsService, owner *VClusterHandler, logger *zap.Logger) *MonitoringHandler {
	return &MonitoringHandler{metrics: metrics, owner: owner, logger: logger}
}

// WithSLOs serves tenant SLOs.
func (h *MonitoringHandler) WithSLOs(slos *services.SLOService) *MonitoringHandler {
	h.slos = slos
	return h
}

// MetricsEnabled reports whether Prometheus-backed views are served.
func (h *MonitoringHandler) MetricsEnabled() bool { return h != nil && h.metrics != nil }

// APMEnabled reports whether the APM views are served.
func (h *MonitoringHandler) APMEnabled() bool { return h.MetricsEnabled() && h.metrics.APMEnabled() }

// SLOsEnabled reports whether tenant SLOs are served.
func (h *MonitoringHandler) SLOsEnabled() bool { return h != nil && h.slos != nil }

// WithLogs serves tenant log search.
func (h *MonitoringHandler) WithLogs(logs *services.TenantLogsService) *MonitoringHandler {
	h.logs = logs
	return h
}

// LogsEnabled reports whether log search is served.
func (h *MonitoringHandler) LogsEnabled() bool { return h != nil && h.logs != nil }

// authorize checks the caller and their cloudspace; false means it answered.
func (h *MonitoringHandler) authorize(w http.ResponseWriter, r *http.Request) (string, bool) {
	cloudSpaceID := chi.URLParam(r, "cloudSpaceId")
	if middleware.GetUserID(r.Context()) == "" {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return "", false
	}
	if status, _, err := h.owner.verifyCloudSpaceOwnership(r.Header.Get("Authorization"), cloudSpaceID); err != nil {
		h.owner.respondUpstreamError(w, status, err)
		return "", false
	}
	return cloudSpaceID, true
}

// respond writes a service result, mapping the domain errors.
func (h *MonitoringHandler) respond(w http.ResponseWriter, r *http.Request, v interface{}, err error, what string, okStatus int) {
	switch {
	case errors.Is(err, services.ErrInvalidRange):
		render.Status(r, http.StatusBadRequest)
		render.JSON(w, r, map[string]string{"error": "unsupported range"})
	case errors.Is(err, services.ErrSLOInvalid), errors.Is(err, services.ErrLogQueryInvalid), errors.Is(err, services.ErrAlertInvalid):
		render.Status(r, http.StatusBadRequest)
		render.JSON(w, r, map[string]string{"error": err.Error()})
	case errors.Is(err, services.ErrAlertTestTooSoon):
		render.Status(r, http.StatusTooManyRequests)
		render.JSON(w, r, map[string]string{"error": err.Error()})
	case errors.Is(err, services.ErrAlertTestFailed):
		render.Status(r, http.StatusUnprocessableEntity)
		render.JSON(w, r, map[string]string{"error": err.Error()})
	case errors.Is(err, services.ErrSLOExists), errors.Is(err, services.ErrAlertRuleExists):
		render.Status(r, http.StatusConflict)
		render.JSON(w, r, map[string]string{"error": err.Error()})
	case errors.Is(err, services.ErrUnknownEnvironment), errors.Is(err, services.ErrUnknownApp), errors.Is(err, services.ErrSLONotFound), errors.Is(err, services.ErrAlertNotFound):
		render.Status(r, http.StatusNotFound)
		render.JSON(w, r, map[string]string{"error": err.Error()})
	case err != nil:
		h.logger.Error(what+" failed", zap.Error(err), zap.String("cloud_space_id", chi.URLParam(r, "cloudSpaceId")))
		render.Status(r, http.StatusInternalServerError)
		render.JSON(w, r, map[string]string{"error": "Couldn't read " + what})
	case v == nil:
		w.WriteHeader(http.StatusNoContent)
	default:
		if okStatus != http.StatusOK {
			render.Status(r, okStatus)
		}
		render.JSON(w, r, v)
	}
}

// APMServices godoc
// @Summary Request figures for every web app in a cloudspace
// @Description Requests per second, p50/p95/p99, 4xx and 5xx rates and Apdex for each web app, with the previous period and a sparkline. From ingress-nginx; apps need no instrumentation.
// @Tags Monitoring
// @Security BearerAuth
// @Produce json
// @Param cloudSpaceId path string true "Cloudspace ID"
// @Param range query string false "1h, 6h, 24h (default) or 7d"
// @Param environment query string false "An environment's host namespace"
// @Success 200 {object} services.APMServicesReport
// @Router /cloudspaces/{cloudSpaceId}/monitoring/apm/services [get]
func (h *MonitoringHandler) APMServices(w http.ResponseWriter, r *http.Request) {
	cloudSpaceID, ok := h.authorize(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	rep, err := h.metrics.APMServices(r.Context(), middleware.GetTenantID(r.Context()), cloudSpaceID, q.Get("environment"), q.Get("range"))
	h.respond(w, r, rep, err, "APM services", http.StatusOK)
}

// APMApp godoc
// @Summary Request figures for one app
// @Description Summary, timeline, routes (address rule paths), status classes and deploys in the period.
// @Tags Monitoring
// @Security BearerAuth
// @Produce json
// @Param cloudSpaceId path string true "Cloudspace ID"
// @Param appId path string true "App ID"
// @Param range query string false "1h, 6h, 24h (default) or 7d"
// @Success 200 {object} services.APMAppReport
// @Router /cloudspaces/{cloudSpaceId}/monitoring/apm/apps/{appId} [get]
func (h *MonitoringHandler) APMApp(w http.ResponseWriter, r *http.Request) {
	cloudSpaceID, ok := h.authorize(w, r)
	if !ok {
		return
	}
	rep, err := h.metrics.APMApp(r.Context(), middleware.GetTenantID(r.Context()), cloudSpaceID, chi.URLParam(r, "appId"), r.URL.Query().Get("range"))
	h.respond(w, r, rep, err, "APM app", http.StatusOK)
}

// Logs godoc
// @Summary Search the logs of a cloudspace's apps
// @Description Newest lines first. Page back with before, or follow with after (both a line's time). Keeps logs for as long as the platform's log store does.
// @Tags Monitoring
// @Security BearerAuth
// @Produce json
// @Param cloudSpaceId path string true "Cloudspace ID"
// @Param environment query string false "An environment's host namespace"
// @Param app query string false "App ID"
// @Param range query string false "15m, 1h (default), 6h, 24h or 3d"
// @Param q query string false "Lines containing this text, ignoring case"
// @Param level query string false "error, or warn for warnings and worse"
// @Param limit query int false "Lines to return, up to 500 (default 200)"
// @Param before query string false "Only lines before this time, in nanoseconds"
// @Param after query string false "Only lines from this time on, in nanoseconds"
// @Success 200 {object} services.LogReport
// @Router /cloudspaces/{cloudSpaceId}/monitoring/logs [get]
func (h *MonitoringHandler) Logs(w http.ResponseWriter, r *http.Request) {
	cloudSpaceID, ok := h.authorize(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	in := services.LogSearch{
		Environment: q.Get("environment"), AppID: q.Get("app"), Range: q.Get("range"), Text: q.Get("q"), Level: q.Get("level"),
	}
	limit, err1 := positiveInt(q.Get("limit"), 31)
	before, err2 := positiveInt(q.Get("before"), 63)
	after, err3 := positiveInt(q.Get("after"), 63)
	if err1 != nil || err2 != nil || err3 != nil {
		render.Status(r, http.StatusBadRequest)
		render.JSON(w, r, map[string]string{"error": "limit, before and after must be whole numbers"})
		return
	}
	in.Limit, in.Before, in.After = int(limit), int64(before), int64(after)
	rep, err := h.logs.Search(r.Context(), middleware.GetTenantID(r.Context()), cloudSpaceID, in)
	if errors.Is(err, services.ErrLogsUnavailable) {
		h.logger.Warn("log search failed", zap.Error(err), zap.String("cloud_space_id", cloudSpaceID))
		err = nil
	}
	h.respond(w, r, rep, err, "logs", http.StatusOK)
}

// positiveInt reads an optional query parameter; empty is 0.
func positiveInt(s string, bits int) (uint64, error) {
	if s == "" {
		return 0, nil
	}
	return strconv.ParseUint(s, 10, bits)
}

// ListSLOs godoc
// @Summary A cloudspace's SLOs with error budget and burn rates
// @Tags Monitoring
// @Security BearerAuth
// @Produce json
// @Param cloudSpaceId path string true "Cloudspace ID"
// @Param environment query string false "An environment's host namespace"
// @Param app query string false "App ID"
// @Success 200 {object} services.SLOList
// @Router /cloudspaces/{cloudSpaceId}/monitoring/slos [get]
func (h *MonitoringHandler) ListSLOs(w http.ResponseWriter, r *http.Request) {
	cloudSpaceID, ok := h.authorize(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	list, err := h.slos.List(r.Context(), middleware.GetTenantID(r.Context()), cloudSpaceID, q.Get("environment"), q.Get("app"))
	h.respond(w, r, list, err, "SLOs", http.StatusOK)
}

// CreateSLO godoc
// @Summary Add an SLO to an app
// @Description kind availability or latency; target 0.9 to 0.9999; window 7, 28 or 30 days; latency_threshold_ms rounds up to the next measured bucket.
// @Tags Monitoring
// @Security BearerAuth
// @Accept json
// @Produce json
// @Param cloudSpaceId path string true "Cloudspace ID"
// @Param body body services.SLOInput true "SLO"
// @Success 201 {object} models.SLO
// @Failure 409 {object} map[string]string "The app already has an SLO of that kind"
// @Router /cloudspaces/{cloudSpaceId}/monitoring/slos [post]
func (h *MonitoringHandler) CreateSLO(w http.ResponseWriter, r *http.Request) {
	cloudSpaceID, ok := h.authorize(w, r)
	if !ok {
		return
	}
	var in services.SLOInput
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil {
		render.Status(r, http.StatusBadRequest)
		render.JSON(w, r, map[string]string{"error": "invalid JSON body"})
		return
	}
	ctx := r.Context()
	slo, err := h.slos.Create(ctx, middleware.GetTenantID(ctx), cloudSpaceID, middleware.GetUserID(ctx), middleware.GetUserEmail(ctx), in)
	h.respond(w, r, slo, err, "SLO", http.StatusCreated)
}

// UpdateSLO godoc
// @Summary Change an SLO's target, window, threshold, source, alert email or enabled
// @Tags Monitoring
// @Security BearerAuth
// @Accept json
// @Produce json
// @Param cloudSpaceId path string true "Cloudspace ID"
// @Param sloId path string true "SLO ID"
// @Param body body services.SLOInput true "Fields to change"
// @Success 200 {object} models.SLO
// @Router /cloudspaces/{cloudSpaceId}/monitoring/slos/{sloId} [put]
func (h *MonitoringHandler) UpdateSLO(w http.ResponseWriter, r *http.Request) {
	cloudSpaceID, ok := h.authorize(w, r)
	if !ok {
		return
	}
	var in services.SLOInput
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil {
		render.Status(r, http.StatusBadRequest)
		render.JSON(w, r, map[string]string{"error": "invalid JSON body"})
		return
	}
	slo, err := h.slos.Update(r.Context(), middleware.GetTenantID(r.Context()), cloudSpaceID, chi.URLParam(r, "sloId"), in)
	h.respond(w, r, slo, err, "SLO", http.StatusOK)
}

// DeleteSLO godoc
// @Summary Delete an SLO and its history
// @Tags Monitoring
// @Security BearerAuth
// @Param cloudSpaceId path string true "Cloudspace ID"
// @Param sloId path string true "SLO ID"
// @Success 204
// @Router /cloudspaces/{cloudSpaceId}/monitoring/slos/{sloId} [delete]
func (h *MonitoringHandler) DeleteSLO(w http.ResponseWriter, r *http.Request) {
	cloudSpaceID, ok := h.authorize(w, r)
	if !ok {
		return
	}
	err := h.slos.Delete(r.Context(), middleware.GetTenantID(r.Context()), cloudSpaceID, chi.URLParam(r, "sloId"))
	h.respond(w, r, nil, err, "SLO", http.StatusNoContent)
}

// SLOHistory godoc
// @Summary An SLO's daily SLI and the error budget left over time
// @Tags Monitoring
// @Security BearerAuth
// @Produce json
// @Param cloudSpaceId path string true "Cloudspace ID"
// @Param sloId path string true "SLO ID"
// @Param range query string false "7d, 30d (default) or 90d"
// @Success 200 {object} services.SLOHistory
// @Router /cloudspaces/{cloudSpaceId}/monitoring/slos/{sloId}/history [get]
func (h *MonitoringHandler) SLOHistory(w http.ResponseWriter, r *http.Request) {
	cloudSpaceID, ok := h.authorize(w, r)
	if !ok {
		return
	}
	hist, err := h.slos.History(r.Context(), middleware.GetTenantID(r.Context()), cloudSpaceID, chi.URLParam(r, "sloId"), r.URL.Query().Get("range"))
	h.respond(w, r, hist, err, "SLO history", http.StatusOK)
}

// Metrics godoc
// @Summary Request latency, traffic, errors and network for a cloudspace
// @Description From ingress-nginx and the kubelet, for the whole cloudspace, one environment or one app. The namespaces are always the cloudspace's own; null values are steps with no data.
// @Tags Monitoring
// @Security BearerAuth
// @Produce json
// @Param cloudSpaceId path string true "Cloudspace ID"
// @Param range query string false "1h, 6h, 24h (default) or 7d"
// @Param environment query string false "An environment's host namespace"
// @Param app query string false "App ID"
// @Success 200 {object} services.MonitoringMetricsReport
// @Failure 400 {object} map[string]string
// @Failure 403 {object} ErrorResponse "Not the cloudspace owner"
// @Failure 404 {object} map[string]string "Unknown environment or app"
// @Router /cloudspaces/{cloudSpaceId}/monitoring/metrics [get]
func (h *MonitoringHandler) Metrics(w http.ResponseWriter, r *http.Request) {
	cloudSpaceID := chi.URLParam(r, "cloudSpaceId")
	if middleware.GetUserID(r.Context()) == "" {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	if status, _, err := h.owner.verifyCloudSpaceOwnership(r.Header.Get("Authorization"), cloudSpaceID); err != nil {
		h.owner.respondUpstreamError(w, status, err)
		return
	}

	q := r.URL.Query()
	rep, err := h.metrics.Metrics(r.Context(), middleware.GetTenantID(r.Context()), cloudSpaceID,
		q.Get("environment"), q.Get("app"), q.Get("range"))
	switch {
	case errors.Is(err, services.ErrInvalidRange):
		render.Status(r, http.StatusBadRequest)
		render.JSON(w, r, map[string]string{"error": "range must be 1h, 6h, 24h or 7d"})
	case errors.Is(err, services.ErrUnknownEnvironment), errors.Is(err, services.ErrUnknownApp):
		render.Status(r, http.StatusNotFound)
		render.JSON(w, r, map[string]string{"error": err.Error()})
	case err != nil:
		h.logger.Error("monitoring metrics failed", zap.Error(err), zap.String("cloud_space_id", cloudSpaceID))
		render.Status(r, http.StatusInternalServerError)
		render.JSON(w, r, map[string]string{"error": "Couldn't read monitoring metrics"})
	default:
		render.JSON(w, r, rep)
	}
}
