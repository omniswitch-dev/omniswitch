# Try model failover locally

For an automated walkthrough from the repository root, run
`go run ./cmd/gateway demo`. It checks primary, fallback, and recovery using
local mock providers and prints the provider attempts from the gateway trace.

Use the same `support-chat` request to see OmniSwitch switch from one upstream
model to another after a failure. Both providers are local mocks. You need the
repository checkout, Go as specified in `go.mod`, `curl`, and `jq`.

From the repository root, start the primary in one terminal:

```sh
(cd bench && MOCK_LISTEN=127.0.0.1:4181 go run ./cmd/mock-upstream)
```

Start the backup in a second terminal:

```sh
(cd bench && MOCK_LISTEN=127.0.0.1:4182 go run ./cmd/mock-upstream)
```

Validate the [example config](../examples/failover/gateway.yaml) and run the gateway
in a third terminal. The gateway uses a fresh temporary data directory and
caching is off so each request exercises routing.

```sh
go run ./cmd/gateway validate-config examples/failover/gateway.yaml
OMNISWITCH_CONFIG=examples/failover/gateway.yaml \
  OMNISWITCH_DATA="$(mktemp -d)" go run ./cmd/gateway serve
```

In a fourth terminal, run the same request before, during, and after a primary
outage. Both mocks and the gateway listen on loopback.

```sh
chat_model() {
  curl -fsS http://127.0.0.1:8180/v1/chat/completions \
    -H 'Content-Type: application/json' \
    -d '{"model":"support-chat","messages":[{"role":"user","content":"Hello"}]}' \
    | jq -er '.model'
}

chat_model                              # primary-chat
curl -fsS -X POST http://127.0.0.1:4181/admin/fault \
  -H 'Content-Type: application/json' \
  -d '{"type":"503","rate":1,"duration_seconds":60}'
chat_model                              # backup-chat
curl -fsS http://127.0.0.1:4181/stats | jq '.faults_injected'
# {"503": 1}
curl -fsS -X POST http://127.0.0.1:4181/admin/fault \
  -H 'Content-Type: application/json' -d '{"type":"none"}'
chat_model                              # primary-chat
```

Stop each server with Ctrl+C. The demo disables same-provider retries, so
the primary's 503 sends the request directly to the backup. For streaming,
the router can switch up to the first upstream chunk. See
[routing and retry settings](CONFIGURATION.md#fail-over-to-a-different-model).

## Move a simple route from LiteLLM

For a [LiteLLM proxy config](https://docs.litellm.ai/docs/proxy/configs) with
one deployment per model group and an ordered
[`router_settings.fallbacks` list](https://docs.litellm.ai/docs/proxy/reliability),
use this mapping:

| LiteLLM setting | OmniSwitch equivalent |
| --- | --- |
| Primary `model_list` group's `model_name` | Key under `routes`; clients keep sending this alias |
| Primary `litellm_params` deployment | Provider account in `providers`, plus a `variants` entry with its upstream model ID |
| Backup model group names in `fallbacks` | Resolve each group to its provider account and upstream model ID, then list the pairs in `fallback_targets` in the same order |

For custom OpenAI-compatible accounts, put the endpoint in `base_url` and point
`api_key_env` at the name of an environment variable holding the provider key.
Set retries and timeouts explicitly. LiteLLM can retry within a model group;
OmniSwitch's `max_retries` applies to each provider target. Check that each
backup supports your requests, validate the config, and repeat the outage
test in staging before changing your application's gateway URL.
