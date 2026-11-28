package gateway

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/omniswitch-dev/omniswitch/internal/provider"
	"github.com/omniswitch-dev/omniswitch/internal/router"
)

// Rerank serves a provider-neutral /v1/rerank endpoint for RAG retrieval
// stacks. It reuses the gateway's normal auth, budget, guardrail, routing, and
// logging posture.
func (h *Handler) Rerank(w http.ResponseWriter, r *http.Request) {
	r, span := startInferenceSpan(r, "/v1/rerank")
	defer span.End()
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "only POST is supported")
		return
	}
	r, cfg := h.withSettings(r)
	r.Body = http.MaxBytesReader(w, r.Body, cfg.maxRequestBytes)
	var request provider.RerankRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return
	}
	if strings.TrimSpace(request.Model) == "" || strings.TrimSpace(request.Query) == "" || len(request.Documents) == 0 {
		writeError(w, http.StatusBadRequest, "model, query, and documents are required")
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
	reservation, verdict := h.reserveBudget(r.Context(), keyID, h.estimateInputBudget(r.Context(), activeRouter, request.Model, providerHint, request.Query, request.Documents))
	if verdict.rejected() {
		w.Header().Set("x-omniswitch-trace-id", traceID)
		writeBudgetVerdict(w, verdict)
		return
	}
	defer reservation.release()
	r = r.WithContext(withBudgetReservation(r.Context(), reservation))

	logRequest := provider.ChatRequest{Model: request.Model, Messages: []provider.Message{{Role: "user", Content: rerankGuardrailText(request)}}}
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

	response, meta, err := activeRouter.Rerank(r.Context(), request, providerHint)
	if err != nil {
		h.logRequest(r.Context(), logContext{ID: requestID, TraceID: traceID, SessionID: sessionID, Request: logRequest, Meta: &meta, APIKeyID: keyID, Status: providerErrorLogStatus(err), ErrorMessage: err.Error()})
		w.Header().Set("x-omniswitch-trace-id", traceID)
		writeProviderError(w, "rerank provider error: ", err)
		return
	}
	if response.ID == "" {
		response.ID = requestID
	}
	if response.Object == "" {
		response.Object = "list"
	}
	if response.Model == "" {
		response.Model = request.Model
	}
	logResponse := provider.ChatResponse{ID: response.ID, Object: "rerank", Created: time.Now().Unix(), Model: response.Model, Usage: response.Usage}
	h.logRequest(r.Context(), logContext{ID: requestID, TraceID: traceID, SessionID: sessionID, Request: logRequest, Response: &logResponse, Meta: &meta, APIKeyID: keyID, Status: "success"})
	w.Header().Set("x-omniswitch-trace-id", traceID)
	w.Header().Set("x-omniswitch-session-id", sessionID)
	writeJSON(w, http.StatusOK, response)
}

func rerankGuardrailText(request provider.RerankRequest) string {
	parts := []string{"query: " + request.Query}
	for index, document := range request.Documents {
		text := strings.TrimSpace(rerankDocumentText(document))
		if text != "" {
			parts = append(parts, "document "+strconv.Itoa(index)+": "+text)
		}
	}
	return strings.Join(parts, "\n")
}

func rerankDocumentText(document any) string {
	switch value := document.(type) {
	case string:
		return value
	case map[string]any:
		if text, ok := value["text"].(string); ok {
			return text
		}
		if text, ok := value["content"].(string); ok {
			return text
		}
	}
	payload, err := json.Marshal(document)
	if err != nil {
		return ""
	}
	return string(payload)
}
