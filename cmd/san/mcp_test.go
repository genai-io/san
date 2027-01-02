package main

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/mcp"
	"github.com/genai-io/san/internal/setting"
)

func TestParseMCPCallArgs(t *testing.T) {
	got, err := parseMCPCallArgs("", false, strings.NewReader(""))
	if err != nil || len(got) != 0 {
		t.Fatalf("empty args = (%v, %v)", got, err)
	}

	got, err = parseMCPCallArgs(`{"repo":"genai-io/san","limit":5}`, false, strings.NewReader(""))
	if err != nil || got["repo"] != "genai-io/san" {
		t.Fatalf("inline args = (%v, %v)", got, err)
	}

	got, err = parseMCPCallArgs("", true, strings.NewReader(`{"query":"auth"}`))
	if err != nil || got["query"] != "auth" {
		t.Fatalf("stdin args = (%v, %v)", got, err)
	}

	got, err = parseMCPCallArgs("-", false, strings.NewReader(`{"ok":true}`))
	if err != nil || got["ok"] != true {
		t.Fatalf("dash stdin args = (%v, %v)", got, err)
	}

	if _, err := parseMCPCallArgs(`{"a":1}`, true, strings.NewReader(`{"b":2}`)); err == nil {
		t.Fatal("expected positional args + --stdin conflict to fail")
	}
	if _, err := parseMCPCallArgs(`null`, false, strings.NewReader("")); err == nil {
		t.Fatal("expected JSON null to fail object check")
	}
	if _, err := parseMCPCallArgs(`[1,2,3]`, false, strings.NewReader("")); err == nil {
		t.Fatal("expected JSON array to fail object check")
	}
	if _, err := parseMCPCallArgs(`{bad`, false, strings.NewReader("")); err == nil {
		t.Fatal("expected invalid JSON to fail")
	}
}

func TestFormatMCPInspectText(t *testing.T) {
	var buf bytes.Buffer
	formatMCPInspectText(&buf, []mcpInspectOutput{
		{
			Server:        "github",
			Transport:     mcp.TransportHTTP,
			EstimatedToks: 420,
			Tools: []mcp.MCPTool{{
				Name:        "list_prs",
				Description: "List open pull requests\nSecond line omitted",
				InputSchema: map[string]any{"type": "object"},
			}},
			Skills: []mcp.MCPSkill{{
				Name:        "triage",
				Description: "Triage incoming PRs\nExtra skill line",
			}},
			Prompts: []mcp.MCPPrompt{{
				Name:        "review",
				Description: "Review a PR\nExtra prompt line",
			}},
			ResourceCount: 2,
		},
		{
			Server:    "broken",
			Transport: mcp.TransportSTDIO,
			Error:     "command not found",
		},
	}, true)

	out := buf.String()
	for _, want := range []string{
		"github [http] (1 tools (~420 tok), 1 skills, 1 prompts, 2 resources)",
		"list_prs",
		"List open pull requests",
		`"type": "object"`,
		"skill  github:triage  Triage incoming PRs",
		"prompt /mcp__github__review  Review a PR",
		"broken [stdio] — error: command not found",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("formatMCPInspectText missing %q:\n%s", want, out)
		}
	}
	for _, hidden := range []string{"Second line omitted", "Extra skill line", "Extra prompt line"} {
		if strings.Contains(out, hidden) {
			t.Fatalf("expected single-line description, leaked %q:\n%s", hidden, out)
		}
	}
}

func TestMCPAddAndListCLI(t *testing.T) {
	home := t.TempDir()
	proj := t.TempDir()
	t.Setenv("HOME", home)
	prevWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(proj); err != nil {
		t.Fatal(err)
	}
	if err := setting.TrustWorkspace(proj); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(prevWD) })

	runAdd := func(args ...string) (string, error) {
		cmd := newMCPAddCmd()
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(args)
		err := cmd.Execute()
		return out.String(), err
	}

	// Add stdio server with multiple env vars.
	if out, err := runAdd("fs", "-s", "local", "-e", "API_KEY=a=b", "-e", "DEBUG=1", "--", "npx", "-y", "@scope/pkg", "."); err != nil {
		t.Fatalf("san mcp add stdio failed: %v\n%s", err, out)
	}
	// Add http server with multiple headers.
	if out, err := runAdd("github", "-t", "http", "-s", "local", "-H", "Authorization: Bearer tok", "-H", "X-Org: acme", "https://api.githubcopilot.com/mcp/"); err != nil {
		t.Fatalf("san mcp add http failed: %v\n%s", err, out)
	}

	// Invalid header, extra args before '--', and mismatched flags fail cleanly.
	if _, err := runAdd("bad-hdr", "-t", "http", "-H", "NoColon", "https://example.com/mcp"); err == nil {
		t.Fatal("expected malformed header to fail")
	}
	if _, err := runAdd("bad-mix", "-t", "stdio", "-H", "X-Test: 1", "--", "echo", "hi"); err == nil {
		t.Fatal("expected --header on stdio to fail")
	}
	if _, err := runAdd("bad-env", "-t", "http", "-e", "A=1", "https://example.com/mcp"); err == nil {
		t.Fatal("expected --env on http to fail")
	}
	if _, err := runAdd("bad-dash", "extra-arg", "--", "echo", "hi"); err == nil || !strings.Contains(err.Error(), "before '--'") {
		t.Fatalf("expected extra args before '--' to fail, got %v", err)
	}

	// add-json validates ServerConfig (rejects empty config and invalid URL).
	runAddJSON := func(args ...string) error {
		cmd := newMCPAddJSONCmd()
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(args)
		return cmd.Execute()
	}
	if err := runAddJSON("empty-json", `{}`); err == nil {
		t.Fatal("expected empty JSON config to fail validation")
	}
	if err := runAddJSON("bad-url", `{"type":"http","url":"ftp://bad"}`); err == nil {
		t.Fatal("expected invalid URL in add-json to fail validation")
	}
	if err := runAddJSON("upper-bad", `{"type":"HTTP","url":"ftp://bad"}`); err == nil {
		t.Fatal("expected uppercase HTTP with invalid URL to fail validation")
	}
	if err := runAddJSON("upper-ok", `{"type":"HTTP","url":"https://upper.example.com/mcp"}`); err != nil {
		t.Fatalf("expected uppercase HTTP with valid URL to succeed: %v", err)
	}
	if got := func() mcp.ServerConfig {
		cfgs, _ := mcp.NewConfigLoader(proj).LoadAll()
		return cfgs["upper-ok"]
	}(); got.Type != mcp.TransportHTTP {
		t.Fatalf("expected normalized type 'http', got %q", got.Type)
	}

	loader := mcp.NewConfigLoader(proj)
	configs, err := loader.LoadAll()
	if err != nil {
		t.Fatalf("LoadAll: %v", err)
	}
	if got := configs["fs"]; got.Command != "npx" || got.Env["API_KEY"] != "a=b" || got.Env["DEBUG"] != "1" {
		t.Fatalf("unexpected saved fs config: %+v", got)
	}
	if got := configs["github"]; got.Type != mcp.TransportHTTP || got.Headers["Authorization"] != "Bearer tok" || got.Headers["X-Org"] != "acme" {
		t.Fatalf("unexpected saved github config: %+v", got)
	}

	listCmd := newMCPListCmd()
	var listBuf bytes.Buffer
	listCmd.SetOut(&listBuf)
	listCmd.SetErr(&listBuf)
	if err := listCmd.Execute(); err != nil {
		t.Fatalf("san mcp list failed: %v", err)
	}
	listOut := listBuf.String()
	for _, want := range []string{"fs [stdio] (local) [2 env]", "github [http] (local) [2 headers]"} {
		if !strings.Contains(listOut, want) {
			t.Fatalf("san mcp list missing %q:\n%s", want, listOut)
		}
	}
}
