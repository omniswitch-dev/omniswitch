# API Reference

OmniSwitch exposes OpenAI-compatible inference endpoints and OmniSwitch management endpoints.

## Request quota headers

When the gateway's local or Redis rate limiter makes a quota decision, the
response includes a snapshot of the caller's allowance based on its key, or
its IP address when the request has no key identity.

| Response header | Meaning |
|---|---|
| `x-ratelimit-limit-requests` | The effective request limit for the quota window, including per-key overrides. |
| `x-ratelimit-remaining-requests` | Requests left in the current window after the quota decision. |
| `x-ratelimit-reset-requests` | Duration until the full allowance is restored if no new requests are admitted, for example `1.5s`. |
| `Retry-After` | On a gateway quota rejection (`429`), the seconds until a request can be admitted, rounded up. |

The local sliding window restores slots individually, so a caller may retry
before the full quota resets. Redis restores the allowance at its next fixed
window boundary. These headers describe the gateway request quota independent
of upstream provider limits or token budgets.

## OpenAI-Compatible Gateway

### `POST /v1/chat/completions`

Accepts OpenAI-style chat completion requests.

Supported request fields, and how each is handled per adapter:

| Field | openai / azure / groq / custom (OpenAI-compatible) | anthropic | google |
|---|---|---|---|
| `model`, `messages`, `temperature`, `max_tokens`, `top_p`, `stream`, `stop` | forwarded | forwarded/translated | forwarded/translated |
| `tools`, `tool_choice` | forwarded | translated | translated |
| `message.name` (per-message) | forwarded | dropped (no Anthropic equivalent) | dropped (no Gemini equivalent) |
| OpenAI content arrays with `text` and `image_url` parts | forwarded | translated | translated |
| `response_format` (`text`, `json_object`, `json_schema`) | forwarded | translated to `output_config.format` (`json_schema`); any other `type` is rejected | translated to `responseMimeType`/`responseSchema`; any other `type` is rejected |
| `max_completion_tokens` | forwarded | translated to `max_tokens` (wins over `max_tokens` if both set) | translated to `maxOutputTokens` (wins over `max_tokens` if both set) |
| `parallel_tool_calls` | forwarded | translated to `tool_choice.disable_parallel_tool_use` | **rejected** (400 `unsupported_parameter`) |
| `stream_options.include_usage` | forwarded | honored: an extra chunk with empty `choices` and populated `usage` is emitted before `[DONE]` | honored: same synthesized final-chunk behavior |
| `store`, `metadata` | forwarded | ignored (platform bookkeeping only; no effect on generation, not forwarded upstream) | ignored (same as anthropic) |
| `n` (only `1` is safe) | forwarded | **rejected** if `n > 1` | **rejected** if `n > 1` |
| `seed` | forwarded | **rejected** | **rejected** |
| `presence_penalty`, `frequency_penalty` | forwarded | **rejected** | **rejected** |
| `logit_bias` | forwarded | **rejected** if non-empty | **rejected** if non-empty |
| `reasoning_effort` | forwarded | **rejected** if non-empty | **rejected** if non-empty |
| `service_tier` | forwarded | **rejected** if non-empty | **rejected** if non-empty |
| `user` | forwarded | dropped (no Anthropic equivalent) | dropped (no Gemini equivalent) |
| any other/future top-level OpenAI field (e.g. `prediction`, `modalities`, `audio`) | forwarded byte-for-byte (captured via an internal `Extra` map, not silently dropped) | dropped (adapter-specific request shape has no passthrough slot) | dropped (same) |

"Rejected" means the gateway returns HTTP 400 with an OpenAI-style error body
instead of silently ignoring the field or forwarding a request that would
behave differently than requested:

```json
{"error": {"message": "anthropic does not support the \"seed\" parameter; remove it or use an OpenAI-compatible provider", "type": "invalid_request_error", "param": "seed", "code": "unsupported_parameter"}}
```

This applies to both the non-streaming and streaming (`stream: true`) paths.

A request can set both `temperature` and `top_p`. When it sets both, the
`anthropic` adapter and the `bedrock` adapter for Claude models send only
`temperature`, because those models reject the pair. See
[Claude sampling parameters](CONFIGURATION.md#claude-sampling-parameters).

Requests to OpenAI-compatible upstreams (`openai`, `azure`, `groq`, `custom`,
and any preset built on `custom`) never hit this path: every field above,
plus any field OmniSwitch does not model by name, is forwarded verbatim.

Cache keys (exact-match cache) and guardrail evaluation see the full request:
the cache key is derived from the request's complete JSON encoding (so two
requests differing only in, say, `response_format` or `seed` never collide on
the same cached response), and guardrails evaluate the actual `messages`
content, which is unaffected by any of the fields above.

Headers:

- `Authorization: Bearer <omniswitch-api-key>` when `OMNISWITCH_AUTH=true`
- `x-omniswitch-provider`: force a provider or provider alias
- `x-omniswitch-config`: use a dynamic gateway config by name or ID (create
  one with [`POST /api/configs`](#post-apiconfigs)); an unknown or disabled
  config returns `400`
- `x-omniswitch-shadow-provider`: run a secondary provider asynchronously
- `x-omniswitch-trace-id`: group calls into a trace
- `x-omniswitch-session-id`: group calls into an agent session

Streaming is available on this endpoint with `stream: true`. OmniSwitch's default
guardrail mode buffers stream output before emitting SSE so output policies can
be enforced.

### `POST /v1/responses`

Implements a subset of the OpenAI Responses API. It uses the same routing,
cache, budget, guardrail, and logging path as chat completions.

Supported request fields:

- `model`, `instructions`, `temperature`, `max_output_tokens`, `top_p`.
- `input` as a string or an array of `message`, `function_call`, and
  `function_call_output` items. Message content is a string or an array of
  `input_text`, `output_text`, `text`, `input_image`, and `image_url` parts.
- Named `function` tools, including `strict`, `tool_choice` (`auto`, `none`,
  `required`, or a named function), and `parallel_tool_calls`.
- `text.format` with `text`, `json_object`, or `json_schema` (requiring `name`
  and `schema`, optionally `description` and `strict`). Provider support governs
  structured output; unsupported native-adapter controls return an error.
- `stream` and `store: false` (the gateway does not persist Responses state).

For tool loops, resend the full history: original messages, returned
`function_call` items, and a `function_call_output` for each call. Function calls
require `call_id`, `name`, and JSON-object `arguments`; tool results require a
matching unresolved `call_id` and `output` as a string or an array of
`input_text` parts. Text parts are joined in order with newlines. Consecutive
calls become one assistant turn, including parallel calls. See
[agent workflows](AGENT_WORKFLOWS.md).

HTTP 400 is returned for built-in tools, unknown item/content types, invalid
choices or tool history, unsupported tool result parts such as images and
files, and requests for stored state (`previous_response_id`, non-null
`conversation`, `store: true`, or
`background: true`). Unmodeled fields, including `reasoning`, are still ignored.
This is a stateless compatibility subset, not full Responses parity.

A response puts assistant text in a `message` output item and each tool call in
its own `function_call` item. Streaming emits `response.created`,
`response.output_item.added`, `response.content_part.added`,
`response.output_text.delta`, `response.output_text.done`,
`response.content_part.done`, `response.function_call_arguments.delta`,
`response.function_call_arguments.done`, `response.output_item.done`, and
`response.completed` as applicable, followed by `[DONE]`. Events have monotonic
`sequence_number` values, and the terminal response includes the assembled
`output` array even for text-only streams. If the provider stops at a token limit
or reports a content filter, the response has status `incomplete` and
`incomplete_details.reason` is `max_output_tokens` or `content_filter`.
Streaming emits `response.incomplete` and preserves partial output. Treat tool
calls marked `incomplete` as partial, since their arguments may be unfinished.
A mid-stream error sends `response.failed`.

JSON responses and terminal streaming responses include cached input tokens in
`usage.input_tokens_details.cached_tokens` and reasoning tokens in
`usage.output_tokens_details.reasoning_tokens`. These counts come from the
provider's usage report and default to zero when omitted. With native Anthropic
streaming, `input_tokens` retains the provider's uncached input count.

### `POST /v1/messages`

Accepts an Anthropic Messages compatibility subset through the same governed
chat pipeline. With authentication enabled, the SDK's `x-api-key` header accepts
an OmniSwitch API key on `/v1/messages`. An explicit `Authorization` header
always takes precedence; OIDC tokens still require Bearer authentication.

Supported fields:

- `model`, `messages` (`user` or `assistant`), `max_tokens`, `temperature`,
  `top_p`, `stop_sequences`, and `stream`. Omitted `max_tokens` retains the
  gateway/provider default; explicit values must be positive.
- `system` as a string or an array of text blocks.
- String message content or `text`, user `image` (URL or base64), assistant
  `tool_use`, and user `tool_result` blocks.
- Custom tool definitions (`name`, `description`, `input_schema`, `strict`)
  and `tool_choice` (`auto`, `none`, `any`, or `tool` with a name), including
  `disable_parallel_tool_use`.

Tool results must precede text/images in their user message and reference an
unresolved `tool_use_id` from the full supplied history. Results can be strings
or text-block arrays; image/document tool results are unsupported. `is_error:
true` is represented as a `Tool error: ` prefix in the canonical tool message.
Unknown content blocks, server tools, malformed IDs/arguments, and non-null
`thinking` requests are rejected with HTTP 400. Other unmodeled request fields
are ignored. No extended-thinking, prompt-cache-control, or full vendor parity
is claimed.

Non-streaming output includes `text` and `tool_use` blocks, with parsed JSON
inputs, usage, and `stop_reason: tool_use` for tool turns. A provider content
filter maps to `stop_reason: refusal` in both JSON and streaming responses.
Invalid upstream JSON arguments return HTTP 502. Streaming uses Anthropic SSE
events with `input_json_delta` for tool arguments. Custom-tool `strict` is forwarded to
OpenAI-compatible and native Anthropic providers; Google/Bedrock adapters reject
`strict: true` rather than silently discarding it.

### `POST /v1/embeddings`

Forwards OpenAI-compatible embedding requests (`model`, `input`, optional
`encoding_format`, `dimensions`, and `user`) to OpenAI or a compatible custom
provider. Input budget and guardrail checks apply; providers without an
embeddings implementation are skipped in a configured fallback chain.

### `POST /v1/rerank`

Accepts a common RAG rerank request shape (`model`, `query`, `documents`,
optional `top_n`, `return_documents`, `max_chunks_per_doc`, and `user`) and
routes it to providers that implement reranking. Custom OpenAI-compatible
providers forward rerank traffic to `/rerank`; fallback chains skip providers
without rerank support. Query and document text are inspected by input
guardrails before the provider call.

### `GET /v1/models`

Returns all models registered through provider adapters and provider catalog aliases.
For OpenAI, Anthropic, Google, and Groq, the advertised model list and the
per-1M-token pricing used for cost estimation and cost-optimal routing both
come from the consolidated model catalog at
`internal/provider/catalog/models.json` (see "Model catalog" in
[docs/CONFIGURATION.md](CONFIGURATION.md)).

## A2A Gateway

### `GET /.well-known/agent-card.json`

Publishes a public A2A v1 Agent Card for OmniSwitch's JSON-RPC interface. The
card advertises `/a2a` as a governed text inference agent and is cacheable by
A2A clients with `Cache-Control` and `ETag` validators.

### `POST /a2a`

Accepts a subset of A2A v1 JSON-RPC. A message's text parts go through the same
chat-completions path that OpenAI-compatible clients use. Provide the model
with `metadata.model` or the `x-omniswitch-model` header.

Supported A2A methods:

- `SendMessage` (alias `message/send`): runs the inference and returns the
  completed task directly in `result`, with the reply as an artifact.
- [`SendStreamingMessage`](https://a2a-protocol.org/v1.0.1/specification/#942-sendstreamingmessage)
  starts a new text task and opens an SSE stream. The first JSON-RPC result
  contains `task` with state `TASK_STATE_WORKING`. On success, the gateway sends
  one `artifactUpdate` with the whole reply. A final `statusUpdate` carries the
  terminal state and available gateway response metadata. The gateway uses
  the supplied `message.contextId` or generates one. Use `GetTask` to inspect a
  completed task and `CancelTask` to cancel a working task.
- `SendMessageStream` (alias `message/stream`) retains the legacy
  `status-update` and `artifact-update` result format.
- `GetTask` (alias `tasks/get`): returns a task using the legacy task
  representation, including lowercase state values.
- `CancelTask` (alias `tasks/cancel`): cancels a working task and stops its
  inference. A finished task returns error `-32002`.
- `GetExtendedAgentCard`

Each task belongs to the API key and workspace that created it. A task that
is unknown, expired or owned by another caller returns error `-32001` (task
not found). A request with an invalid JSON-RPC envelope, duplicate members or
members that differ only in case returns `-32600`.

The gateway keeps tasks in memory for 1 hour, at most 10,000 in total and at
most 1,000 for each owner. When an owner reaches its limit, the gateway
removes that owner's oldest task, finished tasks first. When the total limit
is reached, the owner with the most tasks loses one. A removed working task
is canceled. Tasks are not shared between replicas and do not survive a
restart.

When authorization rules are configured, the gateway reads at most 1 MiB of
a `POST /a2a` or `POST /v1/*` body to evaluate them. A larger body gets HTTP
403 `invalid request body for authorization policy`.

Token-by-token output, task continuation and subscription, push
notifications, and outbound A2A client calls are outside this subset.

## Health Checks

`/healthz` and `/readyz` are served ahead of the authentication, authorization
and rate-limit middleware, so orchestrators can probe them without a key.
Both accept `GET` and `HEAD`.

### `GET /healthz`

Liveness. Returns `200 {"status":"ok"}` whenever the process is serving HTTP;
it never touches the store or providers.

### `GET /readyz`

Readiness. Returns `200 {"status":"ready"}` when the store answers a ping and
at least one provider is registered (or `OMNISWITCH_ALLOW_NO_PROVIDERS=true`).
Otherwise returns `503 {"status":"not ready","reasons":[...]}`.

## Management API

### `GET /api/health`

Returns health information.

### `GET /api/version`

Returns the build metadata of the running binary:

```json
{"version": "0.2.0-beta", "commit": "abc1234", "built": "2026-01-01T00:00:00Z"}
```

Builds without release metadata report `dev`, `none` and `unknown`.

### `GET /api/logs`

Query recent request logs.

Query parameters:

- `limit`
- `offset`
- `provider`
- `status`

Raw `request_body` and `response_body` are present only when
`log_payloads: true` is explicitly enabled; metadata, usage, cache, and status
remain available by default.

Each log row has `workspace_id` and `organization_id` when the caller that
sent the request had a tenant. The results contain only rows of the caller's
[tenant](#tenant-scope).

### `GET /api/metrics`

Returns gateway metrics.

Query parameters:

- `window`: `1h`, `6h`, `7d`, or `30d`

The metrics count only requests of the caller's [tenant](#tenant-scope).

### `GET /api/metrics/providers`

Returns per-provider aggregate metrics for the caller's tenant.

### `GET /metrics`

Returns Prometheus text-format gateway metrics for the last 24 hours when
`prometheus_enabled` is true. With gateway authentication enabled, a viewer,
member, admin, or owner key is required. These metrics cover all tenants, so
a [scoped caller](#tenant-scope) gets `403`. With
`OMNISWITCH_METRICS_PUBLIC=true`, the endpoint needs no key and any caller
can read it.

### `GET /api/providers`

Returns registered provider names and exposed models.

### `GET /api/config`

Returns a redacted runtime configuration posture summary for authenticated
operators. It includes gateway settings, rate-limit backend, identity mode,
authorization rule names/effects, guardrail rule/webhook names, provider counts,
route summaries, MCP target posture, and A2A capability flags. It does not
return bootstrap keys, provider credentials, target headers, webhook URLs,
provider base URLs, Redis URLs, or policy expressions.

### `GET /api/analytics/cost`

Aggregated spend from the request logs. Query parameters:

- `window`: `1h`, `6h`, `24h` (default), `7d`, or `30d`
- `groupBy`: `day` (default), `provider`, `model`, `api_key_id`, `session_id`,
  or `status`; any other value returns `400`

```json
{"groupBy": "model", "rows": [{"group": "gpt-4o-mini", "request_count": 12, "total_cost": 0.0042, "total_tokens": 9150, "avg_latency_ms": 640.5}]}
```

The rows cover only the caller's [tenant](#tenant-scope). Admins and owners
see all keys of the tenant; other roles see only their own key's rows.

### `GET /api/traces/{trace_id}`

Returns everything recorded for one `x-omniswitch-trace-id`:
`{"trace_id", "logs", "guardrail_events", "shadow_logs", "feedback"}`.
Returns `404` when the trace does not exist or is not visible to the caller:
the trace is outside the caller's [tenant](#tenant-scope), or, for non-admin
roles, it has no request from the caller's own key.

### `GET /api/configs`

Lists stored dynamic gateway configs as `{"configs": [...]}`. Disabled configs
are included only with `include_disabled=true`. With `id=<id>` or
`name=<name>`, returns a single enabled config (`404` if it is missing or
disabled). Requires the `admin` role, because config bodies can contain
secrets.

Stored configs apply to all tenants. All `/api/configs` methods return `403`
to a [scoped caller](#tenant-scope).

### `POST /api/configs`

Creates or replaces a dynamic config that requests can select with the
`x-omniswitch-config` header. Requires `admin`.

```json
{
  "id": "cfg_optional",
  "name": "cheap-routing",
  "description": "optional",
  "format": "yaml",
  "body": "routes:\n  gpt-4o:\n    provider: groq\n    model: llama-3.3-70b-versatile\n",
  "enabled": true
}
```

`name` and `body` are required. `body` uses the same schema as the gateway
config file (see [CONFIGURATION.md](CONFIGURATION.md)); `format` is `yaml`
(default) or `json`. The body is parsed before it is stored, and a parse
error returns `400`. An omitted `id` is generated; posting an existing `id`
replaces that record. Returns `201` with the stored record.

A create, update or delete takes effect at once on the replica that handles
it. Other replicas cache stored configs for up to 5 seconds. See
[Stored configs](CONFIGURATION.md#stored-configs).

### `PATCH /api/configs?id=<id>` (or `?name=<name>`)

Body `{"enabled": true|false}` enables or disables a config. Requires `admin`.

### `DELETE /api/configs?id=<id>` (or `?name=<name>`)

Deletes a config and returns `{"deleted": true}`. Requires `admin`.

### `GET /api/config/raw` and `POST /api/config/raw`

Reads or replaces the gateway config file named by `OMNISWITCH_CONFIG`
(`404` when no config file is configured). `GET` returns
`{"path", "format", "body"}`. `POST` takes `{"body": "...", "format": "yaml"}`,
validates it, writes the file, and returns `{"saved": true, "path": ...}`.
Both methods require `admin` and return `403` to a
[scoped caller](#tenant-scope).

The gateway checks the file every 2 seconds and applies these settings
without a restart:

- `routes` (requests that use a stored config get the new routes too);
- guardrails, including `guardrails.stream_buffer`;
- `cache_threshold`, `cache_ttl` and `cache_scope`;
- `log_payloads` and `max_request_bytes`;
- `shadow_provider`;
- `alerts`;
- `budget_fail_open` and `budget_refresh_interval`;
- `circuit_breaker_failures` and `circuit_breaker_cooldown`. A change installs
  a new breaker with all circuits closed, for client traffic and for shadow
  traffic. A reload without a change keeps open circuits open.

The gateway logs and skips a file that is not valid. Providers, identity,
rate-limit backends and MCP targets need a restart.

### `POST /api/virtual-keys`

Stores an encrypted provider credential and exposes it as a virtual provider on next gateway startup.

```json
{
  "name": "azure-prod",
  "provider_type": "custom",
  "provider_name": "azure-prod",
  "base_url": "https://YOUR_RESOURCE.openai.azure.com/openai/deployments/gpt-4o/chat/completions?api-version=2024-10-21",
  "provider_key": "real-provider-secret",
  "metadata": {
    "auth_header": "api-key",
    "models": "gpt-4o,gpt-4o-mini"
  }
}
```

The response redacts `provider_key`. Use `OMNISWITCH_VAULT_KEY` to keep stored credentials decryptable across restarts.

Virtual keys configure providers for the whole gateway. All virtual-key
routes return `403` to a [scoped caller](#tenant-scope).

### `GET /api/virtual-keys`

Lists virtual provider keys without decrypted provider credentials.

### `POST /api/virtual-keys/rotate`

Rotates the encrypted provider credential for an existing virtual key.

```json
{
  "name": "azure-prod",
  "provider_key": "new-real-provider-secret"
}
```

### `DELETE /api/virtual-keys?name=<virtual_key_name>`

Revokes a virtual key without deleting its audit history.

### `GET /api/feedback`

Lists feedback entries of the caller's [tenant](#tenant-scope).

Query parameters:

- `limit`
- `trace_id`
- `request_id`

### `POST /api/feedback`

Records human feedback.

```json
{
  "trace_id": "trace_123",
  "score": 1,
  "rating": "up",
  "comment": "Useful response",
  "user_id": "user_123",
  "metadata": {
    "screen": "chat"
  }
}
```

`score` must be `-1`, `0`, or `1`.

The entry records the caller's tenant. A [scoped caller](#tenant-scope) can
name only a `request_id` or `trace_id` of its own tenant. Otherwise the
gateway returns `404` `request not found` or `trace not found`. A global
caller can name any request or trace, including one that is not logged yet.

### `POST /api/keys`

Creates a OmniSwitch API key.

```json
{
  "name": "production-app",
  "workspace_id": "ws_123",
  "role": "admin",
  "allowed_models": ["support", "gpt-4o-mini"],
  "allowed_providers": ["@openai-prod", "anthropic"],
  "rate_limit": 120,
  "budget_usd": 500,
  "monthly_cost_budget": 50,
  "monthly_token_budget": 1000000,
  "expires_in": "720h"
}
```

All limits are optional; zero or a missing field means no limit.

- `budget_usd` is a lifetime cap. It is compared with the key's total spend
  and never resets.
- `monthly_cost_budget` (USD) and `monthly_token_budget` are compared with
  the key's usage since the start of the current UTC month, so they reset
  every month. Usage counts every request that incurred upstream cost,
  including a response that a guardrail denied after generation. Cache hits
  do not count.
- `expires_in` is a Go duration such as `720h`. Day units such as `30d` are
  rejected.

A request over a budget gets HTTP 402 `budget_exceeded` with a message that
names the budget. When the gateway cannot read the key's budget state, the
request gets HTTP 503 `budget_unavailable`, unless `budget_fail_open` is
`true`:

```json
{"error": {"message": "budget state is temporarily unavailable; request rejected", "type": "budget_unavailable", "code": "budget_unavailable"}}
```

See [Key Budgets](CONFIGURATION.md#key-budgets) for how the gateway
estimates and enforces budgets.

A caller cannot create a key with a role above its own (`403`). A key
without `workspace_id` is global. For a [scoped caller](#tenant-scope):

- A workspace-scoped caller creates keys in its own workspace. An omitted
  `workspace_id` uses that workspace. Another workspace returns `403`.
- An organization-scoped caller must set `workspace_id` (`400` when it is
  missing). A workspace outside its organization returns `404`.

### `GET /api/keys`

Lists API keys as `{"keys": [...]}`. A workspace-scoped caller sees the keys
of its workspace. An organization-scoped caller sees the keys of all
workspaces of its organization.

`allowed_models` is an optional list of at most 256 exact client-facing model
IDs. Omitted, `null`, or `[]` preserves unrestricted model access. With
authentication enabled, a model outside the list returns 403 before inference;
the list applies to all POST `/v1/*` inference endpoints, including streaming,
and to the shared chat pipeline used by A2A messages.
A restricted caller creating a child key cannot grant broader model access.
An omitted or empty child list inherits the caller's restrictions.

`allowed_providers` is an optional list of up to 128 provider names from
`GET /api/providers`. Names are case-insensitive, are limited to 128 bytes each, and include the `@` prefix
for named provider accounts, such as `@openai-prod`. Omitted, `null`, or `[]`
gives unrestricted provider access for keys issued by an unrestricted caller.
Keys created before this field existed retain unrestricted provider access.

The provider policy applies to chat (including streaming), Responses, Messages,
A2A inference, embeddings, and rerank. Routing skips disallowed fallback and
variant providers before sending the request. Explicit provider overrides,
guardrail reroutes, or routes with no permitted provider return HTTP 403
with code `provider_access_denied` on the inference HTTP API. A2A reports
the denial through its JSON-RPC result. Disallowed shadow calls are skipped.
Cache entries are isolated by provider allowlist in addition to the
configured cache scope.

`GET /v1/models` filters registered models and base route aliases by both
allowlists. Conditional variants count as potential routes at discovery time.
A provider-restricted caller can issue only equally or more restricted keys.
An omitted or empty child list inherits its provider list. You can set both
allowlists and the key budgets from the dashboard's API Keys page.

### `DELETE /api/keys?id=<key_id>`

Disables an API key and returns `{"status": "deleted"}`. A key that does not
exist or that the caller cannot see returns `404`. A scoped caller cannot see
global keys. A key with a role above the caller's role returns `403`.

### `POST /api/orgs`

Creates an organization.

```json
{
  "name": "Acme",
  "metadata": {
    "tier": "enterprise"
  }
}
```

Only global callers can create organizations. A
[scoped caller](#tenant-scope) gets `403`.

### `GET /api/orgs`

Lists organizations as `{"organizations": [...]}`. A scoped caller sees only
its own organization, or the organization that owns its workspace.

### `POST /api/workspaces`

Creates a workspace inside an organization.

```json
{
  "organization_id": "org_123",
  "name": "Production"
}
```

A workspace-scoped caller gets `403`. For an organization-scoped caller,
`organization_id` defaults to its own organization, and another organization
returns `404`.

### `GET /api/workspaces`

Lists workspaces of the caller's [tenant](#tenant-scope). Use
`organization_id` to filter. A filter outside the tenant returns an empty
list.

### `POST /api/users`

Creates or updates a user. `workspace_id` and `role` are optional. When
`workspace_id` is set, the gateway also adds the user to that workspace with
`role` (default `viewer`).

```json
{
  "email": "ada@example.com",
  "name": "Ada Lovelace",
  "workspace_id": "ws_123",
  "role": "member"
}
```

A [scoped caller](#tenant-scope) always creates a user together with a
membership in one of its workspaces:

- A workspace-scoped caller uses its own workspace when `workspace_id` is
  omitted.
- An organization-scoped caller must set `workspace_id` (`400` when it is
  missing).
- A workspace the caller cannot see returns `404`.
- A role above the caller's role returns `403`. An existing member with a
  role above the caller's role also returns `403`.
- When the email exists, the gateway adds that user to the workspace and does
  not change the user's name or metadata.

### `GET /api/users`

Lists users. A scoped caller sees only users that are members of a workspace
of its tenant.

### `POST /api/workspace-members`

Creates or updates a workspace membership.

```json
{
  "workspace_id": "ws_123",
  "user_id": "user_123",
  "role": "admin"
}
```

`role` defaults to `viewer`. For a [scoped caller](#tenant-scope), a
workspace that the caller cannot see returns `404`, an unknown user returns
`404`, and a role above the caller's role returns `403`. A member who has a
role above the caller's role also returns `403`.

### `GET /api/workspace-members`

Lists workspace memberships of the caller's tenant. Use `workspace_id` to
filter.

### `POST /api/prompts`

Creates a prompt template in the workspace given by the body's
`workspace_id`. Reusing an existing `name` in the same workspace creates the
next version.

Prompts belong to a workspace. A global caller uses the global namespace by
default and can set any `workspace_id`. A workspace-scoped caller always uses
its own workspace, and another `workspace_id` returns `404`. An
organization-scoped caller must set `workspace_id` (`400` when it is
missing), and a workspace outside its organization returns `404`. Responses
omit `workspace_id` for the global namespace.

### `GET /api/prompts`

Lists the prompt templates of one workspace. Use `?workspace_id=` to select
it.

### `GET /api/prompts/versions?name=<prompt_name>`

Lists all versions for a prompt name in one workspace, newest version first.
Use `&workspace_id=` to select the workspace.

### `POST /api/prompts/render`

Renders a prompt template with variables. A global caller without
`workspace_id` can render any prompt by ID. Otherwise, a prompt outside the
selected workspace returns `404`.

Select one immutable version with `prompt_id`, or resolve a deployment label:

```json
{
  "name": "support",
  "label": "production",
  "variables": {"name": "Ada"}
}
```

These selectors are mutually exclusive. Missing versions or labels return 404.
The response is `{"rendered":"..."}`. Values containing `{{other_variable}}`
are inserted literally; replacements never recursively expand supplied values.
Unprovided variables remain unchanged.

### `POST /api/prompts/labels`

Promotes a prompt version to a named label. Reassign the same label to an older
`prompt_id` to roll back. The move is atomic, persists across restarts, and does
not change any prompt version. It requires a member, admin, or owner key when
authentication is enabled.

```json
{"name":"support","label":"production","prompt_id":"prompt_123"}
```

Labels are 1–64 characters, start with a letter or digit, and otherwise contain
letters, digits, `.`, `_`, or `-`. A version belonging to another prompt name
returns 404 and leaves the existing label unchanged. Responses include `name`,
`label`, `prompt_id`, and `updated_at`.

### `GET /api/prompts/labels?name=<prompt_name>`

Lists that prompt's deployment labels in `{"labels":[...]}`, sorted by label.
An unknown prompt returns an empty list. Labels follow the same workspace
namespace rules as prompt versions. Workspace callers use their own namespace;
organization callers must select a workspace in their organization; global
callers default to the global namespace and may select a workspace. Use
`workspace_id` in POST label/render bodies and as a query parameter for GET
labels. Cross-workspace assignment, listing, and rendering return 404.

### `POST /api/evals/policy`

Replays a batch of tool requests against one or more OmniSwitch policy files.

```json
{
  "policy_paths": ["policies/production-delete.yaml"],
  "requests": [
    {
      "agent": {"id": "coder", "department": "engineering"},
      "tool": {"name": "github"},
      "action": {"name": "delete"},
      "resource": {
        "type": "repo",
        "name": "payments",
        "environment": "production"
      }
    }
  ]
}
```

The response includes aggregate `allowed`, `denied`, and `errors` counts plus each decision trace.

## Moderation

### `POST /v1/moderations`

Provides an OpenAI-compatible moderation response using OmniSwitch's configured
local input guardrails. `input` accepts a string or an array of strings. Each
result includes `flagged`, `categories`, and `category_scores`; no request text
is sent to an external moderation provider.

## MCP Gateway

### `POST /mcp`

Evaluates MCP JSON-RPC `tools/call` requests through OmniSwitch policy and forwards allowed requests upstream. With `mcp.targets` configured, `tools/list` federates tools from each target under `target__tool` names and `tools/call` dispatches the prefixed name to its owning target. Target headers are configured server-side and OmniSwitch credentials are not forwarded upstream.

### `POST /v1/mcp/tools/call`

Alias for the MCP tool-call gateway.

The MCP gateway supports JSON-RPC over HTTP, including streaming
`text/event-stream` responses from streamable HTTP/SSE-capable upstreams.
For HTTP requests declaring MCP `2026-07-28`, the gateway validates the standard
routing headers against the request body and regenerates them after routing.
It forwards tool parameter headers unchanged and retains the standard client
metadata on federated list requests. This support covers request routing;
targets still handle their own protocol lifecycle and capabilities.
Targets can opt into OIDC bearer-token delegation with
`forward_bearer_token: true`, or exchange the OIDC caller's token for a
target token with `token_exchange` (RFC 8693). Local OmniSwitch API keys are
never forwarded or exchanged. A call that exceeds the target `timeout` (default
2 minutes, measured to the upstream response headers) gets HTTP 502 with a
JSON-RPC `-32603` error.
It supports persistent stdio targets, HTTP and streamable HTTP, and targets
that set `openapi_spec` (see "OpenAPI-to-MCP conversion" in
[`CONFIGURATION.md`](CONFIGURATION.md)). A2A is exposed separately through
the `/.well-known/agent-card.json` and `/a2a` endpoints.

## Roles and Scopes

When `OMNISWITCH_AUTH=true`, API-key roles are `viewer`, `member`, `admin`, and
`owner` (`editor` is an alias for `member`). All valid keys can call inference
(`/v1/*`) and MCP (`/mcp`). For `/api/*` routes the gateway requires:

| Route | Read (`GET`, `HEAD`, `OPTIONS`) | Write (any other method) |
|---|---|---|
| `/api/health` | none | none |
| `/api/keys`, `/api/virtual-keys`, `/api/virtual-keys/rotate`, `/api/users`, `/api/workspace-members`, `/api/configs`, `/api/config/raw` | `admin` | `admin` |
| `/api/orgs`, `/api/workspaces` | `viewer` | `admin` |
| `/api/prompts`, `/api/prompts/versions`, `/api/prompts/render`, `/api/evals/policy` | `viewer` | `member` |
| `/api/feedback` | `viewer` | `viewer` |
| Any other `/api/*` route | `viewer` | `admin` |

Key, user, membership, and config routes need `admin` even to read, because
they expose credential metadata, user emails, or raw configuration that can
contain secrets. In the dashboard reads (`/api/logs`, `/api/metrics`,
`/api/metrics/providers`, `/api/analytics/cost` and `/api/traces/{trace_id}`),
admins and owners see all keys of their tenant. Other roles see only the
requests of their own key. [Tenant scope](#tenant-scope) sets the tenant.

## Tenant scope

Each caller has a tenant scope:

- A **global** caller has no workspace and no organization. All callers are
  global when authentication is off. A key without `workspace_id` is global.
- A **workspace-scoped** caller has a workspace: an API key with
  `workspace_id`, or an OIDC identity with a `workspace_claim`. An API key
  also carries the organization that owns its workspace.
- An **organization-scoped** caller has an organization and no workspace (an
  OIDC identity with an `organization_claim`).

Role checks apply to all callers. In addition, a scoped caller sees and
changes only the records of its tenant: a workspace-scoped caller sees its
workspace, and an organization-scoped caller sees all workspaces of its
organization. A scoped caller never sees records that have no tenant.
Request logs and feedback record the tenant of the caller that created
them. Rows written before this release have no tenant, so only global
callers see them.

A record outside the caller's tenant returns `404`, the same as a missing
record. Gateway-wide resources return `403` to scoped callers:

| Route | Scoped callers |
|---|---|
| `/api/configs`, `/api/config/raw` | `403` |
| `/api/virtual-keys`, `/api/virtual-keys/rotate` | `403` |
| `/metrics` | `403`, unless `OMNISWITCH_METRICS_PUBLIC=true` |
| `POST /api/orgs` | `403` |
| `POST /api/workspaces` | `403` for workspace-scoped callers |

`POST /api/evals/policy` replays policy files and reads no tenant records,
so it is not tenant-scoped.

## Request body limits

`/api/*` request bodies are limited to 1 MiB. `/api/configs` and
`/api/config/raw` accept up to 8 MiB. A larger body gets HTTP 413
`request body too large`. The gateway rejects a body with a larger
`Content-Length` before it reads it. `gateway.max_request_bytes` limits
inference request bodies (see [docs/CONFIGURATION.md](CONFIGURATION.md)).
