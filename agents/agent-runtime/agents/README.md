# Agents

Each folder here defines one agent. Nothing else lists agents: the runtime,
the Agent Registry, the web app and the docs all read these folders.

```
agents/<id>/
  agent.yaml   identity, purpose, model tier, tools, autonomy, scope, limits
  prompt.md    system prompt (agent-core agents)
  evals/       scenarios the harness plays (internal/evals)
```

Rules, checked by `go test ./agents/ ./internal/adapters/ai/agents/`:

- `id` matches the folder and is lower-case words joined by hyphens. It is the
  agent's identity everywhere: runs, approvals, usage, traces and
  `spiffe://tcr/agent/<id>`.
- `version` is semver. Bump it on any change to the folder: prompt, tools,
  model tier, limits or evals. The Registry refuses a changed definition
  published under a version it already holds. Then run
  `go run ./cmd/agentlock` to record it in `versions.lock.json`; the tests
  fail when a folder changed without a higher version. To change an agent
  again before its new version is released, restore the lock from main
  first (`git checkout origin/main -- agents/versions.lock.json`).
- `tools` lists every tool, with `access` read, change or side-effect. A tool
  that is not listed is never offered. External MCP servers are granted by
  name in `mcp_servers`.
- `model` names a tier and capabilities, never a model ID.
- An agent that takes runs needs at least one scenario in `evals/`. It stays
  `draft` until it has ten and meets `evals.min_score`; loading refuses an
  `active` run agent with fewer than ten.
- `aliases` keeps earlier IDs working for callers and old records.
