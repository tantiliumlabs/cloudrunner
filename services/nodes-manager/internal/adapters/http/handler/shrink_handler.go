package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/kubernetes/clusters"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/kubernetes/headroom"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/kubernetes/karpenter"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/kubernetes/nodes"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/port"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/usecase"
)

// The shrink half of the capacity API: keep a pool's nodes before a ramp,
// and take one node out of a group no autoscaler manages. Elsewhere,
// lowering the placeholders is the shrink and the autoscaler does the rest.

// HoldRequest keeps a pool's nodes for a while.
type HoldRequest struct {
	Minutes int    `json:"minutes"`
	Reason  string `json:"reason"`
}

// How a hold is kept.
const (
	holdByBudget     = "disruption_budget"
	holdByAnnotation = "scale_down_disabled"
	// holdNotNeeded: no autoscaler runs, so nothing removes nodes.
	holdNotNeeded = "not_needed"
)

func (h *Handler) holdPool(w http.ResponseWriter, r *http.Request) {
	var req HoldRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		h.jsonError(w, "invalid body: "+err.Error(), http.StatusBadRequest)
		return
	}
	d := time.Duration(req.Minutes) * time.Minute
	if req.Minutes < 1 || d > karpenter.MaxHold || req.Reason == "" {
		h.jsonError(w, fmt.Sprintf("minutes must be between 1 and %d, and a reason is required", int(karpenter.MaxHold/time.Minute)), http.StatusBadRequest)
		return
	}
	h.changeHold(w, r, req.Reason, d)
}

func (h *Handler) releasePool(w http.ResponseWriter, r *http.Request) {
	h.changeHold(w, r, "", 0)
}

// changeHold holds the pool for d, or releases it when d is 0.
func (h *Handler) changeHold(w http.ResponseWriter, r *http.Request, reason string, d time.Duration) {
	kind, pool := chi.URLParam(r, "kind"), chi.URLParam(r, "pool")
	if err := headroom.ValidPool(kind, pool); err != nil {
		h.nodeError(w, err, "invalid pool")
		return
	}
	c := h.cluster(w, r)
	if c == nil {
		return
	}
	ctx, now := r.Context(), time.Now()
	var (
		method   string
		until    time.Time
		released bool
		err      error
	)
	if kind == entity.PoolKarpenter {
		method = holdByBudget
		if c.Karpenter == nil {
			h.nodeError(w, fmt.Errorf("%w: Karpenter isn't available on this cluster", port.ErrNotSupported), "")
			return
		}
		if d > 0 {
			until, err = c.Karpenter.HoldConsolidation(ctx, pool, now, d)
		} else {
			released, err = c.Karpenter.ReleaseConsolidation(ctx, pool)
		}
	} else {
		in := h.capacityInput(r, c)
		insp := nodes.NewInspector(c.Kube, c.Metrics)
		var caps entity.ClusterCapabilities
		if caps, err = insp.Capabilities(ctx, in); err == nil {
			switch {
			case d > 0 && (!caps.ClusterAutoscaler || in.NotAutoscaled(caps.Distribution, pool)):
				method = holdNotNeeded
			case d > 0 && caps.Distribution == entity.DistributionGKE:
				// GKE runs the autoscaler itself and doesn't document the
				// annotation; keeping the placeholders holds the nodes.
				err = fmt.Errorf("%w: on GKE keep the pool's placeholders instead", port.ErrNotSupported)
			case d > 0:
				method = holdByAnnotation
				until, err = insp.HoldScaleDown(ctx, pool, in.Groups, now, d)
			default:
				method = holdByAnnotation
				released, err = insp.ReleaseScaleDown(ctx, pool, in.Groups)
			}
		}
	}
	if err != nil {
		h.holdError(w, r, c, kind, pool, reason, err)
		return
	}
	out := map[string]any{"cluster": c.ID, "pool": pool, "kind": kind, "method": method}
	if d > 0 {
		if !until.IsZero() {
			out["until"] = until
		}
		// Renewals that changed nothing aren't recorded: until is then
		// sooner than was asked for.
		if method != holdNotNeeded && !until.Before(now.Add(d).Truncate(time.Second)) {
			h.recordCapacity(r, c, "capacity.hold", kind+"/"+pool, reason, "until "+until.Format(time.RFC3339), nil)
		}
	} else {
		out["released"] = released
		if released {
			h.recordCapacity(r, c, "capacity.release", kind+"/"+pool, reason, "", nil)
		}
	}
	h.jsonOK(w, out)
}

func (h *Handler) holdError(w http.ResponseWriter, r *http.Request, c *clusters.Cluster, kind, pool, reason string, err error) {
	h.recordCapacity(r, c, "capacity.hold", kind+"/"+pool, reason, "", err)
	switch {
	case errors.Is(err, karpenter.ErrBudgetsOwned), errors.Is(err, karpenter.ErrConflict):
		h.jsonError(w, err.Error(), http.StatusConflict)
	case kind == entity.PoolKarpenter:
		h.karpenterError(w, "hold node pool", err)
	default:
		h.nodeError(w, err, "failed to hold the node group")
	}
}

// RemoveNodeRequest takes one node out of a group.
type RemoveNodeRequest struct {
	Reason string `json:"reason"`
}

// removeNode drains the group's least used node and removes it. It answers
// 202 with the drain, which carries on in the background. Only on our own
// clusters: our cloud credentials are for our account.
func (h *Handler) removeNode(w http.ResponseWriter, r *http.Request) {
	var req RemoveNodeRequest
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
	if h.nm.Groups == nil || h.nm.Drains == nil || c.TenantID != "" {
		h.jsonError(w, "nodes can't be removed on this cluster", http.StatusNotImplemented)
		return
	}
	d, err := h.nm.Drains.RemoveNode(r.Context(), h.drainCluster(c), nodes.NewInspector(c.Kube, c.Metrics),
		chi.URLParam(r, "group"), actor(r), req.Reason)
	if err != nil {
		var none *usecase.NothingToRemoveError
		if errors.As(err, &none) {
			writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "reasons": none.Reasons})
			return
		}
		h.drainError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, d)
}

// capacityDrain lets Plimsoll follow a removal it asked for.
func (h *Handler) capacityDrain(w http.ResponseWriter, r *http.Request) {
	if h.nm == nil || h.nm.Drains == nil {
		h.jsonError(w, "drains are not configured", http.StatusServiceUnavailable)
		return
	}
	d, ok := h.nm.Drains.Get(r.Context(), chi.URLParam(r, "id"))
	if !ok {
		h.jsonError(w, "drain not found", http.StatusNotFound)
		return
	}
	h.jsonOK(w, d)
}

func (h *Handler) recordCapacity(r *http.Request, c *clusters.Cluster, action, target, reason, after string, failed error) {
	who := actor(r)
	h.logger.Info(action, zap.String("cluster", c.ID), zap.String("target", target), zap.String("user", who), zap.Error(failed))
	if h.nm == nil || h.nm.Actions == nil {
		return
	}
	a := &entity.NodeAction{Cluster: c.ID, Target: target, Action: action, Actor: who, Reason: reason, Result: "ok", CreatedAt: time.Now()}
	if after != "" {
		b, _ := json.Marshal(after)
		a.After = string(b)
	}
	if failed != nil {
		a.Result = "error: " + failed.Error()
	}
	if err := h.nm.Actions.Record(r.Context(), a); err != nil {
		h.logger.Debug("recording capacity change failed", zap.Error(err))
	}
}
