package api

// POST /v1/embeddings — OpenAI's embeddings API.
//
// Admission is the chat path's: API key, rate limit, daily quota, routing by
// model with failover, and a concurrency slot. The engine (oMLX, or any
// OpenAI-compatible server) gets the request on an allow-list and answers in
// OpenAI's shape, which is relayed as-is.

import (
	"context"
	"gateway42/internal/httpx"
	"gateway42/internal/reqlog"
	"log/slog"
	"net/http"
)

// Embedder is implemented by engines that serve embeddings. It is separate
// from Engine so an adapter (or a test double) without embeddings support
// need not stub it; handleEmbeddings answers 400 for such an engine.
type Embedder interface {
	Embed(ctx context.Context, req map[string]interface{}) (map[string]interface{}, error)
}

// openAICompatEmbeddingRequest forwards the OpenAI embeddings parameters.
func openAICompatEmbeddingRequest(data map[string]interface{}) map[string]interface{} {
	req := map[string]interface{}{}
	for _, key := range []string{"model", "input", "encoding_format", "dimensions", "user"} {
		if v, ok := data[key]; ok {
			req[key] = v
		}
	}
	return req
}

func (srv *Server) handleEmbeddings(w http.ResponseWriter, r *http.Request) {
	user := userFromContext(r)
	if user == nil {
		writeOpenAIError(w, 401, "Invalid API key", "authentication_error")
		return
	}
	if q := srv.store.CheckQuota(user.Name); q.Exceeded() {
		writeOpenAIError(w, 429, "Daily token quota exceeded", "rate_limit_error")
		return
	}
	data, ok := srv.decodeAPIBody(w, r, writeOpenAIError)
	if !ok {
		return
	}
	model, _ := data["model"].(string)
	if model == "" {
		writeOpenAIError(w, 400, "'model' is required", "invalid_request_error")
		return
	}
	if data["input"] == nil {
		writeOpenAIError(w, 400, "'input' is required", "invalid_request_error")
		return
	}

	adapter, release, ok := srv.acquireEngine(w, r, model, writeOpenAIError)
	if !ok {
		return
	}
	defer release()

	embedder, ok := adapter.(Embedder)
	if !ok {
		writeOpenAIError(w, 400, "The engine serving this model does not support embeddings", "invalid_request_error")
		return
	}
	req := openAICompatEmbeddingRequest(data)

	result, err := embedder.Embed(r.Context(), req)
	if err != nil {
		if r.Context().Err() != nil {
			slog.Info("client disconnected before embeddings", "model", model, "user", user.ID)
			return
		}
		slog.Error("engine embeddings", "err", err, "model", model)
		reqlog.FromContext(r).SetUpstreamErr(err)
		writeOpenAIEngineFailure(w, err)
		return
	}
	var payload interface{} = result
	// The usage block (prompt_tokens) is what the request log and the daily
	// quota count, as for completions; the vectors themselves are not logged.
	reqlog.RecordCompletion(r, payload)
	httpx.JSON(w, 200, payload)
}
