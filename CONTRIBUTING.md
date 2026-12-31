# Contributing to Tantilium CloudRunner

Thank you for helping. This guide covers how to propose a change, set up a development environment and get a pull request merged.

By taking part you agree to follow the [Code of Conduct](CODE_OF_CONDUCT.md).

## Ways to contribute

- **Report a bug** or **request a feature** with an issue. Search existing issues first.
- **Improve the docs.** The documentation lives at <https://docs.kubeopera.io>.
- **Fix a bug or build a feature.** For anything larger than a small fix, open an issue first and describe what you plan to do, so a maintainer can confirm the approach before you spend time on it.
- **Review pull requests.** Reviews from contributors are welcome and count.

Issues labelled `good first issue` are a good place to start.

## Sign your commits (DCO)

Every commit must carry a `Signed-off-by` line. By adding it, you certify the [Developer Certificate of Origin](https://developercertificate.org/): that you wrote the change, or otherwise have the right to submit it under the project's licence.

```bash
git commit -s -m "fix(auth-service): reject expired refresh tokens"
```

That adds a line like this, using your Git name and email:

```text
Signed-off-by: Jane Doe <jane@example.com>
```

Use your real name. A check on every pull request rejects unsigned commits. To sign commits you already made, run `git rebase --signoff main` and force-push your branch.

We don't require a Contributor Licence Agreement.

## Development setup

You need:

- Go 1.26 or later;
- Docker, to build images;
- for some services, PostgreSQL, Redis or RabbitMQ; each service's README says which.

```bash
git clone https://github.com/<you>/cloudrunner
cd cloudrunner
```

Each directory under `services/`, `controllers/`, `agents/` and `tools/` is its own Go module, and `go.work` joins them. Work inside the module you're changing:

```bash
cd services/slo-manager
go build ./...
go vet ./...
go test -race ./...
```

Most modules also have a `Makefile` (`make help` lists its targets).

### Shared packages

Some packages are shared between modules by copying, because each module builds on its own. The canonical sources are under `pkg/`. To change one, edit it under `pkg/`, run `scripts/sync-shared-packages.sh` from the repository root, and commit the copies too. CI fails if a copy differs from its source.

### Architecture rules

Services follow a hexagonal (ports and adapters) layout:

- `internal/domain` and `internal/ports` have **no** infrastructure imports: no database, HTTP, messaging or Kubernetes packages.
- `internal/application` (or `internal/core/services`) depends only on ports.
- `internal/adapters` implements the ports.

New behaviour that talks to an external system goes behind a port, with an adapter, so it can be tested and replaced.

## Pull requests

1. Fork the repository and create a branch from `main`.
2. Keep each pull request to one logical change. Large changes are easier to review as a series of smaller pull requests.
3. Add or update tests. Bug fixes should include a test that fails without the fix.
4. Update the documentation if you change behaviour, configuration or an API.
5. Write commit messages in the [Conventional Commits](https://www.conventionalcommits.org/) style, with the module as the scope, for example `feat(kubeopera-api): ...` or `fix(tenant-controller): ...`. The changelog is generated from them.
6. Make sure CI passes: build, tests, lint, and the DCO, licence and secret-scanning checks.

A maintainer reviews every pull request. Changes need one approval from a maintainer of the area (see `CODEOWNERS`), and two for changes to security-sensitive code, public APIs or CRDs. Maintainers merge using squash merge.

### Configuration and defaults

Don't hardcode environment-specific values such as domains, registries, regions, account IDs or image tags. Read them from configuration, with a neutral default (for example `example.com`) or none.

### Dependencies

New dependencies must be under a licence compatible with Apache-2.0: Apache-2.0, MIT, BSD, ISC or MPL-2.0. GPL, LGPL, AGPL and SSPL dependencies can't be accepted. CI checks this.

## Releases

Releases are cut by maintainers with [release-please](https://github.com/googleapis/release-please):

1. Every push to `main` updates an open release pull request. It holds the next version, chosen from the commit types (`feat` bumps the minor version, `fix` the patch version, until 1.0), and the generated changelog.
2. Merging that pull request tags the release (`vX.Y.Z`) and publishes it on GitHub.
3. Publishing the release triggers the Images workflow. It builds every image for linux/amd64 and linux/arm64, pushes it to `ghcr.io/tantiliumlabs/cloudrunner/<name>:X.Y.Z`, signs it with cosign (keyless), and attaches an SBOM and provenance.

The same release pushes the Helm chart, at the release version, to `oci://ghcr.io/tantiliumlabs/cloudrunner/charts/cloudrunner`. release-please keeps the chart's `version` and `appVersion` in step with the release.

Every push to `main` also publishes `edge` and commit-SHA tags.

A release published with the default `GITHUB_TOKEN` doesn't start other workflows. The `RELEASE_PLEASE_TOKEN` repository secret must hold a token with `contents` and `pull-requests` write access, such as a GitHub App token, so that the release triggers the image build.

When GitHub Actions isn't available, a maintainer makes the release by hand: the same images, SBOMs, provenance and chart, signed with the project's own key instead. The public half is [`cosign.pub`](cosign.pub). The release notes say when a release is signed this way.

To check an image signed with the project's key (0.1.3 and 0.1.4), with cosign 3 or later:

```bash
cosign verify ghcr.io/tantiliumlabs/cloudrunner/kubeopera-api:0.1.4 \
  --key https://raw.githubusercontent.com/tantiliumlabs/cloudrunner/main/cosign.pub
```

To check an image signed by GitHub Actions (up to 0.1.1, and any release whose notes don't mention the key):

```bash
cosign verify ghcr.io/tantiliumlabs/cloudrunner/kubeopera-api:X.Y.Z \
  --certificate-identity-regexp 'https://github.com/tantiliumlabs/cloudrunner/.github/workflows/images.yml@.*' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

## Getting help

Ask questions in GitHub Discussions. Use issues for bugs and feature requests only.
