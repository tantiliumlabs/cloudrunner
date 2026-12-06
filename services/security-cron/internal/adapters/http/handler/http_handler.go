package handler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/tantiliumlabs/cloudrunner/services/security-cron/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/security-cron/internal/core/services"
)

// maxBodyBytes caps ingest request bodies at 10 MiB to prevent OOM attacks.
const maxBodyBytes int64 = 10 * 1024 * 1024

// maxConcurrentScans is the maximum number of scan goroutines that may run simultaneously.
const maxConcurrentScans = 10

// scanTimeout is the maximum duration for a single scan run.
const scanTimeout = 5 * time.Minute

type HTTPHandler struct {
	scheduler *services.SchedulerService
	clusterID string
	// sem is a bounded semaphore that limits concurrent scan goroutines.
	sem chan struct{}
}

func NewHTTPHandler(scheduler *services.SchedulerService, clusterID string) *HTTPHandler {
	return &HTTPHandler{
		scheduler: scheduler,
		clusterID: clusterID,
		sem:       make(chan struct{}, maxConcurrentScans),
	}
}

func (h *HTTPHandler) RegisterRoutes(router chi.Router) {
	// Health is unauthenticated — used by Kubernetes liveness probes.
	router.Get("/health", h.Health)

	// All trigger and ingest endpoints require a valid API key.
	router.Group(func(r chi.Router) {
		r.Use(apiKeyAuth)

		// Optional ingestion passthrough endpoints for cluster integrations.
		r.Post("/api/v1/ingest/trivy", h.IngestTrivyReport)
		r.Post("/api/v1/ingest/kyverno", h.IngestKyvernoReport)
		r.Post("/api/v1/ingest/falco", h.IngestFalcoEvent)

		r.Post("/trigger/trivy", h.TriggerTrivy)
		r.Post("/trigger/kyverno", h.TriggerKyverno)
		r.Post("/trigger/falco", h.TriggerFalco)
		r.Post("/trigger/kube-bench", h.TriggerKubeBench)
		r.Post("/trigger/kube-audit", h.TriggerKubeAudit)
		r.Post("/trigger/rbac", h.TriggerRBAC)
		r.Post("/trigger/secrets", h.TriggerSecrets)
		r.Post("/trigger/network", h.TriggerNetwork)
		r.Post("/trigger/all", h.TriggerAll)
	})
}

func (h *HTTPHandler) IngestTrivyReport(w http.ResponseWriter, r *http.Request) {
	body, ok := readLimitedBody(w, r)
	if !ok {
		return
	}

	var parsed domain.TrivyReport
	if err := json.Unmarshal(body, &parsed); err != nil {
		http.Error(w, "invalid trivy report json", http.StatusBadRequest)
		return
	}

	if !h.runAsync(w, func(ctx context.Context) error {
		return h.scheduler.ForwardTrivyReport(ctx, h.clusterID, body)
	}) {
		return
	}
	respondJSON(w, map[string]string{"status": "accepted"})
}

func (h *HTTPHandler) IngestKyvernoReport(w http.ResponseWriter, r *http.Request) {
	body, ok := readLimitedBody(w, r)
	if !ok {
		return
	}

	var parsed domain.KyvernoReport
	if err := json.Unmarshal(body, &parsed); err != nil {
		http.Error(w, "invalid kyverno report json", http.StatusBadRequest)
		return
	}

	if !h.runAsync(w, func(ctx context.Context) error {
		return h.scheduler.ForwardKyvernoReport(ctx, h.clusterID, body)
	}) {
		return
	}
	respondJSON(w, map[string]string{"status": "accepted"})
}

func (h *HTTPHandler) IngestFalcoEvent(w http.ResponseWriter, r *http.Request) {
	body, ok := readLimitedBody(w, r)
	if !ok {
		return
	}

	var parsed domain.FalcoEvent
	if err := json.Unmarshal(body, &parsed); err != nil {
		http.Error(w, "invalid falco event json", http.StatusBadRequest)
		return
	}

	if !h.runAsync(w, func(ctx context.Context) error {
		return h.scheduler.ForwardFalcoEvent(ctx, h.clusterID, body)
	}) {
		return
	}
	respondJSON(w, map[string]string{"status": "accepted"})
}

// Health godoc
// @Summary Health check
// @Description Returns service health status
// @Tags health
// @Produce json
// @Success 200 {object} map[string]string
// @Router /health [get]
func (h *HTTPHandler) Health(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, map[string]string{"status": "healthy"})
}

// TriggerTrivy godoc
// @Summary Trigger Trivy scan
// @Tags triggers
// @Produce json
// @Success 202 {object} map[string]string
// @Router /trigger/trivy [post]
func (h *HTTPHandler) TriggerTrivy(w http.ResponseWriter, r *http.Request) {
	if !h.runAsync(w, func(ctx context.Context) error {
		return h.scheduler.RunTrivyScan(ctx, h.clusterID)
	}) {
		return
	}
	respondJSON(w, map[string]string{"status": "accepted"})
}

// TriggerKyverno godoc
// @Summary Trigger Kyverno policy scan
// @Tags triggers
// @Produce json
// @Success 202 {object} map[string]string
// @Router /trigger/kyverno [post]
func (h *HTTPHandler) TriggerKyverno(w http.ResponseWriter, r *http.Request) {
	if !h.runAsync(w, func(ctx context.Context) error {
		return h.scheduler.RunKyvernoScan(ctx, h.clusterID)
	}) {
		return
	}
	respondJSON(w, map[string]string{"status": "accepted"})
}

// TriggerFalco godoc
// @Summary Trigger Falco runtime scan
// @Tags triggers
// @Produce json
// @Success 202 {object} map[string]string
// @Router /trigger/falco [post]
func (h *HTTPHandler) TriggerFalco(w http.ResponseWriter, r *http.Request) {
	if !h.runAsync(w, func(ctx context.Context) error {
		return h.scheduler.RunFalcoScan(ctx, h.clusterID)
	}) {
		return
	}
	respondJSON(w, map[string]string{"status": "accepted"})
}

// TriggerKubeBench godoc
// @Summary Trigger kube-bench scan
// @Tags triggers
// @Produce json
// @Success 202 {object} map[string]string
// @Router /trigger/kube-bench [post]
func (h *HTTPHandler) TriggerKubeBench(w http.ResponseWriter, r *http.Request) {
	if !h.runAsync(w, func(ctx context.Context) error {
		return h.scheduler.RunKubeBenchScan(ctx, h.clusterID)
	}) {
		return
	}
	respondJSON(w, map[string]string{"status": "accepted"})
}

// TriggerKubeAudit godoc
// @Summary Trigger kube-audit scan
// @Tags triggers
// @Produce json
// @Success 202 {object} map[string]string
// @Router /trigger/kube-audit [post]
func (h *HTTPHandler) TriggerKubeAudit(w http.ResponseWriter, r *http.Request) {
	if !h.runAsync(w, func(ctx context.Context) error {
		return h.scheduler.RunKubeAuditScan(ctx, h.clusterID)
	}) {
		return
	}
	respondJSON(w, map[string]string{"status": "accepted"})
}

// TriggerRBAC godoc
// @Summary Trigger RBAC audit
// @Tags triggers
// @Produce json
// @Success 202 {object} map[string]string
// @Router /trigger/rbac [post]
func (h *HTTPHandler) TriggerRBAC(w http.ResponseWriter, r *http.Request) {
	if !h.runAsync(w, func(ctx context.Context) error {
		return h.scheduler.RunRBACScan(ctx, h.clusterID)
	}) {
		return
	}
	respondJSON(w, map[string]string{"status": "accepted"})
}

// TriggerSecrets godoc
// @Summary Trigger secrets hygiene scan
// @Tags triggers
// @Produce json
// @Success 202 {object} map[string]string
// @Router /trigger/secrets [post]
func (h *HTTPHandler) TriggerSecrets(w http.ResponseWriter, r *http.Request) {
	if !h.runAsync(w, func(ctx context.Context) error {
		return h.scheduler.RunSecretsHygieneScan(ctx, h.clusterID)
	}) {
		return
	}
	respondJSON(w, map[string]string{"status": "accepted"})
}

// TriggerNetwork godoc
// @Summary Trigger network policy scan
// @Tags triggers
// @Produce json
// @Success 202 {object} map[string]string
// @Router /trigger/network [post]
func (h *HTTPHandler) TriggerNetwork(w http.ResponseWriter, r *http.Request) {
	if !h.runAsync(w, func(ctx context.Context) error {
		return h.scheduler.RunNetworkPolicyScan(ctx, h.clusterID)
	}) {
		return
	}
	respondJSON(w, map[string]string{"status": "accepted"})
}

// TriggerAll godoc
// @Summary Trigger all scans
// @Tags triggers
// @Produce json
// @Success 202 {object} map[string]string
// @Router /trigger/all [post]
func (h *HTTPHandler) TriggerAll(w http.ResponseWriter, r *http.Request) {
	if !h.runAsync(w, func(ctx context.Context) error {
		return h.scheduler.RunAllScans(ctx, h.clusterID)
	}) {
		return
	}
	respondJSON(w, map[string]string{"status": "accepted"})
}

// runAsync dispatches job to a goroutine protected by a bounded semaphore.
// Returns false (and writes a 429) if the semaphore is full; returns true
// and writes nothing if the job was successfully enqueued.
func (h *HTTPHandler) runAsync(w http.ResponseWriter, job func(context.Context) error) bool {
	select {
	case h.sem <- struct{}{}:
		// Acquired a semaphore slot — proceed.
	default:
		http.Error(w, "too many scans in progress, try again later", http.StatusTooManyRequests)
		return false
	}

	go func() {
		defer func() {
			<-h.sem
			if r := recover(); r != nil {
				slog.Error("async scan panicked", "panic", r)
			}
		}()
		ctx, cancel := context.WithTimeout(context.Background(), scanTimeout)
		defer cancel()
		if err := job(ctx); err != nil {
			slog.Error("async scan failed", "error", err)
		}
	}()
	return true
}

// readLimitedBody reads r.Body up to maxBodyBytes.
// Writes the appropriate error response and returns (nil, false) on failure.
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

func respondJSON(w http.ResponseWriter, payload interface{}) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(payload); err != nil {
		slog.Error("failed to encode JSON response", "error", err)
	}
}
