# Tantilium CloudRunner

Tantilium CloudRunner (TCR) is an open-source platform for running applications on Kubernetes. It manages clusters, deploys applications, monitors them, controls cost and security, and uses AI agents to investigate problems and propose fixes, which a person approves.

TCR runs on AWS, Azure, Google Cloud, Oracle Cloud and your own infrastructure. Each tenant gets an isolated environment with its own quotas, users and policies.

**Documentation:** https://docs.kubeopera.io

## What it does

- **Cluster management.** Create, register and upgrade clusters on EKS, AKS, GKE, OKE or your own infrastructure, and give each team an isolated virtual cluster.
- **Application delivery.** Describe an application (image or repository, ports, resources, scaling). TCR generates the Kubernetes manifests and deploys them through GitOps.
- **Observability.** Health scores, metrics, logs, traces, SLOs and application performance, correlated per workload.
- **AI investigation.** Reasoning agents inspect a cluster with live tools and return a ranked root cause and a fix.
- **Fixes with a person in control.** When an application breaks, TCR proposes a fix, such as going back to the last good release. A person approves it, TCR carries it out and checks that the application recovered, and the fix can be undone. Changes that an agent proposes wait for approval in the same way.
- **Auto-approval (planned).** Teams will be able to turn on auto-approval for low-risk changes when they are ready for agents to act alone.
- **Cost and capacity.** Cost forecasting, rightsizing, predictive scaling and node management.
- **Security.** Continuous scanning and compliance scoring.
- **Automation.** A REST API and webhooks for scripts and CI pipelines.

## Repository layout

Each directory below is its own Go module. `go.work` at the root ties them together, so the whole tree opens as one workspace in your editor.

| Directory | Contents |
|---|---|
| `services/` | Platform services: the core API (`kubeopera-api`), authentication, builds, GitOps scaffolding, cluster provisioning, node management, observability gateways, SLOs, incidents and security. |
| `controllers/` | Kubernetes controllers: tenants and virtual clusters, host clusters, applications, and the app advisor. |
| `agents/` | AI agents and their runtime: the agent runtime with its specialist agents, policy and approvals, the observability agent and the app advisor. |
| `tools/` | Small supporting tools. |
| `pkg/` | Canonical sources of the packages shared between modules. Run `scripts/sync-shared-packages.sh` after editing them. |

Every service follows the same hexagonal layout: `cmd/` wires things together, `internal/domain` and `internal/ports` hold business rules and interfaces with no infrastructure imports, and `internal/adapters` holds the HTTP, database, messaging and Kubernetes code. See the [architecture overview](https://docs.kubeopera.io/docs/concepts/architecture).

Optional integrations are plug-ins behind small interfaces. For example, plan limits come from any service that implements the entitlements API (`ENTITLEMENTS_BASE_URL`; unset means unlimited), and email goes over SMTP (`SMTP_*`) unless a notification service is configured.

## Getting started

### Try it on your machine

You need Docker, [kind](https://kind.sigs.k8s.io/), `kubectl` and `helm`. No cloud account is used.

```bash
git clone https://github.com/tantiliumlabs/cloudrunner
cd cloudrunner
hack/quickstart.sh            # published images
# or
hack/quickstart.sh --build    # build the core images from your checkout
```

The script creates a kind cluster called `cloudrunner` and installs the Helm chart with its own PostgreSQL and Redis. When it finishes, it prints the administrator's password and the commands to log in and call the API. `hack/quickstart.sh --delete` removes the cluster.

The quickstart runs the core: the API (`kubeopera-api`), authentication (`auth-service`) and the tenant, host-cluster, application and advisor controllers. The other services are installed separately.

### Install on a cluster

```bash
helm install cloudrunner oci://ghcr.io/tantiliumlabs/cloudrunner/charts/cloudrunner \
  --namespace kubeopera-system --create-namespace
```

Install into `kubeopera-system`, because the controllers keep their Secrets there. For production, use your own PostgreSQL (`database.bundled.enabled=false` and `database.*`) and turn on the ingress. [charts/cloudrunner](charts/cloudrunner/README.md) lists the settings.

### Build from source

```bash
cd services/kubeopera-api && go build ./... && go test ./...
```

You need Go 1.26 or later. Services read their configuration from environment variables; each service's README and the [service reference](https://docs.kubeopera.io/docs/services/overview) list them.

## Contributing

Contributions are welcome. Read [CONTRIBUTING.md](CONTRIBUTING.md) first: every commit needs a `Signed-off-by` line (the [Developer Certificate of Origin](https://developercertificate.org/)). This project follows the [Code of Conduct](CODE_OF_CONDUCT.md).

To report a security vulnerability, don't open an issue; see [SECURITY.md](SECURITY.md).

## License

Apache License 2.0. See [LICENSE](LICENSE) and [NOTICE](NOTICE).

## Trademarks

"Tantilium" and "Tantilium CloudRunner" are trademarks. The Apache License covers the code, not the names or logos. You may say that your product is built on or compatible with Tantilium CloudRunner. If you distribute a modified version, don't call it Tantilium CloudRunner, or anything that suggests it is the official project.
