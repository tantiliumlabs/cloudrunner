# Kubegenic

Kubegenic generates Kubernetes manifest files (deployments, services, configmaps, secrets, statefulsets, daemonsets, jobs, cronjobs, RBAC, ingress) from a simple application schema.

## Features

- Generates workload manifests based on app type (web, api, worker, stateful, daemon, job, cron).
- Supports ConfigMaps and Secrets.
- Optional Service + Ingress.
- Optional RBAC (ServiceAccount, Role/RoleBinding or ClusterRole/ClusterRoleBinding).
- Emits separate YAML files per resource.

## Quick Start

1) Build:

```
go build ./cmd/kubegenic
```

2) Run using the example schema:

```
./kubegenic -schema examples/schema.yaml -out manifests
```

## Schema

See examples in [examples/schema.yaml](examples/schema.yaml).

Key fields:

- `app.name` (required)
- `app.type` (required): web | api | worker | stateful | daemon | job | cron
- `app.containers` (required)
- `app.service` and `app.ingress` are optional
- `app.configMaps`, `app.secrets` are optional
- `app.rbac` optional (set `enabled: true`)
- `app.podAnnotations`, `app.imagePullSecrets`, `app.nodeSelector`, `app.tolerations`, `app.affinity`, `app.securityContext`
- `app.deployment`, `app.statefulSet`, `app.job`, `app.cronJob` for workload-specific settings
- Container fields include `imagePullPolicy`, `workingDir`, `envFrom`, `livenessProbe`, `readinessProbe`, `startupProbe`, `lifecycle`, `securityContext`
- `app.initContainers`, `app.topologySpreadConstraints`
- `app.autoscaling` for HPA, `app.podDisruptionBudget` for PDB
- `app.networkPolicy` for NetworkPolicy
- `app.serviceMonitor` for ServiceMonitor (Prometheus Operator)
- NetworkPolicy supports `podSelectorMatchExpressions` and peer `namespaceSelectorMatchExpressions`/`podSelectorMatchExpressions`.
- ServiceMonitor endpoints support `bearerTokenFile`, `basicAuth`, and `tlsConfig`.
- `app.persistentVolumeClaims` for standalone PVCs
- `app.statefulSet.volumeClaimTemplates` for StatefulSet PVC templates

## Output

Manifests are written to the output directory (default: `manifests`). Each resource is written to its own file.

## Notes

- Secrets use `stringData` so you can provide plain text values.
- When `resources.include` is set in the schema, it overrides auto-detected resources from `app.type`.
