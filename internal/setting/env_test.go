package setting

import (
	"slices"
	"testing"
)

func TestRuntimeEnv(t *testing.T) {
	got := RuntimeEnv("sess-42", "anthropic", "claude-4", "/tmp/transcript.jsonl")
	want := []string{
		"SAN_SESSION_ID=sess-42", "CLAUDE_SESSION_ID=sess-42",
		"SAN_PROVIDER=anthropic", "CLAUDE_PROVIDER=anthropic",
		"SAN_MODEL=claude-4", "CLAUDE_MODEL=claude-4",
		"SAN_TRANSCRIPT_PATH=/tmp/transcript.jsonl", "CLAUDE_TRANSCRIPT_PATH=/tmp/transcript.jsonl",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("RuntimeEnv() = %v, want %v", got, want)
	}
	if empty := RuntimeEnv("", "", "", ""); len(empty) != 0 {
		t.Fatalf("RuntimeEnv with empty fields = %v, want empty", empty)
	}
}
