package proxy

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hnatekmarorg/lmproxy/config"
)

// TestHandlerPropagatesClientCancellation pins the disconnect contract: when
// the client aborts mid-stream, the backend must observe its request context
// being canceled. Before the fix, lmproxy built the upstream request without
// the client's context, so an aborted client left vLLM generating for a
// nobody — the orphaned generation wasted GPU time and lengthened the queue
// for the very retry that triggered the abort.
//
// The keepalive interval is shortened because a fully silent server-side
// stream only surfaces the dead client connection on the next keepalive
// write (or the next real chunk); the tick bounds the worst-case teardown
// latency to one interval.
func TestHandlerPropagatesClientCancellation(t *testing.T) {
	old := sseKeepaliveInterval
	sseKeepaliveInterval = 50 * time.Millisecond
	defer func() { sseKeepaliveInterval = old }()

	backendSawCancel := make(chan struct{})

	// Backend streams headers, then blocks until ITS context is canceled.
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		close(backendSawCancel)
	}))
	defer backend.Close()

	cfg := &config.Config{
		Server: config.HTTPConfig{
			MaxRequestBodySize: 1 << 20,
		},
		Endpoints: []config.Endpoint{
			{
				Host:   backend.URL,
				Models: []config.ModelConfig{{ID: "test-model"}},
			},
		},
	}
	p := NewProxy(cfg)

	psrv := httptest.NewServer(http.HandlerFunc(p.Handler))
	defer psrv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, psrv.URL+"/v1/chat/completions",
		strings.NewReader(`{"model":"test-model","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatalf("failed to build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := psrv.Client().Do(req)
	if err != nil {
		t.Fatalf("request failed before streaming: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 from backend, got %d", resp.StatusCode)
	}

	// Client aborts mid-stream.
	cancel()

	select {
	case <-backendSawCancel:
		// Backend observed the disconnect through the propagated context.
	case <-time.After(5 * time.Second):
		t.Fatal("backend did not observe client cancellation within 5s — context is not propagated to the upstream request")
	}
}

// TestSSEKeepaliveSentDuringSilence guards the keepalive behavior: while the
// client is alive but the backend is silent, phantom chunks must still be
// emitted (they reset the AI SDK watchdog on the client side).
func TestSSEKeepaliveSentDuringSilence(t *testing.T) {
	old := sseKeepaliveInterval
	sseKeepaliveInterval = 20 * time.Millisecond
	defer func() { sseKeepaliveInterval = old }()

	pr, pw := io.Pipe()
	defer pw.Close()

	// Backend silence for 300ms, then one real chunk.
	go func() {
		time.Sleep(300 * time.Millisecond)
		pw.Write([]byte("data: {\"id\":\"real\",\"object\":\"chat.completion.chunk\"}\n\n"))
		pw.Close()
	}()

	rec := httptest.NewRecorder()
	streamSSE(context.Background(), rec, pr, "test-request-id", time.Now())

	body := rec.Body.String()
	ka := strings.Index(body, `"model":"keepalive"`)
	real := strings.Index(body, `"id":"real"`)
	if ka == -1 {
		t.Fatalf("expected a keepalive phantom chunk during backend silence, body: %q", body)
	}
	if real == -1 {
		t.Fatalf("expected the real chunk to be forwarded, body: %q", body)
	}
	if ka > real {
		t.Fatalf("keepalive chunk arrived after the real chunk; keepalive did not fire during silence")
	}
}
