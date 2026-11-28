# Observability Egress

OmniSwitch ships with SQLite-backed logs, traces, sessions, and feedback, plus
two standard egress paths for external observability platforms.

## OpenTelemetry (traces)

Chat Completions, Responses, Messages, Embeddings, Rerank, Moderations,
and A2A create OpenTelemetry server spans labeled with the public endpoint.
Send [W3C Trace Context](https://www.w3.org/TR/trace-context/) headers
(`traceparent` and optional `tracestate`) to connect an inference request to
its caller's trace. Chat-based inference attaches provider calls as child
spans and records LLM details such as model, usage, and cache decisions.
Export via OTLP/HTTP:

```yaml
observability:
  otlp_endpoint: https://otel.yourcompany.com:4318
  service_name: omniswitch-prod
  headers:
    authorization: "Bearer ${OTEL_TOKEN}"
  insecure: false
  timeout: 10s
```

Environment equivalents: `OMNISWITCH_OTEL_ENDPOINT`, `OMNISWITCH_OTEL_HEADERS`,
`OMNISWITCH_OTEL_SERVICE_NAME`, `OMNISWITCH_OTEL_ENABLED`,
`OMNISWITCH_OTEL_INSECURE`, `OMNISWITCH_OTEL_TIMEOUT`.

### Langfuse

Langfuse ingests OTLP traces natively. Point the OTLP endpoint at your
Langfuse region (`https://cloud.langfuse.com/...` or self-hosted) and set the
basic-auth header pair from your Langfuse keys:

```bash
export OMNISWITCH_OTEL_ENABLED=true
export OMNISWITCH_OTEL_ENDPOINT=https://cloud.langfuse.com/api/public/otel/v1/traces
# base64("pk-...:sk-...")
export OMNISWITCH_OTEL_HEADERS="authorization=Basic <b64>"
export OMNISWITCH_OTEL_SERVICE_NAME=omniswitch
```

Traces appear in Langfuse with provider latency, guardrail decisions, and cost
attributes attached to spans.

### Jaeger / Grafana Tempo

Any OTLP/HTTP collector works. For local development:

```bash
docker run --rm -p 4318:4318 -p 16686:16686 jaegertracing/all-in-one:latest
export OMNISWITCH_OTEL_ENABLED=true
export OMNISWITCH_OTEL_ENDPOINT=http://localhost:4318
export OMNISWITCH_OTEL_INSECURE=true
```

## Prometheus (metrics)

Enable `/metrics` on the gateway port:

```bash
export OMNISWITCH_PROMETHEUS_ENABLED=true
curl -s localhost:8080/metrics | head
```

Scrape config:

```yaml
scrape_configs:
  - job_name: omniswitch
    static_configs:
      - targets: ["omniswitch.internal:8080"]
```

When authentication is on, `/metrics` needs an API key or OIDC token like
other endpoints. The metrics cover the whole gateway, so a caller with a
workspace or organization gets 403. Set `OMNISWITCH_METRICS_PUBLIC=true` to
serve `/metrics` without authentication, for example to a scraper on a
private network that cannot send a key.

Use the series with `last_24h` in their names for rolling totals and averages.
These are gauges. Replicas that share a database report the same window, so
select one replica when querying those gauges.

For the rate of successful request log writes per gateway process, use
`rate(omniswitch_request_logs_written_total[5m])`. This counter resets when the
process restarts. The legacy rolling series, including
`omniswitch_requests_total`, remain available for existing dashboards. Use the
new counter for `rate()` or `increase()` queries.

The `omniswitch_stream_first_content_seconds` histogram measures elapsed time
to the first assistant text or tool call flushed by the gateway. It counts
live streams, cache replays, and buffered responses. Streams that emit no
content have no observation. The buckets, count, and sum are per process and
reset on restart.

For fleet-wide p95 first-content latency in seconds:

```promql
histogram_quantile(0.95, sum by (le) (rate(omniswitch_stream_first_content_seconds_bucket[5m])))
```

## Built-in trace waterfall

The dashboard renders per-request waterfalls from span data recorded in the
`request_logs.metadata` column (`_spans`): budget checks, input guardrails,
cache lookup, provider calls, and output guardrails with durations. No external
system required.

Chat traces show provider attempts in order, including retries, circuit breaker
skips, and the fallback target. For streams, an attempt succeeds when the first
upstream chunk arrives. The request log records the outcome of the full stream.

Streaming Chat Completions, Responses, and Messages requests record one
`stream_first_content` span when the gateway first writes and flushes
assistant text or a tool call. It includes cache lookup, provider fallback,
guardrail buffering, and response translation when applicable. It excludes
role, usage, finish, and error events. A stream without content has no span.
OTLP traces export the same gateway-side duration in seconds as
`omniswitch.stream.time_to_first_content_seconds`.
