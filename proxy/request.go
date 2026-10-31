package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/hnatekmarorg/lmproxy/config"
	"github.com/hnatekmarorg/lmproxy/util"
)

func prepareRequestBody(r *http.Request, modelConfig *config.ModelConfig, targetPath string, maxBodySize int, requestID string, endpoint *config.Endpoint, upstreamMaxLen int64) (io.Reader, error) {
	isInferenceEndpoint := strings.HasSuffix(targetPath, "/completions") || strings.HasSuffix(targetPath, "/generate")

	if modelConfig == nil || r.Method != "POST" || !isInferenceEndpoint {
		return r.Body, nil
	}

	noFloor := endpoint == nil || endpoint.MaxTokensOverride <= 0
	if len(modelConfig.Body) == 0 && len(modelConfig.ExtraBody) == 0 && len(modelConfig.ChatTemplateKwargs) == 0 && noFloor {
		return r.Body, nil
	}

	// Only apply size limit when we need to read/merge the body
	if maxBodySize > 0 {
		r.Body = http.MaxBytesReader(nil, r.Body, int64(maxBodySize))
	}

	var requestBody map[string]interface{}
	originalBodySize := 0
	if r.Body != nil {
		bodyBytes, err := io.ReadAll(r.Body)
		if err != nil {
			slog.Error("Failed to read request body", "request_id", requestID, "error", err)
			return nil, fmt.Errorf("failed to read request body: %w", err)
		}
		originalBodySize = len(bodyBytes)
		if len(bodyBytes) > 0 {
			if err := json.Unmarshal(bodyBytes, &requestBody); err != nil {
				slog.Error("Failed to parse request body as JSON", "request_id", requestID, "error", err, "body_size", len(bodyBytes))
				return nil, fmt.Errorf("invalid JSON in request body: %w", err)
			}
		} else {
			// Handle whitespace-only or empty body
			trimmed := strings.TrimSpace(string(bodyBytes))
			if len(trimmed) > 0 {
				slog.Error("Failed to parse request body as JSON", "request_id", requestID, "error", "whitespace-only body")
				return nil, fmt.Errorf("request body contains only whitespace")
			}
		}
	}

	if requestBody == nil {
		requestBody = make(map[string]interface{})
	}

	slog.Debug("Merging request body", "request_id", requestID, "original_size", originalBodySize, "has_body", len(modelConfig.Body) > 0, "has_extra_body", len(modelConfig.ExtraBody) > 0, "has_chat_template_kwargs", len(modelConfig.ChatTemplateKwargs) > 0)

	util.MergeMap(requestBody, modelConfig.Body, "")
	util.MergeMap(requestBody, modelConfig.ExtraBody, "extra_body")
	util.MergeMap(requestBody, modelConfig.ChatTemplateKwargs, "chat_template_kwargs")

	if endpoint != nil && endpoint.MaxTokensOverride > 0 {
		applyMaxTokensFloor(requestBody, endpoint.MaxTokensOverride, upstreamMaxLen, requestID)
	}

	bodyBytes, err := json.Marshal(requestBody)
	if err != nil {
		slog.Error("Failed to marshal request body", "request_id", requestID, "error", err)
		return nil, fmt.Errorf("failed to marshal request body: %w", err)
	}
	slog.Debug("Request body processed", "request_id", requestID, "original_size", originalBodySize, "processed_size", len(bodyBytes), "modified", originalBodySize != len(bodyBytes))
	return bytes.NewBuffer(bodyBytes), nil
}

func buildProxyRequest(r *http.Request, targetURL *url.URL, body io.Reader) (*http.Request, error) {
	// Carry the client's request context: when the client disconnects mid-stream,
	// the context is canceled and the transport tears down the backend connection,
	// so vLLM stops generating for a client that is no longer reading.
	proxyReq, err := http.NewRequestWithContext(r.Context(), r.Method, targetURL.String(), body)
	if err != nil {
		return nil, err
	}

	proxyReq.Host = targetURL.Host
	return proxyReq, nil
}

// currentMaxTokens returns the client-requested output token budget, checking
// both max_tokens and max_completion_tokens. Returns -1 when unset or invalid.
func currentMaxTokens(body map[string]interface{}) int64 {
	for _, key := range []string{"max_tokens", "max_completion_tokens"} {
		switch v := body[key].(type) {
		case float64:
			if v > 0 {
				return int64(v)
			}
		case int:
			if v > 0 {
				return int64(v)
			}
		case int64:
			if v > 0 {
				return int64(v)
			}
		}
	}
	return -1
}

// estimatePromptTokens conservatively estimates the prompt's token count from
// character counts (~3 chars/token, deliberately erring high) plus fixed
// allowances for image/audio parts, so the max_tokens floor never overflows
// the backend's context window.
func estimatePromptTokens(body map[string]interface{}) int64 {
	const overhead int64 = 128 // chat template wrapper, roles, special tokens
	total := overhead
	msgs, _ := body["messages"].([]interface{})
	for _, m := range msgs {
		msg, ok := m.(map[string]interface{})
		if !ok {
			continue
		}
		switch content := msg["content"].(type) {
		case string:
			total += int64(len(content)) / 3
		case []interface{}:
			for _, part := range content {
				p, ok := part.(map[string]interface{})
				if !ok {
					continue
				}
				if txt, ok := p["text"].(string); ok {
					total += int64(len(txt)) / 3
					continue
				}
				if _, isImg := p["image_url"]; isImg {
					total += 2000
					continue
				}
				if _, isAudio := p["input_audio"]; isAudio {
					total += 4000
					continue
				}
				encoded, err := json.Marshal(p)
				if err == nil {
					total += int64(len(encoded)) / 3
				}
			}
		}
		if tcs, ok := msg["tool_calls"].([]interface{}); ok {
			encoded, err := json.Marshal(tcs)
			if err == nil {
				total += int64(len(encoded)) / 3
			}
		}
	}
	if tools, ok := body["tools"].([]interface{}); ok {
		encoded, err := json.Marshal(tools)
		if err == nil {
			total += int64(len(encoded)) / 3
		}
	}
	return total
}

// applyMaxTokensFloor raises the request's output token budget to at least
// `floor` (clients like opencode hard-cap max_tokens at 32k, far below what
// modern backends allow), then clamps it so prompt + completion fit within
// the backend's max_model_len — vLLM rejects overflow with a 400 rather than
// clamping. Both max_tokens and max_completion_tokens are set so the floor
// holds regardless of which field the client used. A client value >= floor
// is respected and left untouched.
func applyMaxTokensFloor(body map[string]interface{}, floor int, upstreamMaxLen int64, requestID string) {
	if floor <= 0 {
		return
	}
	client := currentMaxTokens(body)
	if client >= int64(floor) {
		return
	}
	target := int64(floor)
	if upstreamMaxLen > 0 {
		est := estimatePromptTokens(body)
		budget := upstreamMaxLen - est - 512
		if budget < 1 {
			slog.Debug("max_tokens floor skipped: prompt fills context window",
				"request_id", requestID, "estimated_prompt_tokens", est,
				"upstream_max_model_len", upstreamMaxLen)
			return
		}
		if budget < target {
			target = budget
		}
	}
	body["max_tokens"] = int(target)
	body["max_completion_tokens"] = int(target)
	slog.Debug("Applied max_tokens floor",
		"request_id", requestID, "client_value", client, "floor", floor,
		"upstream_max_model_len", upstreamMaxLen, "applied", target)
}
