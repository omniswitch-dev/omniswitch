package gateway

import (
	"net/http"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	oteltrace "go.opentelemetry.io/otel/trace"
)

// startInferenceSpan starts one server span for the public endpoint. An
// embedding middleware may already have installed an active parent span.
// Otherwise, continue the caller's W3C trace from the HTTP headers.
func startInferenceSpan(r *http.Request, route string) (*http.Request, oteltrace.Span) {
	ctx := r.Context()
	if !oteltrace.SpanContextFromContext(ctx).IsValid() {
		ctx = propagation.TraceContext{}.Extract(ctx, propagation.HeaderCarrier(r.Header))
	}
	ctx, span := otel.Tracer("sentinel/gateway").Start(ctx, "POST "+route,
		oteltrace.WithSpanKind(oteltrace.SpanKindServer),
		oteltrace.WithAttributes(
			attribute.String("http.request.method", r.Method),
			attribute.String("http.route", route),
		),
	)
	return r.WithContext(ctx), span
}
