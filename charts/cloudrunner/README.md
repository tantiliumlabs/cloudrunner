# cloudrunner Helm chart

Installs the core of Tantilium CloudRunner:

| Component | What it does |
|---|---|
| `kubeopera-api` | The platform API. |
| `auth-service` | Users, logins, tokens, API keys and roles. |
| `tenant-controller` | Turns `Tenant` resources into isolated environments (namespaces or virtual clusters). |
| `host-cluster-controller` | Registers and prepares `HostCluster` resources. |
| `app-controller` | Turns `KubeOperaApp` resources into manifests and delivers them through GitOps. |
| `advisor-controller` | Runs the app advisor for `AdvisorAgent` resources. |

The CRDs are in `crds/`. Helm installs them the first time, but doesn't upgrade or delete them; apply a newer version yourself with `kubectl apply --server-side -f crds/`.

## Install

```bash
helm install cloudrunner oci://ghcr.io/tantiliumlabs/cloudrunner/charts/cloudrunner \
  --namespace kubeopera-system --create-namespace
```

The chart must be installed in `kubeopera-system`. To try it out locally, run `hack/quickstart.sh` from the repository root.

After the install, a hook Job creates the administrator (`admin.email`). Read the password with:

```bash
kubectl -n kubeopera-system get secret cloudrunner-secrets \
  -o jsonpath='{.data.ADMIN_PASSWORD}' | base64 -d; echo
```

## Secrets

On first install the chart generates a Secret, `<release>-secrets`, with random values: JWT secrets, an Ed25519 token signing key, the field-encryption key, the internal API key, the database password and the administrator's password. Upgrades keep the existing values. The Secret is kept when the release is uninstalled, so a reinstall can still read the database. Delete it yourself to start over.

To manage the Secret yourself, for example with External Secrets or Sealed Secrets, set `secrets.existingSecret` to a Secret with the keys `JWT_ACCESS_SECRET`, `JWT_REFRESH_SECRET`, `MASTER_KEY` (32 characters), `INTERNAL_API_KEY`, `KUBEOPERA_JWT_SECRET`, `JWT_SIGNING_KEY` (an Ed25519 private key in PKCS#8 PEM, for `authService.jwtSigningAlg=EdDSA`), `ADMIN_PASSWORD` and, with the bundled database, `DB_PASSWORD`.

## Production

The defaults are for trying CloudRunner out. For production:

- **Database.** Use a managed or operator-run PostgreSQL: `database.bundled.enabled=false`, plus `database.host`, `database.name`, `database.user`, `database.sslMode=require`, and `database.passwordSecret`/`database.passwordKey` for the password. The password must be URL-safe. `auth-service` and `kubeopera-api` use separate schemas (`auth` and `kubeopera_api`) in the same database.
- **Redis.** `redis.bundled.enabled=false` and `redis.host`.
- **Ingress.** `ingress.enabled=true`, with `ingress.apiHost`, `ingress.authHost`, `ingress.className` and TLS.
- **GitOps delivery.** Set `kubeoperaApi.fluxGitUrl` to the repository that app-controller pushes manifests to. The cluster needs Flux.
- **Images.** Pin `global.imageTag` to a release. Images are signed with cosign; see CONTRIBUTING.md.

## Settings

| Setting | Default | Description |
|---|---|---|
| `global.imageRegistry` | `ghcr.io/tantiliumlabs/cloudrunner` | Registry and prefix for the platform images. |
| `global.imageTag` | chart `appVersion` | Tag for every platform image. |
| `global.environment` | `production` | `ENVIRONMENT` for every service. `development` allows insecure defaults. |
| `secrets.existingSecret` | `""` | Use your own Secret instead of the generated one. |
| `admin.enabled` / `admin.email` | `true` / `admin@example.com` | Create the first administrator. |
| `database.bundled.enabled` | `true` | Run PostgreSQL in the release. |
| `database.bundled.persistence.enabled` | `true` | Keep the bundled database on a volume. |
| `redis.bundled.enabled` | `true` | Run Redis in the release. |
| `authService.jwtSigningAlg` | `EdDSA` | `EdDSA` (asymmetric, published at `/.well-known/jwks.json`) or `HS256`. |
| `kubeoperaApi.appsDomainSuffix` | `""` | Domain for default app addresses. |
| `kubeoperaApi.fluxGitUrl` | `""` | GitOps repository; empty turns GitOps delivery off. |
| `controllers.<name>.enabled` | `true` | Turn a controller off (`app`, `tenant`, `hostCluster`, `advisor`). |
| `ingress.enabled` | `false` | Expose the API and authentication through an Ingress. |

`values.yaml` documents the rest.
