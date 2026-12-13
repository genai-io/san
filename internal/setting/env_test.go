package setting

import (
	"slices"
	"testing"
)

func TestRuntimeEnv(t *testing.T) {
	got := RuntimeEnv(RuntimeEnvMeta{
		SessionID:      "sess-42",
		Provider:       "anthropic",
		Model:          "claude-4",
		TranscriptPath: "/tmp/transcript.jsonl",
		ProjectDir:     "/tmp/project",
		ConfigDir:      "/home/u/.san",
		SkillsDir:      "/home/u/.san/skills",
	})
	want := []string{
		"SAN_SESSION_ID=sess-42", "CLAUDE_SESSION_ID=sess-42",
		"SAN_PROVIDER=anthropic", "CLAUDE_PROVIDER=anthropic",
		"SAN_MODEL=claude-4", "CLAUDE_MODEL=claude-4",
		"SAN_TRANSCRIPT_PATH=/tmp/transcript.jsonl", "CLAUDE_TRANSCRIPT_PATH=/tmp/transcript.jsonl",
		"SAN_PROJECT_DIR=/tmp/project", "CLAUDE_PROJECT_DIR=/tmp/project",
		"SAN_CONFIG_DIR=/home/u/.san", "CLAUDE_CONFIG_DIR=/home/u/.san",
		"SAN_SKILLS_DIR=/home/u/.san/skills", "CLAUDE_SKILLS_DIR=/home/u/.san/skills",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("RuntimeEnv() = %v, want %v", got, want)
	}
	if empty := RuntimeEnv(RuntimeEnvMeta{}); len(empty) != 0 {
		t.Fatalf("RuntimeEnv with empty fields = %v, want empty", empty)
	}
}
