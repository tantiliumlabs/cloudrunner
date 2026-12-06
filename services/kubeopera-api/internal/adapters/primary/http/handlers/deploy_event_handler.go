package handlers

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/render"
	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/primary/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/services"
	pkgerrors "github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/pkg/errors"
)

// DeployEventHandler serves who-changed-what: per-app deploy history with
// authors, a cloudspace's recent changes, and the one-call app summary the
// cloudspace home uses. Read-only.
type DeployEventHandler struct {
	appService *services.AppService
	logger     *zap.Logger
}

func NewDeployEventHandler(appService *services.AppService, logger *zap.Logger) *DeployEventHandler {
	return &DeployEventHandler{appService: appService, logger: logger}
}

func (h *DeployEventHandler) fail(w http.ResponseWriter, r *http.Request, err error, msg string) {
	code := http.StatusInternalServerError
	var appErr *pkgerrors.AppError
	if errors.As(err, &appErr) && appErr.Code == "NOT_FOUND" {
		code = http.StatusNotFound
		msg = "App not found"
	} else {
		h.logger.Error(msg, zap.Error(err))
	}
	render.Status(r, code)
	render.JSON(w, r, map[string]string{"error": msg})
}

func (h *DeployEventHandler) badRequest(w http.ResponseWriter, r *http.Request, msg string) {
	render.Status(r, http.StatusBadRequest)
	render.JSON(w, r, map[string]string{"error": msg})
}

const (
	defaultEventsPerPage = 25
	maxEventsPerPage     = 100
)

// eventFilter reads since and until (RFC 3339), change_type (comma separated),
// q (part of an app name), limit, and page with per_page from the query.
func eventFilter(r *http.Request) (ports.DeployEventFilter, string) {
	q := r.URL.Query()
	f := ports.DeployEventFilter{CloudSpaceID: q.Get("cloud_space_id")}
	if raw := q.Get("since"); raw != "" {
		t, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return f, "since must be an RFC 3339 timestamp"
		}
		f.Since = t
	}
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			return f, "limit must be a positive whole number"
		}
		f.Limit = n
	}
	if raw := q.Get("until"); raw != "" {
		t, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return f, "until must be an RFC 3339 timestamp"
		}
		f.Until = t
	}
	if raw := q.Get("change_type"); raw != "" {
		for _, part := range strings.Split(raw, ",") {
			t := models.ChangeType(strings.TrimSpace(part))
			if !t.Valid() {
				return f, "change_type must be one of new_app, new_version, rollback, settings, scale, removed"
			}
			f.ChangeTypes = append(f.ChangeTypes, t)
		}
	}
	f.AppSearch = strings.TrimSpace(q.Get("q"))
	if q.Has("page") {
		page, err := strconv.Atoi(q.Get("page"))
		if err != nil || page < 1 {
			return f, "page must be a positive whole number"
		}
		perPage := defaultEventsPerPage
		if raw := q.Get("per_page"); raw != "" {
			perPage, err = strconv.Atoi(raw)
			if err != nil || perPage < 1 || perPage > maxEventsPerPage {
				return f, "per_page must be between 1 and 100"
			}
		}
		f.Limit, f.Offset = perPage, (page-1)*perPage
	}
	return f, ""
}

// AppSummary godoc
// @Summary Apps with their latest deploy
// @Description One row per app (same filters and live status as GET /apps) with the most recent deploy event: when, what kind, which version, and who.
// @Tags Apps
// @Security BearerAuth
// @Produce json
// @Param cloud_space_id query string false "Cloud Space ID"
// @Param tenant_cr_name query string false "Environment (Tenant CR name)"
// @Success 200 {object} map[string]interface{}
// @Router /apps/summary [get]
func (h *DeployEventHandler) AppSummary(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	apps, err := h.appService.AppSummaries(r.Context(), ports.AppFilter{
		TenantID:     middleware.GetTenantID(r.Context()),
		CloudSpaceID: q.Get("cloud_space_id"),
		TenantCRName: q.Get("tenant_cr_name"),
		Page:         1,
		PerPage:      100,
	})
	if err != nil {
		h.fail(w, r, err, "Failed to summarise apps")
		return
	}
	render.JSON(w, r, map[string]interface{}{"apps": apps, "generated_at": time.Now().UTC()})
}

// ListForApp godoc
// @Summary An app's deploy events
// @Tags Apps
// @Security BearerAuth
// @Produce json
// @Param appId path string true "App ID"
// @Param since query string false "RFC 3339 lower bound"
// @Param limit query int false "Max events (default and cap 200)"
// @Success 200 {object} map[string]interface{}
// @Router /apps/{appId}/deploy-events [get]
func (h *DeployEventHandler) ListForApp(w http.ResponseWriter, r *http.Request) {
	f, msg := eventFilter(r)
	if msg != "" {
		h.badRequest(w, r, msg)
		return
	}
	f.TenantID = middleware.GetTenantID(r.Context())
	f.AppID = chi.URLParam(r, "appId")
	f.CloudSpaceID = ""
	events, err := h.appService.ListDeployEvents(r.Context(), f)
	if err != nil {
		h.fail(w, r, err, "Failed to list deploy events")
		return
	}
	render.JSON(w, r, map[string]interface{}{"events": events})
}

// List godoc
// @Summary Recent deploy events
// @Description The caller's deploy events, newest first, optionally for one cloudspace.
// @Tags Apps
// @Security BearerAuth
// @Produce json
// @Param cloud_space_id query string false "Cloud Space ID"
// @Param since query string false "RFC 3339 lower bound"
// @Param until query string false "RFC 3339 upper bound (exclusive)"
// @Param change_type query string false "Comma separated: new_app, new_version, rollback, settings, scale, removed"
// @Param q query string false "Part of an app name"
// @Param limit query int false "Max events (default and cap 200)"
// @Param page query int false "Page from 1; adds total, per_page and summary to the response"
// @Param per_page query int false "Events per page (default 25, cap 100)"
// @Success 200 {object} map[string]interface{}
// @Router /deploy-events [get]
func (h *DeployEventHandler) List(w http.ResponseWriter, r *http.Request) {
	f, msg := eventFilter(r)
	if msg != "" {
		h.badRequest(w, r, msg)
		return
	}
	f.TenantID = middleware.GetTenantID(r.Context())
	events, err := h.appService.ListDeployEvents(r.Context(), f)
	if err != nil {
		h.fail(w, r, err, "Failed to list deploy events")
		return
	}
	if !r.URL.Query().Has("page") {
		render.JSON(w, r, map[string]interface{}{"events": events})
		return
	}
	summary, err := h.appService.SummarizeDeployEvents(r.Context(), f)
	if err != nil {
		h.fail(w, r, err, "Failed to list deploy events")
		return
	}
	render.JSON(w, r, map[string]interface{}{
		"events":   events,
		"page":     f.Offset/f.Limit + 1,
		"per_page": f.Limit,
		"total":    summary.Matching(f.ChangeTypes),
		"summary":  summary,
	})
}

// ListInternal serves incident correlation (incident-manager), behind the
// internal API key: every tenant's events, or one tenant's via ?tenant_id=.
// Includes tenant_id on each event, which tenant-facing routes omit.
func (h *DeployEventHandler) ListInternal(w http.ResponseWriter, r *http.Request) {
	f, msg := eventFilter(r)
	if msg != "" {
		h.badRequest(w, r, msg)
		return
	}
	f.TenantID = r.URL.Query().Get("tenant_id")
	events, err := h.appService.ListDeployEvents(r.Context(), f)
	if err != nil {
		h.fail(w, r, err, "Failed to list deploy events")
		return
	}
	type internalEvent struct {
		TenantID string `json:"tenant_id"`
		Event    any    `json:"event"`
	}
	out := make([]internalEvent, 0, len(events))
	for _, e := range events {
		out = append(out, internalEvent{TenantID: e.TenantID, Event: e})
	}
	render.JSON(w, r, map[string]interface{}{"events": out})
}
