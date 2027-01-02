package mcp

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestParseEnvPairs(t *testing.T) {
	got, err := ParseEnvPairs([]string{"API_KEY=abc=123==", "EMPTY=", " SPACE_VAL = keep me "})
	if err != nil {
		t.Fatalf("ParseEnvPairs failed: %v", err)
	}
	want := map[string]string{
		"API_KEY":   "abc=123==",
		"EMPTY":     "",
		"SPACE_VAL": " keep me ",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}

	for _, bad := range []string{"NO_EQUALS", "=secret_val", "BAD KEY=secret_val"} {
		_, err := ParseEnvPairs([]string{bad})
		if err == nil {
			t.Fatalf("expected error for env %q", bad)
		}
		if strings.Contains(err.Error(), "secret_val") {
			t.Fatalf("error leaked secret value for %q: %v", bad, err)
		}
	}
}

func TestParseHeaderPairs(t *testing.T) {
	got, err := ParseHeaderPairs([]string{
		"Authorization: Bearer tok:123",
		"X-Org:  acme  ",
		"X-Empty:",
	})
	if err != nil {
		t.Fatalf("ParseHeaderPairs failed: %v", err)
	}
	want := map[string]string{
		"Authorization": "Bearer tok:123",
		"X-Org":         "acme",
		"X-Empty":       "",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}

	for _, bad := range []string{"NoColon", ": secret_tok", "Bad Header: secret_tok", "X-Test: secret_tok\nb"} {
		_, err := ParseHeaderPairs([]string{bad})
		if err == nil {
			t.Fatalf("expected error for header %q", bad)
		}
		if strings.Contains(err.Error(), "secret_tok") {
			t.Fatalf("error leaked secret value for %q: %v", bad, err)
		}
	}
}

func TestParseAddCommand(t *testing.T) {
	spec, err := ParseAddCommand([]string{
		"fs", "-s", "project", "-e", "DEBUG=1", "--env=TOKEN=a=b",
		"--", "npx", "-y", "@modelcontextprotocol/server-filesystem", ".",
	})
	if err != nil {
		t.Fatalf("stdio ParseAddCommand failed: %v", err)
	}
	if spec.Name != "fs" || spec.Scope != ScopeProject || spec.Config.Type != TransportSTDIO {
		t.Fatalf("unexpected spec: %+v", spec)
	}
	if spec.Config.Command != "npx" || !reflect.DeepEqual(spec.Config.Args, []string{"-y", "@modelcontextprotocol/server-filesystem", "."}) {
		t.Fatalf("unexpected cmd/args: %+v", spec.Config)
	}
	if spec.Config.Env["DEBUG"] != "1" || spec.Config.Env["TOKEN"] != "a=b" {
		t.Fatalf("unexpected env: %#v", spec.Config.Env)
	}

	httpSpec, err := ParseAddCommand([]string{
		"-t", "http", "-s", "user",
		"-H", "Authorization: Bearer secret",
		"--header=X-Org: acme",
		"github", "https://api.githubcopilot.com/mcp/",
	})
	if err != nil {
		t.Fatalf("http ParseAddCommand failed: %v", err)
	}
	if httpSpec.Name != "github" || httpSpec.Scope != ScopeUser || httpSpec.Config.Type != TransportHTTP {
		t.Fatalf("unexpected httpSpec: %+v", httpSpec)
	}
	if httpSpec.Config.URL != "https://api.githubcopilot.com/mcp/" {
		t.Fatalf("unexpected url: %q", httpSpec.Config.URL)
	}
	if httpSpec.Config.Headers["Authorization"] != "Bearer secret" || httpSpec.Config.Headers["X-Org"] != "acme" {
		t.Fatalf("unexpected headers: %#v", httpSpec.Config.Headers)
	}

	if _, err := ParseAddCommand([]string{"fs", "-H", "X-Test: 1", "--", "echo"}); err == nil || !strings.Contains(err.Error(), "--header") {
		t.Fatalf("expected --header rejection for stdio, got %v", err)
	}
	if _, err := ParseAddCommand([]string{"gh", "-t", "http", "-e", "A=1", "https://example.com/mcp"}); err == nil || !strings.Contains(err.Error(), "--env") {
		t.Fatalf("expected --env rejection for http, got %v", err)
	}
	if _, err := ParseAddCommand([]string{"bad__name", "--", "echo"}); err == nil {
		t.Fatalf("expected __ server name rejection")
	}
	if _, err := ParseAddCommand([]string{"gh", "-t", "sse", "ftp://bad"}); err == nil {
		t.Fatalf("expected invalid URL rejection")
	}
	if _, err := ParseAddCommand([]string{"fs", "extra-before-dash", "--", "echo"}); err == nil || !strings.Contains(err.Error(), "before '--'") {
		t.Fatalf("expected extra args before '--' rejection, got %v", err)
	}
	if _, err := ParseAddCommand([]string{"fs", "echo", "--"}); err == nil {
		t.Fatalf("expected trailing '--' with args before it to fail")
	}
}

func TestSplitAndFormatCommandArgsRoundTrip(t *testing.T) {
	cmd := "npx"
	args := []string{"-y", "@scope/pkg", "dir with spaces", `say "hi"`}
	formatted := FormatCommandArgs(cmd, args)
	parts, err := SplitShellArgs(formatted)
	if err != nil {
		t.Fatalf("SplitShellArgs(%q) failed: %v", formatted, err)
	}
	want := append([]string{cmd}, args...)
	if !reflect.DeepEqual(parts, want) {
		t.Fatalf("roundtrip = %#v, want %#v (formatted=%q)", parts, want, formatted)
	}
}

func TestServerSetUpdateServerRenameAndMoveScope(t *testing.T) {
	tmp := t.TempDir()
	loader := NewConfigLoaderForTest(tmp)
	reg := &ServerSet{
		clients:    make(map[string]*Client),
		configs:    make(map[string]ServerConfig),
		disabled:   make(map[string]bool),
		connecting: make(map[string]bool),
		connectErr: make(map[string]string),
		loader:     loader,
		cwd:        tmp,
	}

	orig := ServerConfig{
		Type:    TransportHTTP,
		URL:     "https://example.com/mcp",
		Headers: map[string]string{"Authorization": "Bearer old"},
	}
	if err := reg.AddServer("api", orig, ScopeLocal); err != nil {
		t.Fatalf("AddServer: %v", err)
	}

	// Update headers and move from local to user scope.
	updated := ServerConfig{
		Type:    TransportHTTP,
		URL:     "https://example.com/v2/mcp",
		Headers: map[string]string{"Authorization": "Bearer new", "X-Env": "prod"},
	}
	if err := reg.UpdateServer("api", ScopeLocal, "api", updated, ScopeUser); err != nil {
		t.Fatalf("UpdateServer move scope: %v", err)
	}
	loaded, err := loader.LoadAll()
	if err != nil {
		t.Fatalf("LoadAll: %v", err)
	}
	got := loaded["api"]
	if got.Scope != ScopeUser || got.URL != "https://example.com/v2/mcp" || got.Headers["X-Env"] != "prod" {
		t.Fatalf("unexpected moved config: %+v", got)
	}
	// Verify local file no longer has stale shadowing entry.
	localRaw, err := os.ReadFile(filepath.Join(loader.localDir, "mcp.local.json"))
	if err == nil && strings.Contains(string(localRaw), `"api"`) {
		t.Fatalf("stale api entry remained in local scope: %s", string(localRaw))
	}

	// Rename api -> api-v2.
	if err := reg.UpdateServer("api", ScopeUser, "api-v2", updated, ScopeUser); err != nil {
		t.Fatalf("UpdateServer rename: %v", err)
	}
	if _, exists := reg.Config("api"); exists {
		t.Fatal("old server name still present after rename")
	}
	if cfg, exists := reg.Config("api-v2"); !exists || cfg.Headers["Authorization"] != "Bearer new" {
		t.Fatalf("renamed server missing or wrong: exists=%v cfg=%+v", exists, cfg)
	}
}
