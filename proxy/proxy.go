package proxy

import (
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/hnatekmarorg/lmproxy/config"
)

type Proxy struct {
	endpoints          []config.Endpoint
	topLevelModels     []config.ModelConfig
	profiles           []config.Profile
	client             *http.Client
	maxRequestBodySize int
	timeout            time.Duration
	reachableOnly      bool

	reachMu     sync.Mutex
	reachCache  map[string][]upstreamModel // host -> upstream models
	reachExpiry time.Time
	reachTTL    time.Duration
}

func NewProxy(cfg *config.Config) *Proxy {
	timeout := time.Duration(cfg.Server.Timeout) * time.Second

	// Use Transport with separate timeouts for connection vs. body read
	// This allows long-running SSE streams while still timing out slow connections
	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   100, // Increase for many concurrent streams
		IdleConnTimeout:       0,   // Disable idle timeout - breaks long streams
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: timeout, // Timeout for getting response headers only
		ExpectContinueTimeout: 1 * time.Second,
		// Disable compression to pass through backend responses as-is
		DisableCompression: true,
	}

	// Create client with transport - no overall timeout to allow long streams
	// The ResponseHeaderTimeout in transport handles initial connection timeout
	client := &http.Client{
		Transport: transport,
	}

	reachableOnly := false
	if cfg.Server.ReachableOnly != nil {
		reachableOnly = *cfg.Server.ReachableOnly
	}

	return &Proxy{
		endpoints:          cfg.Endpoints,
		topLevelModels:     cfg.Models,
		profiles:           cfg.Profiles,
		client:             client,
		maxRequestBodySize: cfg.Server.MaxRequestBodySize,
		timeout:            timeout,
		reachableOnly:      reachableOnly,
		reachCache:         make(map[string][]upstreamModel),
		reachTTL:           15 * time.Second,
	}
}

// cachedUpstreams returns the per-host upstream model list, querying backends
// at most once per TTL. Used for profile resolution so we don't hammer every
// upstream on each request.
func (p *Proxy) cachedUpstreams() map[string][]upstreamModel {
	p.reachMu.Lock()
	defer p.reachMu.Unlock()
	if time.Now().Before(p.reachExpiry) && len(p.reachCache) > 0 {
		return p.reachCache
	}
	fresh := p.queryAllUpstreams()
	if len(fresh) > 0 {
		p.reachCache = fresh
		p.reachExpiry = time.Now().Add(p.reachTTL)
	}
	return p.reachCache
}

// resolveProfileTarget resolves a profile ID to the first reachable candidate
// and returns the target URL, the (possibly overridden) model config, and a
// flag indicating success. If no candidate is reachable, the first candidate
// is used as a fallback so requests still route.
func (p *Proxy) resolveProfileTarget(profile *config.Profile, requestID string) (*url.URL, *config.ModelConfig, bool) {
	reachable := p.cachedUpstreams()

	for _, candID := range profile.Candidates {
		endpoint, model := p.findModelByID(candID)
		if endpoint == nil || model == nil {
			slog.Warn("Profile candidate not found", "request_id", requestID, "profile", profile.ID, "candidate", candID)
			continue
		}
		// Check reachability: model's upstream name must be present on its host.
		if p.modelReachable(model, endpoint.Host, reachable) {
			target, err := url.Parse(endpoint.Host)
			if err != nil {
				slog.Error("Invalid endpoint URL", "request_id", requestID, "host", endpoint.Host, "error", err)
				continue
			}
			merged := p.applyProfileOverrides(model, profile)
			slog.Debug("Profile resolved to reachable candidate", "request_id", requestID, "profile", profile.ID, "candidate", candID, "endpoint", endpoint.Host)
			return target, merged, true
		}
		slog.Debug("Profile candidate not reachable", "request_id", requestID, "profile", profile.ID, "candidate", candID, "endpoint", endpoint.Host)
	}

	// Fallback: first candidate even if not verified reachable.
	if len(profile.Candidates) > 0 {
		candID := profile.Candidates[0]
		endpoint, model := p.findModelByID(candID)
		if endpoint != nil && model != nil {
			target, err := url.Parse(endpoint.Host)
			if err == nil {
				merged := p.applyProfileOverrides(model, profile)
				slog.Warn("Profile: no reachable candidate, falling back to first",
					"request_id", requestID, "profile", profile.ID, "candidate", candID)
				return target, merged, true
			}
		}
	}
	return nil, nil, false
}

// modelReachable reports whether the candidate's upstream model name is
// advertised by its host. It checks Body["model"] first, then the model ID.
func (p *Proxy) modelReachable(model *config.ModelConfig, host string, reachable map[string][]upstreamModel) bool {
	models := reachable[host]
	var upstreamName string
	if model.Body != nil {
		if m, ok := model.Body["model"].(string); ok {
			upstreamName = m
		}
	}
	for _, um := range models {
		if upstreamName != "" && um.ID == upstreamName {
			return true
		}
		if um.ID == model.ID {
			return true
		}
	}
	return false
}

// applyProfileOverrides returns a copy of the candidate ModelConfig with
// profile-level body/extra_body/chat_template_kwargs merged over it.
func (p *Proxy) applyProfileOverrides(model *config.ModelConfig, profile *config.Profile) *config.ModelConfig {
	merged := *model // shallow copy
	merged.Body = p.mergeMapCopy(model.Body, profile.Body)
	merged.ExtraBody = p.mergeMapCopy(model.ExtraBody, profile.ExtraBody)
	merged.ChatTemplateKwargs = p.mergeMapCopy(model.ChatTemplateKwargs, profile.ChatTemplateKwargs)
	return &merged
}

func (p *Proxy) mergeMapCopy(base, over map[string]interface{}) map[string]interface{} {
	if len(base) == 0 && len(over) == 0 {
		return nil
	}
	out := make(map[string]interface{})
	for k, v := range base {
		out[k] = v
	}
	for k, v := range over {
		out[k] = v
	}
	return out
}

func (p *Proxy) Handler(w http.ResponseWriter, r *http.Request) {
	requestID := generateRequestID()
	startTime := time.Now()

	slog.Info("Request received", "request_id", requestID, "method", r.Method, "path", r.URL.Path, "remote_addr", r.RemoteAddr)

	// Handle /v1/models endpoint
	if r.URL.Path == "/v1/models" || r.URL.Path == "/v1/models/" {
		p.handleListModels(w, r)
		slog.Info("Request completed", "request_id", requestID, "status", http.StatusOK, "duration_ms", time.Since(startTime).Milliseconds())
		return
	}

	// Handle /v1/responses endpoint (Responses API)
	// This uses body-based routing by model ID
	if strings.HasSuffix(r.URL.Path, "/v1/responses") || r.URL.Path == "/v1/responses" {
		p.responsesHandler(w, r, requestID, startTime)
		return
	}

	endpointCfg, modelConfig, targetURL := p.resolveTargetURL(r.URL, requestID)
	if targetURL == nil {
		// Try body-based routing by model ID
		targetURL, modelConfig = p.resolveTargetByModelID(r, requestID)
		if targetURL != nil && modelConfig != nil {
			endpointCfg, _ = p.findModelByID(modelConfig.ID)
		}
	}
	if targetURL == nil {
		http.Error(w, "Not Found", http.StatusNotFound)
		slog.Info("Request completed", "request_id", requestID, "status", http.StatusNotFound, "duration_ms", time.Since(startTime).Milliseconds(), "response_size", 0)
		return
	}

	targetPath := p.computeTargetPath(r.URL.Path, modelConfig)
	targetURL.Path = targetPath
	targetURL.RawQuery = r.URL.RawQuery

	slog.Debug("Forwarding request to backend", "request_id", requestID, "target_url", targetURL.String(), "method", r.Method)

	var upstreamMaxLen int64
	if endpointCfg != nil && endpointCfg.MaxTokensOverride > 0 && modelConfig != nil {
		served, _ := modelConfig.Body["model"].(string)
		if served == "" {
			served = modelConfig.ID
		}
		for _, um := range p.cachedUpstreams()[endpointCfg.Host] {
			if um.ID == served && um.MaxModelLen > 0 {
				upstreamMaxLen = um.MaxModelLen
				break
			}
		}
	}

	body, err := prepareRequestBody(r, modelConfig, targetPath, p.maxRequestBodySize, requestID, endpointCfg, upstreamMaxLen)
	if err != nil {
		// Check for JSON parsing errors (syntax errors, not "invalid JSON" string)
		status := http.StatusInternalServerError
		if strings.Contains(err.Error(), "invalid character") || strings.Contains(err.Error(), "json:") {
			status = http.StatusBadRequest
		}
		http.Error(w, err.Error(), status)
		slog.Info("Request completed", "request_id", requestID, "status", status, "duration_ms", time.Since(startTime).Milliseconds(), "response_size", 0, "error", err.Error())
		return
	}

	proxyReq, err := buildProxyRequest(r, targetURL, body)
	if err != nil {
		http.Error(w, "Bad Gateway", http.StatusBadGateway)
		slog.Info("Request completed", "request_id", requestID, "status", http.StatusBadGateway, "duration_ms", time.Since(startTime).Milliseconds(), "response_size", 0, "error", err.Error())
		return
	}

	copyHeaders(proxyReq.Header, r.Header)

	resp, err := p.client.Do(proxyReq)
	if err != nil {
		http.Error(w, "Bad Gateway", http.StatusBadGateway)
		slog.Info("Request completed", "request_id", requestID, "status", http.StatusBadGateway, "duration_ms", time.Since(startTime).Milliseconds(), "response_size", 0, "error", err.Error())
		return
	}
	defer resp.Body.Close()

	copyHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)

	responseSize := forwardResponseBody(w, resp, requestID, startTime, r.Context())
	slog.Info("Request completed", "request_id", requestID, "status", resp.StatusCode, "duration_ms", time.Since(startTime).Milliseconds(), "response_size", responseSize)
}
