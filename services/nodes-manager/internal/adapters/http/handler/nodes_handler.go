package handler

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"go.uber.org/zap"

	authMiddleware "github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/kubernetes/clusters"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/kubernetes/nodes"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/port"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/usecase"
)

// Node management across every cluster KubeOpera knows about: live node
// views, cordon/uncordon, drain, and cloud node groups. Nodes are
// cluster-scoped infrastructure, so the whole surface is super_admin only.

// registryMaxAge: how stale the cluster registry may be before a request
// re-reads it (clusters are registered from the UI at any time).
const registryMaxAge = time.Minute

// NodeManagement is what the node routes need.
type NodeManagement struct {
	Clusters *clusters.Registry
	Groups   *usecase.NodeGroupService
	Drains   *usecase.DrainService
	Actions  port.ActionLog // may be nil
	// Autopilot repairs and relieves nodes on its own; nil when off.
	Autopilot *usecase.Autopilot
	// Prices puts list prices on capacity snapshots; nil when off.
	Prices *usecase.Prices
	// HostClusterTag is the name the host cluster's node groups are tagged
	// with (k8s.io/cluster-autoscaler/<name>), when it differs from the
	// cluster's registered name.
	HostClusterTag string
}

// WithNodeManagement attaches the node management routes' dependencies.
func (h *Handler) WithNodeManagement(nm *NodeManagement) *Handler {
	h.nm = nm
	return h
}

func (h *Handler) registerNodeManagementRoutes(r chi.Router) {
	r.With(requireSuperAdmin).Get("/clusters", h.listClusters)
	r.Route("/clusters/{cluster}", func(r chi.Router) {
		r.Group(func(r chi.Router) {
			r.Use(requireSuperAdmin)
			r.Get("/nodes", h.listClusterNodes)
			r.Get("/nodes/{node}", h.getClusterNode)
			r.Get("/nodes/{node}/pods", h.nodePods)
			r.Get("/nodes/{node}/events", h.nodeEvents)
			r.Get("/nodes/{node}/actions", h.nodeActions)
			r.Post("/nodes/{node}/cordon", h.cordonNode)
			r.Post("/nodes/{node}/uncordon", h.uncordonNode)

			r.Get("/autopilot", h.autopilotStatus)
			r.Get("/nodegroups", h.listNodeGroups)
			r.Get("/nodegroups/{group}", h.getNodeGroup)
			r.Patch("/nodegroups/{group}", h.resizeNodeGroup)
		})
		// Drains are also started by agent-runtime's drain_node_action tool,
		// once a person has approved it there (it replaced action-agent-srv's
		// drain). The drain's own safety checks apply to it the same way.
		r.Group(func(r chi.Router) {
			r.Use(requireSuperAdminOrAgentRuntime)
			r.Get("/nodes/{node}/drain/preview", h.drainPreview)
			r.Post("/nodes/{node}/drain", h.startDrain)
			r.Get("/drains/current", h.currentDrain)
			r.Get("/drains/{drainId}", h.getDrain)
		})
	})
}

// agentRuntimeUserID is the user_id in agent-runtime's service tokens.
const agentRuntimeUserID = "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime"

func requireSuperAdminOrAgentRuntime(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c, ok := authMiddleware.ClaimsFromContext(r.Context()); ok && c.UserType == "service" && c.UserID == agentRuntimeUserID {
			next.ServeHTTP(w, r)
			return
		}
		requireSuperAdmin(next).ServeHTTP(w, r)
	})
}

func requireSuperAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claims, ok := authMiddleware.ClaimsFromContext(r.Context())
		if !ok || claims.UserType != "super_admin" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(ErrorResponse{Error: "super_admin only"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func actor(r *http.Request) string {
	if c, ok := authMiddleware.ClaimsFromContext(r.Context()); ok {
		if c.Email != "" {
			return c.Email
		}
		return c.UserID
	}
	return ""
}

// cluster resolves {cluster}, or writes the error and returns nil.
func (h *Handler) cluster(w http.ResponseWriter, r *http.Request) *clusters.Cluster {
	if h.nm == nil || h.nm.Clusters == nil {
		h.jsonError(w, "kubernetes access is not configured", http.StatusServiceUnavailable)
		return nil
	}
	h.nm.Clusters.RefreshIfStale(r.Context(), registryMaxAge)
	id := chi.URLParam(r, "cluster")
	if c, ok := h.nm.Clusters.Get(id); ok {
		return c
	}
	// Maybe registered since the last refresh.
	h.nm.Clusters.RefreshIfStale(r.Context(), 0)
	if c, ok := h.nm.Clusters.Get(id); ok {
		return c
	}
	h.jsonError(w, "cluster not found or not reachable: "+id, http.StatusNotFound)
	return nil
}

func (h *Handler) scope(c *clusters.Cluster) port.ClusterScope {
	name := c.Name
	if c.IsHost && h.nm.HostClusterTag != "" {
		name = h.nm.HostClusterTag
	}
	s := port.ClusterScope{ClusterID: c.ID, ClusterName: name, Provider: c.Provider, Region: c.Region}
	if c.Config != nil && !c.IsHost {
		s.APIServer = c.Config.Host
	}
	return s
}

func (h *Handler) listClusters(w http.ResponseWriter, r *http.Request) {
	if h.nm == nil || h.nm.Clusters == nil {
		h.jsonError(w, "kubernetes access is not configured", http.StatusServiceUnavailable)
		return
	}
	h.nm.Clusters.RefreshIfStale(r.Context(), registryMaxAge)
	out := []clusters.Info{}
	for _, c := range h.nm.Clusters.List() {
		out = append(out, c.Info)
	}
	h.jsonOK(w, map[string]any{"clusters": out})
}

func (h *Handler) listClusterNodes(w http.ResponseWriter, r *http.Request) {
	c := h.cluster(w, r)
	if c == nil {
		return
	}
	list, err := nodes.NewInspector(c.Kube, c.Metrics).List(r.Context())
	if err != nil {
		h.nodeError(w, err, "failed to list nodes")
		return
	}
	// Self-managed clusters carry no node group label; match instances.
	if h.nm.Groups != nil {
		idx := h.nm.Groups.InstanceGroups(r.Context(), h.scope(c))
		for i := range list {
			if list[i].NodeGroup == "" && list[i].InstanceID != "" {
				list[i].NodeGroup = idx[list[i].InstanceID]
			}
		}
	}
	metrics := true
	for _, n := range list {
		if n.Memory.Used == nil {
			metrics = false
			break
		}
	}
	h.jsonOK(w, map[string]any{"cluster": c.Info, "nodes": list, "metrics_available": metrics && len(list) > 0, "updated_at": time.Now()})
}

func (h *Handler) getClusterNode(w http.ResponseWriter, r *http.Request) {
	c := h.cluster(w, r)
	if c == nil {
		return
	}
	d, err := nodes.NewInspector(c.Kube, c.Metrics).Get(r.Context(), chi.URLParam(r, "node"))
	if err != nil {
		h.nodeError(w, err, "failed to read node")
		return
	}
	if d.NodeGroup == "" && d.InstanceID != "" && h.nm.Groups != nil {
		d.NodeGroup = h.nm.Groups.GroupOfInstance(r.Context(), h.scope(c), d.InstanceID)
	}
	h.jsonOK(w, d)
}

func (h *Handler) nodePods(w http.ResponseWriter, r *http.Request) {
	c := h.cluster(w, r)
	if c == nil {
		return
	}
	pods, err := nodes.NewInspector(c.Kube, c.Metrics).Pods(r.Context(), chi.URLParam(r, "node"))
	if err != nil {
		h.nodeError(w, err, "failed to list pods")
		return
	}
	h.jsonOK(w, map[string]any{"pods": pods})
}

func (h *Handler) nodeEvents(w http.ResponseWriter, r *http.Request) {
	c := h.cluster(w, r)
	if c == nil {
		return
	}
	events, err := nodes.NewInspector(c.Kube, c.Metrics).Events(r.Context(), chi.URLParam(r, "node"))
	if err != nil {
		h.nodeError(w, err, "failed to list events")
		return
	}
	h.jsonOK(w, map[string]any{"events": events})
}

func (h *Handler) nodeActions(w http.ResponseWriter, r *http.Request) {
	c := h.cluster(w, r)
	if c == nil {
		return
	}
	if h.nm.Actions == nil {
		h.jsonOK(w, map[string]any{"actions": []entity.NodeAction{}, "available": false})
		return
	}
	acts, err := h.nm.Actions.Recent(r.Context(), c.ID, chi.URLParam(r, "node"), 50)
	if err != nil {
		// History is optional (the database may be down); say so, don't fail.
		h.jsonOK(w, map[string]any{"actions": []entity.NodeAction{}, "available": false})
		return
	}
	h.jsonOK(w, map[string]any{"actions": acts, "available": true})
}

type cordonRequest struct {
	Reason string `json:"reason"`
}

func (h *Handler) cordonNode(w http.ResponseWriter, r *http.Request)   { h.setCordon(w, r, true) }
func (h *Handler) uncordonNode(w http.ResponseWriter, r *http.Request) { h.setCordon(w, r, false) }

func (h *Handler) setCordon(w http.ResponseWriter, r *http.Request, on bool) {
	c := h.cluster(w, r)
	if c == nil {
		return
	}
	var req cordonRequest
	if !decodeOptional(w, r, &req, h) {
		return
	}
	node := chi.URLParam(r, "node")
	action := "uncordon"
	if on {
		action = "cordon"
	}
	if d, ok := h.drainsRunningOn(c.ID, node); ok && !on {
		h.jsonError(w, "a drain is running on this node ("+d.ID+"); wait for it to finish before uncordoning", http.StatusConflict)
		return
	}
	err := nodes.NewInspector(c.Kube, c.Metrics).Cordon(r.Context(), node, on)
	result := "ok"
	if err != nil {
		result = "error: " + err.Error()
	}
	h.logger.Info("node "+action, zap.String("cluster", c.ID), zap.String("node", node),
		zap.String("actor", actor(r)), zap.String("reason", req.Reason), zap.String("result", result))
	if h.nm.Actions != nil {
		a := &entity.NodeAction{Cluster: c.ID, Target: node, Action: action, Actor: actor(r), Reason: req.Reason, Result: result}
		if rerr := h.nm.Actions.Record(r.Context(), a); rerr != nil {
			h.logger.Warn("recording node action failed", zap.Error(rerr))
		}
	}
	if err != nil {
		h.nodeError(w, err, action+" failed")
		return
	}
	h.jsonOK(w, map[string]any{"node": node, "unschedulable": on})
}

func (h *Handler) drainsRunningOn(cluster, node string) (*entity.Drain, bool) {
	if h.nm.Drains == nil {
		return nil, false
	}
	d, ok := h.nm.Drains.Running(cluster)
	if !ok || d.Node != node {
		return nil, false
	}
	return d, true
}

func (h *Handler) drainCluster(c *clusters.Cluster) usecase.DrainCluster {
	return usecase.DrainCluster{ID: c.ID, Scope: h.scope(c), Ops: nodes.NewInspector(c.Kube, c.Metrics)}
}

func (h *Handler) drainPreview(w http.ResponseWriter, r *http.Request) {
	c := h.cluster(w, r)
	if c == nil {
		return
	}
	if h.nm.Drains == nil {
		h.jsonError(w, "drain is not configured", http.StatusServiceUnavailable)
		return
	}
	p, err := h.nm.Drains.Preview(r.Context(), h.drainCluster(c), chi.URLParam(r, "node"))
	if err != nil {
		h.nodeError(w, err, "drain preview failed")
		return
	}
	h.jsonOK(w, p)
}

type drainRequest struct {
	ConfirmName  string `json:"confirm_name"`
	Reason       string `json:"reason"`
	Force        bool   `json:"force"`
	Surge        bool   `json:"surge"`
	TimeoutSecs  int    `json:"timeout_seconds"`
	GraceSeconds *int64 `json:"grace_seconds"`
}

func (h *Handler) startDrain(w http.ResponseWriter, r *http.Request) {
	c := h.cluster(w, r)
	if c == nil {
		return
	}
	if h.nm.Drains == nil {
		h.jsonError(w, "drain is not configured", http.StatusServiceUnavailable)
		return
	}
	var req drainRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req); err != nil {
		h.jsonError(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	d, err := h.nm.Drains.Start(r.Context(), h.drainCluster(c), usecase.DrainRequest{
		Node: chi.URLParam(r, "node"), ConfirmName: req.ConfirmName, Reason: req.Reason,
		Force: req.Force, Surge: req.Surge, TimeoutSecs: req.TimeoutSecs, GraceSeconds: req.GraceSeconds,
		Actor: actor(r),
	})
	if err != nil {
		h.drainError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, d)
}

func (h *Handler) currentDrain(w http.ResponseWriter, r *http.Request) {
	c := h.cluster(w, r)
	if c == nil {
		return
	}
	if h.nm.Drains != nil {
		if d, ok := h.nm.Drains.Running(c.ID); ok {
			h.jsonOK(w, map[string]any{"drain": d})
			return
		}
	}
	h.jsonOK(w, map[string]any{"drain": nil})
}

func (h *Handler) getDrain(w http.ResponseWriter, r *http.Request) {
	c := h.cluster(w, r)
	if c == nil {
		return
	}
	if h.nm.Drains == nil {
		h.jsonError(w, "drain is not configured", http.StatusServiceUnavailable)
		return
	}
	d, ok := h.nm.Drains.Get(r.Context(), chi.URLParam(r, "drainId"))
	if !ok || d.Cluster != c.ID {
		h.jsonError(w, "drain not found (drain progress is kept in memory and lost on restart)", http.StatusNotFound)
		return
	}
	h.jsonOK(w, d)
}

func (h *Handler) listNodeGroups(w http.ResponseWriter, r *http.Request) {
	c := h.cluster(w, r)
	if c == nil {
		return
	}
	if h.nm.Groups == nil {
		h.jsonError(w, "node groups are not configured", http.StatusServiceUnavailable)
		return
	}
	groups, err := h.nm.Groups.List(r.Context(), h.scope(c))
	if err != nil {
		h.nodeError(w, err, "failed to list node groups")
		return
	}
	h.attachNodeNames(r, c, groups)
	h.jsonOK(w, map[string]any{"cluster": c.Info, "node_groups": groups, "ceiling": h.nm.Groups.Ceiling()})
}

func (h *Handler) getNodeGroup(w http.ResponseWriter, r *http.Request) {
	c := h.cluster(w, r)
	if c == nil {
		return
	}
	if h.nm.Groups == nil {
		h.jsonError(w, "node groups are not configured", http.StatusServiceUnavailable)
		return
	}
	g, err := h.nm.Groups.Get(r.Context(), h.scope(c), chi.URLParam(r, "group"))
	if err != nil {
		h.nodeError(w, err, "failed to read node group")
		return
	}
	one := []entity.NodeGroup{*g}
	h.attachNodeNames(r, c, one)
	h.jsonOK(w, map[string]any{"node_group": one[0], "ceiling": h.nm.Groups.Ceiling()})
}

// attachNodeNames fills each instance's Kubernetes node name and capacity
// type by matching ProviderIDs.
func (h *Handler) attachNodeNames(r *http.Request, c *clusters.Cluster, groups []entity.NodeGroup) {
	list, err := nodes.NewInspector(c.Kube, nil).List(r.Context())
	if err != nil {
		return
	}
	byInstance := map[string]entity.NodeSummary{}
	for _, n := range list {
		if n.InstanceID != "" {
			byInstance[n.InstanceID] = n
		}
	}
	for gi := range groups {
		for ii := range groups[gi].Instances {
			inst := &groups[gi].Instances[ii]
			if n, ok := byInstance[inst.ID]; ok {
				inst.NodeName, inst.CapacityType = n.Name, n.CapacityType
			}
		}
	}
}

type resizeRequest struct {
	Min     *int   `json:"min"`
	Max     *int   `json:"max"`
	Desired *int   `json:"desired"`
	Reason  string `json:"reason"`
}

func (h *Handler) resizeNodeGroup(w http.ResponseWriter, r *http.Request) {
	c := h.cluster(w, r)
	if c == nil {
		return
	}
	if h.nm.Groups == nil {
		h.jsonError(w, "node groups are not configured", http.StatusServiceUnavailable)
		return
	}
	var req resizeRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req); err != nil {
		h.jsonError(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	res, err := h.nm.Groups.Resize(r.Context(), h.scope(c), chi.URLParam(r, "group"), usecase.ResizeRequest{
		Change: entity.SizeChange{Min: req.Min, Max: req.Max, Desired: req.Desired},
		Actor:  actor(r), Reason: req.Reason,
	})
	if err != nil {
		h.nodeError(w, err, "resize failed")
		return
	}
	h.jsonOK(w, res)
}

// autopilotStatus says whether the autopilot runs on this cluster and with
// which settings; its actions are in each node's action log.
func (h *Handler) autopilotStatus(w http.ResponseWriter, r *http.Request) {
	c := h.cluster(w, r)
	if c == nil {
		return
	}
	if h.nm.Autopilot == nil || !c.IsHost {
		h.jsonOK(w, map[string]any{"enabled": false})
		return
	}
	s := h.nm.Autopilot.Settings()
	h.jsonOK(w, map[string]any{
		"enabled": true,
		"repair": map[string]any{"enabled": s.RepairEnabled, "after_seconds": s.RepairAfter.Seconds(),
			"every_seconds": s.RepairEvery.Seconds(), "max_unhealthy_fraction": s.MaxUnhealthy},
		"relief": map[string]any{"enabled": s.ReliefEnabled, "memory_high": s.MemoryHigh, "memory_target": s.MemoryTarget,
			"memory_low": s.MemoryLow, "evictions_per_node": s.EvictionsPerNode, "eviction_window_seconds": s.EvictionWindow.Seconds()},
	})
}

// nodeError maps domain errors onto HTTP statuses.
func (h *Handler) nodeError(w http.ResponseWriter, err error, msg string) {
	status := http.StatusInternalServerError
	switch {
	case usecase.IsValidation(err), errors.Is(err, port.ErrInvalid):
		status = http.StatusBadRequest
	case errors.Is(err, port.ErrNodeNotFound), errors.Is(err, port.ErrNodeGroupNotFound):
		status = http.StatusNotFound
	case errors.Is(err, port.ErrForbidden), errors.Is(err, port.ErrLocked):
		status = http.StatusForbidden
	case errors.Is(err, port.ErrConflict):
		status = http.StatusConflict
	case errors.Is(err, port.ErrNotSupported):
		status = http.StatusNotImplemented
	case errors.Is(err, port.ErrNotConfigured):
		status = http.StatusServiceUnavailable
	}
	if status == http.StatusInternalServerError {
		h.logger.Error(msg, zap.Error(err))
		h.jsonError(w, msg+": "+err.Error(), status)
		return
	}
	h.jsonError(w, err.Error(), status)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// decodeOptional decodes a body when there is one.
func decodeOptional(w http.ResponseWriter, r *http.Request, v any, h *Handler) bool {
	if r.Body == nil || r.ContentLength == 0 {
		return true
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(v); err != nil && !errors.Is(err, io.EOF) {
		h.jsonError(w, "invalid JSON body", http.StatusBadRequest)
		return false
	}
	return true
}


// drainError answers a drain that could not start.
func (h *Handler) drainError(w http.ResponseWriter, err error) {
	var refused *usecase.RefusedError
	var busy *usecase.InProgressError
	switch {
	case errors.As(err, &refused):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": err.Error(), "refusals": refused.Reasons})
	case errors.As(err, &busy):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "drain": busy.Drain})
	case errors.Is(err, usecase.ErrRateLimited):
		h.jsonError(w, err.Error(), http.StatusTooManyRequests)
	default:
		h.nodeError(w, err, "drain failed to start")
	}
}
