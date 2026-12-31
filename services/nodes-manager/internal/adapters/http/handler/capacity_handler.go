package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"go.uber.org/zap"

	authMiddleware "github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/kubernetes/clusters"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/kubernetes/headroom"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/kubernetes/nodes"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/port"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/usecase"
)

// Capacity routes (/api/v1/capacity) for Plimsoll, the capacity agent. It
// decides; nodes-manager is the only thing that touches clusters and clouds.
// Super admins may read them too.

// plimsollUserID is the user_id in Plimsoll's service tokens.
const plimsollUserID = "plimsoll"

func (h *Handler) registerCapacityRoutes(r chi.Router) {
	r.Route("/capacity", func(r chi.Router) {
		r.Use(requireSuperAdminOrPlimsoll)
		r.Get("/clusters", h.capacityClusters)
		r.Get("/clusters/{cluster}/snapshot", h.capacitySnapshot)
		r.Get("/clusters/{cluster}/headroom", h.listHeadroom)
		r.Put("/clusters/{cluster}/headroom/{kind}/{pool}", h.setHeadroom)
		r.Post("/clusters/{cluster}/nodegroups/{group}/raise", h.raiseNodeGroup)
		r.Put("/clusters/{cluster}/holds/{kind}/{pool}", h.holdPool)
		r.Delete("/clusters/{cluster}/holds/{kind}/{pool}", h.releasePool)
		r.Post("/clusters/{cluster}/nodegroups/{group}/remove-node", h.removeNode)
		r.Get("/drains/{id}", h.capacityDrain)
	})
}

func requireSuperAdminOrPlimsoll(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := authMiddleware.ClaimsFromContext(r.Context())
		if ok && (c.UserType == "super_admin" || (c.UserType == "service" && c.UserID == plimsollUserID)) {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(ErrorResponse{Error: "super_admin only"})
	})
}

// capacityClusters lists the clusters whose capacity can be managed.
func (h *Handler) capacityClusters(w http.ResponseWriter, r *http.Request) { h.listClusters(w, r) }

// capacitySnapshot is one cluster's capacity now.
func (h *Handler) capacitySnapshot(w http.ResponseWriter, r *http.Request) {
	c := h.cluster(w, r)
	if c == nil {
		return
	}
	s, err := nodes.NewInspector(c.Kube, c.Metrics).Snapshot(r.Context(), h.capacityInput(r, c))
	if err != nil {
		h.nodeError(w, err, "failed to read the cluster's capacity")
		return
	}
	if h.nm.Prices != nil {
		cloud := s.Capabilities.Cloud
		if cloud == "" {
			cloud = c.Provider
		}
		h.nm.Prices.PriceSnapshot(r.Context(), cloud, s)
	}
	h.jsonOK(w, map[string]any{"cluster": c.Info, "snapshot": s})
}

func (h *Handler) capacityInput(r *http.Request, c *clusters.Cluster) nodes.CapacityInput {
	in := nodes.CapacityInput{Cloud: c.Provider, TKS: c.IsTKS}
	if c.Karpenter != nil {
		in.Karpenter = c.Karpenter
	}
	// Our cloud credentials are for our own account. In a tenant's account
	// they would find nothing, or a group of ours with the same name.
	if h.nm.Groups == nil || c.TenantID != "" {
		return in
	}
	groups, err := h.nm.Groups.List(r.Context(), h.scope(c))
	// A cloud with no adapter or no credentials isn't a fault: its Karpenter
	// pools need neither. Any other error is.
	in.GroupsSupported = !errors.Is(err, port.ErrNotSupported) && !errors.Is(err, port.ErrNotConfigured)
	if err != nil {
		in.GroupsErr = err
		return in
	}
	in.Groups, in.Autoscaled = map[string]string{}, map[string]bool{}
	for _, g := range groups {
		in.Autoscaled[g.ID] = g.AutoscalerManaged
		for _, inst := range g.Instances {
			in.Groups[inst.ID] = g.ID
		}
	}
	return in
}

// listHeadroom lists the cluster's placeholder sets.
func (h *Handler) listHeadroom(w http.ResponseWriter, r *http.Request) {
	c := h.cluster(w, r)
	if c == nil {
		return
	}
	sets, err := headroom.New(c.Kube).List(r.Context())
	if err != nil {
		h.nodeError(w, err, "failed to read the placeholders")
		return
	}
	h.jsonOK(w, map[string]any{"cluster": c.ID, "headroom": sets})
}

// SetHeadroomRequest sizes one pool's placeholders.
type SetHeadroomRequest struct {
	Replicas       int32  `json:"replicas"`
	PodCPUMillis   int64  `json:"pod_cpu_millis"`
	PodMemoryBytes int64  `json:"pod_memory_bytes"`
	Reason         string `json:"reason"`
	// OnlyRaise refuses a change that would lower what the pool holds.
	OnlyRaise bool `json:"only_raise"`
}

// setHeadroom sizes one pool's placeholders. Repeating it changes nothing.
func (h *Handler) setHeadroom(w http.ResponseWriter, r *http.Request) {
	var req SetHeadroomRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		h.jsonError(w, "invalid body: "+err.Error(), http.StatusBadRequest)
		return
	}
	ch := headroom.Change{
		Replicas: req.Replicas, PodCPUMillis: req.PodCPUMillis, PodMemoryBytes: req.PodMemoryBytes,
		Actor: actor(r), Reason: req.Reason, OnlyRaise: req.OnlyRaise,
	}
	if err := ch.Validate(); err != nil {
		h.nodeError(w, err, "invalid change")
		return
	}
	c := h.cluster(w, r)
	if c == nil {
		return
	}
	kind, pool := chi.URLParam(r, "kind"), chi.URLParam(r, "pool")
	ctx := r.Context()
	target, err := nodes.NewInspector(c.Kube, c.Metrics).HeadroomTarget(ctx, h.capacityInput(r, c), kind, pool)
	if err != nil {
		h.nodeError(w, err, "failed to place the placeholders")
		return
	}
	m := headroom.New(c.Kube)
	before, err := m.Get(ctx, kind, pool)
	if err != nil {
		h.nodeError(w, err, "failed to read the placeholders")
		return
	}
	after, err := m.Set(ctx, target, ch)
	if errors.Is(err, headroom.ErrWouldLower) {
		h.jsonError(w, err.Error(), http.StatusConflict)
		return
	}
	if err != nil {
		h.recordHeadroom(r, c, kind, pool, req.Reason, before, nil, err)
		h.nodeError(w, err, "failed to set the placeholders")
		return
	}
	if before == nil || before.Replicas != after.Replicas || before.PodCPUMillis != after.PodCPUMillis ||
		before.PodMemoryBytes != after.PodMemoryBytes {
		h.recordHeadroom(r, c, kind, pool, req.Reason, before, after, nil)
	}
	h.jsonOK(w, map[string]any{"cluster": c.ID, "headroom": after})
}

func (h *Handler) recordHeadroom(r *http.Request, c *clusters.Cluster, kind, pool, reason string,
	before, after *entity.HeadroomSet, failed error) {
	who := actor(r)
	h.logger.Info("headroom change", zap.String("cluster", c.ID), zap.String("pool", kind+"/"+pool),
		zap.String("user", who), zap.Error(failed))
	if h.nm == nil || h.nm.Actions == nil {
		return
	}
	a := &entity.NodeAction{Cluster: c.ID, Target: kind + "/" + pool, Action: "headroom.set", Actor: who,
		Reason: reason, Result: "ok", CreatedAt: time.Now()}
	if before != nil {
		b, _ := json.Marshal(before)
		a.Before = string(b)
	}
	if after != nil {
		b, _ := json.Marshal(after)
		a.After = string(b)
	}
	if failed != nil {
		a.Result = "error: " + failed.Error()
	}
	if err := h.nm.Actions.Record(r.Context(), a); err != nil {
		h.logger.Debug("recording headroom change failed", zap.Error(err))
	}
}

// RaiseNodeGroupRequest asks for a node group's desired size.
type RaiseNodeGroupRequest struct {
	Desired int    `json:"desired"`
	Reason  string `json:"reason"`
}

// raiseNodeGroup raises a node group's desired size, for groups no
// autoscaler manages (placeholders would buy nothing there). It never
// lowers one: removing nodes goes through a drain. Only the platform's own
// clusters: our cloud credentials are for our account.
func (h *Handler) raiseNodeGroup(w http.ResponseWriter, r *http.Request) {
	var req RaiseNodeGroupRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		h.jsonError(w, "invalid body: "+err.Error(), http.StatusBadRequest)
		return
	}
	c := h.cluster(w, r)
	if c == nil {
		return
	}
	if h.nm.Groups == nil || c.TenantID != "" {
		h.jsonError(w, "node groups can't be changed on this cluster", http.StatusNotImplemented)
		return
	}
	id := chi.URLParam(r, "group")
	g, err := h.nm.Groups.Get(r.Context(), h.scope(c), id)
	if err != nil {
		h.nodeError(w, err, "failed to read the node group")
		return
	}
	switch {
	case req.Desired == g.Desired:
		h.jsonOK(w, map[string]any{"cluster": c.ID, "node_group": g, "changed": false})
		return
	case req.Desired < g.Desired:
		h.jsonError(w, fmt.Sprintf("desired %d is below the group's %d; this route only raises", req.Desired, g.Desired),
			http.StatusConflict)
		return
	case g.AutoscalerManaged:
		h.jsonError(w, "an autoscaler manages "+g.Name+"; raise its placeholders instead", http.StatusConflict)
		return
	}
	desired := req.Desired
	res, err := h.nm.Groups.Resize(r.Context(), h.scope(c), id, usecase.ResizeRequest{
		Change: entity.SizeChange{Desired: &desired}, Actor: actor(r), Reason: req.Reason,
	})
	if err != nil {
		h.nodeError(w, err, "raise failed")
		return
	}
	h.jsonOK(w, map[string]any{"cluster": c.ID, "node_group": res.After, "changed": true, "warnings": res.Warnings})
}
