package handlers

import (
	"context"
	"net/http"

	"github.com/go-chi/render"
	"go.uber.org/zap"

	kubernetesadapter "github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/secondary/kubernetes"
)

type allTenantsLister interface {
	ListAllTenants(ctx context.Context) ([]kubernetesadapter.TenantSummary, error)
}

// InternalVClusterHandler serves GET /internal/v1/vclusters (InternalAPIKey)
// for observability-agent-srv: every tenant's Ready vCluster and the host
// namespace it runs in.
type InternalVClusterHandler struct {
	tenants allTenantsLister
	logger  *zap.Logger
}

// NewInternalVClusterHandler takes a nil client when kubeopera-api runs
// outside a cluster; List then answers 503.
func NewInternalVClusterHandler(cr *kubernetesadapter.CRClient, logger *zap.Logger) *InternalVClusterHandler {
	h := &InternalVClusterHandler{logger: logger}
	if cr != nil {
		h.tenants = cr
	}
	return h
}

// internalVCluster leaves out everything else in TenantSummary, such as the
// kubeconfig Secret's name.
type internalVCluster struct {
	CloudSpaceID string `json:"cloud_space_id"`
	Name         string `json:"name"`
	Namespace    string `json:"namespace"`
}

func (h *InternalVClusterHandler) List(w http.ResponseWriter, r *http.Request) {
	if h.tenants == nil {
		http.Error(w, "vClusters are not available", http.StatusServiceUnavailable)
		return
	}
	all, err := h.tenants.ListAllTenants(r.Context())
	if err != nil {
		h.logger.Error("failed to list vclusters", zap.Error(err))
		http.Error(w, "failed to list vclusters", http.StatusInternalServerError)
		return
	}
	out := make([]internalVCluster, 0, len(all))
	for _, t := range all {
		if t.Phase == "Ready" && t.Namespace != "" {
			out = append(out, internalVCluster{CloudSpaceID: t.CloudSpaceID, Name: t.Name, Namespace: t.Namespace})
		}
	}
	render.JSON(w, r, map[string]any{"data": out})
}
