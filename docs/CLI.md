# Command Line

The `omniswitch` binary is both the gateway server and its own CLI. Running
it with no arguments is equivalent to `omniswitch serve`.

```
Usage:
  omniswitch [command]

Commands:
  serve             Start the gateway server (default when no command is given)
  demo              Try provider failover and inspect the trace without API keys
  validate-config   Validate a gateway config file and exit (defaults to $OMNISWITCH_CONFIG)
  import-litellm    Convert basic LiteLLM chat routes and ordered fallbacks to OmniSwitch YAML
  doctor            Check a running gateway's health, readiness, and model access
  version           Print version information
  help              Show this help text

Flags:
  -h, --help        Show this help text
  -v, --version     Print version information
```

`--help`, `--version`, `validate-config`, and `import-litellm` can run while
a gateway instance is already listening.

## `omniswitch demo`

Run a local failover walkthrough with two mock providers on temporary loopback
ports. It sends one model alias through the gateway before, during, and after
a simulated HTTP 503, then prints the selected model and recorded attempts.
The demo uses a temporary SQLite store and removes it when the command exits.
Try it from this checkout using `go run ./cmd/gateway demo`.

## `omniswitch serve`

Starts the gateway. Configuration comes from environment variables and,
optionally, a config file pointed to by `OMNISWITCH_CONFIG` (see
[`docs/CONFIGURATION.md`](CONFIGURATION.md)). At minimum, set one provider
API key:

```bash
OPENAI_API_KEY=sk-... omniswitch serve
```

The process starts listening on `OMNISWITCH_LISTEN` (default `127.0.0.1:8080`
while authentication is off, `:8080` once `OMNISWITCH_AUTH=true`) and runs until it receives `SIGINT` or `SIGTERM`, at which point it stops
accepting new connections, drains in-flight requests (including open SSE
streams) for up to `OMNISWITCH_SHUTDOWN_TIMEOUT` (default `30s`), and exits
`0`.

## `omniswitch validate-config [path]`

Loads and validates a gateway config file without starting the server.
Useful in CI or a pre-deploy step to catch a bad config before a rollout.

```bash
omniswitch validate-config examples/gateway-config.yaml
# OK: examples/gateway-config.yaml

omniswitch validate-config ./broken.yaml
# invalid config ./broken.yaml: <reason>
# exit code 1
```

If no path is given, it falls back to `OMNISWITCH_CONFIG`. If neither is set,
it prints a usage error and exits `2`.

## `omniswitch import-litellm <config.yaml>`

Convert a simple [LiteLLM proxy config](https://docs.litellm.ai/docs/proxy/configs)
into validated OmniSwitch YAML. The importer prints only YAML to stdout and
puts setup guidance or errors on stderr.

```bash
omniswitch import-litellm litellm.yaml > gateway.yaml
omniswitch validate-config gateway.yaml
```

Each `model_list` alias must have one deployment with `litellm_params.model`
set to `openai/<upstream model ID>` and an explicit OpenAI-compatible
`api_base` such as `https://api.openai.com/v1`. For authenticated upstreams,
set `api_key: os.environ/VARIABLE` in LiteLLM and export the referenced
variable when serving OmniSwitch. The importer copies only the variable name.
`router_settings.fallbacks` can provide an ordered list of backup aliases for
each primary alias. Each backup must have its own deployment in `model_list`.

The generated gateway binds to loopback with authentication enabled and caching
off. Set `OMNISWITCH_BOOTSTRAP_API_KEY` before the first start. A LiteLLM
`general_settings.master_key` environment reference is accepted, but you set
the OmniSwitch key independently. The importer rejects literal credentials,
other settings such as routing policies or retries, duplicate deployments,
and chained fallbacks. Prepare a copy containing only these supported fields
and configure the remaining behavior in OmniSwitch before serving traffic.
Try the [local failover quickstart](FAILOVER_QUICKSTART.md) to verify a route.

## `omniswitch doctor`

Check a running gateway without making inference requests or changing stored
state:

```bash
omniswitch doctor
OMNISWITCH_API_KEY=your-gateway-key omniswitch doctor --url https://gateway.example.com
omniswitch doctor --api-key-env OMNISWITCH_BOOTSTRAP_API_KEY --json
```

The command requests `GET /healthz`, `GET /readyz`, and `GET /v1/models`.
Authentication is sent only to the models endpoint. It reports common connection,
authentication, readiness, and empty-model failures with a suggested fix. Keys
and server response bodies are never printed; redirects are not followed.

Flags: `--url` (default `http://127.0.0.1:8080`, including an optional proxy path
prefix), `--api-key-env` (default `OMNISWITCH_API_KEY`), `--timeout` (total deadline,
default `10s`, maximum `1m`), and `--json` (machine-readable `ok` and `checks`).
Credentials, queries, and fragments in `--url` are rejected. Exit status is `0`
when all three checks pass, `1` for failed checks, and `2` for invalid arguments.
A passing check confirms setup reachability and model visibility; it does not
verify upstream provider credentials, inference quality, or actual model access.

## `omniswitch version` / `omniswitch --version` / `omniswitch -v`

Prints the build version, commit, and build date, then exits `0`. Useful for
confirming what an installer or Docker image shipped:

```bash
omniswitch version
# omniswitch version 0.2.0-beta (commit abcdef1, built 2026-09-11T00:00:00Z)
```

Release builds report the version without the leading `v` of the git tag.
Builds without release metadata (for example `go build` or `go run`) report
`dev (commit none, built unknown)`. To stamp an image built from source, pass
the `VERSION`, `COMMIT`, and `DATE` build arguments of the `Dockerfile`, for
example `docker build --build-arg VERSION=0.2.0-beta --build-arg COMMIT=$(git rev-parse --short HEAD) .`.
With Docker Compose, set `OMNISWITCH_BUILD_VERSION`, `OMNISWITCH_BUILD_COMMIT`,
and `OMNISWITCH_BUILD_DATE` before `docker compose build`.

## `omniswitch help` / `omniswitch --help` / `omniswitch -h`

Prints the usage text above and exits `0`.

## Unknown commands

Any other first argument prints an error to stderr followed by the usage
text, and exits `1`.

## Health endpoints

These are HTTP endpoints on the running gateway, not CLI subcommands, but
they are the operational counterpart to this CLI and are documented here for
discoverability:

- `GET /healthz` — liveness. Always returns `200 {"status":"ok"}` once the
  process is up; it does not touch the store or provider registry. Point a
  process supervisor's liveness probe here.
- `GET /readyz` — readiness. Returns `200 {"status":"ready"}` when the store
  is reachable and at least one provider is registered (or
  `OMNISWITCH_ALLOW_NO_PROVIDERS=true` is set), otherwise `503
  {"status":"not ready","reasons":[...]}`. Point a load balancer's readiness
  probe here.

Both endpoints are always unauthenticated and bypass `gateway.auth`, rate
limiting, and CORS, so they are safe for infrastructure health checks that
cannot present an API key.

## The policy CLI (`omniswitch-policy`)

A separate binary, `omniswitch-policy`, ships alongside `omniswitch` in
release archives and Homebrew. It manages MCP tool-call policy files (the CEL
rules read by `mcp.policy` / `OMNISWITCH_MCP_POLICY`) independently of the
gateway process. Run `omniswitch-policy --help` for its own usage.
