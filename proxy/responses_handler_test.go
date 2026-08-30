package proxy

import (
	"encoding/json"
	"testing"
)

func TestConvertResponsesToChat_SimpleString(t *testing.T) {
	responsesReq := map[string]interface{}{
		"model":            "deepseek",
		"input":            "Hello, world!",
		"instructions":     "Be helpful.",
		"max_output_tokens": float64(100),
		"temperature":      float64(0.5),
	}

	chatReq, err := convertResponsesToChat(responsesReq, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Check model
	if chatReq["model"] != "deepseek" {
		t.Errorf("expected model 'deepseek', got %v", chatReq["model"])
	}

	// Check max_tokens mapping
	if chatReq["max_tokens"] != float64(100) {
		t.Errorf("expected max_tokens 100, got %v (type: %T)", chatReq["max_tokens"], chatReq["max_tokens"])
	}

	// Check temperature
	if chatReq["temperature"] != float64(0.5) {
		t.Errorf("expected temperature 0.5, got %v", chatReq["temperature"])
	}

	// Check messages
	messages, ok := chatReq["messages"].([]map[string]interface{})
	if !ok {
		t.Fatalf("expected messages to be []map[string]interface{}, got %T", chatReq["messages"])
	}
	if len(messages) != 2 {
		t.Fatalf("expected 2 messages, got %d", len(messages))
	}

	// First message should be system (from instructions)
	if messages[0]["role"] != "system" {
		t.Errorf("expected first message role 'system', got %v", messages[0]["role"])
	}
	if messages[0]["content"] != "Be helpful." {
		t.Errorf("expected first message content 'Be helpful.', got %v", messages[0]["content"])
	}

	// Second message should be user (from input)
	if messages[1]["role"] != "user" {
		t.Errorf("expected second message role 'user', got %v", messages[1]["role"])
	}
	if messages[1]["content"] != "Hello, world!" {
		t.Errorf("expected second message content 'Hello, world!', got %v", messages[1]["content"])
	}
}

func TestConvertResponsesToChat_JSONSchema(t *testing.T) {
	schema := map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"name": map[string]interface{}{"type": "string"},
			"age":  map[string]interface{}{"type": "integer"},
		},
	}

	responsesReq := map[string]interface{}{
		"model": "deepseek",
		"input": "Extract a person",
		"text": map[string]interface{}{
			"format": map[string]interface{}{
				"type":        "json_schema",
				"json_schema": schema,
			},
		},
	}

	chatReq, err := convertResponsesToChat(responsesReq, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	rf, ok := chatReq["response_format"].(map[string]interface{})
	if !ok {
		t.Fatal("expected response_format in chat request")
	}
	if rf["type"] != "json_schema" {
		t.Errorf("expected response_format type 'json_schema', got %v", rf["type"])
	}
	if rf["json_schema"] == nil {
		t.Error("expected json_schema in response_format")
	}
}

func TestConvertResponsesToChat_InputArray(t *testing.T) {
	responsesReq := map[string]interface{}{
		"model": "deepseek",
		"input": []interface{}{
			map[string]interface{}{
				"role":    "user",
				"content": "Tell me about AI",
			},
			map[string]interface{}{
				"role":    "user",
				"content": "And also about ML",
			},
		},
	}

	chatReq, err := convertResponsesToChat(responsesReq, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	messages, ok := chatReq["messages"].([]map[string]interface{})
	if !ok {
		t.Fatalf("expected messages to be []map[string]interface{}, got %T", chatReq["messages"])
	}
	if len(messages) != 2 {
		t.Fatalf("expected 2 messages, got %d", len(messages))
	}
	if messages[0]["role"] != "user" {
		t.Errorf("expected role 'user', got %v", messages[0]["role"])
	}
}

func TestConvertResponsesToChat_MissingInput(t *testing.T) {
	responsesReq := map[string]interface{}{
		"model": "deepseek",
	}

	_, err := convertResponsesToChat(responsesReq, nil)
	if err == nil {
		t.Fatal("expected error for missing input")
	}
}

func TestConvertChatToResponses_Basic(t *testing.T) {
	chatResp := map[string]interface{}{
		"id": "chatcmpl-abc123",
		"choices": []interface{}{
			map[string]interface{}{
				"index":         0,
				"finish_reason": "stop",
				"message": map[string]interface{}{
					"role":    "assistant",
					"content": "Hello! How can I help you?",
				},
			},
		},
		"usage": map[string]interface{}{
			"prompt_tokens":     float64(10),
			"completion_tokens": float64(7),
			"total_tokens":      float64(17),
		},
	}

	resp := convertChatToResponses(chatResp, "deepseek")

	// Check object type
	if resp["object"] != "response" {
		t.Errorf("expected object 'response', got %v", resp["object"])
	}

	// Check output_text
	if resp["output_text"] != "Hello! How can I help you?" {
		t.Errorf("expected output_text 'Hello! How can I help you?', got %v", resp["output_text"])
	}

	// Check status
	if resp["status"] != "completed" {
		t.Errorf("expected status 'completed', got %v", resp["status"])
	}

	// Check model
	if resp["model"] != "deepseek" {
		t.Errorf("expected model 'deepseek', got %v", resp["model"])
	}

	// Check usage mapping
	usage, ok := resp["usage"].(map[string]interface{})
	if !ok {
		t.Fatal("expected usage in response")
	}
	if usage["input_tokens"] != float64(10) {
		t.Errorf("expected input_tokens 10, got %v (type: %T)", usage["input_tokens"], usage["input_tokens"])
	}
	if usage["output_tokens"] != float64(7) {
		t.Errorf("expected output_tokens 7, got %v", usage["output_tokens"])
	}
	if usage["total_tokens"] != float64(17) {
		t.Errorf("expected total_tokens 17, got %v", usage["total_tokens"])
	}

	// Check id format
	id, ok := resp["id"].(string)
	if !ok {
		t.Fatal("expected id string")
	}
	if len(id) < 5 || id[:4] != "resp" {
		t.Errorf("expected id starting with 'resp_', got %s", id)
	}
}

func TestConvertChatToResponses_Incomplete(t *testing.T) {
	chatResp := map[string]interface{}{
		"id": "chatcmpl-abc456",
		"choices": []interface{}{
			map[string]interface{}{
				"index":         0,
				"finish_reason": "length",
				"message": map[string]interface{}{
					"role":    "assistant",
					"content": "Partial response...",
				},
			},
		},
	}

	resp := convertChatToResponses(chatResp, "deepseek")

	if resp["status"] != "incomplete" {
		t.Errorf("expected status 'incomplete' for length finish_reason, got %v", resp["status"])
	}
}

func TestMapFinishReason(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"stop", "completed"},
		{"length", "incomplete"},
		{"content_filter", "incomplete"},
		{"tool_calls", "incomplete"},
		{"unknown", "completed"},
	}

	for _, tc := range tests {
		t.Run(tc.input, func(t *testing.T) {
			result := mapFinishReason(tc.input)
			if result != tc.expected {
				t.Errorf("mapFinishReason(%q) = %q, want %q", tc.input, result, tc.expected)
			}
		})
	}
}

func TestJSONRoundTrip(t *testing.T) {
	// Simulate a full round-trip: Responses API -> Chat -> Responses
	responsesReq := map[string]interface{}{
		"model":            "deepseek",
		"input":            "What is the capital of France?",
		"instructions":     "Answer concisely.",
		"max_output_tokens": 50,
	}

	chatReq, err := convertResponsesToChat(responsesReq, nil)
	if err != nil {
		t.Fatalf("conversion error: %v", err)
	}

	// Verify serialization
	chatJSON, err := json.Marshal(chatReq)
	if err != nil {
		t.Fatalf("marshal error: %v", err)
	}

	var chatUnmarshalled map[string]interface{}
	if err := json.Unmarshal(chatJSON, &chatUnmarshalled); err != nil {
		t.Fatalf("unmarshal error: %v", err)
	}

	// Verify messages survived serialization
	if _, ok := chatUnmarshalled["messages"]; !ok {
		t.Error("messages not found after JSON round-trip")
	}

	// Simulate a chat completion response
	chatResp := map[string]interface{}{
		"id": "chatcmpl-test",
		"choices": []interface{}{
			map[string]interface{}{
				"index":         0,
				"finish_reason": "stop",
				"message": map[string]interface{}{
					"role":    "assistant",
					"content": "Paris",
				},
			},
		},
		"usage": map[string]interface{}{
			"prompt_tokens":     15,
			"completion_tokens": 1,
			"total_tokens":      16,
		},
	}

	resp := convertChatToResponses(chatResp, "deepseek")

	respJSON, err := json.Marshal(resp)
	if err != nil {
		t.Fatalf("marshal error: %v", err)
	}

	var respUnmarshalled map[string]interface{}
	if err := json.Unmarshal(respJSON, &respUnmarshalled); err != nil {
		t.Fatalf("unmarshal error: %v", err)
	}

	if respUnmarshalled["output_text"] != "Paris" {
		t.Errorf("expected output_text 'Paris', got %v", respUnmarshalled["output_text"])
	}
}
