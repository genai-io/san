package setting

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRouteConfigJSONShorthandAndRules(t *testing.T) {
	raw := `{
		"routes": {
			"fast": "google:vertex/gemini-2.5-flash",
			"auto": {
				"description": "Cache-aware auto router",
				"sticky": "cache",
				"cacheTTLSeconds": 300,
				"cacheMinTokens": 8192,
				"rules": [
					{
						"name": "complex",
						"when": { "complexity": ["complex"] },
						"target": { "model": "google:vertex/claude-opus-4-6", "effort": "high" },
						"tier": 3
					}
				],
				"default": { "model": "google:vertex/claude-sonnet-4-6", "effort": "medium" },
				"fallback": ["google:vertex/gemini-2.5-pro"]
			},
			"local": {
				"localOnly": true,
				"default": "ollama/qwen3:32b"
			}
		}
	}`
	var d Data
	if err := json.Unmarshal([]byte(raw), &d); err != nil {
		t.Fatalf("unmarshal routes: %v", err)
	}
	if d.Routes["fast"].Default.Model != "google:vertex/gemini-2.5-flash" {
		t.Fatalf("fast route = %+v", d.Routes["fast"])
	}
	auto := d.Routes["auto"]
	if auto.EffectiveSticky() != RouteStickyCache || auto.EffectiveCacheMinTokens() != 8192 || len(auto.Rules) != 1 || len(auto.Fallback) != 1 {
		t.Fatalf("auto route = %+v", auto)
	}
	if !d.Routes["local"].LocalOnly || d.Routes["local"].Default.Model != "ollama/qwen3:32b" {
		t.Fatalf("local route = %+v", d.Routes["local"])
	}
	// Shorthand route must round-trip as a JSON string.
	marshaled, err := json.Marshal(d.Routes["fast"])
	if err != nil {
		t.Fatalf("marshal shorthand route: %v", err)
	}
	if string(marshaled) != `"google:vertex/gemini-2.5-flash"` {
		t.Fatalf("shorthand route marshaled as %s, want string shorthand", marshaled)
	}
}

func TestProjectSettingsFindingsReportsRoutes(t *testing.T) {
	dir := t.TempDir()
	sanDir := filepath.Join(dir, ".san")
	if err := os.MkdirAll(sanDir, 0o755); err != nil {
		t.Fatal(err)
	}
	content := `{"routes": {"auto": {"default": "openai:api_key/gpt-5"}, "local-only": {"default": "inherit"}}}`
	if err := os.WriteFile(filepath.Join(sanDir, "settings.json"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	findings := ProjectSettingsFindings(dir)
	found := false
	for _, f := range findings {
		if strings.Contains(f, "define model routes: auto, local-only") {
			found = true
		}
	}
	if !found {
		t.Fatalf("ProjectSettingsFindings = %v, want route finding for both auto and local-only", findings)
	}
}
