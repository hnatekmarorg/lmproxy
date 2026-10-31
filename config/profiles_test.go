package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTmpConfig(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(p, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	return p
}

const profilesBase = `
endpoints:
  - host: http://10.0.0.1:8000
    models:
      - id: model-a
        body:
          model: upstream/a
          temperature: 0.7
      - id: model-b
        body:
          model: upstream/b
          temperature: 0.2
  - host: http://10.0.0.2:8000
    models:
      - id: model-c
        body:
          model: upstream/c
          temperature: 1.0
`

func TestLoad_ValidProfiles(t *testing.T) {
	content := profilesBase + `
profiles:
  - id: thinking
    candidates:
      - model-a
      - model-b
    body:
      temperature: 0.9
    chat_template_kwargs:
      enable_thinking: true
  - id: quick
    path: /quick
    candidates:
      - model-c
`
	cfg, err := Load(writeTmpConfig(t, content))
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if len(cfg.Profiles) != 2 {
		t.Fatalf("expected 2 profiles, got %d", len(cfg.Profiles))
	}
	if cfg.Profiles[0].ID != "thinking" {
		t.Errorf("expected first profile id 'thinking', got %q", cfg.Profiles[0].ID)
	}
}

func TestLoad_ProfileConflictsWithModelID(t *testing.T) {
	content := profilesBase + `
profiles:
  - id: model-a
    candidates: [model-b]
`
	_, err := Load(writeTmpConfig(t, content))
	if err == nil {
		t.Fatal("expected error for profile ID conflicting with model ID")
	}
}

func TestLoad_ProfileEmptyCandidates(t *testing.T) {
	content := profilesBase + `
profiles:
  - id: thinking
`
	_, err := Load(writeTmpConfig(t, content))
	if err == nil || !strings.Contains(err.Error(), "at least one candidate") {
		t.Fatalf("expected empty-candidate error, got %v", err)
	}
}

func TestLoad_ProfileUnknownCandidate(t *testing.T) {
	content := profilesBase + `
profiles:
  - id: thinking
    candidates:
      - does-not-exist
`
	_, err := Load(writeTmpConfig(t, content))
	if err == nil || !strings.Contains(err.Error(), "does not match any configured model") {
		t.Fatalf("expected unknown-candidate error, got %v", err)
	}
}

func TestLoad_ProfileDuplicateCandidate(t *testing.T) {
	content := profilesBase + `
profiles:
  - id: thinking
    candidates:
      - model-a
      - model-a
`
	_, err := Load(writeTmpConfig(t, content))
	if err == nil || !strings.Contains(err.Error(), "duplicate candidate") {
		t.Fatalf("expected duplicate-candidate error, got %v", err)
	}
}

func TestLoad_ProfileDuplicateID(t *testing.T) {
	content := profilesBase + `
profiles:
  - id: thinking
    candidates: [model-a]
  - id: thinking
    candidates: [model-b]
`
	_, err := Load(writeTmpConfig(t, content))
	if err == nil || !strings.Contains(err.Error(), "duplicate profile id") {
		t.Fatalf("expected duplicate-profile error, got %v", err)
	}
}

func TestFindModel(t *testing.T) {
	cfg, err := Load(writeTmpConfig(t, profilesBase))
	if err != nil {
		t.Fatal(err)
	}
	ep, mc := cfg.FindModel("model-b")
	if ep == nil || mc == nil {
		t.Fatal("expected to find model-b")
	}
	if ep.Host != "http://10.0.0.1:8000" {
		t.Errorf("expected host 10.0.0.1, got %q", ep.Host)
	}
	if _, mc := cfg.FindModel("nope"); mc != nil {
		t.Error("expected nil for unknown model")
	}
}

func TestProfileForModel(t *testing.T) {
	content := profilesBase + `
profiles:
  - id: thinking
    candidates: [model-a]
`
	cfg, err := Load(writeTmpConfig(t, content))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ProfileForModel("thinking") == nil {
		t.Error("expected to find profile 'thinking'")
	}
	if cfg.ProfileForModel("nope") != nil {
		t.Error("expected nil for unknown profile")
	}
}
