package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"go.uber.org/zap"
	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/kubernetes/clusters"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/kubernetes/karpenter"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
)

// Karpenter management across every cluster KubeOpera knows about
// (/api/v1/karpenter/...). Node pools are cluster-scoped infrastructure, so
// the whole surface is super_admin only. Clusters come from the same
// registry as the node pages (h.cluster in nodes_handler.go).
//
// Pools and classes that Flux, Argo CD or Helm own are read-only here: an
// edit would be reverted on their next sync, and Git is where those specs
// live. Changing one returns 409 with where to change it instead.

func (h *Handler) registerKarpenterRoutes(r chi.Router) {
	r.Route("/karpenter", func(r chi.Router) {
		r.Use(requireSuperAdmin)
		r.Get("/clusters", h.karpenterClusters)
		r.Route("/clusters/{cluster}", func(r chi.Router) {
			r.Get("/", h.karpenterCluster)

			r.Get("/nodepools", h.kListNodePools)
			r.Post("/nodepools", h.kCreateNodePool)
			r.Get("/nodepools/{name}", h.kGetNodePool)
			r.Put("/nodepools/{name}", h.kUpdateNodePool)
			r.Delete("/nodepools/{name}", h.kDeleteNodePool)

			r.Get("/nodeclaims", h.kListNodeClaims)
			r.Delete("/nodeclaims/{name}", h.kDeleteNodeClaim)

			r.Get("/nodeclasses", h.kListNodeClasses)
			r.Post("/nodeclasses", h.kCreateNodeClass)
			r.Get("/nodeclasses/{kind}/{name}", h.kGetNodeClass)
			r.Put("/nodeclasses/{kind}/{name}", h.kUpdateNodeClass)
			r.Delete("/nodeclasses/{kind}/{name}", h.kDeleteNodeClass)
		})
	})
}

func clusterView(ctx context.Context, c *clusters.Cluster, refresh bool) entity.ClusterKarpenter {
	return entity.ClusterKarpenter{
		ID: c.ID, Name: c.Name, Provider: c.Provider, Region: c.Region, IsHost: c.IsHost,
		Karpenter: c.Karpenter.Status(ctx, refresh),
	}
}

func (h *Handler) karpenterClusters(w http.ResponseWriter, r *http.Request) {
	if h.nm == nil || h.nm.Clusters == nil {
		h.jsonOK(w, []entity.ClusterKarpenter{})
		return
	}
	h.nm.Clusters.RefreshIfStale(r.Context(), registryMaxAge)
	list := h.nm.Clusters.List()
	out := make([]entity.ClusterKarpenter, len(list))
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	refresh := r.URL.Query().Get("refresh") == "1"
	var wg sync.WaitGroup
	for i, c := range list {
		wg.Add(1)
		go func(i int, c *clusters.Cluster) {
			defer wg.Done()
			out[i] = clusterView(ctx, c, refresh)
		}(i, c)
	}
	wg.Wait()
	h.jsonOK(w, out)
}

func (h *Handler) karpenterCluster(w http.ResponseWriter, r *http.Request) {
	if c := h.cluster(w, r); c != nil {
		h.jsonOK(w, clusterView(r.Context(), c, r.URL.Query().Get("refresh") == "1"))
	}
}

// --- NodePools ---

func (h *Handler) kListNodePools(w http.ResponseWriter, r *http.Request) {
	c := h.cluster(w, r)
	if c == nil {
		return
	}
	pools, err := c.Karpenter.ListNodePools(r.Context())
	if err != nil {
		h.karpenterError(w, "list node pools", err)
		return
	}
	h.jsonOK(w, pools)
}

func (h *Handler) kGetNodePool(w http.ResponseWriter, r *http.Request) {
	c := h.cluster(w, r)
	if c == nil {
		return
	}
	p, err := c.Karpenter.GetNodePool(r.Context(), chi.URLParam(r, "name"))
	if err != nil {
		h.karpenterError(w, "get node pool", err)
		return
	}
	h.jsonOK(w, p)
}

func (h *Handler) kCreateNodePool(w http.ResponseWriter, r *http.Request) {
	c := h.cluster(w, r)
	if c == nil {
		return
	}
	var p entity.NodePool
	if !h.decode(w, r, &p) {
		return
	}
	if err := karpenter.ValidateNodePool(&p); err != nil {
		h.jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := c.Karpenter.CreateNodePool(r.Context(), &p); err != nil {
		h.karpenterError(w, "create node pool", err)
		return
	}
	h.audit(r, c, "nodepool.create", p.Name)
	h.jsonCreated(w, map[string]string{"status": "created", "name": p.Name})
}

func (h *Handler) kUpdateNodePool(w http.ResponseWriter, r *http.Request) {
	c := h.cluster(w, r)
	if c == nil {
		return
	}
	var p entity.NodePool
	if !h.decode(w, r, &p) {
		return
	}
	p.Name = chi.URLParam(r, "name")
	if h.gitOwned(w, r, c, "NodePool", "", p.Name) {
		return
	}
	if err := karpenter.ValidateNodePool(&p); err != nil {
		h.jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := c.Karpenter.UpdateNodePool(r.Context(), &p); err != nil {
		h.karpenterError(w, "update node pool", err)
		return
	}
	h.audit(r, c, "nodepool.update", p.Name)
	h.jsonOK(w, map[string]string{"status": "updated", "name": p.Name})
}

func (h *Handler) kDeleteNodePool(w http.ResponseWriter, r *http.Request) {
	c := h.cluster(w, r)
	if c == nil {
		return
	}
	name := chi.URLParam(r, "name")
	if h.gitOwned(w, r, c, "NodePool", "", name) {
		return
	}
	if err := c.Karpenter.DeleteNodePool(r.Context(), name); err != nil {
		h.karpenterError(w, "delete node pool", err)
		return
	}
	h.audit(r, c, "nodepool.delete", name)
	w.WriteHeader(http.StatusNoContent)
}

// --- NodeClaims ---

func (h *Handler) kListNodeClaims(w http.ResponseWriter, r *http.Request) {
	c := h.cluster(w, r)
	if c == nil {
		return
	}
	claims, err := c.Karpenter.ListNodeClaims(r.Context(), r.URL.Query().Get("nodepool"))
	if err != nil {
		h.karpenterError(w, "list node claims", err)
		return
	}
	h.jsonOK(w, claims)
}

func (h *Handler) kDeleteNodeClaim(w http.ResponseWriter, r *http.Request) {
	c := h.cluster(w, r)
	if c == nil {
		return
	}
	name := chi.URLParam(r, "name")
	if err := c.Karpenter.DeleteNodeClaim(r.Context(), name); err != nil {
		h.karpenterError(w, "delete node claim", err)
		return
	}
	h.audit(r, c, "nodeclaim.delete", name)
	w.WriteHeader(http.StatusNoContent)
}

// --- NodeClasses ---

type nodeClassRequest struct {
	Kind string                 `json:"kind"`
	Name string                 `json:"name"`
	Spec map[string]interface{} `json:"spec"`
}

func (h *Handler) kListNodeClasses(w http.ResponseWriter, r *http.Request) {
	c := h.cluster(w, r)
	if c == nil {
		return
	}
	ncs, err := c.Karpenter.ListNodeClasses(r.Context())
	if err != nil {
		h.karpenterError(w, "list node classes", err)
		return
	}
	h.jsonOK(w, ncs)
}

func (h *Handler) kGetNodeClass(w http.ResponseWriter, r *http.Request) {
	c := h.cluster(w, r)
	if c == nil {
		return
	}
	nc, err := c.Karpenter.GetNodeClass(r.Context(), chi.URLParam(r, "kind"), chi.URLParam(r, "name"))
	if err != nil {
		h.karpenterError(w, "get node class", err)
		return
	}
	h.jsonOK(w, nc)
}

func (h *Handler) kCreateNodeClass(w http.ResponseWriter, r *http.Request) {
	c := h.cluster(w, r)
	if c == nil {
		return
	}
	var req nodeClassRequest
	if !h.decode(w, r, &req) {
		return
	}
	if req.Kind == "" || req.Name == "" || req.Spec == nil {
		h.jsonError(w, "kind, name and spec are required", http.StatusBadRequest)
		return
	}
	if err := c.Karpenter.CreateNodeClass(r.Context(), req.Kind, req.Name, req.Spec); err != nil {
		h.karpenterError(w, "create node class", err)
		return
	}
	h.audit(r, c, "nodeclass.create", req.Kind+"/"+req.Name)
	h.jsonCreated(w, map[string]string{"status": "created", "kind": req.Kind, "name": req.Name})
}

func (h *Handler) kUpdateNodeClass(w http.ResponseWriter, r *http.Request) {
	c := h.cluster(w, r)
	if c == nil {
		return
	}
	var req nodeClassRequest
	if !h.decode(w, r, &req) {
		return
	}
	if req.Spec == nil {
		h.jsonError(w, "spec is required", http.StatusBadRequest)
		return
	}
	kind, name := chi.URLParam(r, "kind"), chi.URLParam(r, "name")
	if h.gitOwned(w, r, c, "NodeClass", kind, name) {
		return
	}
	if err := c.Karpenter.UpdateNodeClass(r.Context(), kind, name, req.Spec); err != nil {
		h.karpenterError(w, "update node class", err)
		return
	}
	h.audit(r, c, "nodeclass.update", kind+"/"+name)
	h.jsonOK(w, map[string]string{"status": "updated", "kind": kind, "name": name})
}

func (h *Handler) kDeleteNodeClass(w http.ResponseWriter, r *http.Request) {
	c := h.cluster(w, r)
	if c == nil {
		return
	}
	kind, name := chi.URLParam(r, "kind"), chi.URLParam(r, "name")
	if h.gitOwned(w, r, c, "NodeClass", kind, name) {
		return
	}
	if err := c.Karpenter.DeleteNodeClass(r.Context(), kind, name); err != nil {
		h.karpenterError(w, "delete node class", err)
		return
	}
	h.audit(r, c, "nodeclass.delete", kind+"/"+name)
	w.WriteHeader(http.StatusNoContent)
}

// --- helpers ---

func (h *Handler) decode(w http.ResponseWriter, r *http.Request, v interface{}) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		h.jsonError(w, "invalid request body: "+err.Error(), http.StatusBadRequest)
		return false
	}
	return true
}

func (h *Handler) jsonCreated(w http.ResponseWriter, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		h.logger.Error("failed to encode json response", zap.Error(err))
	}
}

// karpenterError maps adapter/API errors to a status. Kubernetes validation
// messages (CRD schema, webhooks) are passed through: they're what tells the
// user which field is wrong.
func (h *Handler) karpenterError(w http.ResponseWriter, op string, err error) {
	switch {
	case errors.Is(err, karpenter.ErrNotInstalled):
		h.jsonError(w, err.Error(), http.StatusConflict)
	case errors.Is(err, karpenter.ErrNotFound):
		h.jsonError(w, "not found", http.StatusNotFound)
	case errors.Is(err, karpenter.ErrAlreadyExists):
		h.jsonError(w, "already exists", http.StatusConflict)
	case errors.Is(err, karpenter.ErrUnknownNodeClassKind):
		h.jsonError(w, err.Error(), http.StatusBadRequest)
	case apierrors.IsInvalid(err), apierrors.IsBadRequest(err):
		h.jsonError(w, err.Error(), http.StatusUnprocessableEntity)
	case apierrors.IsForbidden(err):
		h.jsonError(w, "nodes-manager is not allowed to "+op+" on this cluster: "+err.Error(), http.StatusForbidden)
	default:
		h.logger.Warn("karpenter request failed", zap.String("op", op), zap.Error(err))
		h.jsonError(w, op+" failed: "+err.Error(), http.StatusBadGateway)
	}
}

// gitOwned reports (and answers 409) when the object is owned by Flux,
// Argo CD or Helm. A lookup error is left for the write itself to report.
func (h *Handler) gitOwned(w http.ResponseWriter, r *http.Request, c *clusters.Cluster, what, kind, name string) bool {
	owner := ""
	switch what {
	case "NodePool":
		if p, err := c.Karpenter.GetNodePool(r.Context(), name); err == nil {
			owner = p.ManagedBy
		}
	case "NodeClass":
		if nc, err := c.Karpenter.GetNodeClass(r.Context(), kind, name); err == nil {
			owner = nc.ManagedBy
		}
	}
	if owner == "" {
		return false
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusConflict)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"error":      what + " " + name + " is managed by " + owner + "; change it in Git (an edit here would be reverted on the next sync)",
		"managed_by": owner,
	})
	return true
}

// audit logs the change and records it in the node action log, so it shows
// in the dashboard's history next to cordons, drains and resizes.
func (h *Handler) audit(r *http.Request, c *clusters.Cluster, action, target string) {
	who := actor(r)
	h.logger.Info("karpenter change",
		zap.String("action", action), zap.String("cluster", c.ID), zap.String("target", target), zap.String("user", who))
	if h.nm == nil || h.nm.Actions == nil {
		return
	}
	act := &entity.NodeAction{Cluster: c.ID, Target: target, Action: "karpenter." + action, Actor: who, Result: "ok", CreatedAt: time.Now()}
	if err := h.nm.Actions.Record(r.Context(), act); err != nil {
		h.logger.Debug("recording karpenter change failed", zap.Error(err))
	}
}
