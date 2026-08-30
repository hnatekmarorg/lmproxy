package proxy

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hnatekmarorg/lmproxy/config"
)

// makeUpstreamTestServer returns an httptest server that advertises the given
// model IDs via /v1/models.
func makeUpstreamTestServer(t *testing.T, advertised ...string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"object":"list","data":[`))
			for i, m := range advertised {
				if i > 0 {
					w.Write([]byte(","))
				}
				w.Write([]byte(`{"id":"` + m + `","object":"model"}`))
			}
			w.Write([]byte(`]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestResolveProfileTarget_ReachableFirst(t *testing.T) {
	// Upstream 1 advertises upstream/a; upstream 2 advertises upstream/c.
	up1 := makeUpstreamTestServer(t, "upstream/a")
	up2 := makeUpstreamTestServer(t, "upstream/c")

	cfg := &config.Config{
		Endpoints: []config.Endpoint{
			{Host: up1.URL, Models: []config.ModelConfig{
				{ID: "model-a", Body: map[string]interface{}{"model": "upstream/a", "temperature": 0.7}},
			}},
			{Host: up2.URL, Models: []config.ModelConfig{
				{ID: "model-c", Body: map[string]interface{}{"model": "upstream/c", "temperature": 1.0}},
			}},
		},
		Profiles: []config.Profile{
			{ID: "thinking", Candidates: []string{"model-a", "model-c"},
				Body: map[string]interface{}{"temperature": 0.9}},
		},
	}
	p := NewProxy(cfg)
	profile := p.profileForID("thinking")
	if profile == nil {
		t.Fatal("profile not found")
	}

	targetURL, mc, ok := p.resolveProfileTarget(profile, "test")
	if !ok {
		t.Fatal("expected profile resolution to succeed")
	}
	if targetURL.Host != up1.URL[7:] {
		t.Errorf("expected route to up1 (%s), got %s", up1.URL, targetURL.String())
	}
	// Profile override should be applied: temperature 0.9 (not candidate's 0.7).
	if got, ok := mc.Body["temperature"].(float64); !ok || got != 0.9 {
		t.Errorf("expected profile overridden temperature 0.9, got %v", mc.Body["temperature"])
	}
	// Upstream model name must stay the candidate's.
	if got, _ := mc.Body["model"].(string); got != "upstream/a" {
		t.Errorf("expected upstream model 'upstream/a', got %q", got)
	}
}

func TestResolveProfileTarget_UnreachableFirst_FallsBackToReachable(t *testing.T) {
	// Upstream 1 is completely down (closed server). Upstream 2 advertises upstream/c.
	dead := httptest.NewServer(http.NotFoundHandler())
	dead.Close() // ensure it's dead

	up2 := makeUpstreamTestServer(t, "upstream/c")

	cfg := &config.Config{
		Endpoints: []config.Endpoint{
			{Host: dead.URL, Models: []config.ModelConfig{
				{ID: "model-a", Body: map[string]interface{}{"model": "upstream/a"}},
			}},
			{Host: up2.URL, Models: []config.ModelConfig{
				{ID: "model-c", Body: map[string]interface{}{"model": "upstream/c"}},
			}},
		},
		Profiles: []config.Profile{
			{ID: "gen", Candidates: []string{"model-a", "model-c"}},
		},
	}
	p := NewProxy(cfg)
	profile := p.profileForID("gen")

	targetURL, _, ok := p.resolveProfileTarget(profile, "test")
	if !ok {
		t.Fatal("expected profile resolution to succeed (fallback)")
	}
	if targetURL.Host != up2.URL[7:] {
		t.Errorf("expected fallback to up2 (%s), got %s", up2.URL, targetURL.String())
	}
}

func TestResolveProfileTarget_AllUnreachable_UsesFirstCandidate(t *testing.T) {
	dead := httptest.NewServer(http.NotFoundHandler())
	dead.Close()

	cfg := &config.Config{
		Endpoints: []config.Endpoint{
			{Host: dead.URL, Models: []config.ModelConfig{
				{ID: "model-a", Body: map[string]interface{}{"model": "upstream/a"}},
			}},
		},
		Profiles: []config.Profile{
			{ID: "gen", Candidates: []string{"model-a"}},
		},
	}
	p := NewProxy(cfg)
	profile := p.profileForID("gen")

	targetURL, _, ok := p.resolveProfileTarget(profile, "test")
	if !ok {
		t.Fatal("expected profile resolution to still route (first-candidate fallback)")
	}
	if targetURL.Host != dead.URL[7:] {
		t.Errorf("expected route to first candidate (%s), got %s", dead.URL, targetURL.String())
	}
}

func TestResolveProfileTarget_NoCandidatesResolved(t *testing.T) {
	dead := httptest.NewServer(http.NotFoundHandler())
	dead.Close()

	cfg := &config.Config{
		Endpoints: []config.Endpoint{
			{Host: dead.URL, Models: []config.ModelConfig{
				{ID: "model-a", Body: map[string]interface{}{"model": "upstream/a"}},
			}},
		},
		Profiles: []config.Profile{
			// Candidate references model that exists but isn't in endpoints slice?
			// This config is invalid by validation, but resolveProfileTarget should
			// not panic on a missing candidate.
			{ID: "gen", Candidates: []string{"missing"}},
		},
	}
	p := NewProxy(cfg)
	profile := p.profileForID("gen")

	targetURL, _, ok := p.resolveProfileTarget(profile, "test")
	if ok || targetURL != nil {
		t.Fatalf("expected failure for missing candidate, got ok=%v target=%v", ok, targetURL)
	}
}
