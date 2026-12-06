package handlers

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/render"
	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/pricing"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/services"
)

// PricingHandler prices apps before they are deployed: the size presets the
// new-app wizard offers, and quotes for custom sizes. Read-only and
// tenant-agnostic; nothing here changes how apps are created -- a chosen
// preset is sent to POST /apps as ordinary configuration.resources and
// configuration.autoscaling.
type PricingHandler struct {
	// rates is nil when a configured PRICING_CONFIG_PATH couldn't be loaded:
	// every route then answers 503 rather than quote from the wrong rates.
	rates  *pricing.Rates
	logger *zap.Logger
}

func NewPricingHandler(rates *pricing.Rates, logger *zap.Logger) *PricingHandler {
	return &PricingHandler{rates: rates, logger: logger}
}

type pricedSize struct {
	pricing.Size
	Quote pricing.Quote `json:"quote"`
}

type appSizesResponse struct {
	Region string       `json:"region"`
	Sizes  []pricedSize `json:"sizes"`
}

func (h *PricingHandler) unavailable(w http.ResponseWriter, r *http.Request) bool {
	if h.rates != nil {
		return false
	}
	render.Status(r, http.StatusServiceUnavailable)
	render.JSON(w, r, map[string]string{"error": "Pricing is not available"})
	return true
}

func (h *PricingHandler) badRequest(w http.ResponseWriter, r *http.Request, err error) {
	render.Status(r, http.StatusBadRequest)
	render.JSON(w, r, map[string]string{"error": err.Error()})
}

// AppSizes godoc
// @Summary App size presets with monthly prices
// @Description S/M/L presets as POST /apps configuration.resources/autoscaling, each with a monthly price at its minimum and maximum instance count.
// @Tags Pricing
// @Security BearerAuth
// @Produce json
// @Param region query string false "Region code, e.g. eu-west-2"
// @Param currency query string false "USD, GBP or EUR (default USD)"
// @Success 200 {object} appSizesResponse
// @Router /pricing/app-sizes [get]
func (h *PricingHandler) AppSizes(w http.ResponseWriter, r *http.Request) {
	if h.unavailable(w, r) {
		return
	}
	region, currency := r.URL.Query().Get("region"), r.URL.Query().Get("currency")
	out := appSizesResponse{Region: region, Sizes: make([]pricedSize, 0, len(pricing.Sizes))}
	for _, s := range pricing.Sizes {
		q, err := h.rates.QuoteFor(s.Resources.Requests, s.Autoscaling.Min, s.Autoscaling.Max, region, currency)
		if err != nil {
			h.badRequest(w, r, err)
			return
		}
		out.Sizes = append(out.Sizes, pricedSize{Size: s, Quote: q})
	}
	render.JSON(w, r, out)
}

// Quote godoc
// @Summary Price a custom app size
// @Description Monthly price for per-instance resource requests at min..max instances.
// @Tags Pricing
// @Security BearerAuth
// @Produce json
// @Param cpu query string true "CPU request per instance, e.g. 500m"
// @Param memory query string true "Memory request per instance, e.g. 1Gi"
// @Param min query int false "Minimum instances (default 1)"
// @Param max query int false "Maximum instances (default min)"
// @Param region query string false "Region code"
// @Param currency query string false "USD, GBP or EUR (default USD)"
// @Success 200 {object} pricing.Quote
// @Router /pricing/quote [get]
func (h *PricingHandler) Quote(w http.ResponseWriter, r *http.Request) {
	if h.unavailable(w, r) {
		return
	}
	q := r.URL.Query()
	minInstances, err := intParam(q.Get("min"), 1)
	if err != nil {
		h.badRequest(w, r, err)
		return
	}
	maxInstances, err := intParam(q.Get("max"), minInstances)
	if err != nil {
		h.badRequest(w, r, err)
		return
	}
	quote, err := h.rates.QuoteFor(models.ResourceSpec{CPU: q.Get("cpu"), Memory: q.Get("memory")},
		minInstances, maxInstances, q.Get("region"), q.Get("currency"))
	if err != nil {
		if !errors.Is(err, pricing.ErrInvalidQuote) {
			h.logger.Error("pricing quote failed", zap.Error(err))
		}
		h.badRequest(w, r, err)
		return
	}
	render.JSON(w, r, quote)
}

// JobQuote godoc
// @Summary Price a job
// @Description Price of one run at the given size and run time and, with a schedule, per month. A job uses nothing between runs.
// @Tags Pricing
// @Security BearerAuth
// @Produce json
// @Param cpu query string true "CPU request, e.g. 500m"
// @Param memory query string true "Memory request, e.g. 1Gi"
// @Param duration_minutes query int true "How long a run usually takes, 1 to 1440"
// @Param schedule query string false "Cron schedule of a scheduled job"
// @Param time_zone query string false "IANA time zone of the schedule (default UTC)"
// @Param region query string false "Region code"
// @Param currency query string false "USD, GBP or EUR (default USD)"
// @Success 200 {object} pricing.JobQuote
// @Router /pricing/job-quote [get]
func (h *PricingHandler) JobQuote(w http.ResponseWriter, r *http.Request) {
	if h.unavailable(w, r) {
		return
	}
	q := r.URL.Query()
	minutes, err := strconv.Atoi(q.Get("duration_minutes"))
	if err != nil {
		h.badRequest(w, r, errors.New("duration_minutes must be a whole number"))
		return
	}
	var runs *int
	if schedule := q.Get("schedule"); schedule != "" {
		n, err := services.RunsInHours(schedule, q.Get("time_zone"), pricing.HoursPerMonth, time.Now())
		if err != nil {
			h.badRequest(w, r, err)
			return
		}
		runs = &n
	}
	quote, err := h.rates.JobQuoteFor(models.ResourceSpec{CPU: q.Get("cpu"), Memory: q.Get("memory")}, minutes, runs, q.Get("region"), q.Get("currency"))
	if err != nil {
		if !errors.Is(err, pricing.ErrInvalidQuote) {
			h.logger.Error("pricing job quote failed", zap.Error(err))
		}
		h.badRequest(w, r, err)
		return
	}
	render.JSON(w, r, quote)
}

func intParam(raw string, def int) (int, error) {
	if raw == "" {
		return def, nil
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return 0, errors.New("instance counts must be whole numbers")
	}
	return v, nil
}
