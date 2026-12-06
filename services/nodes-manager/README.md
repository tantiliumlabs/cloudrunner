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
