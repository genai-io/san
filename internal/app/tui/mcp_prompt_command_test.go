package tui

import (
	"reflect"
	"testing"

	"github.com/genai-io/san/internal/mcp"
)

func TestParseMCPPromptSlashArgs(t *testing.T) {
	specs := []mcp.MCPPromptArgument{
		{Name: "region", Required: true},
		{Name: "window", Required: false},
	}

	// Positional mapping
	args, missing, err := parseMCPPromptSlashArgs(specs, "east-china 30d")
	if err != nil {
		t.Fatalf("positional parse failed: %v", err)
	}
	if len(missing) != 0 {
		t.Fatalf("unexpected missing args: %v", missing)
	}
	want := map[string]string{"region": "east-china", "window": "30d"}
	if !reflect.DeepEqual(args, want) {
		t.Fatalf("positional args = %v, want %v", args, want)
	}

	// Key=value mapping
	args, missing, err = parseMCPPromptSlashArgs(specs, `window=7d region="east china"`)
	if err != nil {
		t.Fatalf("kv parse failed: %v", err)
	}
	if len(missing) != 0 {
		t.Fatalf("unexpected missing args: %v", missing)
	}
	wantKV := map[string]string{"region": "east china", "window": "7d"}
	if !reflect.DeepEqual(args, wantKV) {
		t.Fatalf("kv args = %v, want %v", args, wantKV)
	}

	// Missing required argument detection
	_, missing, err = parseMCPPromptSlashArgs(specs, "window=7d")
	if err != nil {
		t.Fatalf("missing check error: %v", err)
	}
	if !reflect.DeepEqual(missing, []string{"region"}) {
		t.Fatalf("missing = %v, want [region]", missing)
	}
}

func TestFormatMCPPromptArgHint(t *testing.T) {
	got := formatMCPPromptArgHint([]mcp.MCPPromptArgument{
		{Name: "region", Required: true},
		{Name: "domain", Required: false},
	})
	if got != "<region> [domain]" {
		t.Fatalf("formatMCPPromptArgHint = %q, want %q", got, "<region> [domain]")
	}
}
