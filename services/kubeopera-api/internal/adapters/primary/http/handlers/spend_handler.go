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

// SpendHandler serves a cloudspace's measured spend (COST_METERING=on).
type SpendHandler struct {
	spend       *services.SpendService
	utilization *services.UtilizationService
	logger      *zap.Logger
}

func NewSpendHandler(spend *services.SpendService, logger *zap.Logger) *SpendHandler {
	return &SpendHandler{spend: spend, logger: logger}
}

// WithUtilization also serves reserved and used resources over time, which come
// from the same meter.
func (h *SpendHandler) WithUtilization(u *services.UtilizationService) *SpendHandler {
	h.utilization = u
	return h
}

// Utilization godoc
// @Summary A cloudspace's CPU and memory, reserved and used, over time
// @Description Averages per time bucket from the cost meter, by environment, or by app for one environment. Used values are null where they weren't measured.
// @Tags Pricing
// @Security BearerAuth
// @Produce json
// @Param cloudSpaceId path string true "Cloudspace ID"
// @Param range query string false "24h (5 min buckets, default), 7d (1 h) or 30d (6 h)"
// @Param environment query string false "An environment's host namespace, to see its apps"
// @Success 200 {object} services.UtilizationReport
// @Router /cloudspaces/{cloudSpaceId}/utilization [get]
func (h *SpendHandler) Utilization(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	rep, err := h.utilization.Utilization(r.Context(), middleware.GetTenantID(r.Context()), chi.URLParam(r, "cloudSpaceId"),
		q.Get("environment"), q.Get("range"))
	switch {
	case errors.Is(err, services.ErrInvalidRange):
		render.Status(r, http.StatusBadRequest)
		render.JSON(w, r, map[string]string{"error": err.Error()})
	case err != nil:
		h.logger.Error("utilization report failed", zap.Error(err))
		render.Status(r, http.StatusInternalServerError)
		render.JSON(w, r, map[string]string{"error": "Couldn't read resource utilization"})
	default:
		render.JSON(w, r, rep)
	}
}

// Get godoc
// @Summary A cloudspace's measured spend for a month
// @Description Spend so far, per app and per day, with a month-end forecast. Priced like /pricing/quote: pass the cloudspace's region and budget currency. Only the caller's own tenant's usage is ever read; an unknown cloudspace reports nothing spent.
// @Tags Pricing
// @Security BearerAuth
// @Produce json
// @Param cloudSpaceId path string true "Cloudspace ID"
// @Param month query string false "YYYY-MM (default this month, UTC)"
// @Param region query string false "Region code, e.g. eu-west-2"
// @Param currency query string false "USD, GBP or EUR (default USD)"
// @Success 200 {object} services.SpendReport
// @Router /cloudspaces/{cloudSpaceId}/spend [get]
func (h *SpendHandler) Get(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	rep, err := h.spend.Spend(r.Context(), middleware.GetTenantID(r.Context()), chi.URLParam(r, "cloudSpaceId"),
		q.Get("month"), q.Get("region"), q.Get("currency"))
	switch {
	case errors.Is(err, services.ErrInvalidMonth), errors.Is(err, pricing.ErrInvalidQuote):
		render.Status(r, http.StatusBadRequest)
		render.JSON(w, r, map[string]string{"error": err.Error()})
	case err != nil:
		h.logger.Error("spend report failed", zap.Error(err))
		render.Status(r, http.StatusInternalServerError)
		render.JSON(w, r, map[string]string{"error": "Couldn't read spend"})
	default:
		render.JSON(w, r, rep)
	}
}
