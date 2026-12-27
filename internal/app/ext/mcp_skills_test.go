package ext

import (
	"bytes"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/mcp"
	"github.com/genai-io/san/internal/skill"
)

func TestSyncMCPSkillsEmptyAndNilSafety(t *testing.T) {
	reg := skill.NewRegistry()
	if SyncMCPSkills(nil, nil) {
		t.Fatal("nil registry should return false")
	}
	if SyncMCPSkills(nil, reg) {
		t.Fatal("nil server set with empty registry should return false")
	}
	set := mcp.NewServerSetForTestWithTools(map[string][]mcp.MCPTool{
		"plain": {{Name: "ping"}},
	})
	if SyncMCPSkills(set, reg) {
		t.Fatal("server without skills should return false")
	}
	var buf bytes.Buffer
	buf.WriteString(reg.PromptSection())
	if strings.TrimSpace(buf.String()) != "" {
		t.Fatalf("expected empty PromptSection, got %q", buf.String())
	}
}
