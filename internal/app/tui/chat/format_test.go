package chat

import (
	"testing"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/tui-go/ansi"
)

func TestGetModelLimitsPrefersCurrentProvider(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	store, err := llm.NewStore()
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	if err := store.CacheModels(llm.OpenAI, llm.AuthAPIKey, []llm.ModelInfo{
		{ID: "gpt-5.5", ContextWindow: 400000, MaxOutput: 16384},
	}); err != nil {
		t.Fatalf("CacheModels(api_key): %v", err)
	}
	if err := store.CacheModels(llm.OpenAI, llm.AuthSubscription, []llm.ModelInfo{
		{ID: "gpt-5.5", ContextWindow: 272000, MaxOutput: 16384},
	}); err != nil {
		t.Fatalf("CacheModels(subscription): %v", err)
	}

	current := &llm.CurrentModelInfo{
		ModelID:    "gpt-5.5",
		Provider:   llm.OpenAI,
		AuthMethod: llm.AuthSubscription,
	}

	for range 30 {
		if got := GetContextWindow(store, current); got != 272000 {
			t.Fatalf("input limit = %d, want 272000", got)
		}
	}
}

func TestGetModelLimitsUsesConnectedAuthWhenCurrentAuthMissing(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	store, err := llm.NewStore()
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	if err := store.Connect(llm.OpenAI, llm.AuthSubscription); err != nil {
		t.Fatalf("Connect(subscription): %v", err)
	}
	if err := store.CacheModels(llm.OpenAI, llm.AuthAPIKey, []llm.ModelInfo{
		{ID: "gpt-5.5", ContextWindow: 400000, MaxOutput: 16384},
	}); err != nil {
		t.Fatalf("CacheModels(api_key): %v", err)
	}
	if err := store.CacheModels(llm.OpenAI, llm.AuthSubscription, []llm.ModelInfo{
		{ID: "gpt-5.5", ContextWindow: 272000, MaxOutput: 16384},
	}); err != nil {
		t.Fatalf("CacheModels(subscription): %v", err)
	}

	current := &llm.CurrentModelInfo{
		ModelID:  "gpt-5.5",
		Provider: llm.OpenAI,
	}

	for range 30 {
		if got := GetContextWindow(store, current); got != 272000 {
			t.Fatalf("input limit = %d, want 272000", got)
		}
	}
}

func TestGetContextWindowUnknownIsZero(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	store, err := llm.NewStore()
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	got := GetContextWindow(store, &llm.CurrentModelInfo{
		ModelID: "unknown-model", Provider: llm.OpenAI, AuthMethod: llm.AuthAPIKey,
	})
	if got != 0 {
		t.Fatalf("GetContextWindow() = %d, want 0", got)
	}
	if got := GetContextWindow(nil, nil); got != 0 {
		t.Fatalf("GetContextWindow(nil, nil) = %d, want 0", got)
	}
}

func TestContextLimitOverrideWinsAndClears(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	store, err := llm.NewStore()
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	if err := store.CacheModels(llm.OpenAI, llm.AuthAPIKey, []llm.ModelInfo{
		{ID: "m", ContextWindow: 200000, MaxOutput: 8000},
	}); err != nil {
		t.Fatalf("CacheModels: %v", err)
	}
	current := &llm.CurrentModelInfo{ModelID: "m", Provider: llm.OpenAI, AuthMethod: llm.AuthAPIKey}

	if err := store.SetContextLimit("m", 1_000_000, 64_000); err != nil {
		t.Fatalf("SetContextLimit: %v", err)
	}
	if got := GetContextWindow(store, current); got != 1_000_000 {
		t.Fatalf("GetContextWindow() = %d, want 1000000", got)
	}
	if window, budget := GetContextLimits(store, current, 0); window != 1_000_000 || budget != llm.ContextBudget(1_000_000, 64_000) {
		t.Fatalf("GetContextLimits() = %d, %d", window, budget)
	}

	if err := store.ClearContextLimit("m"); err != nil {
		t.Fatalf("ClearContextLimit: %v", err)
	}
	if got := GetContextWindow(store, current); got != 200000 {
		t.Fatalf("GetContextWindow() after clear = %d, want 200000", got)
	}

	if err := store.CacheModels(llm.Copilot, llm.AuthSubscription, []llm.ModelInfo{
		{ID: "gemini-4-neon", ContextWindow: 265536, MaxPromptTokens: 200000, MaxOutput: 65536},
	}); err != nil {
		t.Fatalf("CacheModels copilot: %v", err)
	}
	neon := &llm.CurrentModelInfo{ModelID: "gemini-4-neon", Provider: llm.Copilot, AuthMethod: llm.AuthSubscription}
	if window, budget := GetContextLimits(store, neon, 0); window != 265536 || budget != 200000 {
		t.Fatalf("GetContextLimits(gemini-4-neon) = (%d, %d), want (265536, 200000)", window, budget)
	}
	if threshold := GetCompactionThreshold(core.CompactionPolicy{Percent: 90}, store, neon, 0); threshold != 180000 {
		t.Fatalf("GetCompactionThreshold(gemini-4-neon) = %d, want 180000", threshold)
	}
}

func TestFormatHelpers(t *testing.T) {
	if got := FormatTokenCount(500); got != "500" {
		t.Fatalf("FormatTokenCount(500) = %q", got)
	}
	if got := FormatTokenCount(12500); got != "12.5k" {
		t.Fatalf("FormatTokenCount(12500) = %q", got)
	}
	if got := FormatTokenCount(2_500_000); got != "2.5M" {
		t.Fatalf("FormatTokenCount(2.5M) = %q", got)
	}
	if got := ShortenPathForProject("/repo/cmd/main.go", "/repo"); got != "cmd/main.go" {
		t.Fatalf("ShortenPathForProject = %q", got)
	}
	if got := ShortenPathForProject("/repo-other/cmd/main.go", "/repo"); got != "/repo-other/cmd/main.go" {
		t.Fatalf("ShortenPathForProject sibling dir = %q, want unchanged", got)
	}
	if got := ShortenPathForProject("/etc/hosts", ""); got != "/etc/hosts" {
		t.Fatalf("ShortenPathForProject empty cwd = %q, want /etc/hosts", got)
	}
	if got := shortAgentDisplayID("一二三四五六七八九十甲乙丙"); got != "一二三四…十甲乙丙" {
		t.Fatalf("shortAgentDisplayID UTF-8 = %q", got)
	}
	if got := agentColor(DarkTheme(), " #123456 "); !got.Set || got == DarkTheme().Success {
		t.Fatalf("agentColor trimmed hex = %+v", got)
	}
	if got := agentColor(DarkTheme(), "#bad"); got != DarkTheme().Success {
		t.Fatalf("agentColor invalid hex = %+v, want Success fallback", got)
	}
	if got := TruncateText("abcdef", 4); got != "abc…" {
		t.Fatalf("TruncateText = %q", got)
	}
	if got := TruncateKeepEnd("路径/很长/说明.md", 8); ansi.Width(got) > 8 || got == "" {
		t.Fatalf("TruncateKeepEnd CJK = %q (width %d)", got, ansi.Width(got))
	}
}

func TestActivityRowBudgetAndTruncateActivityText(t *testing.T) {
	for _, tc := range []struct {
		width, want int
	}{
		{0, 80},
		{40, 40},
		{60, 60},
		{80, 68},
		{100, 85},
		{180, 153},
	} {
		if got := activityRowBudget(tc.width); got != tc.want {
			t.Errorf("activityRowBudget(%d) = %d, want %d", tc.width, got, tc.want)
		}
	}

	if got := truncateActivityText("Bash(set -e cfg=services/example-api/deploy/staging/config.yaml)", 30); got != "Bash(set -e cfg=services/exa…)" || ansi.Width(got) != 30 {
		t.Fatalf("truncateActivityText tool call = %q (width %d)", got, ansi.Width(got))
	}
	if got := truncateActivityText("Bash(中文路径测试非常长的命令参数)", 20); ansi.Width(got) > 20 || got[len(got)-1] != ')' {
		t.Fatalf("truncateActivityText CJK tool call = %q (width %d)", got, ansi.Width(got))
	}
	if got := truncateActivityText("Bash failed: permission denied · Bash(very long cmd)", 20); got != "Bash failed: permis…" {
		t.Fatalf("truncateActivityText cut before paren = %q", got)
	}
	if got := truncateActivityText("Bash failed: exit (1) · Bash(very long cmd)", 28); got != "Bash failed: exit (1) · Bas…" {
		t.Fatalf("truncateActivityText prior closed paren = %q", got)
	}
	if got := truncateActivityText("Bash failed: exit (1) · Bash(very long cmd)", 36); got != "Bash failed: exit (1) · Bash(very …)" {
		t.Fatalf("truncateActivityText second open paren = %q", got)
	}
	if got := truncateActivityText("Bash(echo (a) and very long command)", 22); got != "Bash(echo (a) and ve…)" {
		t.Fatalf("truncateActivityText nested paren = %q", got)
	}
	if got := truncateActivityText("To main: very long subject line", 15); got != "To main: very …" {
		t.Fatalf("truncateActivityText plain = %q", got)
	}
}
