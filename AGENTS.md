# OmniSwitch agent guide

Use this guide for work assigned to one of the five OmniSwitch teams. The task
prompt supplies your team number. If it does not, ask which team to use before
picking team work. These assignments coordinate agent work. Maintainer
authority and reviews are defined in [GOVERNANCE.md](GOVERNANCE.md) and
[CODEOWNERS](CODEOWNERS).

## Team ownership

| Team | Responsibilities | Primary paths |
| --- | --- | --- |
| 1. Inference Gateway | Inference API contracts, provider adapters, routing, retries, fallback, streaming, and caching | `internal/provider/`, `internal/router/`, `internal/cache/`, and inference handlers in `internal/gateway/` |
| 2. Agent Protocols & Policy | MCP, A2A, tool authorization, policy evaluation, guardrails, and policy audit | `internal/proxy/`, `internal/adapter/mcp/`, `internal/policy/`, `internal/guardrail/`, `internal/audit/`, `policies/`, and the corresponding gateway handlers |
| 3. Control Plane & Data | API keys, OIDC, workspace permissions, tenant data, storage, budgets, prompts, and evals | `internal/admin/`, `internal/org/`, `internal/store/`, `internal/prompt/`, `internal/eval/`, and identity and budget code in the gateway |
| 4. Build, Release & Reliability | CLI, onboarding, installers, package builds, CI, containers, Helm, Homebrew, and the benchmark harness | `cmd/` and `internal/cli/` for CLI and onboarding, `deploy/`, `packaging/`, `bench/`, `.github/workflows/`, `install.sh`, and [homebrew-tap](https://github.com/omniswitch-dev/homebrew-tap) |
| 5. Developer Experience & Observability | Dashboard, metrics, traces, website, Node and Python SDK interfaces, and integration examples | `internal/dashboard/`, `internal/telemetry/`, `internal/trace/`, `sdk/`, `examples/`, and [omniswitch-website](https://github.com/omniswitch-dev/omniswitch-website) |

Each team owns the tests and technical documentation for its features.
Within shared packages, follow the responsibility first. Team 1 owns the
inference contract and Team 5 owns its SDK integration. Team 3 owns data
contracts and access rules and Team 5 owns dashboard presentation. Team 4
owns wheel builds and distribution. Team 5 owns the public Python SDK interface.

For changes spanning teams, name one lead and identify the affected reviewers.
Treat gateway startup, route registration, middleware, and configuration as
shared. A change to a shared file follows the ownership of the behavior it
changes.

## Working on an assignment

Read [Agent coordination](docs/AGENT_COORDINATION.md) before selecting or editing
a task. Scheduled runs can inspect the repositories and prepare local changes
within an approved assignment or exclusive lane. A task with unclear ownership,
shared contracts, or production effects needs a maintainer decision before
implementation.

Report the task, base commit, diff or worktree, tests, and any handoff. Keep
the result local for review. Remote writes and releases require approval
for the reviewed change.

Each chat or scheduled task should include its team number and authorization
scope. The team number identifies ownership. It grants no repository permission.
