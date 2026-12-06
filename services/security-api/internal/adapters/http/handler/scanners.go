package handler

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/security-api/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/security-api/internal/core/services"
)

// RouteOption adds optional routes to RegisterRoutes.
type RouteOption func(*routeOptions)

type routeOptions struct {
	scanners *services.ScannerService
}

// WithScanners serves the scanner schedule and manual start/stop.
func WithScanners(s *services.ScannerService) RouteOption {
	return func(o *routeOptions) { o.scanners = s }
}

// scannerHandler controls when the cluster scanners run. Platform callers
// may read the status; only a signed-in super admin may change it.
type scannerHandler struct {
	service *services.ScannerService
}

func (h *scannerHandler) ready(w http.ResponseWriter, r *http.Request, change bool) bool {
	c := callerFrom(r.Context())
	if !c.platform || (change && !c.superAdmin) {
		writeError(w, http.StatusForbidden, "only a super admin can control the scanners")
		return false
	}
	if h.service == nil {
		writeError(w, http.StatusServiceUnavailable, "scanner control is not enabled on this cluster")
		return false
	}
	return true
}

// status godoc
// @Summary Scanner schedule and state
// @Description When the cluster scanners run, whether they should be running now and why, and each scanner workload's state.
// @Tags scanners
// @Produce json
// @Success 200 {object} services.ScannerStatus
// @Router /api/v1/scanners [get]
func (h *scannerHandler) status(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w, r, false) {
		return
	}
	st, err := h.service.Status(r.Context())
	h.respond(w, st, err)
}

// updateSchedule godoc
// @Summary Set the scanner schedule
// @Description Days are 0 (Sunday) to 6 (Saturday); start_time is HH:MM in timezone; duration 15–1440 minutes. A manual start or stop in force is kept.
// @Tags scanners
// @Accept json
// @Produce json
// @Param schedule body domain.ScannerSchedule true "Schedule"
// @Success 200 {object} services.ScannerStatus
// @Router /api/v1/scanners/schedule [put]
func (h *scannerHandler) updateSchedule(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w, r, true) {
		return
	}
	var sched domain.ScannerSchedule
	if !decodeBody(w, r, &sched) {
		return
	}
	st, err := h.service.UpdateSchedule(r.Context(), sched, callerFrom(r.Context()).subject)
	h.respond(w, st, err)
}

type startRequest struct {
	// DurationMinutes defaults to the schedule's duration.
	DurationMinutes int `json:"duration_minutes"`
}

// start godoc
// @Summary Start the scanners now
// @Description Runs the scanners for duration_minutes (default: the schedule's duration), whatever the schedule says.
// @Tags scanners
// @Accept json
// @Produce json
// @Param request body startRequest false "How long to run"
// @Success 200 {object} services.ScannerStatus
// @Router /api/v1/scanners/start [post]
func (h *scannerHandler) start(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w, r, true) {
		return
	}
	var req startRequest
	if r.ContentLength != 0 && !decodeBody(w, r, &req) {
		return
	}
	minutes := req.DurationMinutes
	if minutes == 0 {
		cur, err := h.service.Status(r.Context())
		if err != nil {
			h.respond(w, nil, err)
			return
		}
		minutes = cur.Schedule.DurationMinutes
	}
	st, err := h.service.Start(r.Context(), time.Duration(minutes)*time.Minute, callerFrom(r.Context()).subject)
	h.respond(w, st, err)
}

// stop godoc
// @Summary Stop the scanners now
// @Description Inside a scheduled window they stay stopped until it ends; outside one, this ends a manual start.
// @Tags scanners
// @Produce json
// @Success 200 {object} services.ScannerStatus
// @Router /api/v1/scanners/stop [post]
func (h *scannerHandler) stop(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w, r, true) {
		return
	}
	st, err := h.service.Stop(r.Context(), callerFrom(r.Context()).subject)
	h.respond(w, st, err)
}

func (h *scannerHandler) respond(w http.ResponseWriter, st *services.ScannerStatus, err error) {
	var verr *services.ValidationError
	switch {
	case errors.As(err, &verr):
		writeError(w, http.StatusBadRequest, verr.Error())
	case err != nil:
		slog.Error("scanner control failed", "error", err)
		writeError(w, http.StatusInternalServerError, "scanner control failed")
	default:
		respondJSON(w, st)
	}
}

func decodeBody(w http.ResponseWriter, r *http.Request, into any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return false
	}
	return true
}
