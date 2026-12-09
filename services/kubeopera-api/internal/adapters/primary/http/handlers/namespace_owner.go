package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

// vClusterNamespacePrefix is how tenant-controller names a vCluster's host
// namespace: vcluster-<Tenant CR name>.
const vClusterNamespacePrefix = "vcluster-"

type appFinder interface {
	FindAll(ctx context.Context, filter ports.AppFilter) ([]*models.App, int, error)
}

// NamespaceOwnerHandler serves GET /internal/v1/namespace-owner?namespace=
// (InternalAPIKey) for agent-runtime: which tenant owns a host-cluster
// namespace, so an automatic run on an anomaly there is scoped to that
// tenant and spends against its AI budget.
//
//	200 {"namespace", "platform": true}              not a vCluster namespace
//	200 {"namespace", "tenant_id", "tenant_cr_name"} a tenant's vCluster
//	404                                               a vCluster with no known tenant
type NamespaceOwnerHandler struct {
	apps   appFinder
	logger *zap.Logger
}

func NewNamespaceOwnerHandler(apps appFinder, logger *zap.Logger) *NamespaceOwnerHandler {
	return &NamespaceOwnerHandler{apps: apps, logger: logger}
}

type namespaceOwner struct {
	Namespace    string `json:"namespace"`
	Platform     bool   `json:"platform,omitempty"`
	TenantID     string `json:"tenant_id,omitempty"`
	TenantCRName string `json:"tenant_cr_name,omitempty"`
}

func (h *NamespaceOwnerHandler) Get(w http.ResponseWriter, r *http.Request) {
	ns := strings.TrimSpace(r.URL.Query().Get("namespace"))
	if ns == "" {
		http.Error(w, "namespace is required", http.StatusBadRequest)
		return
	}
	out := namespaceOwner{Namespace: ns}
	name, isVCluster := strings.CutPrefix(ns, vClusterNamespacePrefix)
	if !isVCluster || name == "" {
		out.Platform = true
		writeOwner(w, out)
		return
	}
	apps, _, err := h.apps.FindAll(r.Context(), ports.AppFilter{TenantCRName: name, PerPage: 20})
	if err != nil {
		h.logger.Error("namespace owner lookup failed", zap.String("namespace", ns), zap.Error(err))
		http.Error(w, "lookup failed", http.StatusInternalServerError)
		return
	}
	for _, a := range apps {
		if a.TenantID != "" {
			out.TenantID, out.TenantCRName = a.TenantID, name
			writeOwner(w, out)
			return
		}
	}
	http.Error(w, "no tenant known for this namespace", http.StatusNotFound)
}

func writeOwner(w http.ResponseWriter, v namespaceOwner) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
