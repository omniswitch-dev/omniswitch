package router

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/cel-go/cel"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	oteltrace "go.opentelemetry.io/otel/trace"

	"github.com/omniswitch-dev/omniswitch/internal/provider"
)

// Strategy defines how the router selects a provider.
type Strategy string

const (
	StrategyDirect       Strategy = "direct"        // Use the specified provider.
	StrategyFallback     Strategy = "fallback"      // Try primary, then fallback providers.
	StrategyRoundRobin   Strategy = "round-robin"   // Distribute across providers.
	StrategyLeastLatency Strategy = "least-latency" // Prefer the fastest recent provider.
	StrategyCostOptimal  Strategy = "cost-optimal"  // Prefer the lowest input-token price.
)

// Route defines how to reach a provider for a given request.
type Route struct {
	Strategy         Strategy           `json:"strategy,omitempty" yaml:"strategy,omitempty"`
	Provider         string             `json:"provider" yaml:"provider"`
	Fallbacks        []string           `json:"fallbacks,omitempty" yaml:"fallbacks,omitempty"`
	FallbackTargets  []FallbackTarget   `json:"fallback_targets,omitempty" yaml:"fallback_targets,omitempty"`
	FallbackCodes    []int              `json:"fallback_codes,omitempty" yaml:"fallback_codes,omitempty"`
	MaxRetries       int                `json:"max_retries,omitempty" yaml:"max_retries,omitempty"`
	RetryBackoff     string             `json:"retry_backoff,omitempty" yaml:"retry_backoff,omitempty"`
	RetryBackoffMode BackoffMode        `json:"retry_backoff_mode,omitempty" yaml:"retry_backoff_mode,omitempty"`
	RetryCodes       []int              `json:"retry_codes,omitempty" yaml:"retry_codes,omitempty"`
	Timeout          string             `json:"timeout,omitempty" yaml:"timeout,omitempty"`
	FailoverTimeout  string             `json:"failover_timeout,omitempty" yaml:"failover_timeout,omitempty"`
	ShadowProvider   string             `json:"shadow_provider,omitempty" yaml:"shadow_provider,omitempty"`
	DefaultParams    map[string]any     `json:"default_params,omitempty" yaml:"default_params,omitempty"`
	OverrideParams   map[string]any     `json:"override_params,omitempty" yaml:"override_params,omitempty"`
	DropParams       []string           `json:"drop_params,omitempty" yaml:"drop_params,omitempty"`
	Variants         []Variant          `json:"variants,omitempty" yaml:"variants,omitempty"`
	PrependMessages  []provider.Message `json:"prepend_messages,omitempty" yaml:"prepend_messages,omitempty"`
	AppendMessages   []provider.Message `json:"append_messages,omitempty" yaml:"append_messages,omitempty"`
}

// FallbackTarget specifies the model to use on a backup provider account.
type FallbackTarget struct {
	Provider string `json:"provider" yaml:"provider"`
	Model    string `json:"model" yaml:"model"`
}

type Variant struct {
	Name     string `json:"name" yaml:"name"`
	Provider string `json:"provider" yaml:"provider"`
	Model    string `json:"model" yaml:"model"`
	Weight   int    `json:"weight" yaml:"weight"`
	// Condition is an optional CEL expression with model and prompt variables.
	// Conditional variants are considered before unconditional variants.
	Condition string `json:"condition,omitempty" yaml:"condition,omitempty"`
}

// Router selects and invokes providers based on configured routing strategy.
type Router struct {
	registry   *provider.Registry
	routes     map[string]Route // model -> route overrides
	mu         sync.Mutex
	rrCounters map[string]int // round-robin counters per model
	breakers   *CircuitBreaker
	// breakerSource, when set, is the router whose current circuit breaker
	// this router uses. Clones made by CloneWithRoutes set it to the base
	// router, so they share open circuits with it and follow a breaker that
	// is swapped later.
	breakerSource *Router
	// generation counts changes of the route table and the breaker. Callers
	// that cache derived routers compare it to know when to rebuild them.
	generation atomic.Uint64
	latency    *latencyTracker
	// conditions caches compiled CEL programs for conditional variants,
	// keyed by trimmed expression. It is rebuilt whenever the route table
	// is replaced so it only holds expressions of the current routes.
	conditions map[string]compiledCondition
}

type latencyTracker struct {
	mu      sync.Mutex
	samples map[string][]time.Duration
}

func newLatencyTracker() *latencyTracker {
	return &latencyTracker{samples: map[string][]time.Duration{}}
}

func (t *latencyTracker) record(provider string, d time.Duration) {
	if t == nil || provider == "" || d <= 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	samples := append(t.samples[provider], d)
	const maxSamples = 32
	if len(samples) > maxSamples {
		samples = samples[len(samples)-maxSamples:]
	}
	t.samples[provider] = samples
}

func (t *latencyTracker) average(provider string) time.Duration {
	if t == nil || provider == "" {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	samples := t.samples[provider]
	if len(samples) == 0 {
		return 0
	}
	var total time.Duration
	for _, sample := range samples {
		total += sample
	}
	return total / time.Duration(len(samples))
}

// New creates a new Router.
func New(registry *provider.Registry) *Router {
	return &Router{
		registry:   registry,
		routes:     make(map[string]Route),
		rrCounters: make(map[string]int),
		breakers:   NewCircuitBreaker(5, 60*time.Second),
		latency:    newLatencyTracker(),
		conditions: make(map[string]compiledCondition),
	}
}

func (r *Router) SetCircuitBreaker(breaker *CircuitBreaker) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.breakers = breaker
	r.breakerSource = nil
	r.generation.Add(1)
}

// CircuitBreaker returns the breaker that the router uses now. For a clone
// made by CloneWithRoutes it is the current breaker of the base router.
func (r *Router) CircuitBreaker() *CircuitBreaker {
	r.mu.Lock()
	breaker, source := r.breakers, r.breakerSource
	r.mu.Unlock()
	if source != nil {
		return source.CircuitBreaker()
	}
	return breaker
}

// Generation returns a counter that changes whenever the route table or the
// circuit breaker of r is replaced.
func (r *Router) Generation() uint64 {
	return r.generation.Load()
}

// SetRoute configures a custom route for a specific model.
func (r *Router) SetRoute(model string, route Route) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.routes[model] = route
	compileRouteConditions(r.conditions, map[string]Route{model: route})
	r.generation.Add(1)
}

// ReplaceRoutes atomically swaps the full route table, removing routes that
// are no longer present. Used by config hot-reload.
func (r *Router) ReplaceRoutes(routes map[string]Route) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.routes = make(map[string]Route, len(routes))
	for model, route := range routes {
		r.routes[model] = route
	}
	r.conditions = make(map[string]compiledCondition)
	compileRouteConditions(r.conditions, r.routes)
	r.generation.Add(1)
}

// RouteFor reports whether a logical model has a configured route.
func (r *Router) RouteFor(model string) (Route, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	route, ok := r.routes[model]
	return route, ok
}

// LogicalModels includes operator-defined aliases in model discovery.
func (r *Router) LogicalModels() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	models := make([]string, 0, len(r.routes))
	for model := range r.routes {
		models = append(models, model)
	}
	sort.Strings(models)
	return models
}

// CloneWithRoutes returns a request-scoped router that inherits the registry,
// base routes, and circuit breaker, then overlays the supplied routes. The
// clone always uses the current breaker of r, so a breaker swapped on r
// later applies to the clone too. Routes are copied: rebuild the clone when
// r.Generation changes to pick up new base routes.
func (r *Router) CloneWithRoutes(overrides map[string]Route) *Router {
	r.mu.Lock()
	defer r.mu.Unlock()
	cloned := New(r.registry)
	cloned.breakers = r.breakers
	cloned.breakerSource = r
	if r.breakerSource != nil {
		cloned.breakerSource = r.breakerSource
	}
	cloned.latency = r.latency
	for model, route := range r.routes {
		cloned.routes[model] = route
	}
	for model, route := range overrides {
		cloned.routes[model] = route
	}
	for expression, compiled := range r.conditions {
		cloned.conditions[expression] = compiled
	}
	compileRouteConditions(cloned.conditions, overrides)
	return cloned
}

// CloneForShadow returns a copy of r for mirrored (shadow) traffic. The copy
// keeps r's routes but uses breaker and its own latency tracker, so shadow
// calls can neither open circuits nor skew least-latency routing for
// production traffic.
func (r *Router) CloneForShadow(breaker *CircuitBreaker) *Router {
	// The clone is not shared with any other goroutine yet, so its fields
	// can be set without taking its lock.
	cloned := r.CloneWithRoutes(nil)
	cloned.breakers = breaker
	cloned.breakerSource = nil
	cloned.latency = newLatencyTracker()
	return cloned
}

// TransformRequest applies Portkey-style request shaping to the logical route.
// Defaults only fill omitted fields; overrides always win; drops run last.
func (r *Router) TransformRequest(req provider.ChatRequest) (provider.ChatRequest, error) {
	transformed, _, err := r.TransformRequestWithPolicyKey(req)
	return transformed, err
}

// TransformRequestWithPolicyKey returns an enrichment fingerprint from the
// same route snapshot used for transformation. Gateways can use it to isolate
// semantic caches across prompt-policy revisions, even when token counts match.
func (r *Router) TransformRequestWithPolicyKey(req provider.ChatRequest) (provider.ChatRequest, string, error) {
	route, ok := r.routeFor(req.Model)
	if !ok {
		return req, "", nil
	}
	for field, value := range route.DefaultParams {
		if requestFieldSet(req, field) {
			continue
		}
		if err := setRequestField(&req, field, value); err != nil {
			return req, "", fmt.Errorf("route %q default_params.%s: %w", req.Model, field, err)
		}
	}
	for field, value := range route.OverrideParams {
		if err := setRequestField(&req, field, value); err != nil {
			return req, "", fmt.Errorf("route %q override_params.%s: %w", req.Model, field, err)
		}
	}
	for _, field := range route.DropParams {
		dropRequestField(&req, field)
	}
	// Allocate a fresh slice so requests cannot mutate the route or one another.
	policyKey := ""
	if len(route.PrependMessages)+len(route.AppendMessages) > 0 {
		data, err := json.Marshal(struct {
			Prepend []provider.Message `json:"prepend"`
			Append  []provider.Message `json:"append"`
		}{route.PrependMessages, route.AppendMessages})
		if err != nil {
			return req, "", fmt.Errorf("encode prompt enrichment: %w", err)
		}
		policyKey = fmt.Sprintf("%x", sha256.Sum256(data))
		messages := make([]provider.Message, 0, len(route.PrependMessages)+len(req.Messages)+len(route.AppendMessages))
		messages = append(messages, route.PrependMessages...)
		messages = append(messages, req.Messages...)
		req.Messages = append(messages, route.AppendMessages...)
	}
	return req, policyKey, nil
}

func (r *Router) ShadowProviderForModel(model string) string {
	route, ok := r.routeFor(model)
	if !ok {
		return ""
	}
	return route.ShadowProvider
}

// Embeddings routes OpenAI-compatible embedding requests through the same
// provider/fallback configuration as chat traffic. Providers that do not
// implement embeddings are skipped so mixed fallback chains remain useful.
func (r *Router) Embeddings(ctx context.Context, req provider.EmbeddingRequest, providerHint string) (provider.EmbeddingResponse, provider.ProviderMeta, error) {
	route, hasRoute := r.routeFor(req.Model)
	targets, err := r.requestTargets(ctx, provider.ChatRequest{Model: req.Model}, providerHint, route, hasRoute)
	if err != nil {
		return provider.EmbeddingResponse{}, provider.ProviderMeta{}, err
	}
	var lastErr error
	for _, target := range targets {
		current := target.provider
		req.Model = target.model
		embeddingProvider, ok := current.(provider.EmbeddingProvider)
		if !ok {
			lastErr = fmt.Errorf("provider %q does not support embeddings", current.Name())
			continue
		}
		admission, allowed := r.allowProvider(current.Name())
		if !allowed {
			lastErr = fmt.Errorf("provider %q circuit is open", current.Name())
			continue
		}
		callCtx, cancel := withRouteTimeout(ctx, route.Timeout)
		response, meta, err := embeddingProvider.Embeddings(callCtx, req)
		cancel()
		if err == nil {
			admission.Success()
			r.recordLatency(current.Name(), meta.Latency)
			meta.Fallback = target.fallback
			if meta.Model == "" {
				meta.Model = req.Model
			}
			return response, meta, nil
		}
		r.recordAttemptFailure(ctx, admission, err)
		lastErr = err
		if ctx.Err() != nil || !allowsFallback(err, route.FallbackCodes) {
			break
		}
	}
	return provider.EmbeddingResponse{}, provider.ProviderMeta{Error: errorString(lastErr)}, fmt.Errorf("all embedding providers exhausted: %w", lastErr)
}

func (r *Router) ImageGeneration(ctx context.Context, req provider.ImageRequest, providerHint string) (provider.ImageResponse, provider.ProviderMeta, error) {
	logicalModel := req.Model
	route, hasRoute := r.routeFor(logicalModel)
	targets, err := r.resolveTargets(ctx, logicalModel, req.Model, providerHint, route, hasRoute && providerHint == "", true)
	if err != nil {
		return provider.ImageResponse{}, provider.ProviderMeta{}, err
	}
	var lastErr error
	for _, target := range targets {
		current := target.provider
		req.Model = target.model
		imageProvider, ok := current.(provider.ImageProvider)
		if !ok {
			lastErr = fmt.Errorf("provider %q does not support image generation", current.Name())
			continue
		}
		admission, allowed := r.allowProvider(current.Name())
		if !allowed {
			lastErr = fmt.Errorf("provider %q circuit is open", current.Name())
			continue
		}
		callCtx, cancel := withRouteTimeout(ctx, route.Timeout)
		response, meta, err := imageProvider.ImageGeneration(callCtx, req)
		cancel()
		if err == nil {
			admission.Success()
			r.recordLatency(current.Name(), meta.Latency)
			meta.Fallback = target.fallback
			if meta.Model == "" {
				meta.Model = req.Model
			}
			return response, meta, nil
		}
		r.recordAttemptFailure(ctx, admission, err)
		lastErr = err
		if ctx.Err() != nil || !allowsFallback(err, route.FallbackCodes) {
			break
		}
	}
	return provider.ImageResponse{}, provider.ProviderMeta{Error: errorString(lastErr)}, fmt.Errorf("all image providers exhausted: %w", lastErr)
}

func (r *Router) Transcription(ctx context.Context, req provider.TranscriptionRequest, providerHint string) (provider.TranscriptionResponse, provider.ProviderMeta, error) {
	logicalModel := req.Model
	route, hasRoute := r.routeFor(logicalModel)
	targets, err := r.resolveTargets(ctx, logicalModel, req.Model, providerHint, route, hasRoute && providerHint == "", true)
	if err != nil {
		return provider.TranscriptionResponse{}, provider.ProviderMeta{}, err
	}
	var lastErr error
	for _, target := range targets {
		current := target.provider
		req.Model = target.model
		audioProvider, ok := current.(provider.AudioProvider)
		if !ok {
			lastErr = fmt.Errorf("provider %q does not support audio transcription", current.Name())
			continue
		}
		admission, allowed := r.allowProvider(current.Name())
		if !allowed {
			lastErr = fmt.Errorf("provider %q circuit is open", current.Name())
			continue
		}
		callCtx, cancel := withRouteTimeout(ctx, route.Timeout)
		response, meta, err := audioProvider.Transcription(callCtx, req)
		cancel()
		if err == nil {
			admission.Success()
			r.recordLatency(current.Name(), meta.Latency)
			meta.Fallback = target.fallback
			if meta.Model == "" {
				meta.Model = req.Model
			}
			return response, meta, nil
		}
		r.recordAttemptFailure(ctx, admission, err)
		lastErr = err
		if ctx.Err() != nil || !allowsFallback(err, route.FallbackCodes) {
			break
		}
	}
	return provider.TranscriptionResponse{}, provider.ProviderMeta{Error: errorString(lastErr)}, fmt.Errorf("all transcription providers exhausted: %w", lastErr)
}

func (r *Router) Speech(ctx context.Context, req provider.SpeechRequest, providerHint string) (io.ReadCloser, string, provider.ProviderMeta, error) {
	logicalModel := req.Model
	route, hasRoute := r.routeFor(logicalModel)
	targets, err := r.resolveTargets(ctx, logicalModel, req.Model, providerHint, route, hasRoute && providerHint == "", true)
	if err != nil {
		return nil, "", provider.ProviderMeta{}, err
	}
	var lastErr error
	for _, target := range targets {
		current := target.provider
		req.Model = target.model
		audioProvider, ok := current.(provider.AudioProvider)
		if !ok {
			lastErr = fmt.Errorf("provider %q does not support audio speech", current.Name())
			continue
		}
		admission, allowed := r.allowProvider(current.Name())
		if !allowed {
			lastErr = fmt.Errorf("provider %q circuit is open", current.Name())
			continue
		}
		callCtx, cancel := withRouteTimeout(ctx, route.Timeout)
		body, contentType, meta, err := audioProvider.Speech(callCtx, req)
		if err == nil {
			admission.Success()
			r.recordLatency(current.Name(), meta.Latency)
			meta.Fallback = target.fallback
			if meta.Model == "" {
				meta.Model = req.Model
			}
			return &cancelReadCloser{ReadCloser: body, cancel: cancel}, contentType, meta, nil
		}
		cancel()
		r.recordAttemptFailure(ctx, admission, err)
		lastErr = err
		if ctx.Err() != nil || !allowsFallback(err, route.FallbackCodes) {
			break
		}
	}
	return nil, "", provider.ProviderMeta{Error: errorString(lastErr)}, fmt.Errorf("all speech providers exhausted: %w", lastErr)
}

type cancelReadCloser struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (c *cancelReadCloser) Close() error {
	err := c.ReadCloser.Close()
	c.cancel()
	return err
}

// Rerank routes common RAG reranking requests through providers that implement
// the optional rerank interface. Providers that do not support rerank are
// skipped in a fallback chain.
func (r *Router) Rerank(ctx context.Context, req provider.RerankRequest, providerHint string) (provider.RerankResponse, provider.ProviderMeta, error) {
	route, hasRoute := r.routeFor(req.Model)
	targets, err := r.requestTargets(ctx, provider.ChatRequest{Model: req.Model}, providerHint, route, hasRoute)
	if err != nil {
		return provider.RerankResponse{}, provider.ProviderMeta{}, err
	}
	var lastErr error
	for _, target := range targets {
		current := target.provider
		req.Model = target.model
		rerankProvider, ok := current.(provider.RerankProvider)
		if !ok {
			lastErr = fmt.Errorf("provider %q does not support rerank", current.Name())
			continue
		}
		admission, allowed := r.allowProvider(current.Name())
		if !allowed {
			lastErr = fmt.Errorf("provider %q circuit is open", current.Name())
			continue
		}
		callCtx, cancel := withRouteTimeout(ctx, route.Timeout)
		response, meta, err := rerankProvider.Rerank(callCtx, req)
		cancel()
		if err == nil {
			admission.Success()
			r.recordLatency(current.Name(), meta.Latency)
			meta.Fallback = target.fallback
			if meta.Model == "" {
				meta.Model = req.Model
			}
			return response, meta, nil
		}
		r.recordAttemptFailure(ctx, admission, err)
		lastErr = err
		if ctx.Err() != nil || !allowsFallback(err, route.FallbackCodes) {
			break
		}
	}
	return provider.RerankResponse{}, provider.ProviderMeta{Error: errorString(lastErr)}, fmt.Errorf("all rerank providers exhausted: %w", lastErr)
}

// Execute routes a chat request to the appropriate provider,
// handling retries and fallbacks automatically.
func (r *Router) Execute(ctx context.Context, req provider.ChatRequest, providerHint string) (provider.ChatResponse, provider.ProviderMeta, error) {
	route, hasRoute := r.routeFor(req.Model)
	ctx, cancelFailover := withFailoverTimeout(ctx, route.FailoverTimeout)
	defer cancelFailover()
	targets, err := r.requestTargets(ctx, req, providerHint, route, hasRoute)
	if err != nil {
		return provider.ChatResponse{}, provider.ProviderMeta{}, err
	}
	attempts := 1
	if hasRoute {
		attempts += route.MaxRetries
	}
	var lastErr error
	for _, target := range targets {
		prov := target.provider
		req.Model = target.model
		var targetErr error
		for attempt := 0; attempt < attempts; attempt++ {
			if err := routingContextError(ctx); err != nil {
				return provider.ChatResponse{}, provider.ProviderMeta{}, err
			}
			admission, allowed := r.allowProvider(prov.Name())
			if !allowed {
				lastErr = fmt.Errorf("provider %q circuit is open", prov.Name())
				traceSkippedProvider(ctx, prov.Name(), req.Model, attempt, target.fallback, false, lastErr)
				break
			}
			callCtx, cancel := withRouteTimeout(ctx, route.Timeout)
			callCtx, span := startProviderSpan(callCtx, prov.Name(), req.Model, attempt, target.fallback, false)
			resp, meta, err := prov.ChatCompletion(callCtx, req)
			cancel()
			routingErr := routingContextError(ctx)
			if routingErr != nil {
				err = routingErr
			}
			if err == nil {
				admission.Success()
				r.recordLatency(prov.Name(), meta.Latency)
				meta.Retries = attempt
				meta.Fallback = target.fallback
				if meta.Model == "" {
					meta.Model = req.Model
				}
				finishProviderSpan(span, meta, nil)
				return resp, meta, nil
			}
			finishProviderSpan(span, meta, err)
			r.recordAttemptFailure(ctx, admission, err)
			lastErr = err
			targetErr = err
			meta.Retries = attempt

			if routingErr != nil {
				return provider.ChatResponse{}, meta, routingErr
			}
			// Evaluate fallback policy after retries against this provider.
			if !isRetryable(err, route.RetryCodes) {
				break
			}

			if attempt < attempts-1 {
				delay, ok := retryWait(ctx, route, attempt, err)
				if !ok {
					break
				}
				if err := waitForRetry(ctx, delay); err != nil {
					return provider.ChatResponse{}, meta, err
				}
			}
		}
		if targetErr != nil && !allowsFallback(targetErr, route.FallbackCodes) {
			lastErr = targetErr
			break
		}
	}

	return provider.ChatResponse{}, provider.ProviderMeta{
		Error: errorString(lastErr),
	}, fmt.Errorf("all providers exhausted: %w", lastErr)
}

func (r *Router) ExecuteStream(ctx context.Context, req provider.ChatRequest, providerHint string) (<-chan provider.ChatResponseChunk, provider.ProviderMeta, error) {
	route, hasRoute := r.routeFor(req.Model)
	routingCtx, cancelFailover := withFailoverTimeout(ctx, route.FailoverTimeout)
	defer cancelFailover()
	targets, err := r.requestTargets(routingCtx, req, providerHint, route, hasRoute)
	if err != nil {
		return nil, provider.ProviderMeta{}, err
	}
	timeout := routeTimeout(route.Timeout)
	attempts := 1
	if hasRoute {
		attempts += route.MaxRetries
	}
	var lastErr error
	for _, target := range targets {
		prov := target.provider
		streamer, nativeStream := prov.(provider.StreamProvider)
		req.Model = target.model
		var targetErr error
		for attempt := 0; attempt < attempts; attempt++ {
			if err := routingContextError(routingCtx); err != nil {
				return nil, provider.ProviderMeta{}, err
			}
			admission, allowed := r.allowProvider(prov.Name())
			if !allowed {
				lastErr = fmt.Errorf("provider %q circuit is open", prov.Name())
				traceSkippedProvider(routingCtx, prov.Name(), req.Model, attempt, target.fallback, nativeStream, lastErr)
				break
			}
			var chunks <-chan provider.ChatResponseChunk
			var meta provider.ProviderMeta
			var err error
			if nativeStream {
				chunks, meta, err = r.startStream(ctx, routingCtx, prov.Name(), streamer, req, timeout, attempt, target.fallback, admission)
			} else {
				// Buffered providers can also retry before emitting a chunk.
				callCtx, cancel := withRouteTimeout(routingCtx, route.Timeout)
				callCtx, span := startProviderSpan(callCtx, prov.Name(), req.Model, attempt, target.fallback, false)
				var resp provider.ChatResponse
				resp, meta, err = prov.ChatCompletion(callCtx, req)
				cancel()
				if routingErr := routingContextError(routingCtx); routingErr != nil {
					err = routingErr
				}
				if err == nil {
					if meta.Model == "" {
						meta.Model = req.Model
					}
					admission.Success()
					chunks = provider.StreamFromResponse(ctx, resp)
				}
				finishProviderSpan(span, meta, err)
			}
			if err == nil {
				r.recordLatency(prov.Name(), meta.Latency)
				meta.Retries = attempt
				meta.Fallback = target.fallback
				if meta.Model == "" {
					meta.Model = req.Model
				}
				return chunks, meta, nil
			}
			r.recordAttemptFailure(routingCtx, admission, err)
			lastErr = err
			targetErr = err
			if routingErr := routingContextError(routingCtx); routingErr != nil {
				return nil, meta, routingErr
			}
			if !isRetryable(err, route.RetryCodes) {
				break
			}
			if attempt < attempts-1 {
				delay, ok := retryWait(routingCtx, route, attempt, err)
				if !ok {
					break
				}
				if err := waitForRetry(routingCtx, delay); err != nil {
					return nil, meta, err
				}
			}
		}
		if targetErr != nil && !allowsFallback(targetErr, route.FallbackCodes) {
			lastErr = targetErr
			break
		}
	}

	return nil, provider.ProviderMeta{Error: errorString(lastErr)}, fmt.Errorf("all providers exhausted: %w", lastErr)
}

// errStreamIdleTimeout is reported on the terminal chunk when an upstream
// stream stays silent for longer than the route timeout after it started.
var errStreamIdleTimeout = errors.New("stream idle timeout exceeded")

// finalChunkGrace bounds how long the relay waits to hand the terminal error
// chunk to a consumer whose request context has already ended.
const finalChunkGrace = time.Second

// startStream runs one streaming attempt against a provider.
//
// The route timeout is a time-to-first-response limit: it covers opening the
// upstream stream and receiving its first chunk. Once the first chunk has
// arrived the stream is no longer bound by the route timeout, so long
// generations are not cut off part way; instead the relay applies an idle
// timeout of the same length between chunks. Because nothing has been sent
// to the client before the first chunk, a failure in that phase is returned
// as an error and the caller may retry or fall back to another provider.
//
// The returned channel always ends either with the source closing normally
// or with a terminal chunk whose Err field is set, and the attempt's context
// is cancelled when the relay finishes so no timer or upstream body is left
// running.
func (r *Router) startStream(ctx, routingCtx context.Context, providerName string, streamer provider.StreamProvider, req provider.ChatRequest, timeout time.Duration, attempt int, fallback bool, admission Admission) (<-chan provider.ChatResponseChunk, provider.ProviderMeta, error) {
	attemptCtx, cancel := context.WithCancel(ctx)
	// The routing deadline applies until a provider produces the first chunk.
	// The caller's context remains the parent of the accepted stream.
	var stopFailover func() bool
	if routingCtx.Done() != ctx.Done() {
		stopFailover = context.AfterFunc(routingCtx, cancel)
		defer stopFailover()
	}
	var timedOut atomic.Bool
	var firstByte *time.Timer
	if timeout > 0 {
		firstByte = time.AfterFunc(timeout, func() {
			timedOut.Store(true)
			cancel()
		})
	}
	stopFirstByte := func() bool {
		if firstByte == nil {
			return true
		}
		return firstByte.Stop()
	}
	timeoutErr := func(name string) error {
		return fmt.Errorf("provider %q did not start streaming within route timeout %s: %w", name, timeout, context.DeadlineExceeded)
	}
	fail := func(span providerCallSpan, meta provider.ProviderMeta, err error) (<-chan provider.ChatResponseChunk, provider.ProviderMeta, error) {
		stopFirstByte()
		cancel()
		if routingErr := routingContextError(routingCtx); routingErr != nil {
			err = routingErr
		} else if timedOut.Load() {
			err = timeoutErr(providerName)
		}
		if meta.Error == "" {
			meta.Error = err.Error()
		}
		finishProviderSpan(span, meta, err)
		return nil, meta, err
	}

	spanCtx, span := startProviderSpan(attemptCtx, providerName, req.Model, attempt, fallback, true)
	source, meta, err := streamer.ChatCompletionStream(spanCtx, req)
	if err != nil {
		return fail(span, meta, err)
	}

	var first provider.ChatResponseChunk
	var gotFirst bool
	select {
	case first, gotFirst = <-source:
	case <-attemptCtx.Done():
	}
	if !gotFirst {
		if attemptCtx.Err() != nil {
			// Timed out or cancelled before anything reached the client.
			go drainChunks(source)
			cause := ctx.Err()
			if cause == nil {
				cause = attemptCtx.Err()
			}
			return fail(span, meta, cause)
		}
		// The upstream closed without sending anything: no content, no
		// finish reason and no error. Native adapters report a missing
		// terminal event as ErrStreamTruncated; do the same here so the
		// attempt counts as a failure (and may be retried or fall back)
		// instead of being logged as an empty successful response.
		return fail(span, meta, fmt.Errorf("provider %q: %w", providerName, provider.ErrStreamTruncated))
	}
	if !stopFirstByte() {
		// The route timeout fired just as the first chunk arrived; the
		// attempt context is already cancelled, so the stream is unusable.
		go drainChunks(source)
		return fail(span, meta, timeoutErr(providerName))
	}
	if stopFailover != nil {
		stopFailover()
		if context.Cause(routingCtx) == ErrFailoverTimeout {
			go drainChunks(source)
			return fail(span, meta, ErrFailoverTimeout)
		}
	}
	if first.Err != nil && len(first.Choices) == 0 {
		// The upstream failed before producing output; nothing was sent to
		// the client, so let the caller retry or fall back.
		go drainChunks(source)
		return fail(span, meta, first.Err)
	}
	out := make(chan provider.ChatResponseChunk)
	go relayStream(ctx, cancel, source, first, out, timeout, func(err error) {
		if err == nil {
			admission.Success()
		} else {
			r.recordAttemptFailure(ctx, admission, err)
		}
		finishProviderSpan(span, meta, err)
	})
	return out, meta, nil
}

// relayStream forwards chunks from source to out until source closes, the
// request context ends, or the stream stays idle for longer than idle. It
// reports the terminal outcome before handing it to the consumer, which may
// cancel the request as soon as it sees an error.
func relayStream(ctx context.Context, cancel context.CancelFunc, source <-chan provider.ChatResponseChunk, first provider.ChatResponseChunk, out chan<- provider.ChatResponseChunk, idle time.Duration, finish func(error)) {
	sourceClosed := false
	defer func() {
		cancel()
		if !sourceClosed {
			// The upstream sees the cancellation and should close soon;
			// keep reading so a producer blocked on a send can exit.
			go drainChunks(source)
		}
		close(out)
	}()

	send := func(chunk provider.ChatResponseChunk) bool {
		select {
		case out <- chunk:
			return true
		case <-ctx.Done():
			return false
		}
	}
	sendFinal := func(final provider.ChatResponseChunk) {
		finish(final.Err)
		cancel()
		if ctx.Err() == nil {
			send(final)
			return
		}
		grace := time.NewTimer(finalChunkGrace)
		defer grace.Stop()
		select {
		case out <- final:
		case <-grace.C:
		}
	}
	forward := func(chunk provider.ChatResponseChunk) bool {
		if chunk.Err != nil {
			sendFinal(chunk)
			return false
		}
		if !send(chunk) {
			sendFinal(provider.ChatResponseChunk{Err: ctx.Err()})
			return false
		}
		return true
	}

	if !forward(first) {
		return
	}
	var idleC <-chan time.Time
	var idleTimer *time.Timer
	if idle > 0 {
		idleTimer = time.NewTimer(idle)
		defer idleTimer.Stop()
		idleC = idleTimer.C
	}
	for {
		select {
		case chunk, ok := <-source:
			if !ok {
				sourceClosed = true
				if err := ctx.Err(); err != nil {
					sendFinal(provider.ChatResponseChunk{Err: err})
				} else {
					finish(nil)
				}
				return
			}
			if !forward(chunk) {
				return
			}
			// Start waiting for the next provider chunk after this one
			// is delivered. A slow consumer is not an upstream stall.
			if idleTimer != nil {
				idleTimer.Reset(idle)
			}
		case <-ctx.Done():
			sendFinal(provider.ChatResponseChunk{Err: ctx.Err()})
			return
		case <-idleC:
			sendFinal(provider.ChatResponseChunk{Err: fmt.Errorf("%w after %s", errStreamIdleTimeout, idle)})
			return
		}
	}
}

func drainChunks(source <-chan provider.ChatResponseChunk) {
	for range source {
	}
}

type providerCallSpan struct {
	oteltrace.Span
	observe func(ProviderAttempt)
	attempt ProviderAttempt
}

func startProviderSpan(ctx context.Context, providerName, model string, attempt int, fallback bool, stream bool) (context.Context, providerCallSpan) {
	observe, _ := ctx.Value(providerAttemptObserverKey{}).(func(ProviderAttempt))
	call := providerCallSpan{observe: observe}
	if observe != nil {
		call.attempt = ProviderAttempt{
			Provider: providerName,
			Model:    model,
			Start:    time.Now(),
			Retry:    attempt,
			Fallback: fallback,
			Stream:   stream,
		}
	}
	ctx, call.Span = otel.Tracer("sentinel/router").Start(
		ctx,
		"llm.provider.call",
		oteltrace.WithSpanKind(oteltrace.SpanKindClient),
		oteltrace.WithAttributes(
			attribute.String("llm.provider", providerName),
			attribute.String("llm.request.model", model),
			attribute.Int("sentinel.retry_attempt", attempt),
			attribute.Bool("sentinel.fallback", fallback),
			attribute.Bool("llm.request.stream", stream),
		),
	)
	return ctx, call
}

func (span providerCallSpan) record(status string, err error) {
	if span.observe == nil {
		return
	}
	span.attempt.Status = status
	span.attempt.Duration = time.Since(span.attempt.Start)
	if status == "error" {
		span.attempt.StatusCode, _ = upstreamStatus(err)
	}
	span.observe(span.attempt)
}

func finishProviderSpan(span providerCallSpan, meta provider.ProviderMeta, err error) {
	defer span.End()
	span.SetAttributes(
		attribute.String("llm.response.provider", meta.Provider),
		attribute.String("llm.response.model", meta.Model),
		attribute.Float64("llm.usage.cost_usd", meta.Cost),
	)
	if err != nil {
		span.record("error", err)
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return
	}
	span.record("ok", nil)
	span.SetStatus(codes.Ok, "")
}

func traceSkippedProvider(ctx context.Context, providerName, model string, attempt int, fallback, stream bool, err error) {
	_, span := startProviderSpan(ctx, providerName, model, attempt, fallback, stream)
	defer span.End()
	span.record("skipped", nil)
	span.RecordError(err)
	span.SetStatus(codes.Error, err.Error())
}

func (r *Router) selectVariant(ctx context.Context, route Route, req provider.ChatRequest) (Variant, bool, bool) {
	if len(route.Variants) == 0 {
		return Variant{}, false, false
	}

	variants := make([]Variant, 0, len(route.Variants))
	excluded := false
	total := 0
	for _, variant := range route.Variants {
		if variant.Weight <= 0 || strings.TrimSpace(variant.Condition) != "" && !r.matchesCondition(variant.Condition, req) {
			continue
		}
		if variant.Provider != "" && !providerAllowed(ctx, variant.Provider) {
			excluded = true
			continue
		}
		variants = append(variants, variant)
		total += variant.Weight
	}
	if total <= 0 {
		return Variant{}, false, excluded
	}

	roll := randomInt(total)
	for _, variant := range variants {
		roll -= variant.Weight
		if roll < 0 {
			return variant, true, excluded
		}
	}
	return Variant{}, false, excluded
}

func randomInt(max int) int {
	if max <= 1 {
		return 0
	}
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return int(time.Now().UnixNano() % int64(max))
	}
	return int(binary.BigEndian.Uint64(b[:]) % uint64(max))
}

// allowProvider asks the circuit breaker whether a call to providerName may
// go ahead. Every admitted call must end in exactly one report on the
// returned Admission (Success, Failure or Release, usually through
// recordAttemptFailure) so a half-open probe never stays taken.
func (r *Router) allowProvider(providerName string) (Admission, bool) {
	breaker := r.CircuitBreaker()
	if breaker == nil {
		return Admission{}, true
	}
	return breaker.Acquire(providerName)
}

// recordAttemptFailure reports a failed provider call to the circuit
// breaker. A failure caused by the caller (a cancelled request or an expired
// parent deadline) says nothing about the provider's health, and counting it
// would let a handful of aborted requests take a healthy provider out of
// rotation for every tenant, so it only releases the admission (freeing a
// half-open probe slot) without changing the circuit state.
func (r *Router) recordAttemptFailure(ctx context.Context, admission Admission, err error) {
	if !countsAsProviderFailure(ctx, err) {
		admission.Release()
		return
	}
	admission.Failure()
}

func (r *Router) recordLatency(providerName string, latency time.Duration) {
	r.mu.Lock()
	tracker := r.latency
	r.mu.Unlock()
	if tracker != nil {
		tracker.record(providerName, latency)
	}
}

func errorString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

type providerTarget struct {
	provider provider.Provider
	model    string
	fallback bool
}

// requestTargets selects a weighted variant before resolving the remaining
// route candidates. A policy-filtered variant cannot send an otherwise
// unconfigured alias through the implicit model-name guess.
func (r *Router) requestTargets(ctx context.Context, req provider.ChatRequest, hint string, route Route, hasRoute bool) ([]providerTarget, error) {
	model := req.Model
	useRoute := hint == "" && hasRoute
	allowImplicit := true
	if useRoute {
		variant, selected, excluded := r.selectVariant(ctx, route, req)
		allowImplicit = selected || !excluded
		if selected {
			hint = variant.Provider
			if variant.Model != "" {
				model = variant.Model
			}
		}
	}
	return r.resolveTargets(ctx, req.Model, model, hint, route, useRoute, allowImplicit)
}

// resolveTargets orders the original provider candidates using the route
// strategy, followed by explicit fallback targets in configuration order.
func (r *Router) resolveTargets(ctx context.Context, logicalModel, model, hint string, route Route, useRoute, allowImplicit bool) ([]providerTarget, error) {
	targets, err := r.providerCandidates(ctx, model, hint, route, useRoute, allowImplicit)
	if err != nil {
		return nil, err
	}
	if hint == "" {
		end := len(targets)
		if index := slices.IndexFunc(targets, func(target providerTarget) bool { return target.fallback }); index >= 0 {
			end = index
		}
		r.applyStrategy(logicalModel, route.Strategy, targets[:end])
	}
	for i := 1; i < len(targets); i++ {
		targets[i].fallback = true
	}
	return targets, nil
}

func (r *Router) providerCandidates(ctx context.Context, model, hint string, route Route, useRoute, allowImplicit bool) ([]providerTarget, error) {
	var targets []providerTarget

	if hint != "" {
		if !providerAllowed(ctx, hint) {
			return nil, ErrProviderAccessDenied
		}
		if p, err := r.registry.Get(hint); err == nil {
			targets = append(targets, providerTarget{provider: p, model: model})
		} else if hasProviderAccessPolicy(ctx) && !useRoute {
			return nil, err
		}
	}

	if useRoute && len(targets) == 0 && route.Provider != "" {
		if p, err := r.registry.Get(route.Provider); err == nil {
			targets = append(targets, providerTarget{provider: p, model: model})
		}
	}
	if useRoute && route.Strategy != StrategyDirect {
		for _, fb := range route.Fallbacks {
			if p, err := r.registry.Get(fb); err == nil {
				targets = appendUniqueTarget(targets, providerTarget{provider: p, model: model})
			}
		}
		for _, fallback := range route.FallbackTargets {
			if p, err := r.registry.Get(fallback.Provider); err == nil {
				targets = appendUniqueTarget(targets, providerTarget{provider: p, model: fallback.Model, fallback: true})
			}
		}
	}

	if allowImplicit && len(targets) == 0 {
		if p, err := r.registry.ResolveModel(model); err == nil {
			targets = append(targets, providerTarget{provider: p, model: model})
		} else if p, err := r.registry.Get(guessProvider(model)); err == nil {
			targets = append(targets, providerTarget{provider: p, model: model})
		}
	}

	if hasProviderAccessPolicy(ctx) {
		targets = slices.DeleteFunc(targets, func(target providerTarget) bool {
			return !providerAllowed(ctx, target.provider.Name())
		})
		if len(targets) == 0 {
			return nil, ErrProviderAccessDenied
		}
	}
	if len(targets) == 0 {
		return nil, fmt.Errorf("no provider found for model %q", model)
	}
	return targets, nil
}

// HasEligibleProvider reports if a model could use a permitted backend.
// Conditional variants are considered possible during discovery because the
// client has not supplied a prompt yet.
func (r *Router) HasEligibleProvider(ctx context.Context, model string) bool {
	route, hasRoute := r.routeFor(model)
	allowImplicit := true
	for _, variant := range route.Variants {
		if variant.Weight <= 0 {
			continue
		}
		if variant.Provider != "" && !providerAllowed(ctx, variant.Provider) {
			if strings.TrimSpace(variant.Condition) == "" {
				allowImplicit = false
			}
			continue
		}
		target := variant.Model
		if target == "" {
			target = model
		}
		if _, err := r.providerCandidates(ctx, target, variant.Provider, route, true, true); err == nil {
			return true
		}
	}
	_, err := r.providerCandidates(ctx, model, "", route, hasRoute, allowImplicit)
	return err == nil
}

func (r *Router) applyStrategy(logicalModel string, strategy Strategy, targets []providerTarget) {
	if len(targets) <= 1 {
		return
	}
	switch strategy {
	case StrategyRoundRobin:
		r.mu.Lock()
		index := r.rrCounters[logicalModel]
		r.rrCounters[logicalModel] = index + 1
		r.mu.Unlock()
		offset := index % len(targets)
		if offset != 0 {
			ordered := append(slices.Clone(targets[offset:]), targets[:offset]...)
			copy(targets, ordered)
		}
	case StrategyLeastLatency:
		sort.SliceStable(targets, func(i, j int) bool {
			left := r.latency.average(targets[i].provider.Name())
			right := r.latency.average(targets[j].provider.Name())
			if left == 0 && right == 0 {
				return i < j
			}
			if left == 0 {
				return false
			}
			if right == 0 {
				return true
			}
			return left < right
		})
	case StrategyCostOptimal:
		sort.SliceStable(targets, func(i, j int) bool {
			left, right := targets[i], targets[j]
			leftPrice := provider.InputPricePerMillion(priceProviderName(left.provider.Name(), left.model), left.model)
			rightPrice := provider.InputPricePerMillion(priceProviderName(right.provider.Name(), right.model), right.model)
			if leftPrice == 0 {
				leftPrice = 1_000_000
			}
			if rightPrice == 0 {
				rightPrice = 1_000_000
			}
			return leftPrice < rightPrice
		})
	}
}

func priceProviderName(providerName, model string) string {
	if strings.HasPrefix(providerName, "@") {
		return guessProvider(model)
	}
	return providerName
}

func (r *Router) routeFor(model string) (Route, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	route, ok := r.routes[model]
	return route, ok
}

func appendUniqueTarget(targets []providerTarget, candidate providerTarget) []providerTarget {
	for _, existing := range targets {
		if existing.provider.Name() == candidate.provider.Name() && existing.model == candidate.model {
			return targets
		}
	}
	return append(targets, candidate)
}

func withRouteTimeout(ctx context.Context, timeout string) (context.Context, context.CancelFunc) {
	duration := routeTimeout(timeout)
	if duration <= 0 {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, duration)
}

func withFailoverTimeout(ctx context.Context, timeout string) (context.Context, context.CancelFunc) {
	if duration := routeTimeout(timeout); duration > 0 {
		return context.WithTimeoutCause(ctx, duration, ErrFailoverTimeout)
	}
	return ctx, func() {}
}

func routingContextError(ctx context.Context) error {
	err := ctx.Err()
	if err != nil && context.Cause(ctx) == ErrFailoverTimeout {
		return ErrFailoverTimeout
	}
	return err
}

// routeTimeout parses a route timeout; zero means no timeout.
func routeTimeout(timeout string) time.Duration {
	duration, err := time.ParseDuration(strings.TrimSpace(timeout))
	if err != nil || duration <= 0 {
		return 0
	}
	return duration
}

func waitForRetry(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return routingContextError(ctx)
	case <-timer.C:
		return nil
	}
}

// conditionEnv is the shared CEL environment for conditional variants.
var conditionEnv = sync.OnceValues(func() (*cel.Env, error) {
	return cel.NewEnv(
		cel.Variable("model", cel.StringType),
		cel.Variable("prompt", cel.StringType),
	)
})

// compiledCondition is a conditional-variant expression compiled once.
// A nil program with a non-nil err marks an invalid expression, which never
// matches.
type compiledCondition struct {
	program cel.Program
	err     error
}

func compileCondition(expression string) compiledCondition {
	env, err := conditionEnv()
	if err != nil {
		return compiledCondition{err: err}
	}
	ast, issues := env.Compile(expression)
	if issues != nil && issues.Err() != nil {
		return compiledCondition{err: issues.Err()}
	}
	if ast.OutputType() != cel.BoolType && ast.OutputType() != cel.DynType {
		return compiledCondition{err: fmt.Errorf("expression must return bool, got %s", ast.OutputType())}
	}
	program, err := env.Program(ast)
	if err != nil {
		return compiledCondition{err: err}
	}
	return compiledCondition{program: program}
}

// compileRouteConditions compiles every conditional variant of the routes
// into cache, logging each invalid expression once.
func compileRouteConditions(cache map[string]compiledCondition, routes map[string]Route) {
	for model, route := range routes {
		for _, variant := range route.Variants {
			expression := strings.TrimSpace(variant.Condition)
			if expression == "" {
				continue
			}
			if _, ok := cache[expression]; ok {
				continue
			}
			compiled := compileCondition(expression)
			if compiled.err != nil {
				log.Printf("router: route %q variant %q has an invalid condition %q; the variant will never be selected: %v", model, variant.Name, expression, compiled.err)
			}
			cache[expression] = compiled
		}
	}
}

// matchesCondition evaluates a conditional variant. Every route is stored
// through SetRoute, ReplaceRoutes or CloneWithRoutes, which compile all of
// its conditions, so a missing entry cannot happen and means no match.
func (r *Router) matchesCondition(expression string, req provider.ChatRequest) bool {
	r.mu.Lock()
	compiled := r.conditions[strings.TrimSpace(expression)]
	r.mu.Unlock()
	if compiled.program == nil {
		return false
	}
	result, _, err := compiled.program.Eval(map[string]any{"model": req.Model, "prompt": promptText(req)})
	if err != nil {
		return false
	}
	matched, ok := result.Value().(bool)
	return ok && matched
}

func promptText(req provider.ChatRequest) string {
	parts := make([]string, 0, len(req.Messages))
	for _, message := range req.Messages {
		parts = append(parts, message.Text())
	}
	return strings.Join(parts, "\n")
}

func requestFieldSet(req provider.ChatRequest, field string) bool {
	switch field {
	case "model":
		return req.Model != ""
	case "temperature":
		return req.Temperature != nil
	case "max_tokens":
		return req.MaxTokens != nil
	case "top_p":
		return req.TopP != nil
	case "stop":
		return len(req.Stop) > 0
	case "stream":
		return req.Stream
	case "response_format":
		return req.ResponseFormat != nil
	case "max_completion_tokens":
		return req.MaxCompletionTokens != nil
	case "n":
		return req.N != nil
	case "seed":
		return req.Seed != nil
	case "presence_penalty":
		return req.PresencePenalty != nil
	case "frequency_penalty":
		return req.FrequencyPenalty != nil
	case "logit_bias":
		return len(req.LogitBias) > 0
	case "user":
		return req.User != ""
	case "stream_options":
		return req.StreamOptions != nil
	case "parallel_tool_calls":
		return req.ParallelToolCalls != nil
	case "reasoning_effort":
		return req.ReasoningEffort != ""
	case "service_tier":
		return req.ServiceTier != ""
	case "store":
		return req.Store != nil
	case "metadata":
		return len(req.Metadata) > 0
	default:
		_, ok := req.Extra[field]
		return ok
	}
}

func setRequestField(req *provider.ChatRequest, field string, value any) error {
	switch field {
	case "model":
		text, ok := value.(string)
		if !ok || strings.TrimSpace(text) == "" {
			return fmt.Errorf("must be a non-empty string")
		}
		req.Model = text
	case "temperature":
		number, ok := floatValue(value)
		if !ok {
			return fmt.Errorf("must be a number")
		}
		req.Temperature = &number
	case "max_tokens":
		number, ok := intValue(value)
		if !ok || number < 1 {
			return fmt.Errorf("must be a positive integer")
		}
		req.MaxTokens = &number
	case "top_p":
		number, ok := floatValue(value)
		if !ok || number < 0 || number > 1 {
			return fmt.Errorf("must be a number between 0 and 1")
		}
		req.TopP = &number
	case "stream":
		flag, ok := value.(bool)
		if !ok {
			return fmt.Errorf("must be a boolean")
		}
		req.Stream = flag
	case "stop":
		stops, ok := stringSlice(value)
		if !ok {
			return fmt.Errorf("must be an array of strings")
		}
		req.Stop = stops
	case "max_completion_tokens":
		number, ok := intValue(value)
		if !ok || number < 1 {
			return fmt.Errorf("must be a positive integer")
		}
		req.MaxCompletionTokens = &number
	case "n":
		number, ok := intValue(value)
		if !ok || number < 1 {
			return fmt.Errorf("must be a positive integer")
		}
		req.N = &number
	case "seed":
		number, ok := intValue(value)
		if !ok {
			return fmt.Errorf("must be an integer")
		}
		req.Seed = &number
	case "presence_penalty":
		number, ok := floatValue(value)
		if !ok {
			return fmt.Errorf("must be a number")
		}
		req.PresencePenalty = &number
	case "frequency_penalty":
		number, ok := floatValue(value)
		if !ok {
			return fmt.Errorf("must be a number")
		}
		req.FrequencyPenalty = &number
	case "user":
		text, ok := value.(string)
		if !ok {
			return fmt.Errorf("must be a string")
		}
		req.User = text
	case "parallel_tool_calls":
		flag, ok := value.(bool)
		if !ok {
			return fmt.Errorf("must be a boolean")
		}
		req.ParallelToolCalls = &flag
	case "reasoning_effort":
		text, ok := value.(string)
		if !ok {
			return fmt.Errorf("must be a string")
		}
		req.ReasoningEffort = text
	case "service_tier":
		text, ok := value.(string)
		if !ok {
			return fmt.Errorf("must be a string")
		}
		req.ServiceTier = text
	case "store":
		flag, ok := value.(bool)
		if !ok {
			return fmt.Errorf("must be a boolean")
		}
		req.Store = &flag
	case "logit_bias", "stream_options", "metadata", "response_format":
		// Structured fields: round-trip through JSON so router configs can
		// express them as plain YAML/JSON maps without a bespoke decoder.
		if err := setStructuredRequestField(req, field, value); err != nil {
			return err
		}
	default:
		// Unknown parameter: forward it verbatim via Extra instead of
		// rejecting, so future/beta OpenAI fields configured through
		// default_params/override_params still reach OpenAI-compatible
		// upstreams.
		if err := setExtraRequestField(req, field, value); err != nil {
			return err
		}
	}
	return nil
}

// setStructuredRequestField assigns a map/array-shaped field by marshaling
// the dynamically typed config value to JSON and unmarshaling it into the
// field's concrete Go type.
func setStructuredRequestField(req *provider.ChatRequest, field string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("must be JSON-encodable: %w", err)
	}
	switch field {
	case "logit_bias":
		var bias map[string]int
		if err := json.Unmarshal(data, &bias); err != nil {
			return fmt.Errorf("must be a map of token to bias: %w", err)
		}
		req.LogitBias = bias
	case "stream_options":
		var opts provider.StreamOptions
		if err := json.Unmarshal(data, &opts); err != nil {
			return fmt.Errorf("must be a stream_options object: %w", err)
		}
		req.StreamOptions = &opts
	case "metadata":
		var metadata map[string]string
		if err := json.Unmarshal(data, &metadata); err != nil {
			return fmt.Errorf("must be a map of string to string: %w", err)
		}
		req.Metadata = metadata
	case "response_format":
		var format provider.ResponseFormat
		if err := json.Unmarshal(data, &format); err != nil {
			return fmt.Errorf("must be a response_format object: %w", err)
		}
		req.ResponseFormat = &format
	}
	return nil
}

// setExtraRequestField stores an arbitrary config-supplied value under the
// request's Extra map, keyed by its wire field name.
func setExtraRequestField(req *provider.ChatRequest, field string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("must be JSON-encodable: %w", err)
	}
	if req.Extra == nil {
		req.Extra = map[string]json.RawMessage{}
	}
	req.Extra[field] = json.RawMessage(data)
	return nil
}

func dropRequestField(req *provider.ChatRequest, field string) {
	switch field {
	case "temperature":
		req.Temperature = nil
	case "max_tokens":
		req.MaxTokens = nil
	case "top_p":
		req.TopP = nil
	case "stop":
		req.Stop = nil
	case "stream":
		req.Stream = false
	case "response_format":
		req.ResponseFormat = nil
	case "max_completion_tokens":
		req.MaxCompletionTokens = nil
	case "n":
		req.N = nil
	case "seed":
		req.Seed = nil
	case "presence_penalty":
		req.PresencePenalty = nil
	case "frequency_penalty":
		req.FrequencyPenalty = nil
	case "logit_bias":
		req.LogitBias = nil
	case "user":
		req.User = ""
	case "stream_options":
		req.StreamOptions = nil
	case "parallel_tool_calls":
		req.ParallelToolCalls = nil
	case "reasoning_effort":
		req.ReasoningEffort = ""
	case "service_tier":
		req.ServiceTier = ""
	case "store":
		req.Store = nil
	case "metadata":
		req.Metadata = nil
	default:
		delete(req.Extra, field)
	}
}

func floatValue(value any) (float64, bool) {
	switch number := value.(type) {
	case float64:
		return number, true
	case float32:
		return float64(number), true
	case int:
		return float64(number), true
	case int64:
		return float64(number), true
	case int32:
		return float64(number), true
	default:
		return 0, false
	}
}

func intValue(value any) (int, bool) {
	number, ok := floatValue(value)
	if !ok || number != float64(int(number)) {
		return 0, false
	}
	return int(number), true
}

func stringSlice(value any) ([]string, bool) {
	switch values := value.(type) {
	case []string:
		return append([]string(nil), values...), true
	case []any:
		out := make([]string, 0, len(values))
		for _, value := range values {
			text, ok := value.(string)
			if !ok {
				return nil, false
			}
			out = append(out, text)
		}
		return out, true
	default:
		return nil, false
	}
}

func guessProvider(model string) string {
	lower := strings.ToLower(model)
	switch {
	case strings.HasPrefix(lower, "gpt") || strings.HasPrefix(lower, "o1") || strings.HasPrefix(lower, "o3") || strings.HasPrefix(lower, "chatgpt"):
		return "openai"
	case strings.HasPrefix(lower, "claude"):
		return "anthropic"
	case strings.HasPrefix(lower, "gemini"):
		return "google"
	case strings.HasPrefix(lower, "llama") || strings.HasPrefix(lower, "mixtral") || strings.HasPrefix(lower, "gemma"):
		return "groq"
	case strings.HasPrefix(lower, "deepseek"):
		return "deepseek"
	case strings.HasPrefix(lower, "mistral") || strings.HasPrefix(lower, "codestral") || strings.HasPrefix(lower, "pixtral"):
		return "mistral"
	case strings.HasPrefix(lower, "qwen"):
		return "qwen"
	case strings.HasPrefix(lower, "phi"):
		return "phi"
	case strings.HasPrefix(lower, "command"):
		return "cohere"
	default:
		return "openai"
	}
}
