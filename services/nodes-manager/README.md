# Node Service - Kubernetes Node Lifecycle Management

A production-ready Go application for intelligent node lifecycle management with automatic EC2 and GCP instance provisioning/de-provisioning based on Kubernetes pod scheduling demands.

## Architecture

This project follows **Clean Architecture** principles with clear separation of concerns:

```
node-service/
├── cmd/manager/              # Application entry point
├── internal/
│   ├── domain/              # Core business logic (entities, services, repositories)
│   │   ├── entity/          # Domain models (Node, Pod, Cluster)
│   │   ├── repository/      # Data access interfaces
│   │   └── service/         # Business logic interfaces
│   ├── usecase/             # Application use cases (ScaleUp, ScaleDown, Optimize)
│   ├── adapter/             # External system adapters
│   │   ├── kubernetes/      # Kubernetes client adapters
│   │   ├── cloud/           # Cloud provider abstractions
│   │   │   ├── aws/         # AWS EC2 implementation
│   │   │   └── gcp/         # GCP Compute Engine implementation
│   │   └── metrics/         # Prometheus metrics adapter
│   └── infrastructure/      # Technical infrastructure
│       ├── config/          # Configuration management
│       └── logger/          # Logging utilities
└── pkg/                     # Reusable packages
    ├── algorithm/           # Bin packing and scoring algorithms
    └── utils/               # Utility functions
```

## Key Features

### 1. **Intelligent Bin Packing**
   - First-Fit, Best-Fit, and Worst-Fit algorithms
   - Multiple scoring strategies (Most Requested, Least Requested, Balanced, Priority)
   - Pod-to-node placement optimization

### 2. **Headroom Management**
   - Configurable headroom percentage and absolute values
   - Automatic detection of insufficient headroom
   - Scale-up requirement analysis

### 3. **Automatic Scaling**
   - Scale-up: Provisions new nodes when insufficient resources
   - Scale-down: De-provisions underutilized nodes safely
   - Consolidation: Packs pods efficiently to reduce node count

### 4. **Multi-Cloud Support**
   - AWS EC2 with spot and on-demand instances
   - GCP Compute Engine with custom machine types
   - Pluggable provider architecture

### 5. **Metrics & Monitoring**
   - Prometheus integration for metrics collection
   - Node and cluster-level metrics tracking
   - Scaling event history

## Node groups by cloud

Node groups are read and resized through one interface
(`internal/domain/port/nodegroups.go`), with an adapter per cloud in
`internal/adapters/nodegroups`:

| | AWS | Azure (AKS) | Google (GKE) |
|---|---|---|---|
| A group is | an Auto Scaling group | an AKS node pool | a GKE node pool |
| Belongs to a cluster by | its tags | the cluster's API server address | the cluster's API server address |
| Set | `AWS_REGION` | `AZURE_SUBSCRIPTION_ID` | `GCP_PROJECT_ID` |
| Signs in with | the default AWS chain | `AZURE_TENANT_ID`, `AZURE_CLIENT_ID` and `AZURE_FEDERATED_TOKEN_FILE` or `AZURE_CLIENT_SECRET` | Google's default credentials (`GOOGLE_APPLICATION_CREDENTIALS`) |
| Needs to be allowed | describe, update and terminate in Auto Scaling groups | `Microsoft.ContainerService/managedClusters/read`, `.../agentPools/read`, `write` and `deleteMachines/action`, `.../agentPools/machines/read` | `container.clusters.list` and `update`, `compute.instanceGroupManagers.get` and `update`, `compute.instances.delete` |
| Read-only when marked | tag `kubeopera.io/protected=true` | tag `kubeopera-protected=true` | resource label `kubeopera-protected=true` |

- These credentials are for our own accounts. A tenant's node groups are never
  read or changed; their pools are resized with placeholder pods.
- A pool without autoscaling has no min or max in AKS and GKE, so
  `NODEGROUP_MAX_CEILING` (default 10) is its max here.
- AKS and GKE turn autoscaling on pool by pool. The capacity snapshot says so
  per pool (`autoscaled`), because placeholders in a pool without it would wait
  forever.
- Not supported: GKE Autopilot, replacing one node on AKS or GKE (they repair
  their own), and scale sets or instance groups of clusters that aren't AKS or GKE.

### Conformance

`internal/conformance` holds the checks a kind of cluster must pass before
Plimsoll may change its nodes: capabilities, expand, hold, shrink and no
capacity. `go test ./internal/conformance` runs them against a fake engine for
each kind. To run them on a real pool:

```bash
export CONFORMANCE_URL=http://localhost:8115 CONFORMANCE_TOKEN=...   # a super admin's or Plimsoll's token
export CONFORMANCE_CLUSTER=<id> CONFORMANCE_KIND=nodegroup CONFORMANCE_POOL=test
export CONFORMANCE_DISTRIBUTION=aks      # tks | eks | aks | gke
export CONFORMANCE_METHOD=placeholders   # placeholders | group_size | nothing
export CONFORMANCE_HOLD=scale_down_disabled   # disruption_budget | scale_down_disabled | not_needed; unset on GKE
go test ./internal/conformance -run TestRealCluster -v -count=1 -timeout 2h
```

That only checks the capabilities. With `CONFORMANCE_CHANGE_NODES=true` it also
**buys nodes and removes them again**, so use a pool made for testing, of 5
nodes or fewer, that nothing else is changing.

### Node prices

The capacity snapshot (`GET /api/v1/capacity/clusters/{id}/snapshot`) puts a
list price on each pool, for Plimsoll's cost cap: `hourly_cost` (the priced
nodes together), `node_hourly_cost` (the dearest node), `priced_nodes`,
`price_source` and `price_missing`. Each node is priced at its own capacity
type, spot or on-demand, in USD, without discounts, so prices read high.

| Cloud | Source | Needs |
|---|---|---|
| AWS | Price List API, EC2 spot price history | `pricing:GetProducts`, `ec2:DescribeSpotPriceHistory` |
| Azure | Retail Prices API | nothing: it is public |
| Google | Cloud Billing Catalog (per vCPU and GiB, plus each GPU) | default credentials with `cloud-billing.readonly` |

Prices are cached: on-demand for a day, spot for an hour, a failed lookup for
10 minutes. A node without instance type or region labels, or a shared-core
Google type, isn't priced, and `price_missing` says so. `NODE_PRICES=false`
turns prices off.

AWS and Azure price a GPU machine type whole. Google prices GPUs apart, so a
Google node with GPUs is priced only when its GPU has a price too (GKE's
`cloud.google.com/gke-accelerator` label, or GPU feature discovery's model
name): never as if it had none.

### GPUs

The snapshot counts GPUs (`nvidia.com/gpu`, `amd.com/gpu`, whole devices) as
`gpus` in each pool's `allocatable`, `demand`, `system` and `headroom`, and in
pending pods' `request`. For each pool:

- `gpu_capable`: the pool can make GPU nodes even with none now (a Karpenter
  pool that caps GPUs or asks for GPU instances), or has some.
- `gpu_models`: per kind of GPU, `model` (T4, L4, A10G), `memory_mib`,
  `per_node`, `nodes`, and `waiting_nodes`: nodes that have the GPUs but don't
  offer them yet, while the driver or device plugin starts.

The model comes from NVIDIA GPU feature discovery's labels, or before the
driver is in, from Karpenter's (AWS) or GKE's. `capabilities.gpus` says some
node offers GPUs to pods, so a GPU device plugin runs.

## Configuration

Create a `config/config.yaml` file:

```yaml
app:
  name: "node-service"
  version: "1.0.0"
  environment: "production"
  port: 8080
  graceful_timeout_seconds: 30

kubernetes:
  in_cluster: true
  context_name: "default"

cloud_aws:
  enabled: true
  region: "us-east-1"
  access_key_id: "${AWS_ACCESS_KEY_ID}"
  secret_access_key: "${AWS_SECRET_ACCESS_KEY}"
  subnet_id: "subnet-xxx"
  security_group_id: "sg-xxx"
  key_pair_name: "my-key"
  image_id: "ami-xxx"

cloud_gcp:
  enabled: true
  project_id: "my-project"
  region: "us-central1"
  credentials_path: "/path/to/credentials.json"

cluster:
  name: "production-cluster"
  max_nodes: 100
  min_nodes: 3
  headroom_percentage: 15
  scale_up_threshold: 80.0
  scale_down_threshold: 30.0
  bin_packing_strategy: "BEST_FIT"
  auto_scaling_enabled: true
  scan_interval_seconds: 60
  cooldown_period_seconds: 300
  dry_run_mode: false

metrics:
  enabled: true
  prometheus_url: "http://prometheus:9090"
  metrics_port: 8081

logging:
  level: "info"
  format: "json"
  output_path: "stdout"
```

## Usage

### Build
```bash
make build
```

### Run
```bash
go run cmd/manager/main.go -config=config/config.yaml
```

### Run Tests
```bash
make test
```

### Docker
```bash
docker build -t node-service:latest .
docker run -e KUBECONFIG=/etc/kube/config node-service:latest
```

## Domain Model

### Node Entity
Represents a Kubernetes node with:
- Resource allocation (CPU, Memory, Storage, GPU)
- Current state (Provisioning, Ready, Not Ready, Deprovisioning)
- Cloud instance details (ID, Type, Zone)
- Metrics and conditions

### Pod Entity
Represents a Kubernetes pod with:
- Resource requests and limits
- Node affinity rules
- Tolerations
- Current status

### Cluster Entity
Represents the Kubernetes cluster with:
- Configuration (min/max nodes, headroom, thresholds)
- Current state (list of nodes and pods)
- Metrics and utilization

## Interfaces & Contracts

### Repository Interfaces
- `NodeRepository`: CRUD operations for nodes and node metrics
- `PodRepository`: CRUD operations for pods
- `MetricsRepository`: Metrics persistence and retrieval

### Service Interfaces
- `ProvisionerService`: Instance provisioning/deprovisioning
- `BinPackingService`: Pod scheduling algorithms
- `HeadroomService`: Headroom analysis and scaling decisions

### Adapter Interfaces
- `CloudProvider`: Abstraction for cloud operations
- `KubernetesClient`: Kubernetes API operations
- `PrometheusClient`: Metrics collection

## Algorithms

### Bin Packing
1. **First-Fit**: Place pod on first node with sufficient resources
2. **Best-Fit**: Place pod on node with least wasted space
3. **Worst-Fit**: Place pod on node with most available space

### Scoring
1. **Most Requested**: Prioritize nodes with most constrained resources
2. **Least Requested**: Prioritize nodes with least constrained resources
3. **Balanced**: Balance all resources equally
4. **Priority**: Consider pod priority levels

## Development

### Dependencies
```bash
go mod tidy
go mod download
```

### Code Generation
```bash
make generate
```

### Linting
```bash
make lint
```

### Format Code
```bash
make fmt
```

## Contributing

1. Create a feature branch: `git checkout -b feature/my-feature`
2. Commit changes: `git commit -am 'Add feature'`
3. Push to branch: `git push origin feature/my-feature`
4. Create a Pull Request

## License

Apache License 2.0
