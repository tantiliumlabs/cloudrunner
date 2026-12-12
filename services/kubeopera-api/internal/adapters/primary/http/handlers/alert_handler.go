package handlers

import (
	"encoding/json"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/render"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/primary/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/services"
)

// WithAlerts serves tenant alert rules and channels.
func (h *MonitoringHandler) WithAlerts(alerts *services.AlertService) *MonitoringHandler {
	h.alerts = alerts
	return h
}

// AlertsEnabled reports whether alerts are served.
func (h *MonitoringHandler) AlertsEnabled() bool { return h != nil && h.alerts != nil }

// AlertRoutes adds the alert endpoints under a cloudspace.
func (h *MonitoringHandler) AlertRoutes(r chi.Router) {
	r.Get("/monitoring/alerts", h.ListAlerts)
	r.Get("/monitoring/alert-rules", h.ListAlertRules)
	r.Post("/monitoring/alert-rules", h.CreateAlertRule)
	r.Put("/monitoring/alert-rules/{ruleId}", h.UpdateAlertRule)
	r.Delete("/monitoring/alert-rules/{ruleId}", h.DeleteAlertRule)
	r.Get("/monitoring/alert-channels", h.ListAlertChannels)
	r.Post("/monitoring/alert-channels", h.CreateAlertChannel)
	r.Put("/monitoring/alert-channels/{channelId}", h.UpdateAlertChannel)
	r.Delete("/monitoring/alert-channels/{channelId}", h.DeleteAlertChannel)
	r.Post("/monitoring/alert-channels/{channelId}/test", h.TestAlertChannel)
}

// readBody decodes a small JSON body; false means it answered.
func readBody(w http.ResponseWriter, r *http.Request, v interface{}) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(v); err != nil {
		render.Status(r, http.StatusBadRequest)
		render.JSON(w, r, map[string]string{"error": "invalid JSON body"})
		return false
	}
	return true
}

// ListAlerts godoc
// @Summary A cloudspace's alerts: open ones first, then the latest
// @Tags Monitoring
// @Security BearerAuth
// @Produce json
// @Param cloudSpaceId path string true "Cloudspace ID"
// @Success 200 {object} services.AlertList
// @Router /cloudspaces/{cloudSpaceId}/monitoring/alerts [get]
func (h *MonitoringHandler) ListAlerts(w http.ResponseWriter, r *http.Request) {
	cloudSpaceID, ok := h.authorize(w, r)
	if !ok {
		return
	}
	list, err := h.alerts.ListAlerts(r.Context(), middleware.GetTenantID(r.Context()), cloudSpaceID)
	h.respond(w, r, list, err, "alerts", http.StatusOK)
}

// ListAlertRules godoc
// @Summary A cloudspace's alert rules
// @Tags Monitoring
// @Security BearerAuth
// @Produce json
// @Param cloudSpaceId path string true "Cloudspace ID"
// @Success 200 {object} services.AlertRuleList
// @Router /cloudspaces/{cloudSpaceId}/monitoring/alert-rules [get]
func (h *MonitoringHandler) ListAlertRules(w http.ResponseWriter, r *http.Request) {
	cloudSpaceID, ok := h.authorize(w, r)
	if !ok {
		return
	}
	list, err := h.alerts.ListRules(r.Context(), middleware.GetTenantID(r.Context()), cloudSpaceID)
	h.respond(w, r, list, err, "alert rules", http.StatusOK)
}

// CreateAlertRule godoc
// @Summary Add an alert rule
// @Description kind app_down, error_rate (%), latency_p95 (ms), cpu or memory (% of the limit) or restarts (count); window_minutes 5, 10, 15, 30 or 60; severity warning or critical, which also opens an incident. Without app_id it covers every app. An app's own rule replaces the rule for every app of the same kind.
// @Tags Monitoring
// @Security BearerAuth
// @Accept json
// @Produce json
// @Param cloudSpaceId path string true "Cloudspace ID"
// @Param body body services.AlertRuleInput true "Rule"
// @Success 201 {object} models.AlertRule
// @Failure 409 {object} map[string]string "There is already a rule of that kind"
// @Router /cloudspaces/{cloudSpaceId}/monitoring/alert-rules [post]
func (h *MonitoringHandler) CreateAlertRule(w http.ResponseWriter, r *http.Request) {
	cloudSpaceID, ok := h.authorize(w, r)
	var in services.AlertRuleInput
	if !ok || !readBody(w, r, &in) {
		return
	}
	ctx := r.Context()
	rule, err := h.alerts.CreateRule(ctx, middleware.GetTenantID(ctx), cloudSpaceID, middleware.GetUserID(ctx), in)
	h.respond(w, r, rule, err, "alert rule", http.StatusCreated)
}

// UpdateAlertRule godoc
// @Summary Change a rule's threshold, period, severity or enabled
// @Tags Monitoring
// @Security BearerAuth
// @Accept json
// @Produce json
// @Param cloudSpaceId path string true "Cloudspace ID"
// @Param ruleId path string true "Rule ID"
// @Param body body services.AlertRuleInput true "Fields to change"
// @Success 200 {object} models.AlertRule
// @Router /cloudspaces/{cloudSpaceId}/monitoring/alert-rules/{ruleId} [put]
func (h *MonitoringHandler) UpdateAlertRule(w http.ResponseWriter, r *http.Request) {
	cloudSpaceID, ok := h.authorize(w, r)
	var in services.AlertRuleInput
	if !ok || !readBody(w, r, &in) {
		return
	}
	rule, err := h.alerts.UpdateRule(r.Context(), middleware.GetTenantID(r.Context()), cloudSpaceID, chi.URLParam(r, "ruleId"), in)
	h.respond(w, r, rule, err, "alert rule", http.StatusOK)
}

// DeleteAlertRule godoc
// @Summary Delete an alert rule
// @Tags Monitoring
// @Security BearerAuth
// @Param cloudSpaceId path string true "Cloudspace ID"
// @Param ruleId path string true "Rule ID"
// @Success 204
// @Router /cloudspaces/{cloudSpaceId}/monitoring/alert-rules/{ruleId} [delete]
func (h *MonitoringHandler) DeleteAlertRule(w http.ResponseWriter, r *http.Request) {
	cloudSpaceID, ok := h.authorize(w, r)
	if !ok {
		return
	}
	err := h.alerts.DeleteRule(r.Context(), middleware.GetTenantID(r.Context()), cloudSpaceID, chi.URLParam(r, "ruleId"))
	h.respond(w, r, nil, err, "alert rule", http.StatusNoContent)
}

// ListAlertChannels godoc
// @Summary Where a cloudspace's alerts go
// @Description URLs are never returned, only their host. kinds lists the kinds of channel that can be added here.
// @Tags Monitoring
// @Security BearerAuth
// @Produce json
// @Param cloudSpaceId path string true "Cloudspace ID"
// @Success 200 {object} services.AlertChannelList
// @Router /cloudspaces/{cloudSpaceId}/monitoring/alert-channels [get]
func (h *MonitoringHandler) ListAlertChannels(w http.ResponseWriter, r *http.Request) {
	cloudSpaceID, ok := h.authorize(w, r)
	if !ok {
		return
	}
	list, err := h.alerts.ListChannels(r.Context(), middleware.GetTenantID(r.Context()), cloudSpaceID)
	h.respond(w, r, list, err, "alert channels", http.StatusOK)
}

// CreateAlertChannel godoc
// @Summary Add a channel
// @Description email goes to the caller's own address. slack takes an incoming webhook URL. webhook takes any public https URL; its signing_key is returned once, and each message carries X-Tantilium-Signature: t=<unix time>,v1=<hex HMAC-SHA256 of "<t>.<body>">.
// @Tags Monitoring
// @Security BearerAuth
// @Accept json
// @Produce json
// @Param cloudSpaceId path string true "Cloudspace ID"
// @Param body body services.AlertChannelInput true "Channel"
// @Success 201 {object} services.NewAlertChannel
// @Router /cloudspaces/{cloudSpaceId}/monitoring/alert-channels [post]
func (h *MonitoringHandler) CreateAlertChannel(w http.ResponseWriter, r *http.Request) {
	cloudSpaceID, ok := h.authorize(w, r)
	var in services.AlertChannelInput
	if !ok || !readBody(w, r, &in) {
		return
	}
	ctx := r.Context()
	c, err := h.alerts.CreateChannel(ctx, middleware.GetTenantID(ctx), cloudSpaceID, middleware.GetUserID(ctx), middleware.GetUserEmail(ctx), in)
	h.respond(w, r, c, err, "alert channel", http.StatusCreated)
}

// UpdateAlertChannel godoc
// @Summary Change a channel's name, critical_only or enabled
// @Tags Monitoring
// @Security BearerAuth
// @Accept json
// @Produce json
// @Param cloudSpaceId path string true "Cloudspace ID"
// @Param channelId path string true "Channel ID"
// @Param body body services.AlertChannelInput true "Fields to change"
// @Success 200 {object} models.AlertChannel
// @Router /cloudspaces/{cloudSpaceId}/monitoring/alert-channels/{channelId} [put]
func (h *MonitoringHandler) UpdateAlertChannel(w http.ResponseWriter, r *http.Request) {
	cloudSpaceID, ok := h.authorize(w, r)
	var in services.AlertChannelInput
	if !ok || !readBody(w, r, &in) {
		return
	}
	c, err := h.alerts.UpdateChannel(r.Context(), middleware.GetTenantID(r.Context()), cloudSpaceID, chi.URLParam(r, "channelId"), in)
	h.respond(w, r, c, err, "alert channel", http.StatusOK)
}

// DeleteAlertChannel godoc
// @Summary Delete a channel
// @Tags Monitoring
// @Security BearerAuth
// @Param cloudSpaceId path string true "Cloudspace ID"
// @Param channelId path string true "Channel ID"
// @Success 204
// @Router /cloudspaces/{cloudSpaceId}/monitoring/alert-channels/{channelId} [delete]
func (h *MonitoringHandler) DeleteAlertChannel(w http.ResponseWriter, r *http.Request) {
	cloudSpaceID, ok := h.authorize(w, r)
	if !ok {
		return
	}
	err := h.alerts.DeleteChannel(r.Context(), middleware.GetTenantID(r.Context()), cloudSpaceID, chi.URLParam(r, "channelId"))
	h.respond(w, r, nil, err, "alert channel", http.StatusNoContent)
}

// TestAlertChannel godoc
// @Summary Send a test message to a channel
// @Tags Monitoring
// @Security BearerAuth
// @Param cloudSpaceId path string true "Cloudspace ID"
// @Param channelId path string true "Channel ID"
// @Success 204
// @Failure 422 {object} map[string]string "It wasn't delivered"
// @Failure 429 {object} map[string]string "Too soon after the last test"
// @Router /cloudspaces/{cloudSpaceId}/monitoring/alert-channels/{channelId}/test [post]
func (h *MonitoringHandler) TestAlertChannel(w http.ResponseWriter, r *http.Request) {
	cloudSpaceID, ok := h.authorize(w, r)
	if !ok {
		return
	}
	err := h.alerts.TestChannel(r.Context(), middleware.GetTenantID(r.Context()), cloudSpaceID, chi.URLParam(r, "channelId"))
	h.respond(w, r, nil, err, "alert channel", http.StatusNoContent)
}
