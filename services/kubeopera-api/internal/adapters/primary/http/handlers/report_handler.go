package handlers

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/render"
	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/primary/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/pricing"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/services"
)

// ReportHandler serves a cloudspace's monthly report (UPTIME_PROBES=on).
type ReportHandler struct {
	reports *services.MonthlyReportService
	logger  *zap.Logger
}

func NewReportHandler(reports *services.MonthlyReportService, logger *zap.Logger) *ReportHandler {
	return &ReportHandler{reports: reports, logger: logger}
}

// Get godoc
// @Summary A cloudspace's monthly report
// @Description Uptime, incidents, deploys and spend against the month before. A section is null when its data can't be read.
// @Tags Reports
// @Security BearerAuth
// @Produce json
// @Param cloudSpaceId path string true "Cloudspace ID"
// @Param month query string false "YYYY-MM (default this month, UTC)"
// @Param region query string false "Region code, e.g. eu-west-2"
// @Param currency query string false "USD, GBP or EUR (default USD)"
// @Success 200 {object} services.MonthlyReport
// @Router /cloudspaces/{cloudSpaceId}/report [get]
func (h *ReportHandler) Get(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	rep, err := h.reports.Report(r.Context(), r.Header.Get("Authorization"), middleware.GetTenantID(r.Context()),
		chi.URLParam(r, "cloudSpaceId"), q.Get("month"), q.Get("region"), q.Get("currency"))
	switch {
	case errors.Is(err, services.ErrInvalidMonth), errors.Is(err, pricing.ErrInvalidQuote):
		render.Status(r, http.StatusBadRequest)
		render.JSON(w, r, map[string]string{"error": err.Error()})
	case err != nil:
		h.logger.Error("monthly report failed", zap.Error(err))
		render.Status(r, http.StatusInternalServerError)
		render.JSON(w, r, map[string]string{"error": "Couldn't build the report"})
	default:
		render.JSON(w, r, rep)
	}
}
