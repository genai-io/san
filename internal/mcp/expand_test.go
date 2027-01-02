package mcp

import (
	"strings"
	"testing"
)

func TestExpandConfigForConnect(t *testing.T) {
	envMap := map[string]string{
		"GITHUB_TOKEN": "ghp_live_123",
		"MCP_HOST":     "mcp.internal",
		"EMPTY_VAR":    "",
	}
	lookup := func(k string) (string, bool) {
		v, ok := envMap[k]
		return v, ok
	}

	orig := ServerConfig{
		Name:    "github",
		Type:    TransportHTTP,
		Command: "${CMD:-npx}",
		Args:    []string{"-y", "--token=${GITHUB_TOKEN}", "literal$1"},
		Env:     map[string]string{"API_KEY": "${GITHUB_TOKEN}", "MODE": "${EMPTY_VAR:-prod}"},
		URL:     "https://${MCP_HOST}/mcp",
		Headers: map[string]string{
			"Authorization": "Bearer ${GITHUB_TOKEN}",
			"X-Region":      "${REGION:-us-east}",
			"X-Literal":     "p@ss$word",
		},
	}

	got, err := ExpandConfigForConnect(orig, lookup)
	if err != nil {
		t.Fatalf("ExpandConfigForConnect failed: %v", err)
	}
	if got.Command != "npx" {
		t.Fatalf("Command = %q, want npx", got.Command)
	}
	if got.Args[1] != "--token=ghp_live_123" || got.Args[2] != "literal$1" {
		t.Fatalf("Args = %#v", got.Args)
	}
	if got.Env["API_KEY"] != "ghp_live_123" || got.Env["MODE"] != "prod" {
		t.Fatalf("Env = %#v", got.Env)
	}
	if got.URL != "https://mcp.internal/mcp" {
		t.Fatalf("URL = %q", got.URL)
	}
	if got.Headers["Authorization"] != "Bearer ghp_live_123" || got.Headers["X-Region"] != "us-east" || got.Headers["X-Literal"] != "p@ss$word" {
		t.Fatalf("Headers = %#v", got.Headers)
	}
	// Original config must remain symbolic (never mutated).
	if orig.Headers["Authorization"] != "Bearer ${GITHUB_TOKEN}" || orig.Env["API_KEY"] != "${GITHUB_TOKEN}" {
		t.Fatalf("original config was mutated: %+v", orig)
	}

	// Unset variable without default returns a clear error.
	_, err = ExpandConfigForConnect(ServerConfig{
		URL:     "https://example.com/mcp",
		Headers: map[string]string{"Authorization": "Bearer ${MISSING_TOKEN}"},
	}, lookup)
	if err == nil || !strings.Contains(err.Error(), "MISSING_TOKEN") {
		t.Fatalf("expected missing env error mentioning MISSING_TOKEN, got %v", err)
	}
}
