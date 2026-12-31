# Changelog

## [0.1.4](https://github.com/tantiliumlabs/cloudrunner/compare/v0.1.3...v0.1.4) (2026-12-31)

**Security fix for terraform-runner.** The terraform-runner image of 0.1.3 and earlier contains Terraform 1.7.5 and kubectl 1.29.4, which have known critical vulnerabilities: CVE-2024-3817, CVE-2024-24790, CVE-2025-68121, CVE-2026-33186 and CVE-2026-37236. This release has Terraform 1.17.3 and kubectl 1.32.13. Upgrade if you run terraform-runner.

### ⚠ Before you upgrade

* **Run llm-gateway if you use the agents.** agent-runtime, app-advisor-srv, kubeopera-ai, incident-manager and rca-engine no longer call model providers directly. Set `LLM_GATEWAY_URL` on each, mount a service-account token for it (`LLM_GATEWAY_TOKEN_FILE`), and move the provider settings (`ANTHROPIC_*`, `OPENAI_*`, `LLM_LOCAL_*`, `LLM_TIER_*`) to llm-gateway.
* **Set `PLATFORM_GITOPS_REPOSITORY` for cicd-gateway** if you use its platform pipelines. It no longer has a default.
* **Several services have new database migrations.**
* The images are signed with the key in `cosign.pub`, as in 0.1.3. See Releases in CONTRIBUTING.md for how to check them.

The Helm chart doesn't deploy the agents or the three new services yet.

### Features

* **llm-gateway:** new service, the one path to language models: provider keys, fallback, usage, spend caps and rate limits
* **agent-registry:** new service, a catalogue of agents, MCP servers and models
* **plimsoll:** new service that forecasts node demand and plans capacity through nodes-manager
* **nodes-manager:** capacity, prices and GPUs for each node pool
* **agent-runtime:** interrupted runs can resume; more evaluation cases for the agents
* **cicd-gateway, build-service:** platform pipelines, run notices and GitOps deployment

### Bug fixes

* **terraform-runner:** Terraform 1.17.3 and kubectl 1.32.13

### Dependencies

* update the Go modules of every service

## [0.1.3](https://github.com/tantiliumlabs/cloudrunner/compare/v0.1.1...v0.1.3) (2026-12-31)

**Security release: upgrade as soon as you can.** auth-service returned email verification and password reset codes in its API responses, so anyone who knew a user's email address could take over the account. All earlier versions are affected.

This release also contains the changes listed under 0.1.2 in CHANGELOG.md, which was never released.

### ⚠ Before you upgrade

* **Set up email.** Codes are now sent only by email. Set `SMTP_HOST` and `SMTP_FROM`, and if needed `SMTP_PORT`, `SMTP_USERNAME` and `SMTP_PASSWORD`, for auth-service (`authService.extraEnv` in the Helm chart). Without them, people who register with a password can't verify their address or sign in, and nobody can reset a password.
* **Update API clients** that read `code` from the register, send-verification-email or forgot-password responses. It is no longer there.
* **New signing key.** The images of this release are signed with the key in `cosign.pub`, not by GitHub Actions. See Releases in CONTRIBUTING.md for how to check them.

### Bug fixes

* **auth-service:** email one-time codes instead of returning them
* **auth-service:** limit how often codes can be sent and tried
* **auth-service:** sign the user out everywhere after a password reset

### Documentation

* describe how fixes are approved ([#101](https://github.com/tantiliumlabs/cloudrunner/pull/101)) ([24699c1](https://github.com/tantiliumlabs/cloudrunner/commit/24699c1669863fa71913ab56b6942b3055a68c78))

### Dependencies

* bump the minor-and-patch group across 12 directories with 10 updates ([#99](https://github.com/tantiliumlabs/cloudrunner/pull/99)) ([88d28f9](https://github.com/tantiliumlabs/cloudrunner/commit/88d28f9ad03302bf53869b04a2191f45e30ae8cb))

## 0.1.2 (2026-12-13)

Never released: these changes are part of 0.1.3.

### Features

* **agents:** agent definitions as versioned files, published to a registry ([#97](https://github.com/tantiliumlabs/cloudrunner/issues/97)) ([fa90a38](https://github.com/tantiliumlabs/cloudrunner/commit/fa90a38c48853e9926afc6409e875f4ad6cd5cc3))


### Dependencies

* bump go.opentelemetry.io/proto/otlp ([#93](https://github.com/tantiliumlabs/cloudrunner/issues/93)) ([2ec64bd](https://github.com/tantiliumlabs/cloudrunner/commit/2ec64bdc0e65f0dd4b4523e70a66baabc38d4244))

## [0.1.1](https://github.com/tantiliumlabs/cloudrunner/compare/v0.1.0...v0.1.1) (2026-12-09)


### Dependencies

* bump the minor-and-patch group ([#69](https://github.com/tantiliumlabs/cloudrunner/issues/69)) ([a9e22da](https://github.com/tantiliumlabs/cloudrunner/commit/a9e22dab52f92ee2ae75d703b0fef08b1935b67b))
