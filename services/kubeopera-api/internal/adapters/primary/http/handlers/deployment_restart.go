package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

type deploymentRestarter interface {
	GetRolloutStatus(ctx context.Context, cloudSpaceID, tenantCRName, namespace, name string) (*ports.RolloutStatus, error)
	RestartDeployment(ctx context.Context, cloudSpaceID, tenantCRName, namespace, name string) error
}

// protectedNamespaces hold the cluster's own machinery. An agent never
// restarts anything there; a person does it by hand.
var protectedNamespaces = map[string]bool{
	"kube-system":     true,
	"kube-public":     true,
	"kube-node-lease": true,
	"flux-system":     true,
}

// DeploymentRestartHandler serves POST /internal/v1/deployments/restart
// (InternalAPIKey) for agent-runtime's rollback_deployment tool: a rollout
// restart of one Deployment on the host cluster. With dry_run it changes
// nothing and says what the restart would do, which agent-runtime shows to
// the person approving it. It replaces action-agent-srv's
// /api/v1/actions/rollback.
//
//	200 {namespace, name, dry_run, replicas, available, image, plan}
//	400 missing namespace or name
//	403 a protected namespace
//	404 no such Deployment
//	503 no Kubernetes client
type DeploymentRestartHandler struct {
	k8s    deploymentRestarter
	logger *zap.Logger
}

func NewDeploymentRestartHandler(k8s deploymentRestarter, logger *zap.Logger) *DeploymentRestartHandler {
	return &DeploymentRestartHandler{k8s: k8s, logger: logger}
}

type restartRequest struct {
	Namespace string `json:"namespace"`
	Name      string `json:"deployment_name"`
	Reason    string `json:"reason"`
	DryRun    bool   `json:"dry_run"`
}

type restartResult struct {
	Namespace string `json:"namespace"`
	Name      string `json:"deployment_name"`
	DryRun    bool   `json:"dry_run"`
	Replicas  int32  `json:"replicas"`
	Available int32  `json:"available"`
	Image     string `json:"image,omitempty"`
	Plan      string `json:"plan"`
}

func (h *DeploymentRestartHandler) Restart(w http.ResponseWriter, r *http.Request) {
	if h.k8s == nil {
		http.Error(w, "kubernetes client not configured", http.StatusServiceUnavailable)
		return
	}
	var req restartRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<14)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	if r.URL.Query().Get("dry_run") == "true" {
		req.DryRun = true
	}
	req.Namespace, req.Name = strings.TrimSpace(req.Namespace), strings.TrimSpace(req.Name)
	if req.Namespace == "" || req.Name == "" {
		http.Error(w, "namespace and deployment_name are required", http.StatusBadRequest)
		return
	}
	if protectedNamespaces[req.Namespace] {
		http.Error(w, "deployments in "+req.Namespace+" are not restarted by agents", http.StatusForbidden)
		return
	}

	st, err := h.k8s.GetRolloutStatus(r.Context(), "", "", req.Namespace, req.Name)
	if err != nil {
		h.logger.Error("deployment lookup failed", zap.String("namespace", req.Namespace), zap.String("name", req.Name), zap.Error(err))
		http.Error(w, "deployment lookup failed", http.StatusBadGateway)
		return
	}
	if st == nil {
		http.Error(w, "deployment not found", http.StatusNotFound)
		return
	}

	out := restartResult{
		Namespace: req.Namespace, Name: req.Name, DryRun: req.DryRun,
		Replicas: st.DesiredReplicas, Available: st.AvailableReplicas, Image: st.Image,
	}
	if req.DryRun {
		out.Plan = fmt.Sprintf("Restarts deployment %s/%s: its %d pod(s) (%d available now) are replaced one by one with the same spec and image%s. Nothing is reverted to an older version.",
			req.Namespace, req.Name, st.DesiredReplicas, st.AvailableReplicas, imageSuffix(st.Image))
		writeRestart(w, out)
		return
	}

	if err := h.k8s.RestartDeployment(r.Context(), "", "", req.Namespace, req.Name); err != nil {
		h.logger.Error("deployment restart failed", zap.String("namespace", req.Namespace), zap.String("name", req.Name), zap.Error(err))
		http.Error(w, "deployment restart failed", http.StatusBadGateway)
		return
	}
	h.logger.Info("deployment restarted for agent-runtime",
		zap.String("namespace", req.Namespace), zap.String("name", req.Name), zap.String("reason", req.Reason))
	out.Plan = fmt.Sprintf("Restart of %s/%s started.", req.Namespace, req.Name)
	writeRestart(w, out)
}

func imageSuffix(image string) string {
	if image == "" {
		return ""
	}
	return " (" + image + ")"
}

func writeRestart(w http.ResponseWriter, v restartResult) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
