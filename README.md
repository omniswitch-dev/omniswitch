# <p align="center"><img src="https://raw.githubusercontent.com/omniswitch-dev/omniswitch-website/main/public/favicon.svg" width="48" height="48" alt="OmniSwitch Logo" /><br/>OmniSwitch</p>

<p align="center">
  <strong>Self-hosted AI and MCP gateway with provider failover, tool policies, and request traces</strong>
</p>

<p align="center">
  <a href="https://github.com/omniswitch-dev/omniswitch/actions"><img src="https://img.shields.io/github/actions/workflow/status/omniswitch-dev/omniswitch/ci.yml?branch=main&style=flat-square" alt="Build Status" /></a>
  <a href="https://github.com/omniswitch-dev/omniswitch/releases"><img src="https://img.shields.io/github/v/release/omniswitch-dev/omniswitch?style=flat-square&color=orange" alt="Release" /></a>
  <a href="https://github.com/omniswitch-dev/omniswitch/actions/workflows/codeql.yml"><img src="https://img.shields.io/github/actions/workflow/status/omniswitch-dev/omniswitch/codeql.yml?branch=main&label=codeql&style=flat-square" alt="CodeQL" /></a>
  <a href="https://golang.org"><img src="https://img.shields.io/github/go-mod/go-version/omniswitch-dev/omniswitch?style=flat-square&color=blue" alt="Go Version" /></a>
  <a href="https://github.com/omniswitch-dev/omniswitch/blob/main/LICENSE"><img src="https://img.shields.io/github/license/omniswitch-dev/omniswitch?style=flat-square&color=emerald" alt="License" /></a>
  <a href="https://omniswitch.dev"><img src="https://img.shields.io/badge/website-omniswitch.dev-purple?style=flat-square" alt="Website" /></a>
</p>

OmniSwitch is a self-hosted AI gateway for routing, securing, caching, and
observing LLM traffic across OpenAI-compatible clients, provider backends, MCP
tools, and basic A2A agent discovery. It runs as a single Go binary with SQLite
as the built-in store; Redis is optional when you need shared request limits
across multiple gateway replicas.

## Try failover without an API key

From this checkout with Go installed, run:

```sh
go run ./cmd/gateway demo
```

The same `support-chat` alias routes to the primary, to the backup during a
simulated outage, and back to the primary after recovery. The trace records
each provider attempt:

```text
Primary healthy: primary-chat | trace: primary (ok)
Primary returns 503: backup-chat | trace: primary (error) -> backup (ok)
Primary restored: primary-chat | trace: primary (ok)
```

Both providers are local mocks and the demo cleans up its temporary data.
The dashboard recording below shows the primary returning HTTP 503, the backup
completing the same request, and the primary serving traffic again.

![OmniSwitch request traces showing primary success, an HTTP 503 followed by a successful backup attempt, and primary recovery](docs/assets/failover-trace.gif)

Run the [local failover walkthrough](docs/FAILOVER_QUICKSTART.md) to inspect
these traces in your own dashboard.

## Key Capabilities

- **OpenAI-compatible gateway:** `/v1/chat/completions`, `/v1/responses`, `/v1/messages`, `/v1/embeddings`, `/v1/rerank`, `/v1/moderations`, and `/v1/models`.
- **Agent tool workflows:** Stateless custom-tool round trips in Responses and Anthropic Messages formats, parallel tool IDs, streamed tool calls, image inputs, and Responses structured output. See the [agent quickstart](docs/AGENT_WORKFLOWS.md) for the supported subset.
- **Provider routing:** Native OpenAI, Anthropic, Google, Groq, Azure, Bedrock, and Cohere adapters; one-env-var presets for Mistral, xAI, DeepSeek, Together, Fireworks, Perplexity, Cerebras, and OpenRouter; any OpenAI-compatible custom endpoint.
- **Reliability controls:** [Ordered provider and model fallbacks](docs/CONFIGURATION.md#fail-over-to-a-different-model), weighted variants, CEL route conditions, retries, timeouts, circuit breakers, and shadow routing.
- **Config hot-reload:** Routes, guardrails, cache posture, and circuit breaker settings reload from the config file without restarting; invalid files keep the previous configuration.
- **Rust-accelerated guardrails:** Custom rule scanning runs in a single pass inside an embedded WebAssembly module compiled from Rust, with an identical pure-Go fallback ([benchmarks](BENCHMARKS.md)).
- **Tenant-safe cache and quotas:** Exact and semantic cache with API key, workspace, organization, or global scope; per-key budgets; local or Redis-backed request limits.
- **Identity and authorization:** Hashed API keys with model and upstream provider allowlists, bootstrap owner key, role gates, OIDC/JWKS workload identity, and CEL allow/deny authorization policies.
- **Guardrails:** Built-in PII, injection, SQL, toxic, and secret checks; regex rules; webhook guardrail connectors; local OpenAI-compatible moderation; output redaction and buffered SSE protection.
- **MCP gateway:** HTTP and streamable HTTP/SSE pass-through, persistent stdio targets, federated `tools/list`, policy-gated `tools/call`, target headers, explicit OIDC bearer delegation, **OpenAPI-to-MCP conversion**, and SEP-414 trace context propagation.
- **A2A gateway:** Public Agent Card discovery plus authenticated JSON-RPC `SendMessage` through the governed chat pipeline.
- **Observability and operations:** SQLite logs, per-request trace waterfalls, traces/sessions, feedback, provider metrics, OTLP export (Langfuse/Jaeger/Tempo), Prometheus `/metrics`, Docker, and Kubernetes Kustomize manifests.

## Quickstart

The install script and Homebrew follow the [latest stable release](https://github.com/omniswitch-dev/omniswitch/releases/latest).
The refreshed dashboard, `demo`, and `doctor` belong to the v0.2.0 release line.
If the stable package is older, use the source preview below.

### Stable install

Install with the script:

```bash
curl -fsSL https://raw.githubusercontent.com/omniswitch-dev/omniswitch/main/install.sh | sh
```

Or via Homebrew:

```bash
brew install omniswitch-dev/tap/omniswitch
```

Run it locally, including with older stable packages:

```bash
OMNISWITCH_LISTEN=127.0.0.1:8080 OMNISWITCH_MCP_ENABLED=false OPENAI_API_KEY=sk-... omniswitch serve
```

### Preview the current dashboard from source

With Go 1.26 or newer, run the built-in demo without provider credentials or
start the gateway with a provider key:

```bash
git clone https://github.com/omniswitch-dev/omniswitch.git
cd omniswitch
go run ./cmd/gateway demo
# To open the dashboard and send real requests:
OPENAI_API_KEY=sk-... go run ./cmd/gateway serve
```

The gateway starts on `http://localhost:8080` and serves the dashboard at
`http://localhost:8080/`. The dashboard opens in Dark mode by default. Use
**Theme** to switch to Light or follow your system setting. Your browser
remembers your choice.

In a second terminal, check setup (`go run ./cmd/gateway doctor` for a source build)
and make your first request:

```bash
omniswitch doctor
curl -sS http://127.0.0.1:8080/v1/chat/completions \
  -H 'Content-Type: application/json' \
  -d '{"model":"gpt-4o-mini","messages":[{"role":"user","content":"Reply with hello from OmniSwitch."}]}'
```

`doctor` checks health, storage/provider readiness, and model visibility without
calling a model. The `curl` request uses your configured provider and its normal
pricing. Open the dashboard's Playground to try prompts and inspect requests.
For existing apps, use the [standard SDK examples](docs/AGENT_WORKFLOWS.md) with
your gateway URL and key; no OmniSwitch-specific SDK is required.

For v0.2.0 and newer, authentication is **off by default**. With auth off and no listen address
configured, the gateway listens on `127.0.0.1:8080` only, so it is reachable
from the same machine and nowhere else. To accept traffic from other hosts,
turn on authentication and give the first start a bootstrap admin key:

```bash
export OMNISWITCH_BOOTSTRAP_API_KEY=$(openssl rand -hex 32)
OMNISWITCH_AUTH=true OMNISWITCH_LISTEN=:8080 OPENAI_API_KEY=sk-... omniswitch serve
curl -H "Authorization: Bearer $OMNISWITCH_BOOTSTRAP_API_KEY" http://localhost:8080/v1/models
```

With auth on, the gateway refuses to start when no API key exists (unless OIDC
is configured), so the first start needs `OMNISWITCH_BOOTSTRAP_API_KEY`. The
bootstrap key is an owner key. Enter it under **Dashboard access** to create
workload keys in the browser, or use [the key API](docs/API.md#get-apikeys).

Run with Docker Compose (auth is on, so the first start needs the bootstrap
key; on an empty database the gateway exits without it. Later runs may leave
it unset, but if you set it again use the same value, since a new value
rotates the owner key):

```bash
export OMNISWITCH_BOOTSTRAP_API_KEY=$(openssl rand -hex 32)
OPENAI_API_KEY=sk-... docker compose up -d
```

Run on Kubernetes:

```bash
kubectl apply -k deploy/kubernetes
```

Replace the example secrets in `deploy/kubernetes/secret.example.yaml` before
using the Kubernetes manifests outside a throwaway environment.

## Example Configuration

```yaml
apiVersion: omniswitch.dev/v1
kind: GatewayConfig

gateway:
  listen: ":8080"
  auth: true
  cache_scope: api_key
  log_payloads: false

rate_limit:
  requests: 120
  window: 1m
  redis_url: redis://redis:6379/0

identity:
  oidc:
    jwks_url: https://issuer.example.com/.well-known/jwks.json
    issuer: https://issuer.example.com/
    audience: omniswitch

authorization:
  rules:
    - name: member-model-restriction
      when: 'role == "member" && model == "production-model"'
      effect: deny

providers:
  - name: openai-prod
    type: openai
    api_key_env: OPENAI_API_KEY

guardrails:
  stream_buffer: true
  actions:
    injection: deny
    pii: redact

mcp:
  enabled: true
  policy: policies/production-delete.yaml
  targets:
    - name: github
      upstream: http://127.0.0.1:8091/mcp
      headers:
        x-api-key: "${GITHUB_MCP_TOKEN}"

routes:
  logical-chat:
    fallbacks: ["@anthropic-prod"]
    max_retries: 2
    retry_codes: [429, 500, 502, 503, 504]
    timeout: 30s
    variants:
      - provider: "@openai-prod"
        model: "@openai-prod/gpt-4o-mini"
        weight: 100
```

Run with the config file:

```bash
OMNISWITCH_CONFIG=examples/gateway-config.yaml go run ./cmd/gateway serve
```

## Compatibility Snapshot

| Area | OmniSwitch today |
| --- | --- |
| Inference APIs | Chat, Responses subset, Anthropic Messages subset, embeddings, rerank, models, local moderation |
| Routing | Fallbacks, weighted variants, CEL conditions, retries, timeouts, circuit breaker, shadow traffic |
| Security | API keys with model and provider allowlists, OIDC/JWKS, CEL authorization, workspace/org scoping, encrypted provider vault |
| Guardrails | Built-in checks, regex rules, webhooks, redaction, buffered output checks; single-pass Rust-WASM scanner with Go fallback |
| Hot reload | Routes, guardrails, cache posture, circuit breaker, and shadow provider reload without restart |
| MCP | HTTP, streamable HTTP/SSE, stdio, tool federation, policy and audit |
| A2A | Agent Card, `SendMessage`, `GetExtendedAgentCard` |
| Deployment | Binary, Docker Compose, Kubernetes manifests, optional Redis for shared request limits |

See [docs/PORTKEY_COMPARISON.md](docs/PORTKEY_COMPARISON.md) for the full
Portkey and AgentGateway comparison and [BENCHMARKS.md](BENCHMARKS.md) for
reproducible performance methodology.

## Client Integrations

OmniSwitch works with normal OpenAI-compatible clients by setting the base URL
to your gateway and using an OmniSwitch API key when authentication is enabled.
The lightweight SDK wrappers in `sdk/` add convenience headers for traces,
sessions, provider overrides, dynamic configs, and virtual key routing.

The SDKs are not published to PyPI or npm yet, so install them from this
repository (see [sdk/python](sdk/python/README.md) and
[sdk/node](sdk/node/README.md)):

```bash
pip install "git+https://github.com/omniswitch-dev/omniswitch#subdirectory=sdk/python"
npm install openai ./omniswitch/sdk/node   # from a local clone
```

Python:

```python
from omniswitch import OmniSwitch

client = OmniSwitch(
    gateway_url="http://localhost:8080",
    api_key="sk-omniswitch-...",
    config="production-routing",
)
```

Node.js:

```js
const { OmniSwitch } = require("omniswitch");

const client = new OmniSwitch({
  gatewayUrl: "http://localhost:8080",
  apiKey: "sk-omniswitch-...",
  config: "production-routing",
});
```

## Repository Map

- `cmd/gateway`: AI gateway, dashboard, MCP, A2A, and management API server.
- `internal/gateway`: OpenAI-compatible handlers, identity, quotas, cache, guardrails, and A2A.
- `internal/router`: Provider routing, fallbacks, retries, variants, and request shaping.
- `internal/proxy`: MCP federation, stdio transport, and policy-enforced tool forwarding.
- `internal/store`: SQLite persistence for keys, logs, prompts, feedback, budgets, and cache.
- `internal/accel`: Rust-WASM guardrail accelerator host (`accel/` holds the crate).
- `deploy/kubernetes`: Kustomize baseline for self-hosted Kubernetes deployment.
- `docs`: API, configuration, deployment, architecture, observability, and comparison docs.

## License

OmniSwitch is distributed under the Apache-2.0 License. See [LICENSE](LICENSE).
