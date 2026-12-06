# ARCHITECTURE DOCUMENTATION

## Overview

The Node Service is a production-grade Kubernetes cluster autoscaler with intelligent node lifecycle management. It automatically provisions and de-provisions cloud instances (EC2 on AWS, Compute Engine on GCP) based on pod scheduling demands, utilizing advanced bin packing algorithms and headroom management strategies.

## Clean Architecture Principles

This project implements the Clean Architecture pattern with the following layer separation:

### 1. **Domain Layer** (`internal/domain/`)
The innermost layer containing pure business logic independent of frameworks or tools.

#### Entities (`entity/`)
- **Node**: Represents a Kubernetes node with resource allocation, state, and cloud provider details
- **Pod**: Represents a Kubernetes pod with resource requests, affinity rules, and scheduling constraints
- **Cluster**: Represents the entire Kubernetes cluster with configuration and state

#### Repository Interfaces (`repository/`)
Define contracts for data access without implementation details:
- `NodeRepository`: Node CRUD and metric operations
- `PodRepository`: Pod CRUD and querying
- `MetricsRepository`: Metrics persistence and retrieval

#### Service Interfaces (`service/`)
Define business logic contracts:
- `ProvisionerService`: Cloud instance lifecycle management
- `BinPackingService`: Pod-to-node scheduling algorithms
- `HeadroomService`: Cluster capacity analysis

### 2. **Use Case Layer** (`internal/usecase/`)
Application-specific business rules orchestrating domain services.

- **ScaleUpUseCase**: Handles cluster scale-up when insufficient resources
- **ScaleDownUseCase**: Handles cluster scale-down when over-provisioned
- **OptimizeUseCase**: Handles cluster optimization and consolidation

### 3. **Adapter Layer** (`internal/adapter/`)
Bridges between domain and external systems.

#### Kubernetes Adapters
- `kubernetes/client.go`: Kubernetes API client wrapper
- `kubernetes/node_adapter.go`: Converts K8s nodes to domain entities
- `kubernetes/pod_adapter.go`: Converts K8s pods to domain entities

#### Cloud Provider Adapters
- `cloud/provider.go`: Abstract cloud provider interface
- `aws/ec2_client.go`: AWS EC2 API client
- `aws/provisioner.go`: AWS instance provisioning
- `gcp/compute_client.go`: GCP Compute API client
- `gcp/provisioner.go`: GCP instance provisioning

#### Metrics Adapter
- `metrics/prometheus.go`: Prometheus metrics collection

### 4. **Infrastructure Layer** (`internal/infrastructure/`)
Technical infrastructure and cross-cutting concerns.

- `config/config.go`: Configuration management and loading
- `logger/logger.go`: Logging abstraction and implementation

### 5. **Packages Layer** (`pkg/`)
Reusable utilities and algorithms.

- `algorithm/binpacking.go`: Bin packing algorithms (First-Fit, Best-Fit, Worst-Fit)
- `algorithm/scoring.go`: Pod placement scoring strategies
- `utils/resource.go`: Resource calculation utilities

## Data Flow

### Scale-Up Flow

```
1. Management Loop (cmd/manager/main.go)
   ↓
2. GetPending Pods → Pod Repository
   ↓
3. GetAll Nodes → Node Repository
   ↓
4. RequiresScaleUp Analysis → Headroom Service
   ↓
5. CalculateScaleUpRequirements → Headroom Service
   ↓
6. ProvisionNode (x N) → Provisioner Service
   ↓
7. AWS/GCP EC2/Compute API → Cloud Provider
   ↓
8. Update Node Status → Node Repository
   ↓
9. Emit ScalingEvent → Metrics Repository
```

### Scale-Down Flow

```
1. Management Loop
   ↓
2. GetAll Nodes → Node Repository
   ↓
3. GetAll Pods → Pod Repository
   ↓
4. RequiresScaleDown Analysis → Headroom Service
   ↓
5. IdentifyNodesForRemoval → Headroom Service
   ↓
6. DeprovisionNode (x N) → Provisioner Service
   ↓
7. AWS/GCP Terminate API → Cloud Provider
   ↓
8. Update Node Status → Node Repository
   ↓
9. Emit ScalingEvent → Metrics Repository
```

### Pod Scheduling Flow

```
1. GetPending Pods → Pod Repository
   ↓
2. PackPodsOnNodes → BinPacking Service
   ↓
3. Select Strategy (First/Best/Worst Fit) → Algorithm Package
   ↓
4. Score Nodes → Scoring Algorithms
   ↓
5. Place Pods → Node Allocation
   ↓
6. UpdateNodeName for Pods → Pod Repository
```

## Key Components

### 1. Bin Packing Algorithms

The system implements multiple bin packing strategies:

- **First-Fit**: Places each pod on the first node with sufficient resources (fastest, but may fragment)
- **Best-Fit**: Places each pod on the node with least wasted resources (balanced approach)
- **Worst-Fit**: Places each pod on the node with most available resources (spreads load)

### 2. Scoring Strategies

Different scoring approaches for pod placement:

- **Most Requested**: Prioritizes nodes where resources are most constrained
- **Least Requested**: Prioritizes nodes where resources are least constrained
- **Balanced**: Balances resource utilization across nodes
- **Priority**: Considers pod priority levels

### 3. Headroom Management

Ensures cluster always has sufficient capacity for burst workloads:

- **Percentage-Based**: Maintains a percentage of free resources (e.g., 15%)
- **Absolute-Based**: Maintains absolute resource reservations
- **Configurable Thresholds**: Scale-up/down triggers based on utilization

### 4. Cost Optimization

Intelligent resource management to minimize cloud costs:

- Consolidation of pods to reduce node count
- Selection of cost-effective instance types
- Graceful scale-down with safety checks
- Dry-run mode for testing changes

## Extension Points

### Adding a New Cloud Provider

1. Create a new adapter in `internal/adapter/cloud/newprovider/`
2. Implement the `CloudProvider` interface
3. Add configuration in `internal/infrastructure/config/config.go`
4. Initialize the provider in `cmd/manager/main.go`

### Adding a New Bin Packing Algorithm

1. Create a new packer in `pkg/algorithm/binpacking.go`
2. Implement the `BinPacker` interface
3. Register in the `GetBinPacker` factory function
4. Add configuration option to cluster config

### Adding a New Scoring Strategy

1. Create a new scorer in `pkg/algorithm/scoring.go`
2. Implement the `Scorer` interface
3. Register in the `GetScorer` factory function

## Configuration

The application uses YAML-based configuration with environment variable override support:

```yaml
cluster:
  min_nodes: 3              # Minimum cluster size
  max_nodes: 100            # Maximum cluster size
  headroom_percentage: 15   # % of resources to keep free
  scale_up_threshold: 80    # Trigger scale-up at 80% utilization
  scale_down_threshold: 30  # Trigger scale-down at 30% utilization
```

## Error Handling

The system implements robust error handling:

- **Retryable Errors**: QUOTA_EXCEEDED, SERVICE_UNAVAILABLE, etc.
- **Non-Retryable Errors**: Invalid configuration, missing resources
- **Circuit Breaker Pattern**: Prevents cascading failures
- **Error Tracking**: All errors logged and reported via metrics

## Monitoring & Observability

The system provides comprehensive observability:

### Metrics Exported
- Node provisioning rate
- Pod placement success rate
- Scaling event frequency and duration
- Resource utilization across cluster
- Cost and efficiency metrics

### Events Tracked
- Node provisioning/deprovisioning
- Scale-up/scale-down operations
- Pod placement decisions
- Optimization actions

## Testing Strategy

The project supports multiple testing levels:

### Unit Tests
- Domain entities and value objects
- Business logic algorithms
- Repository implementations

### Integration Tests
- Cloud provider adapters
- Kubernetes client interactions
- Database operations

### End-to-End Tests
- Full scaling scenarios
- Multi-cloud operations
- Failure recovery

## Deployment

### Kubernetes Deployment
```yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: node-service
spec:
  replicas: 1
  template:
    spec:
      containers:
      - name: node-service
        image: node-service:latest
        env:
        - name: KUBECONFIG
          value: /etc/kube/config
        volumeMounts:
        - name: kubeconfig
          mountPath: /etc/kube
      volumes:
      - name: kubeconfig
        configMap:
          name: kubeconfig
```

### Environment Variables
- `KUBECONFIG`: Path to Kubernetes config
- `AWS_REGION`: AWS region
- `AWS_ACCESS_KEY_ID`: AWS credentials
- `AWS_SECRET_ACCESS_KEY`: AWS credentials
- `GCP_PROJECT_ID`: GCP project
- `GCP_CREDENTIALS_PATH`: GCP service account key
- `APP_ENVIRONMENT`: Environment (dev/prod)
- `LOG_LEVEL`: Logging level

## Performance Considerations

1. **Pod Sorting**: Large pending pod lists are sorted by resource request
2. **Node Selection**: First-fit is fastest for scheduling
3. **Metrics Caching**: Node metrics are cached to reduce API calls
4. **Batch Operations**: Multiple nodes provisioned in parallel
5. **Cooldown Periods**: Prevents thrashing from rapid scaling

## Security Considerations

1. **Authentication**: IAM roles for cloud provider access
2. **Authorization**: RBAC for Kubernetes operations
3. **Credential Management**: No hardcoded credentials
4. **Audit Logging**: All scaling operations logged
5. **Network Isolation**: Security groups and network policies

## Future Enhancements

1. **ML-Based Prediction**: ML models for workload prediction
2. **Spot Instances**: Automatic spot instance management
3. **Multi-Region**: Cross-region cluster management
4. **Advanced Affinity**: Pod affinity topology-aware scheduling
5. **Cost Attribution**: Per-team cost tracking
6. **Compliance**: Compliance-aware instance selection
