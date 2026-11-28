# Portkey and AgentGateway Comparison

This map compares documented capabilities and OmniSwitch's implementation.
Comparative latency measurements are still pending. See the vendor
documentation and the benchmark harness. [Portkey AI Gateway](https://portkey.ai/docs/product/ai-gateway) ·
[Portkey Guardrails](https://portkey.ai/docs/product/guardrails) ·
[AgentGateway](https://github.com/agentgateway/agentgateway) · [Benchmark harness](../bench/README.md)

## Feature Availability Matrix

| Area | Portkey options | AgentGateway options | OmniSwitch status and option |
| --- | --- | --- | --- |
| Unified inference API | Universal REST/SDK API across models and multimodal endpoints | OpenAI-compatible routing to cloud and local providers | **Partial:** `/v1/chat/completions`, `/v1/models`, `/v1/responses` subset (text and image input, stateless function-tool round trips, structured output, incomplete status in JSON and SSE), `/v1/messages` core subset, `/v1/embeddings`, `/v1/rerank`, and local `/v1/moderations` |
| Provider coverage | Large managed provider/model catalog, virtual keys, custom hosts | OpenAI, Anthropic, Gemini, Bedrock and provider backends | **Partial:** native OpenAI, Anthropic, Google, Groq, Cohere, Azure OpenAI and AWS Bedrock; any OpenAI-compatible `custom` endpoint, 8 env-var presets, and aliases. No native Vertex AI adapter yet |
| Routing | Fallback, load balancing, canary, conditional routing, retries, timeouts, circuit breaker | Load balancing, failover, prompt enrichment, inference-aware Kubernetes routing | **Implemented (core):** provider-only `fallbacks`, ordered provider and model [`fallback_targets`](CONFIGURATION.md#fail-over-to-a-different-model), weighted `variants`, CEL `condition`, `fallback_codes`, `retry_codes`, constant/linear/exponential retry delays, per-attempt `timeout`, terminal stream outcomes in the circuit breaker, `shadow_provider` |
| Request shaping | Defaults, overrides, drop/forward parameters, config via header/API key | Route policies and prompt enrichment | **Implemented (subset):** `default_params`, `override_params`, `drop_params` for model, temperature, max tokens, top-p, stream, and stop |
| Cache | Simple and semantic cache; config-managed policies | Not a primary advertised cache surface | **Implemented:** exact + semantic cache with `api_key`/`workspace`/`organization`/`global` isolation and TTL; entries are stored in the configured store (SQLite or PostgreSQL) |
| Budgets and quotas | Cost/token budgets and time-window rate limits | Budget/spend controls and token-aware rate limiting | **Partial:** per-key cost/token budgets, local sliding-window request limits, and optional Redis-coordinated fixed windows with request-quota headers. Rate limits count requests |
| Guardrails | Deterministic, AI/partner, custom webhook checks with deny/log/dataset/retry/fallback actions | Regex, OpenAI moderation, Bedrock Guardrails, Model Armor, custom webhooks | **Partial:** built-in PII/injection/SQL/toxic/secret checks, regex rules, local OpenAI-compatible moderation, and HTTP webhook connectors; `deny`, `redact`, `warn`, `log`; structured audit events and buffered SSE output checks. Custom rule scanning runs single-pass in an embedded Rust-WASM module with a pure-Go fallback and precompiled regexes. No native Bedrock/Model Armor connector or guardrail-driven retry/fallback |
| Authentication and authorization | Managed project/workspace controls and key management | JWT, API keys, OAuth, CEL RBAC, TLS | **Implemented (core):** hashed API keys, bootstrap owner, OIDC JWT/JWKS identity, CEL allow/deny policies, fixed role gates, workspace scope, and vault encryption. For MCP targets, OIDC bearer tokens can be forwarded or exchanged (RFC 8693); no mTLS |
| Observability | Detailed logs, traces, analytics, feedback, OTel ingestion | OTel metrics/logs/traces and agent/protocol telemetry | **Partial:** request logs in the configured store (SQLite or PostgreSQL), per-request trace waterfalls (`_spans`), traces/sessions, feedback, provider metrics, OTLP export (Langfuse/Jaeger/Tempo), Prometheus `/metrics` (behind gateway authentication unless `OMNISWITCH_METRICS_PUBLIC=true`); no external log store |
| Prompt management | Templates, partials, releases/publish workflow, experiments | Prompt enrichment at route level | **Partial:** templates, versions, rendering. No approval, rollback/promotion, experiments, or partials |
| MCP | Remote MCP connectivity | Federation; stdio, HTTP, SSE/streamable HTTP, OpenAPI, OAuth | **Partial:** HTTP federation with streamed SSE/streamable-HTTP responses, persistent stdio targets, server-side headers, OIDC bearer delegation, RFC 8693 token exchange per target (`token_exchange`), `tools/list`, policy-gated `tools/call`, and OpenAPI-to-MCP conversion (`openapi_spec`) |
| Agent-to-agent | Agent-framework integrations | Native A2A discovery, negotiation, and task collaboration | **Partial:** public A2A v1 Agent Card discovery plus authenticated JSON-RPC `SendStreamingMessage` with v1 task, artifact and status frames, legacy `SendMessage` and `SendMessageStream` shapes, `GetTask`, `CancelTask`, and `GetExtendedAgentCard`; tasks are in process memory only; no token streaming, subscription, push notifications, or outbound A2A client |
| Kubernetes/control plane | Hosted and self-hosted gateway configuration | Standalone plus Kubernetes Gateway API/controller and inference extensions | **Partial:** redacted `/api/config` posture endpoint, a Helm chart (`deploy/helm/omniswitch`: SQLite or PostgreSQL, optional Redis, PodDisruptionBudget, ServiceMonitor), plus Kustomize manifests for Deployment, Service, ConfigMap, Secret example, PVCs, and Redis. Persistent SQLite upgrades replace the pod, and PostgreSQL upgrades roll. No controller, CRDs, or inference-aware routing |
| High availability/data plane | Managed platform plus self-hosted gateway | Rust proxy/control plane deployment model | **Partial:** gateway replicas can share Redis request limits; config hot-reload covers routes, guardrails, cache posture, circuit breaker, and shadow provider without restart. Keys, logs, budgets, configs and cache entries can use a shared PostgreSQL store (`OMNISWITCH_DATABASE_URL`); A2A tasks stay in process memory; no multi-writer HA control plane yet |

## OmniSwitch Configuration Options Added for This Comparison

```yaml
gateway:
  auth: true
  cache_scope: api_key          # api_key | workspace | organization | global
  log_payloads: false
  cors_origins: [https://app.example.com]
  circuit_breaker_failures: 5
  circuit_breaker_cooldown: 60s
  max_request_bytes: 10485760
  read_header_timeout: 5s
  read_timeout: 30s
  write_timeout: 0s             # preserves SSE streaming
  idle_timeout: 60s

guardrails:
  stream_buffer: true
  actions: {injection: deny, pii: redact}
  webhooks:
    - name: managed-moderation
      url: https://guardrails.example.com/v1/check
      stage: input
      action: deny
      headers: {authorization: "Bearer ${GUARDRAIL_API_KEY}"}
      timeout: 3s
      fail_open: false
  rules:
    - name: no-secret-marker
      stage: both                # input | output | both
      pattern: '(?i)internal-secret'
      action: deny               # deny | redact | warn | log

rate_limit:
  requests: 120
  window: 1m
  redis_url: redis://redis:6379/0
  fail_open: false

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

routes:
  logical-model:
    fallbacks: ["@anthropic-prod"]
    max_retries: 2
    retry_backoff: 500ms
    retry_backoff_mode: exponential
    retry_codes: [429, 500, 502, 503, 504]
    fallback_codes: [429, 500, 502, 503, 504]
    timeout: 30s
    shadow_provider: "@openai-shadow"
    default_params: {temperature: 0.2}
    override_params: {max_tokens: 1000}
    drop_params: [logprobs]
    variants:
      - provider: "@openai-prod"
        model: "@openai-prod/gpt-4o-mini"
        weight: 90
        condition: 'model == "logical-model"'

mcp:
  targets:
    - name: github
      upstream: http://github-mcp.internal/mcp
      policy: policies/production-delete.yaml
      headers: {x-api-key: "${GITHUB_MCP_TOKEN}"}
      forward_bearer_token: false

    - name: filesystem
      transport: stdio
      command: npx
      args: ["-y", "@modelcontextprotocol/server-filesystem", "${WORKSPACE_ROOT}"]
```

Environment-only production options include `OMNISWITCH_BOOTSTRAP_API_KEY`,
`OMNISWITCH_CACHE_SCOPE`, `OMNISWITCH_LOG_PAYLOADS`, `OMNISWITCH_CORS_ORIGINS`,
`OMNISWITCH_GUARDRAIL_STREAM_BUFFER`, OIDC settings, Redis rate-limit settings,
request/server timeout variables, circuit breaker variables, and
`OMNISWITCH_PROMETHEUS_ENABLED`. See
[Configuration](CONFIGURATION.md) for the complete list.

## Important Parity Boundaries

OmniSwitch now covers the highest-leverage gateway baseline: safe cache tenancy,
auth bootstrap/RBAC, OIDC workload identity, CEL authorization, declarative
routing and request shaping, redacted runtime config posture, core compatibility
endpoints, deterministic and webhook guardrails, Redis-coordinated request
limits, MCP federation, stdio MCP, and A2A discovery with an in-memory task
lifecycle. It is still not a drop-in replacement for either larger platform.
The largest gaps are native provider and endpoint breadth, a multi-writer HA
control plane, native MCP OAuth provider integrations, A2A push notifications
and durable tasks, and Kubernetes controller features.

Recommended next investments, in order:

1. Multi-writer, highly available control plane on top of the PostgreSQL store.
2. Fuller A2A task lifecycle and MCP spec conformance (stateless servers, `_meta` trace context).
3. One native MCP OAuth provider flow (Keycloak/Auth0) beyond delegated bearers.
4. Image, audio, batch, and file APIs; native Vertex adapter.
5. Guardrail actions that retry, reroute, or fallback after a violation.
6. Prompt release/experiment workflows and evaluation datasets.
