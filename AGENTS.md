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

1. On a setup-only run, inspect default branches and open pull requests. Report
   your team, a small first task with an acceptance check, any overlap, and any
   repository you cannot access.
2. On an implementation run, continue the existing assignment if unfinished.
   Otherwise check the current default branch and open pull requests, then take
   one approved issue in your area. If there is no ready issue, suggest one
   and stop.
3. Start new implementation work in an isolated worktree from the current
   default branch. Keep the change small enough to verify with focused tests.
   If it grows, report what remains and suggest a smaller next step.
4. Report the issue, changed files or diff, worktree location if available,
   tests and results, and any handoff. Keep scheduled changes available for
   review. Get explicit authorization before pushing, opening a pull request,
   merging, publishing, or deploying.

For a new chat or scheduled task, include your team number, a link to this
guide, and whether the run is setup-only or authorized for implementation.
