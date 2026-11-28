package gateway

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/omniswitch-dev/omniswitch/internal/provider"
	"github.com/omniswitch-dev/omniswitch/internal/router"
)

// Embeddings serves OpenAI-compatible /v1/embeddings for native OpenAI and
// OpenAI-compatible custom providers.
func (h *Handler) Embeddings(w http.ResponseWriter, r *http.Request) {
	r, span := startInferenceSpan(r, "/v1/embeddings")
	defer span.End()
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "only POST is supported")
		return
	}
	r, cfg := h.withSettings(r)
	r.Body = http.MaxBytesReader(w, r.Body, cfg.maxRequestBytes)
	var request provider.EmbeddingRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return
	}
	if strings.TrimSpace(request.Model) == "" || request.Input == nil {
		writeError(w, http.StatusBadRequest, "model and input are required")
		return
	}
	requestID := newRequestID()
	traceID := requestHeaderOrNew(r, "x-omniswitch-trace-id", "trace")
	sessionID := r.Header.Get("x-omniswitch-session-id")
	keyID := r.Header.Get("x-omniswitch-key-id")
	providerHint := r.Header.Get("x-omniswitch-provider")
	identity, _ := IdentityFromContext(r.Context())
	if providerHint != "" && !identity.AllowsProvider(providerHint) {
		writeProviderError(w, "", router.ErrProviderAccessDenied)
		return
	}
	activeRouter, _, err := h.requestRouter(r.Context(), r)
	if err != nil {
		w.Header().Set("x-omniswitch-trace-id", traceID)
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	reservation, verdict := h.reserveBudget(r.Context(), keyID, h.estimateInputBudget(r.Context(), activeRouter, request.Model, providerHint, request.Input))
	if verdict.rejected() {
		w.Header().Set("x-omniswitch-trace-id", traceID)
		writeBudgetVerdict(w, verdict)
		return
	}
	defer reservation.release()
	r = r.WithContext(withBudgetReservation(r.Context(), reservation))
	input, _ := json.Marshal(request.Input)
	logRequest := provider.ChatRequest{Model: request.Model, Messages: []provider.Message{{Role: "user", Content: string(input)}}}
	if gr := h.guardrails.Load(); gr != nil {
		results := gr.EvaluateInputContext(r.Context(), logRequest.Messages)
		h.recordGuardrailResults(r.Context(), requestID, results)
		for _, result := range results {
			if result.Action == "deny" {
				h.logRequest(r.Context(), logContext{ID: requestID, TraceID: traceID, SessionID: sessionID, Request: logRequest, APIKeyID: keyID, Status: "denied", ErrorMessage: result.Message})
				w.Header().Set("x-omniswitch-trace-id", traceID)
				writeJSON(w, http.StatusForbidden, map[string]any{"error": map[string]string{"message": result.Message, "type": result.Type, "code": "guardrail_triggered"}})
				return
			}
		}
	}
	response, meta, err := activeRouter.Embeddings(r.Context(), request, providerHint)
	if err != nil {
		h.logRequest(r.Context(), logContext{ID: requestID, TraceID: traceID, SessionID: sessionID, Request: logRequest, Meta: &meta, APIKeyID: keyID, Status: providerErrorLogStatus(err), ErrorMessage: err.Error()})
		w.Header().Set("x-omniswitch-trace-id", traceID)
		writeProviderError(w, "embedding provider error: ", err)
		return
	}
	logResponse := provider.ChatResponse{ID: requestID, Object: "embedding", Created: time.Now().Unix(), Model: response.Model, Usage: response.Usage}
	h.logRequest(r.Context(), logContext{ID: requestID, TraceID: traceID, SessionID: sessionID, Request: logRequest, Response: &logResponse, Meta: &meta, APIKeyID: keyID, Status: "success"})
	w.Header().Set("x-omniswitch-trace-id", traceID)
	w.Header().Set("x-omniswitch-session-id", sessionID)
	writeJSON(w, http.StatusOK, response)
}
