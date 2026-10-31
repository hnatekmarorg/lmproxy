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
	"time"

	"github.com/google/uuid"
	"github.com/hnatekmarorg/lmproxy/config"
	"github.com/hnatekmarorg/lmproxy/util"
)

// responsesHandler handles the OpenAI Responses API (/v1/responses) by converting
// requests to the Chat Completions format, forwarding to the backend, and
// converting the response back to Responses API format.
//
// The Responses API uses:
//
//	POST /v1/responses
//	{"model": "...", "input": "...", "instructions": "...", "max_output_tokens": N, ...}
//
// This is converted to:
//
//	POST /v1/chat/completions
//	{"model": "...", "messages": [...], "max_tokens": N, ...}
func (p *Proxy) responsesHandler(w http.ResponseWriter, r *http.Request, requestID string, startTime time.Time) {
	// Parse the Responses API request body
	bodyBytes, err := io.ReadAll(io.LimitReader(r.Body, int64(p.maxRequestBodySize)))
	if err != nil {
		slog.Error("Failed to read request body", "request_id", requestID, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "Internal server error")
		return
	}
	defer r.Body.Close()

	if len(bodyBytes) == 0 {
		writeJSONError(w, http.StatusBadRequest, "Request body is required")
		return
	}

	var responsesReq map[string]interface{}
	if err := json.Unmarshal(bodyBytes, &responsesReq); err != nil {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("Invalid JSON: %s", err.Error()))
		return
	}

	// Try path-based routing first, then fall back to body-based model ID routing
	var modelConfig *config.ModelConfig
	var targetURL *url.URL
	var modelID string

	_, mc, tu := p.resolveTargetURL(r.URL, requestID)
	if tu != nil {
		// Path-based routing succeeded
		modelConfig = mc
		targetURL = tu
		// If the body has a model field, use it; otherwise use path-routed model ID
		if m, ok := responsesReq["model"].(string); ok && m != "" {
			modelID = m
		} else if mc != nil {
			modelID = mc.ID
		}
	} else {
		// Fall back to body-based routing by model ID
		modelID, _ = responsesReq["model"].(string)
		if modelID == "" {
			writeJSONError(w, http.StatusBadRequest, "model is required")
			return
		}
		_, mc, tu = p.resolveTargetByModelIDRaw(modelID, requestID)
		if tu == nil {
			writeJSONError(w, http.StatusNotFound, fmt.Sprintf("Model %q not found", modelID))
			return
		}
		modelConfig = mc
		targetURL = tu
	}

	// Convert Responses API request to Chat Completions format
	chatReq, err := convertResponsesToChat(responsesReq, modelConfig)
	if err != nil {
		slog.Error("Failed to convert Responses API request", "request_id", requestID, "error", err)
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("Request conversion error: %s", err.Error()))
		return
	}

	// Set the target path to /v1/chat/completions
	targetURL.Path = "/v1/chat/completions"
	targetURL.RawQuery = r.URL.RawQuery

	// Merge config body defaults with the converted request
	mergedBody := make(map[string]interface{})
	for k, v := range chatReq {
		mergedBody[k] = v
	}
	util.MergeMap(mergedBody, modelConfig.Body, "")
	util.MergeMap(mergedBody, modelConfig.ExtraBody, "extra_body")

	chatBodyBytes, err := json.Marshal(mergedBody)
	if err != nil {
		slog.Error("Failed to marshal chat request", "request_id", requestID, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	slog.Debug("Forwarding Responses API request as Chat Completions",
		"request_id", requestID, "model", modelID, "target", targetURL.String())

	// Build and forward the request. The client's context is carried so a
	// disconnect aborts the upstream call instead of leaving it running.
	proxyReq, err := http.NewRequestWithContext(r.Context(), "POST", targetURL.String(), bytes.NewBuffer(chatBodyBytes))
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, "Bad Gateway")
		return
	}
	proxyReq.Host = targetURL.Host

	// Copy relevant headers (content-type, authorization, etc.)
	copyHeadersForResponses(proxyReq.Header, r.Header)

	resp, err := p.client.Do(proxyReq)
	if err != nil {
		slog.Error("Backend request failed", "request_id", requestID, "error", err)
		writeJSONError(w, http.StatusBadGateway, fmt.Sprintf("Backend error: %s", err.Error()))
		return
	}
	defer resp.Body.Close()

	// Read the chat completion response
	respBodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		slog.Error("Failed to read backend response", "request_id", requestID, "error", err)
		writeJSONError(w, http.StatusBadGateway, "Bad Gateway")
		return
	}

	if resp.StatusCode != http.StatusOK {
		// Forward error responses as-is
		copyHeaders(w.Header(), resp.Header)
		w.WriteHeader(resp.StatusCode)
		w.Write(respBodyBytes)
		return
	}

	// Parse the chat completion response
	var chatResp map[string]interface{}
	if err := json.Unmarshal(respBodyBytes, &chatResp); err != nil {
		slog.Error("Failed to parse chat completion response", "request_id", requestID, "error", err)
		writeJSONError(w, http.StatusBadGateway, "Invalid backend response")
		return
	}

	// Convert to Responses API format
	responsesResp := convertChatToResponses(chatResp, modelID)

	// Check if streaming was requested in the Responses API request
	if isStreaming, _ := responsesReq["stream"].(bool); isStreaming {
		writeJSONError(w, http.StatusBadRequest, "Streaming via Responses API is not yet supported by this proxy")
		return
	}

	// Write the response
	responseJSON, err := json.Marshal(responsesResp)
	if err != nil {
		slog.Error("Failed to marshal Responses API response", "request_id", requestID, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	w.Write(responseJSON)

	slog.Info("Responses API request completed", "request_id", requestID, "model", modelID,
		"status", http.StatusOK, "duration_ms", time.Since(startTime).Milliseconds())
}

// resolveTargetByModelIDRaw finds the endpoint and model config for a given model ID,
// returning the target URL. Similar to resolveTargetByModelID but takes a model ID string.
// It resolves generic profiles to their first reachable candidate.
func (p *Proxy) resolveTargetByModelIDRaw(modelID, requestID string) (*config.Endpoint, *config.ModelConfig, *url.URL) {
	// Profiles take priority: the requested ID may be a generic profile.
	if profile := p.profileForID(modelID); profile != nil {
		targetURL, modelConfig, ok := p.resolveProfileTarget(profile, requestID)
		if ok {
			slog.Debug("Route resolved by profile (Responses API)", "request_id", requestID,
				"profile", modelID, "endpoint", targetURL.String())
			return nil, modelConfig, targetURL
		}
		slog.Warn("Profile has no usable candidate (Responses API)", "request_id", requestID, "profile", modelID)
		return nil, nil, nil
	}

	for i := range p.endpoints {
		endpoint := &p.endpoints[i]
		for j := range endpoint.Models {
			if endpoint.Models[j].ID == modelID {
				targetURL, err := url.Parse(endpoint.Host)
				if err != nil {
					slog.Error("Invalid endpoint URL", "request_id", requestID, "host", endpoint.Host, "error", err)
					return nil, nil, nil
				}
				slog.Debug("Route resolved by model ID (Responses API)", "request_id", requestID,
					"model", modelID, "endpoint", endpoint.Host)
				return endpoint, &endpoint.Models[j], targetURL
			}
		}
	}
	return nil, nil, nil
}

// convertResponsesToChat converts an OpenAI Responses API request to Chat Completions format.
func convertResponsesToChat(responsesReq map[string]interface{}, modelConfig *config.ModelConfig) (map[string]interface{}, error) {
	chatReq := make(map[string]interface{})

	// Copy model field
	if model, ok := responsesReq["model"]; ok {
		chatReq["model"] = model
	}

	// Build messages array from input + instructions
	var messages []map[string]interface{}

	// If instructions are provided, add as system message
	if instructions, ok := responsesReq["instructions"].(string); ok && instructions != "" {
		messages = append(messages, map[string]interface{}{
			"role":    "system",
			"content": instructions,
		})
	}

	// Convert input to messages
	input, hasInput := responsesReq["input"]
	if !hasInput {
		return nil, fmt.Errorf("input is required")
	}

	switch v := input.(type) {
	case string:
		// Simple string input -> user message
		messages = append(messages, map[string]interface{}{
			"role":    "user",
			"content": v,
		})
	case []interface{}:
		// Array of input items (can be messages or content parts)
		for _, item := range v {
			switch itemMap := item.(type) {
			case map[string]interface{}:
				// Could be a message object with role/content
				if role, ok := itemMap["role"].(string); ok {
					msg := map[string]interface{}{
						"role":    role,
						"content": itemMap["content"],
					}
					messages = append(messages, msg)
				} else {
					// Treat as a single user message with the map as content
					messages = append(messages, map[string]interface{}{
						"role":    "user",
						"content": itemMap,
					})
				}
			default:
				messages = append(messages, map[string]interface{}{
					"role":    "user",
					"content": fmt.Sprintf("%v", item),
				})
			}
		}
	default:
		// Fallback: convert to string and use as user message
		messages = append(messages, map[string]interface{}{
			"role":    "user",
			"content": fmt.Sprintf("%v", input),
		})
	}

	chatReq["messages"] = messages

	// Map parameters
	if maxTokens, ok := responsesReq["max_output_tokens"]; ok {
		chatReq["max_tokens"] = maxTokens
	}
	if temperature, ok := responsesReq["temperature"]; ok {
		chatReq["temperature"] = temperature
	}
	if topP, ok := responsesReq["top_p"]; ok {
		chatReq["top_p"] = topP
	}
	if stop, ok := responsesReq["stop"]; ok {
		chatReq["stop"] = stop
	}
	if metadata, ok := responsesReq["metadata"]; ok {
		chatReq["metadata"] = metadata
	}
	if store, ok := responsesReq["store"]; ok {
		chatReq["store"] = store
	}

	// Handle text.format -> response_format conversion
	if text, ok := responsesReq["text"].(map[string]interface{}); ok {
		if format, ok := text["format"].(map[string]interface{}); ok {
			formatType, _ := format["type"].(string)
			switch formatType {
			case "json_schema":
				if schema, ok := format["json_schema"]; ok {
					// The Responses API nests the schema differently
					chatReq["response_format"] = map[string]interface{}{
						"type":        "json_schema",
						"json_schema": schema,
					}
				}
			case "json_object":
				chatReq["response_format"] = map[string]interface{}{
					"type": "json_object",
				}
			case "text":
				// No response_format needed (default)
			}
		}
	}

	// Handle tool definitions and other advanced features
	if tools, ok := responsesReq["tools"]; ok {
		chatReq["tools"] = tools
	}
	if toolChoice, ok := responsesReq["tool_choice"]; ok {
		chatReq["tool_choice"] = toolChoice
	}

	return chatReq, nil
}

// convertChatToResponses converts a Chat Completions response to Responses API format.
func convertChatToResponses(chatResp map[string]interface{}, modelID string) map[string]interface{} {
	resp := make(map[string]interface{})

	// Generate a responses-style ID
	shortID := uuid.New().String()[:12]
	resp["id"] = fmt.Sprintf("resp_%s", shortID)
	resp["object"] = "response"
	resp["created"] = time.Now().Unix()
	resp["model"] = modelID

	// Extract the output text from chat completion choices
	if choices, ok := chatResp["choices"].([]interface{}); ok && len(choices) > 0 {
		if firstChoice, ok := choices[0].(map[string]interface{}); ok {
			if message, ok := firstChoice["message"].(map[string]interface{}); ok {
				if content, ok := message["content"].(string); ok {
					resp["output_text"] = content
				}
			}

			// Extract finish_reason
			if finishReason, ok := firstChoice["finish_reason"]; ok {
				resp["status"] = mapFinishReason(finishReason.(string))
			}
		}
	}

	// Default status
	if _, ok := resp["status"]; !ok {
		resp["status"] = "completed"
	}

	// Convert usage: prompt_tokens -> input_tokens, completion_tokens -> output_tokens
	if usage, ok := chatResp["usage"].(map[string]interface{}); ok {
		newUsage := make(map[string]interface{})
		if pt, ok := usage["prompt_tokens"]; ok {
			newUsage["input_tokens"] = pt
		}
		if ct, ok := usage["completion_tokens"]; ok {
			newUsage["output_tokens"] = ct
		}
		if tt, ok := usage["total_tokens"]; ok {
			newUsage["total_tokens"] = tt
		}
		if len(newUsage) > 0 {
			resp["usage"] = newUsage
		}
	}

	return resp
}

// mapFinishReason converts a Chat Completions finish_reason to Responses API status.
func mapFinishReason(reason string) string {
	switch reason {
	case "stop":
		return "completed"
	case "length":
		return "incomplete"
	case "content_filter":
		return "incomplete"
	case "tool_calls":
		return "incomplete"
	default:
		return "completed"
	}
}

// copyHeadersForResponses copies headers for the Responses API proxy request.
func copyHeadersForResponses(dst, src http.Header) {
	for key, values := range src {
		// Skip host and content-length as they're set automatically
		lower := strings.ToLower(key)
		if lower == "host" || lower == "content-length" {
			continue
		}
		for _, v := range values {
			dst.Add(key, v)
		}
	}
}

// writeJSONError writes a JSON error response.
func writeJSONError(w http.ResponseWriter, statusCode int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(statusCode)
	errResp := map[string]interface{}{
		"error": map[string]interface{}{
			"code":    statusCode,
			"message": message,
		},
	}
	json.NewEncoder(w).Encode(errResp)
}
