package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"
	"github.com/uptrace/bun/driver/pgdriver"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/repository"
)

// --- DB models ---

type dbNode struct {
	bun.BaseModel `bun:"table:nodes.nodes"`

	ID                    string `bun:"id,pk"`
	Name                  string `bun:"name"`
	ClusterID             string `bun:"cluster_id"`
	State                 string `bun:"state"`
	CloudProvider         string `bun:"cloud_provider"`
	InstanceID            string `bun:"instance_id"`
	InstanceType          string `bun:"instance_type"`
	Zone                  string `bun:"zone"`
	TotalCPUMillis        int64  `bun:"total_cpu_millis"`
	TotalMemoryBytes      int64  `bun:"total_memory_bytes"`
	TotalStorageBytes     int64  `bun:"total_storage_bytes"`
	TotalGPUs             int32  `bun:"total_gpus"`
	AllocatedCPUMillis    int64  `bun:"allocated_cpu_millis"`
	AllocatedMemoryBytes  int64  `bun:"allocated_memory_bytes"`
	AllocatedStorageBytes int64  `bun:"allocated_storage_bytes"`
	AllocatedGPUs         int32  `bun:"allocated_gpus"`
	// type:jsonb required -- without it bun infers a []byte Go field as a
	// bytea column, which Postgres then rejects against these actual
	// JSONB columns ("invalid input syntax for type json"). Previously
	// masked entirely by the missing migration (every write failed with
	// "relation does not exist" before ever reaching this validation);
	// surfaced live the moment the migration fix let writes actually
	// reach the table.
	Labels                  []byte     `bun:"labels,type:jsonb"`
	Taints                  []byte     `bun:"taints,type:jsonb"`
	Conditions              []byte     `bun:"conditions,type:jsonb"`
	Pods                    []byte     `bun:"pods,type:jsonb"`
	CreatedAt               time.Time  `bun:"created_at"`
	UpdatedAt               time.Time  `bun:"updated_at"`
	ProvisioningStartedAt   *time.Time `bun:"provisioning_started_at"`
	ProvisioningCompletedAt *time.Time `bun:"provisioning_completed_at"`
	DeprovisioningStartedAt *time.Time `bun:"deprovisioning_started_at"`
}

type dbScalingEvent struct {
	bun.BaseModel `bun:"table:nodes.scaling_events"`

	ID            string     `bun:"id,pk"`
	ClusterID     string     `bun:"cluster_id"`
	EventType     string     `bun:"event_type"`
	Status        string     `bun:"status"`
	NodesAdded    int        `bun:"nodes_added"`
	NodesRemoved  int        `bun:"nodes_removed"`
	NodesAffected []byte     `bun:"nodes_affected,type:jsonb"`
	Reason        string     `bun:"reason"`
	SavingsUSD    float64    `bun:"savings_usd"`
	CreatedAt     time.Time  `bun:"created_at"`
	CompletedAt   *time.Time `bun:"completed_at"`
}

type dbSchedulingDecision struct {
	bun.BaseModel `bun:"table:nodes.scheduling_decisions"`

	ID            string    `bun:"id,pk"`
	ClusterID     string    `bun:"cluster_id"`
	PodName       string    `bun:"pod_name"`
	Namespace     string    `bun:"namespace"`
	SelectedNode  string    `bun:"selected_node"`
	WorkloadClass string    `bun:"workload_class"`
	TotalScore    float64   `bun:"total_score"`
	Dimensions    []byte    `bun:"dimensions,type:jsonb"`
	Rationale     string    `bun:"rationale"`
	CreatedAt     time.Time `bun:"created_at"`
}

// --- Repository ---

// NodeRepository implements repository.NodeRepository using bun + Postgres
type NodeRepository struct {
	db *bun.DB
}

// ScalingEventRepository persists scaling events
type ScalingEventRepository struct {
	db *bun.DB
}

// SchedulingDecisionRepository persists scheduling decisions
type SchedulingDecisionRepository struct {
	db *bun.DB
}

// NewDB creates a bun DB connection to Postgres
func NewDB(dsn string) *bun.DB {
	sqldb := sql.OpenDB(pgdriver.NewConnector(pgdriver.WithDSN(dsn)))
	return bun.NewDB(sqldb, pgdialect.New())
}

// NewNodeRepository creates a new NodeRepository
func NewNodeRepository(db *bun.DB) *NodeRepository {
	return &NodeRepository{db: db}
}

// NewScalingEventRepository creates a new ScalingEventRepository
func NewScalingEventRepository(db *bun.DB) *ScalingEventRepository {
	return &ScalingEventRepository{db: db}
}

// NewSchedulingDecisionRepository creates a new SchedulingDecisionRepository
func NewSchedulingDecisionRepository(db *bun.DB) *SchedulingDecisionRepository {
	return &SchedulingDecisionRepository{db: db}
}

// --- NodeRepository methods ---

func (r *NodeRepository) GetAll(ctx context.Context) ([]*entity.Node, error) {
	var rows []dbNode
	if err := r.db.NewSelect().Model(&rows).Scan(ctx); err != nil {
		return nil, err
	}
	nodes := make([]*entity.Node, 0, len(rows))
	for _, row := range rows {
		n, err := fromDBNode(&row)
		if err != nil {
			return nil, err
		}
		nodes = append(nodes, n)
	}
	return nodes, nil
}

func (r *NodeRepository) GetByID(ctx context.Context, id string) (*entity.Node, error) {
	var row dbNode
	if err := r.db.NewSelect().Model(&row).Where("id = ?", id).Scan(ctx); err != nil {
		return nil, err
	}
	return fromDBNode(&row)
}

func (r *NodeRepository) GetByName(ctx context.Context, name string) (*entity.Node, error) {
	var row dbNode
	if err := r.db.NewSelect().Model(&row).Where("name = ?", name).Scan(ctx); err != nil {
		return nil, err
	}
	return fromDBNode(&row)
}

func (r *NodeRepository) GetByState(ctx context.Context, state entity.NodeState) ([]*entity.Node, error) {
	var rows []dbNode
	if err := r.db.NewSelect().Model(&rows).Where("state = ?", string(state)).Scan(ctx); err != nil {
		return nil, err
	}
	nodes := make([]*entity.Node, 0, len(rows))
	for _, row := range rows {
		n, err := fromDBNode(&row)
		if err != nil {
			return nil, err
		}
		nodes = append(nodes, n)
	}
	return nodes, nil
}

func (r *NodeRepository) Create(ctx context.Context, node *entity.Node) error {
	if node.ID == "" {
		node.ID = uuid.NewString()
	}
	row, err := toDBNode(node)
	if err != nil {
		return err
	}
	_, err = r.db.NewInsert().Model(row).Exec(ctx)
	return err
}

func (r *NodeRepository) Update(ctx context.Context, node *entity.Node) error {
	node.UpdatedAt = time.Now()
	row, err := toDBNode(node)
	if err != nil {
		return err
	}
	_, err = r.db.NewUpdate().Model(row).WherePK().Exec(ctx)
	return err
}

func (r *NodeRepository) Delete(ctx context.Context, id string) error {
	_, err := r.db.NewDelete().TableExpr("nodes.nodes").Where("id = ?", id).Exec(ctx)
	return err
}

func (r *NodeRepository) GetByInstanceID(ctx context.Context, instanceID string) (*entity.Node, error) {
	var row dbNode
	if err := r.db.NewSelect().Model(&row).Where("instance_id = ?", instanceID).Scan(ctx); err != nil {
		return nil, err
	}
	return fromDBNode(&row)
}

func (r *NodeRepository) GetByCloudProvider(ctx context.Context, provider entity.CloudProvider) ([]*entity.Node, error) {
	var rows []dbNode
	if err := r.db.NewSelect().Model(&rows).Where("cloud_provider = ?", string(provider)).Scan(ctx); err != nil {
		return nil, err
	}
	nodes := make([]*entity.Node, 0, len(rows))
	for _, row := range rows {
		n, err := fromDBNode(&row)
		if err != nil {
			return nil, err
		}
		nodes = append(nodes, n)
	}
	return nodes, nil
}

func (r *NodeRepository) SaveMetrics(ctx context.Context, metrics *entity.NodeMetrics) error {
	// In-memory only for now — full time-series store is Phase 2
	return nil
}

func (r *NodeRepository) GetMetrics(ctx context.Context, nodeID string) (*entity.NodeMetrics, error) {
	return &entity.NodeMetrics{NodeID: nodeID}, nil
}

func (r *NodeRepository) GetMetricsHistory(ctx context.Context, nodeID string, limit int) ([]*entity.NodeMetrics, error) {
	return []*entity.NodeMetrics{}, nil
}

func (r *NodeRepository) Count(ctx context.Context) (int, error) {
	return r.db.NewSelect().TableExpr("nodes.nodes").Count(ctx)
}

func (r *NodeRepository) CountByState(ctx context.Context, state entity.NodeState) (int, error) {
	return r.db.NewSelect().TableExpr("nodes.nodes").Where("state = ?", string(state)).Count(ctx)
}

func (r *NodeRepository) SaveAll(ctx context.Context, nodes []*entity.Node) error {
	if len(nodes) == 0 {
		return nil
	}
	rows := make([]*dbNode, 0, len(nodes))
	for _, n := range nodes {
		if n.ID == "" {
			n.ID = uuid.NewString()
		}
		row, err := toDBNode(n)
		if err != nil {
			return err
		}
		rows = append(rows, row)
	}
	_, err := r.db.NewInsert().Model(&rows).
		On("CONFLICT (id) DO UPDATE").
		Set("state = EXCLUDED.state").
		Set("allocated_cpu_millis = EXCLUDED.allocated_cpu_millis").
		Set("allocated_memory_bytes = EXCLUDED.allocated_memory_bytes").
		Set("allocated_storage_bytes = EXCLUDED.allocated_storage_bytes").
		Set("allocated_gpus = EXCLUDED.allocated_gpus").
		Set("conditions = EXCLUDED.conditions").
		Set("pods = EXCLUDED.pods").
		Set("labels = EXCLUDED.labels").
		Set("taints = EXCLUDED.taints").
		Set("updated_at = NOW()").
		Exec(ctx)
	return err
}

// --- ScalingEventRepository methods ---

func (r *ScalingEventRepository) Save(ctx context.Context, event *ScalingEvent) error {
	if event.ID == "" {
		event.ID = uuid.NewString()
	}
	affected, _ := json.Marshal(event.NodesAffected)
	row := &dbScalingEvent{
		ID:            event.ID,
		ClusterID:     event.ClusterID,
		EventType:     event.EventType,
		Status:        event.Status,
		NodesAdded:    event.NodesAdded,
		NodesRemoved:  event.NodesRemoved,
		NodesAffected: affected,
		Reason:        event.Reason,
		SavingsUSD:    event.SavingsUSD,
		CreatedAt:     time.Now(),
	}
	_, err := r.db.NewInsert().Model(row).Exec(ctx)
	return err
}

func (r *ScalingEventRepository) List(ctx context.Context, clusterID string, limit int) ([]ScalingEvent, error) {
	var rows []dbScalingEvent
	q := r.db.NewSelect().Model(&rows).OrderExpr("created_at DESC")
	if clusterID != "" {
		q = q.Where("cluster_id = ?", clusterID)
	}
	if limit > 0 {
		q = q.Limit(limit)
	}
	if err := q.Scan(ctx); err != nil {
		return nil, err
	}
	events := make([]ScalingEvent, 0, len(rows))
	for _, row := range rows {
		var affected []string
		_ = json.Unmarshal(row.NodesAffected, &affected)
		events = append(events, ScalingEvent{
			ID:            row.ID,
			ClusterID:     row.ClusterID,
			EventType:     row.EventType,
			Status:        row.Status,
			NodesAdded:    row.NodesAdded,
			NodesRemoved:  row.NodesRemoved,
			NodesAffected: affected,
			Reason:        row.Reason,
			SavingsUSD:    row.SavingsUSD,
			CreatedAt:     row.CreatedAt,
			CompletedAt:   row.CompletedAt,
		})
	}
	return events, nil
}

// --- SchedulingDecisionRepository methods ---

func (r *SchedulingDecisionRepository) Save(ctx context.Context, d *SchedulingDecision) error {
	if d.ID == "" {
		d.ID = uuid.NewString()
	}
	dims, _ := json.Marshal(d.Dimensions)
	row := &dbSchedulingDecision{
		ID:            d.ID,
		ClusterID:     d.ClusterID,
		PodName:       d.PodName,
		Namespace:     d.Namespace,
		SelectedNode:  d.SelectedNode,
		WorkloadClass: d.WorkloadClass,
		TotalScore:    d.TotalScore,
		Dimensions:    dims,
		Rationale:     d.Rationale,
		CreatedAt:     time.Now(),
	}
	_, err := r.db.NewInsert().Model(row).Exec(ctx)
	return err
}

func (r *SchedulingDecisionRepository) List(ctx context.Context, clusterID string, limit int) ([]SchedulingDecision, error) {
	var rows []dbSchedulingDecision
	q := r.db.NewSelect().Model(&rows).OrderExpr("created_at DESC")
	if clusterID != "" {
		q = q.Where("cluster_id = ?", clusterID)
	}
	if limit > 0 {
		q = q.Limit(limit)
	}
	if err := q.Scan(ctx); err != nil {
		return nil, err
	}
	decisions := make([]SchedulingDecision, 0, len(rows))
	for _, row := range rows {
		var dims map[string]float64
		_ = json.Unmarshal(row.Dimensions, &dims)
		decisions = append(decisions, SchedulingDecision{
			ID:            row.ID,
			ClusterID:     row.ClusterID,
			PodName:       row.PodName,
			Namespace:     row.Namespace,
			SelectedNode:  row.SelectedNode,
			WorkloadClass: row.WorkloadClass,
			TotalScore:    row.TotalScore,
			Dimensions:    dims,
			Rationale:     row.Rationale,
			CreatedAt:     row.CreatedAt,
		})
	}
	return decisions, nil
}

// --- Domain types for events/decisions ---

type ScalingEvent struct {
	ID            string
	ClusterID     string
	EventType     string
	Status        string
	NodesAdded    int
	NodesRemoved  int
	NodesAffected []string
	Reason        string
	SavingsUSD    float64
	CreatedAt     time.Time
	CompletedAt   *time.Time
}

type SchedulingDecision struct {
	ID            string
	ClusterID     string
	PodName       string
	Namespace     string
	SelectedNode  string
	WorkloadClass string
	TotalScore    float64
	Dimensions    map[string]float64
	Rationale     string
	CreatedAt     time.Time
}

// --- Conversion helpers ---

func toDBNode(n *entity.Node) (*dbNode, error) {
	labels, err := json.Marshal(n.Labels)
	if err != nil {
		return nil, err
	}
	taints, err := json.Marshal(n.Taints)
	if err != nil {
		return nil, err
	}
	conditions, err := json.Marshal(n.Conditions)
	if err != nil {
		return nil, err
	}
	pods, err := json.Marshal(n.Pods)
	if err != nil {
		return nil, err
	}
	return &dbNode{
		ID:                      n.ID,
		Name:                    n.Name,
		State:                   string(n.State),
		CloudProvider:           string(n.CloudProvider),
		InstanceID:              n.InstanceID,
		InstanceType:            n.InstanceType,
		Zone:                    n.Zone,
		TotalCPUMillis:          n.TotalResources.CPUMillis,
		TotalMemoryBytes:        n.TotalResources.MemoryBytes,
		TotalStorageBytes:       n.TotalResources.StorageBytes,
		TotalGPUs:               n.TotalResources.GPUs,
		AllocatedCPUMillis:      n.AllocatedResources.CPUMillis,
		AllocatedMemoryBytes:    n.AllocatedResources.MemoryBytes,
		AllocatedStorageBytes:   n.AllocatedResources.StorageBytes,
		AllocatedGPUs:           n.AllocatedResources.GPUs,
		Labels:                  labels,
		Taints:                  taints,
		Conditions:              conditions,
		Pods:                    pods,
		CreatedAt:               n.CreatedAt,
		UpdatedAt:               n.UpdatedAt,
		ProvisioningStartedAt:   n.ProvisioningStartedAt,
		ProvisioningCompletedAt: n.ProvisioningCompletedAt,
		DeprovisioningStartedAt: n.DeprovisioningStartedAt,
	}, nil
}

func fromDBNode(row *dbNode) (*entity.Node, error) {
	n := &entity.Node{
		ID:            row.ID,
		Name:          row.Name,
		State:         entity.NodeState(row.State),
		CloudProvider: entity.CloudProvider(row.CloudProvider),
		InstanceID:    row.InstanceID,
		InstanceType:  row.InstanceType,
		Zone:          row.Zone,
		TotalResources: entity.ResourceAllocation{
			CPUMillis:    row.TotalCPUMillis,
			MemoryBytes:  row.TotalMemoryBytes,
			StorageBytes: row.TotalStorageBytes,
			GPUs:         row.TotalGPUs,
		},
		AllocatedResources: entity.ResourceAllocation{
			CPUMillis:    row.AllocatedCPUMillis,
			MemoryBytes:  row.AllocatedMemoryBytes,
			StorageBytes: row.AllocatedStorageBytes,
			GPUs:         row.AllocatedGPUs,
		},
		CreatedAt:               row.CreatedAt,
		UpdatedAt:               row.UpdatedAt,
		ProvisioningStartedAt:   row.ProvisioningStartedAt,
		ProvisioningCompletedAt: row.ProvisioningCompletedAt,
		DeprovisioningStartedAt: row.DeprovisioningStartedAt,
	}

	if err := json.Unmarshal(row.Labels, &n.Labels); err != nil {
		n.Labels = make(map[string]string)
	}
	if err := json.Unmarshal(row.Taints, &n.Taints); err != nil {
		n.Taints = make([]entity.Taint, 0)
	}
	if err := json.Unmarshal(row.Conditions, &n.Conditions); err != nil {
		n.Conditions = make([]entity.NodeCondition, 0)
	}
	if err := json.Unmarshal(row.Pods, &n.Pods); err != nil {
		n.Pods = make([]string, 0)
	}
	return n, nil
}

// Ensure NodeRepository satisfies repository.NodeRepository
var _ repository.NodeRepository = (*NodeRepository)(nil)
