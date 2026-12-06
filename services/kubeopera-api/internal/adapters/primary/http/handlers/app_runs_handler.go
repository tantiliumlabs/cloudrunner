package handlers

import (
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/render"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/primary/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/services"
)

const defaultRunLogLines = 500

func (h *AppHandler) runsAvailable(w http.ResponseWriter, r *http.Request) bool {
	if h.runs == nil {
		h.sendError(w, r, "Job runs aren't available", http.StatusServiceUnavailable)
		return false
	}
	return true
}

// RunNow: POST /apps/{appId}/runs
func (h *AppHandler) RunNow(w http.ResponseWriter, r *http.Request) {
	if !h.runsAvailable(w, r) {
		return
	}
	run, err := h.runs.RunNow(r.Context(), chi.URLParam(r, "appId"), middleware.GetTenantID(r.Context()))
	if err != nil {
		h.handleError(w, r, err, "Failed to start the run")
		return
	}
	render.Status(r, http.StatusCreated)
	render.JSON(w, r, map[string]interface{}{"run": run})
}

// ListRuns: GET /apps/{appId}/runs?status=&limit=
func (h *AppHandler) ListRuns(w http.ResponseWriter, r *http.Request) {
	if !h.runsAvailable(w, r) {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	runs, err := h.runs.ListRuns(r.Context(), chi.URLParam(r, "appId"), middleware.GetTenantID(r.Context()), r.URL.Query().Get("status"), limit)
	if err != nil {
		h.handleError(w, r, err, "Failed to list runs")
		return
	}
	render.JSON(w, r, map[string]interface{}{"runs": runs})
}

// GetRun: GET /apps/{appId}/runs/{runId}
func (h *AppHandler) GetRun(w http.ResponseWriter, r *http.Request) {
	if !h.runsAvailable(w, r) {
		return
	}
	_, run, err := h.runs.GetRun(r.Context(), chi.URLParam(r, "appId"), middleware.GetTenantID(r.Context()), chi.URLParam(r, "runId"))
	if err != nil {
		h.handleError(w, r, err, "Run not found")
		return
	}
	render.JSON(w, r, map[string]interface{}{"run": run})
}

// CancelRun: POST /apps/{appId}/runs/{runId}/cancel
func (h *AppHandler) CancelRun(w http.ResponseWriter, r *http.Request) {
	if !h.runsAvailable(w, r) {
		return
	}
	run, err := h.runs.CancelRun(r.Context(), chi.URLParam(r, "appId"), middleware.GetTenantID(r.Context()), chi.URLParam(r, "runId"))
	if err != nil {
		h.handleError(w, r, err, "Failed to cancel the run")
		return
	}
	render.JSON(w, r, map[string]interface{}{"run": run})
}

// GetRunLogs: GET /apps/{appId}/runs/{runId}/logs?pod=&tail=
// The newest attempt unless pod names another. pods lists every attempt; it's
// empty once Kubernetes has cleaned up the finished run.
func (h *AppHandler) GetRunLogs(w http.ResponseWriter, r *http.Request) {
	if !h.runsAvailable(w, r) {
		return
	}
	app, run, err := h.runs.GetRun(r.Context(), chi.URLParam(r, "appId"), middleware.GetTenantID(r.Context()), chi.URLParam(r, "runId"))
	if err != nil {
		h.handleError(w, r, err, "Run not found")
		return
	}
	pods, err := h.runs.RunPods(r.Context(), app, run)
	if err != nil {
		h.handleError(w, r, err, "Failed to get logs")
		return
	}
	if len(pods) == 0 {
		render.JSON(w, r, map[string]interface{}{"logs": []string{}, "pods": pods, "expired": run.FinishedAt != nil})
		return
	}
	pod := r.URL.Query().Get("pod")
	if pod == "" {
		pod = pods[len(pods)-1]
	} else if !containsString(pods, pod) {
		h.sendError(w, r, "That pod isn't part of this run", http.StatusBadRequest)
		return
	}
	tail, _ := strconv.Atoi(r.URL.Query().Get("tail"))
	if tail <= 0 {
		tail = defaultRunLogLines
	}
	logs, err := h.k8sService.GetLogs(r.Context(), app.CloudSpaceID, app.TenantCRName, app.Namespace, pod, ports.LogOptions{Tail: tail})
	if err != nil {
		h.handleError(w, r, err, "Failed to get logs")
		return
	}
	render.JSON(w, r, map[string]interface{}{"logs": logs, "pod": pod, "pods": pods})
}

func containsString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

// PauseSchedule: POST /apps/{appId}/pause
func (h *AppHandler) PauseSchedule(w http.ResponseWriter, r *http.Request) {
	h.setSuspended(w, r, true)
}

// ResumeSchedule: POST /apps/{appId}/resume
func (h *AppHandler) ResumeSchedule(w http.ResponseWriter, r *http.Request) {
	h.setSuspended(w, r, false)
}

func (h *AppHandler) setSuspended(w http.ResponseWriter, r *http.Request, suspended bool) {
	app, err := h.appService.SetScheduleSuspended(r.Context(), chi.URLParam(r, "appId"), middleware.GetTenantID(r.Context()), suspended)
	if err != nil {
		h.handleError(w, r, err, "Failed to change the schedule")
		return
	}
	render.JSON(w, r, map[string]interface{}{"workload": app.Workload})
}

// SchedulePreview: GET /schedule/preview?cron=&tz=&n=
func (h *AppHandler) SchedulePreview(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	n, _ := strconv.Atoi(q.Get("n"))
	times, err := services.SchedulePreview(q.Get("cron"), q.Get("tz"), n, time.Now())
	if err != nil {
		h.handleError(w, r, err, "Invalid schedule")
		return
	}
	render.JSON(w, r, map[string]interface{}{"next_runs": times})
}
