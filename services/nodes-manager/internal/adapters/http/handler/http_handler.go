package handler

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"go.uber.org/zap"

	authMiddleware "github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/kubernetes/clusters"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/kubernetes/karpenter"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/repository/postgres"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/repository"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/service"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/pkg/algorithm"
)

// Handler holds all HTTP handler dependencies
type Handler struct {
	nodeRepo     repository.NodeRepository
	eventRepo    *postgres.ScalingEventRepository
	decisionRepo *postgres.SchedulingDecisionRepository
	spotAdvisor  *service.SpotAdvisor
	logger       *zap.Logger
	nm           *NodeManagement // nil: node management routes answer 503
}

// NewHandler creates a new Handler
func NewHandler(
	nodeRepo repository.NodeRepository,
	eventRepo *postgres.ScalingEventRepository,
	decisionRepo *postgres.SchedulingDecisionRepository,
	logger *zap.Logger,
) *Handler {
	return &Handler{
		nodeRepo:     nodeRepo,
		eventRepo:    eventRepo,
		decisionRepo: decisionRepo,
		spotAdvisor:  service.NewSpotAdvisor(),
		logger:       logger,
	}
}

// RegisterRoutes wires all routes onto the chi router
func (h *Handler) RegisterRoutes(r chi.Router, jwtAuth *authMiddleware.JWTAuth) {
	r.Get("/healthz", h.healthz)

	r.Route("/api/v1", func(r chi.Router) {
		r.Use(authMiddleware.RequireAuth(jwtAuth))

		// Older read-only views (the Node Pools page and agent-runtime's
		// tools use some of them). They describe the platform's own nodes,
		// so customers can't read them. The write routes that sat here
		// (a drain that only changed a database row, an optimize trigger
		// that did nothing, NodePool create/delete/consolidate, simulate)
		// were removed: node writes go through the super admin routes below.
		r.Group(func(r chi.Router) {
			r.Use(authMiddleware.RequireNonCustomer)
			r.Get("/nodes", h.listNodes)
			r.Get("/nodes/{id}", h.getNode)
			r.Get("/decisions", h.listDecisions)
			r.Get("/optimize/plan", h.optimizePlan)
			r.Get("/nodepools", h.listNodePools)
			r.Get("/nodepools/{name}", h.getNodePool)
			r.Get("/nodepools/{name}/nodeclaims", h.listNodeClaims)
			r.Get("/spot/market", h.spotMarket)
			r.Get("/workloads/placement", h.workloadPlacement)
		})

		// Super admin node management, per cluster.
		h.registerNodeManagementRoutes(r)
		// Super admin Karpenter management, per cluster.
		h.registerKarpenterRoutes(r)
		// Capacity facts for Plimsoll, the capacity agent.
		h.registerCapacityRoutes(r)
	})
}

// --- Handlers ---

func (h *Handler) healthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if err := json.NewEncoder(w).Encode(map[string]string{"status": "ok"}); err != nil {
		h.logger.Error("failed to encode health response", zap.Error(err))
	}
}

func (h *Handler) listNodes(w http.ResponseWriter, r *http.Request) {
	nodes, err := h.nodeRepo.GetAll(r.Context())
	if err != nil {
		h.jsonError(w, "failed to list nodes", http.StatusInternalServerError)
		return
	}

	resp := make([]NodeResponse, 0, len(nodes))
	for _, n := range nodes {
		resp = append(resp, toNodeResponse(n))
	}
	h.jsonOK(w, resp)
}

func (h *Handler) getNode(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	node, err := h.nodeRepo.GetByID(r.Context(), id)
	if err != nil {
		h.jsonError(w, "node not found", http.StatusNotFound)
		return
	}
	h.jsonOK(w, toNodeResponse(node))
}

func (h *Handler) listDecisions(w http.ResponseWriter, r *http.Request) {
	clusterID := r.URL.Query().Get("cluster_id")
	limit := 50
	if l := r.URL.Query().Get("limit"); l != "" {
		if n, err := strconv.Atoi(l); err == nil && n > 0 {
			limit = n
		}
	}

	decisions, err := h.decisionRepo.List(r.Context(), clusterID, limit)
	if err != nil {
		h.jsonError(w, "failed to list decisions", http.StatusInternalServerError)
		return
	}

	resp := make([]SchedulingDecisionResponse, 0, len(decisions))
	for _, d := range decisions {
		resp = append(resp, SchedulingDecisionResponse{
			ID:            d.ID,
			ClusterID:     d.ClusterID,
			PodName:       d.PodName,
			Namespace:     d.Namespace,
			SelectedNode:  d.SelectedNode,
			WorkloadClass: d.WorkloadClass,
			TotalScore:    d.TotalScore,
			Dimensions:    d.Dimensions,
			Rationale:     d.Rationale,
			CreatedAt:     d.CreatedAt,
		})
	}
	h.jsonOK(w, resp)
}

func (h *Handler) optimizePlan(w http.ResponseWriter, r *http.Request) {
	nodes, err := h.nodeRepo.GetAll(r.Context())
	if err != nil {
		h.jsonError(w, "failed to get nodes", http.StatusInternalServerError)
		return
	}

	var totalUtil float64
	for _, n := range nodes {
		if n.TotalResources.CPUMillis > 0 {
			totalUtil += float64(n.AllocatedResources.CPUMillis) / float64(n.TotalResources.CPUMillis)
		}
	}
	avgUtil := 0.0
	if len(nodes) > 0 {
		avgUtil = (totalUtil / float64(len(nodes))) * 100
	}

	fragmentation := algorithm.GetFragmentation(nodes)
	canConsolidate := fragmentation > 0.5
	spareNodes := 0
	if len(nodes) > 0 && avgUtil < 30 {
		spareNodes = len(nodes) / 4
	}

	recs := make([]string, 0)
	if canConsolidate {
		recs = append(recs, "High fragmentation: consolidate pods to reduce node count")
	}
	if avgUtil < 30 {
		recs = append(recs, "Low utilization: consider scaling down underutilised nodes")
	}

	h.jsonOK(w, OptimizePlanResponse{
		CanConsolidate:         canConsolidate,
		NodesAvailableToRemove: spareNodes,
		AverageUtilizationPct:  avgUtil,
		Recommendations:        recs,
	})
}

// --- helpers ---

func (h *Handler) jsonOK(w http.ResponseWriter, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		h.logger.Error("failed to encode json response", zap.Error(err))
	}
}

func (h *Handler) jsonError(w http.ResponseWriter, msg string, code int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	if err := json.NewEncoder(w).Encode(ErrorResponse{Error: msg}); err != nil {
		h.logger.Error("failed to encode json error response", zap.Error(err))
	}
}

func toNodeResponse(n *entity.Node) NodeResponse {
	util := 0.0
	if n.TotalResources.CPUMillis > 0 {
		cpuUtil := float64(n.AllocatedResources.CPUMillis) / float64(n.TotalResources.CPUMillis)
		memUtil := 0.0
		if n.TotalResources.MemoryBytes > 0 {
			memUtil = float64(n.AllocatedResources.MemoryBytes) / float64(n.TotalResources.MemoryBytes)
		}
		util = ((cpuUtil + memUtil) / 2) * 100
	}

	return NodeResponse{
		ID:            n.ID,
		Name:          n.Name,
		State:         string(n.State),
		CloudProvider: string(n.CloudProvider),
		InstanceID:    n.InstanceID,
		InstanceType:  n.InstanceType,
		Zone:          n.Zone,
		TotalResources: ResourceDTO{
			CPUMillis:    n.TotalResources.CPUMillis,
			MemoryBytes:  n.TotalResources.MemoryBytes,
			StorageBytes: n.TotalResources.StorageBytes,
			GPUs:         n.TotalResources.GPUs,
		},
		AllocatedResources: ResourceDTO{
			CPUMillis:    n.AllocatedResources.CPUMillis,
			MemoryBytes:  n.AllocatedResources.MemoryBytes,
			StorageBytes: n.AllocatedResources.StorageBytes,
			GPUs:         n.AllocatedResources.GPUs,
		},
		UtilizationPct: util,
		Pods:           n.Pods,
		Labels:         n.Labels,
		CreatedAt:      n.CreatedAt,
		UpdatedAt:      n.UpdatedAt,
	}
}

// --- Karpenter NodePool handlers (host cluster, read-only) ---
//
// Kept for agent-runtime's tools and older clients. The full per-cluster
// surface is /api/v1/karpenter/clusters/{cluster}/... (super admin).

// hostKarpenter returns the host cluster, or nil when Karpenter can't be
// reached (lists answer an empty array, as they always have).
func (h *Handler) hostKarpenter() *clusters.Cluster {
	if h.nm == nil || h.nm.Clusters == nil {
		return nil
	}
	c, ok := h.nm.Clusters.Get("host")
	if !ok || c.Karpenter == nil {
		return nil
	}
	return c
}

func (h *Handler) listNodePools(w http.ResponseWriter, r *http.Request) {
	c := h.hostKarpenter()
	if c == nil {
		h.jsonOK(w, []interface{}{})
		return
	}
	pools, err := c.Karpenter.ListNodePools(r.Context())
	if err != nil {
		if errors.Is(err, karpenter.ErrNotInstalled) {
			h.jsonOK(w, []interface{}{})
			return
		}
		h.karpenterError(w, "list node pools", err)
		return
	}
	h.jsonOK(w, pools)
}

func (h *Handler) getNodePool(w http.ResponseWriter, r *http.Request) {
	c := h.hostKarpenter()
	if c == nil {
		h.jsonError(w, "karpenter not available", http.StatusServiceUnavailable)
		return
	}
	pool, err := c.Karpenter.GetNodePool(r.Context(), chi.URLParam(r, "name"))
	if err != nil {
		h.karpenterError(w, "get node pool", err)
		return
	}
	h.jsonOK(w, pool)
}

func (h *Handler) listNodeClaims(w http.ResponseWriter, r *http.Request) {
	c := h.hostKarpenter()
	if c == nil {
		h.jsonOK(w, []interface{}{})
		return
	}
	claims, err := c.Karpenter.ListNodeClaims(r.Context(), chi.URLParam(r, "name"))
	if err != nil {
		if errors.Is(err, karpenter.ErrNotInstalled) {
			h.jsonOK(w, []interface{}{})
			return
		}
		h.karpenterError(w, "list node claims", err)
		return
	}
	h.jsonOK(w, claims)
}

// --- Spot market handler ---

func (h *Handler) spotMarket(w http.ResponseWriter, r *http.Request) {
	region := r.URL.Query().Get("region")
	if region == "" {
		region = "us-east-1"
	}
	prices, err := h.spotAdvisor.GetSpotPrices(r.Context(), region, nil)
	if err != nil {
		h.jsonError(w, "failed to fetch spot prices: "+err.Error(), http.StatusInternalServerError)
		return
	}
	h.jsonOK(w, prices)
}

// --- Workload placement handler ---

func (h *Handler) workloadPlacement(w http.ResponseWriter, r *http.Request) {
	nodes, err := h.nodeRepo.GetAll(r.Context())
	if err != nil {
		h.jsonError(w, "failed to get nodes", http.StatusInternalServerError)
		return
	}

	type placementEntry struct {
		PodName       string  `json:"pod_name"`
		Namespace     string  `json:"namespace"`
		NodeName      string  `json:"node_name"`
		WorkloadClass string  `json:"workload_class"`
		Score         float64 `json:"score"`
	}

	result := make([]placementEntry, 0)
	for _, n := range nodes {
		for _, podName := range n.Pods {
			result = append(result, placementEntry{
				PodName:       podName,
				NodeName:      n.Name,
				WorkloadClass: string(service.WorkloadClassStateless),
				Score:         1.0,
			})
		}
	}
	h.jsonOK(w, result)
}
