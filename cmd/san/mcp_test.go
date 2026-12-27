package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/mcp"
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
