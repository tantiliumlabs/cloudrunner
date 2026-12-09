package handler

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/services"
)

// AnomalyHandler starts automatic runs for anomalies (services.AnomalyTrigger).
type AnomalyHandler interface {
	Handle(ctx context.Context, ev *domain.AnomalyEvent) (services.AnomalyResult, error)
}

// SetAnomalies turns on POST /internal/v1/anomalies (X-Internal-Key), which
// anomaly-detector calls for each anomaly it records.
func (h *Handler) SetAnomalies(a AnomalyHandler) { h.anomalies = a }

func (h *Handler) receiveAnomaly(w http.ResponseWriter, r *http.Request) {
	var ev domain.AnomalyEvent
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&ev); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	ev.ClusterID = strings.TrimSpace(ev.ClusterID)
	ev.Namespace = strings.TrimSpace(ev.Namespace)
	if ev.AnomalyID == "" || ev.Metric == "" || (ev.ClusterID == "" && ev.Namespace == "") {
		http.Error(w, "anomaly_id, metric and cluster_id or namespace are required", http.StatusBadRequest)
		return
	}
	res, err := h.anomalies.Handle(r.Context(), &ev)
	if err != nil {
		slog.Error("anomaly hand-off failed", "anomaly", ev.AnomalyID, "err", err)
		http.Error(w, "could not start a run now; retry later", http.StatusServiceUnavailable)
		return
	}
	status := http.StatusOK
	if res.Status == services.AnomalyStarted {
		status = http.StatusAccepted
	}
	writeJSON(w, status, res)
}
