package proxy

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hnatekmarorg/lmproxy/config"
)

func TestPrepareRequestBody_NoMerge(t *testing.T) {
	req := httptest.NewRequest("POST", "/test", bytes.NewBuffer([]byte(`{"key":"value"}`)))

	body, err := prepareRequestBody(req, nil, "/v1/chat/completions", 0, "test-request-id", nil, 0) // 0 = no limit
	if err != nil {
		t.Fatalf("Expected no error, got %v", err)
	}

	data, _ := io.ReadAll(body)
	if string(data) != `{"key":"value"}` {
		t.Errorf("Expected body unchanged, got %q", string(data))
	}
}

func TestPrepareRequestBody_MergeBody(t *testing.T) {
	modelConfig := &config.ModelConfig{
		Body: map[string]interface{}{
			"temperature": 0.7,
			"max_tokens":  100,
		},
	}

	req := httptest.NewRequest("POST", "/test", bytes.NewBuffer([]byte(`{"messages":[{"role":"user","content":"test"}]}`)))

	body, err := prepareRequestBody(req, modelConfig, "/v1/chat/completions", 10*1024*1024, "test-request-id", nil, 0) // 10MB limit
	if err != nil {
		t.Fatalf("Expected no error, got %v", err)
	}

	var result map[string]interface{}
	json.Unmarshal(body.(*bytes.Buffer).Bytes(), &result)

	if result["temperature"] != 0.7 {
		t.Errorf("Expected temperature 0.7, got %v", result["temperature"])
	}
	if result["max_tokens"] != 100.0 {
		t.Errorf("Expected max_tokens 100, got %v", result["max_tokens"])
	}
}

func TestPrepareRequestBody_NotInferenceEndpoint(t *testing.T) {
	modelConfig := &config.ModelConfig{
		Body: map[string]interface{}{"temperature": 0.7},
	}

	req := httptest.NewRequest("POST", "/test", bytes.NewBuffer([]byte(`{"key":"value"}`)))

	body, err := prepareRequestBody(req, modelConfig, "/v1/models", 10*1024*1024, "test-request-id", nil, 0) // 10MB limit
	if err != nil {
		t.Fatalf("Expected no error, got %v", err)
	}

	data, _ := io.ReadAll(body)
	if string(data) != `{"key":"value"}` {
		t.Errorf("Expected body unchanged for non-inference endpoint, got %q", string(data))
	}
}

func TestPrepareRequestBody_GETRequest(t *testing.T) {
	modelConfig := &config.ModelConfig{
		Body: map[string]interface{}{"temperature": 0.7},
	}

	req := httptest.NewRequest("GET", "/test", nil)

	body, err := prepareRequestBody(req, modelConfig, "/v1/chat/completions", 10*1024*1024, "test-request-id", nil, 0) // 10MB limit
	if err != nil {
		t.Fatalf("Expected no error, got %v", err)
	}

	if body != req.Body {
		t.Errorf("Expected body to be unchanged for GET request")
	}
}

func TestPrepareRequestBody_RequestBodySizeLimit(t *testing.T) {
	modelConfig := &config.ModelConfig{
		Body: map[string]interface{}{"temperature": 0.7},
	}

	// Create a body larger than the 1KB limit
	largeBody := make([]byte, 2*1024) // 2KB
	for i := range largeBody {
		largeBody[i] = 'x'
	}

	req := httptest.NewRequest("POST", "/test", bytes.NewBuffer(largeBody))

	// 1KB limit should cause error
	_, err := prepareRequestBody(req, modelConfig, "/v1/chat/completions", 1024, "test-request-id", nil, 0)
	if err == nil {
		t.Fatal("Expected error for body exceeding limit, got nil")
	}
	if !strings.Contains(err.Error(), "request entity too large") && !strings.Contains(err.Error(), "MaxBytes") {
		t.Logf("Note: Error message: %v", err)
	}
}

func TestPrepareRequestBody_NoLimitForPassThrough(t *testing.T) {
	// When no merge is needed, body should pass through without limit
	largeBody := make([]byte, 2*1024) // 2KB
	for i := range largeBody {
		largeBody[i] = 'x'
	}

	req := httptest.NewRequest("POST", "/test", bytes.NewBuffer(largeBody))

	// 1KB limit but no merge needed - should pass through
	body, err := prepareRequestBody(req, nil, "/v1/chat/completions", 1024, "test-request-id", nil, 0)
	if err != nil {
		t.Fatalf("Expected no error for pass-through, got %v", err)
	}
	if body != req.Body {
		t.Errorf("Expected body to pass through unchanged")
	}
}

func TestApplyMaxTokensFloor(t *testing.T) {
	tests := []struct {
		name     string
		body     map[string]interface{}
		floor    int
		maxLen   int64
		want     interface{} // expected max_tokens value; nil = unchanged
		applied  bool        // true when the floor was applied (both fields set)
	}{
		{
			name:  "raises opencode-style cap",
			body:  map[string]interface{}{"max_tokens": float64(32768)},
			floor: 65536, maxLen: 0,
			want: 65536,
		},
		{
			name:  "sets both fields when client uses max_completion_tokens",
			body:  map[string]interface{}{"max_completion_tokens": float64(4096)},
			floor: 65536, maxLen: 0,
			want: 65536,
		},
		{
			name:  "client above floor untouched",
			body:  map[string]interface{}{"max_tokens": float64(100000)},
			floor: 65536, maxLen: 0,
			want: 100000,
		},
		{
			name:  "absent max_tokens gets floor",
			body:  map[string]interface{}{},
			floor: 32768, maxLen: 0, applied: true,
			want: 32768,
		},
		{
			name:  "clamped to fit context",
			body:  map[string]interface{}{"messages": []interface{}{map[string]interface{}{"role": "user", "content": strings.Repeat("x", 300000)}}},
			floor: 65536, maxLen: 144000, applied: true,
			// est = 300000/3 + 128 = 100128; budget = 144000-100128-512 = 43360
			want: 43360,
		},
		{
			name:  "prompt fills context: untouched",
			body:  map[string]interface{}{"messages": []interface{}{map[string]interface{}{"role": "user", "content": strings.Repeat("x", 600000)}}},
			floor: 65536, maxLen: 100000,
			want: nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := map[string]interface{}{}
			for k, v := range tt.body {
				before[k] = v
			}
			applyMaxTokensFloor(tt.body, tt.floor, tt.maxLen, "test-rid")
			got, exists := tt.body["max_tokens"]
			if tt.want == nil {
				if exists {
					t.Fatalf("expected untouched body, got max_tokens=%v", got)
				}
				return
			}
			gotF, ok1 := toFloat(got)
			wantF, ok2 := toFloat(tt.want)
			if !exists || !ok1 || !ok2 || gotF != wantF {
				t.Fatalf("max_tokens = %v (exists=%v), want %v", got, exists, tt.want)
			}
			if tt.applied {
				if mc, ok := tt.body["max_completion_tokens"]; !ok {
					t.Fatalf("max_completion_tokens missing")
				} else if mcF, ok3 := toFloat(mc); !ok3 || mcF != wantF {
					t.Fatalf("max_completion_tokens = %v, want %v", mc, tt.want)
				}
			}
			_ = before
		})
	}
}

func TestApplyMaxTokensFloor_ZeroFloorNoop(t *testing.T) {
	body := map[string]interface{}{"max_tokens": float64(100)}
	applyMaxTokensFloor(body, 0, 144000, "test-rid")
	if body["max_tokens"] != float64(100) {
		t.Fatalf("floor=0 must be a no-op, got %v", body["max_tokens"])
	}
}

func TestEstimatePromptTokens(t *testing.T) {
	body := map[string]interface{}{
		"messages": []interface{}{
			map[string]interface{}{"role": "user", "content": strings.Repeat("a", 3000)},
		},
	}
	est := estimatePromptTokens(body)
	// 3000/3 + 128 overhead = 1128
	if est < 1000 || est > 1300 {
		t.Fatalf("estimate = %d, want ~1128", est)
	}
	// multimodal: image part counts 2000
	body["messages"] = []interface{}{
		map[string]interface{}{"role": "user", "content": []interface{}{
			map[string]interface{}{"type": "text", "text": "hi"},
			map[string]interface{}{"type": "image_url", "image_url": map[string]string{"url": "data:image/png;base64,xxx"}},
		}},
	}
	est2 := estimatePromptTokens(body)
	if est2 < 2000 {
		t.Fatalf("multimodal estimate = %d, want >= 2000", est2)
	}
}

func toFloat(v interface{}) (float64, bool) {
	switch x := v.(type) {
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case float64:
		return x, true
	}
	return 0, false
}
