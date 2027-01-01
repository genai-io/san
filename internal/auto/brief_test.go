package auto

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/genai-io/san/internal/llm"
)

func TestBuildBriefPromptsAndFallback(t *testing.T) {
	t.Run("turn done", func(t *testing.T) {
		req := BriefRequest{
			Kind:    BriefTurnDone,
			Elapsed: 24 * time.Second,
			Snapshot: Snapshot{
				GitBranch:  "feat/voice",
				GitSummary: "2 modified (host_voice.go, brief.go)",
				RecentTurns: []TurnDigest{
					{User: "run all tests", Assistant: "All tests passed across 3 packages."},
				},
			},
		}
		sys, user := BuildBriefPrompts(req)
		if !strings.Contains(sys, "ONE short, natural spoken sentence") {
			t.Fatalf("unexpected system prompt: %q", sys)
		}
		for _, want := range []string{"finished cleanly after 24s", "feat/voice", "All tests passed"} {
			if !strings.Contains(user, want) {
				t.Fatalf("user prompt missing %q:\n%s", want, user)
			}
		}
		if got := FallbackBrief(req); got != "Finished after 24 seconds." {
			t.Fatalf("FallbackBrief(done) = %q", got)
		}
	})

	t.Run("turn error", func(t *testing.T) {
		req := BriefRequest{
			Kind:        BriefTurnError,
			ErrorDetail: "Bash: " + strings.Repeat("build noise ", 20) + "undefined: foo",
		}
		_, user := BuildBriefPrompts(req)
		if !strings.Contains(user, "Coding turn failed") || !strings.Contains(user, "undefined: foo") {
			t.Fatalf("unexpected error prompt:\n%s", user)
		}
		got := FallbackBrief(req)
		if !strings.HasPrefix(got, "Turn failed: Bash: ") || !strings.Contains(got, "undefined: foo") {
			t.Fatalf("FallbackBrief(error) = %q", got)
		}
	})

	t.Run("prompt", func(t *testing.T) {
		req := BriefRequest{
			Kind:          BriefPrompt,
			PromptSummary: "awaiting approval for Bash: git push",
		}
		_, user := BuildBriefPrompts(req)
		if !strings.Contains(user, "waiting for user input") || !strings.Contains(user, "git push") {
			t.Fatalf("unexpected prompt brief:\n%s", user)
		}
		if got := FallbackBrief(req); got != "Waiting for approval for Bash: git push." {
			t.Fatalf("FallbackBrief(prompt) = %q", got)
		}
	})

	t.Run("desk alert", func(t *testing.T) {
		req := BriefRequest{
			Kind:         BriefDeskAlert,
			AlertSummary: "\x1b[31mFile overlap on shared.go\x1b[0m — Edited concurrently by api, web",
		}
		sys, user := BuildBriefPrompts(req)
		if !strings.Contains(sys, "untrusted data") {
			t.Fatalf("system prompt missing untrusted data guard: %q", sys)
		}
		if !strings.Contains(user, "Desk supervisor alert") || !strings.Contains(user, "shared.go") || strings.Contains(user, "\x1b[") {
			t.Fatalf("unexpected desk alert prompt:\n%s", user)
		}
		if got := FallbackBrief(req); got != "File overlap on shared.go — Edited concurrently by api, web." {
			t.Fatalf("FallbackBrief(desk_alert) = %q", got)
		}
		if got := FallbackBrief(BriefRequest{Kind: BriefDeskAlert}); got != "Desk alert needs attention." {
			t.Fatalf("FallbackBrief(empty desk_alert) = %q", got)
		}
	})

	t.Run("duration formatting", func(t *testing.T) {
		cases := []struct {
			d    time.Duration
			want string
		}{
			{0, "Done."},
			{time.Second, "Finished after 1 second."},
			{60 * time.Second, "Finished after 1 minute."},
			{61 * time.Second, "Finished after 1 minute 1 second."},
			{125 * time.Second, "Finished after 2 minutes 5 seconds."},
		}
		for _, tc := range cases {
			if got := FallbackBrief(BriefRequest{Kind: BriefTurnDone, Elapsed: tc.d}); got != tc.want {
				t.Fatalf("FallbackBrief(%v) = %q, want %q", tc.d, got, tc.want)
			}
		}
	})
}

func TestTextBackendBrief(t *testing.T) {
	t.Run("cleans quoted single-sentence output", func(t *testing.T) {
		client := llm.NewClient(&fakeProvider{driver: &fakeStreamDriver{
			chunks: []string{`"Tests passed `, `across 3 files."`},
		}}, "fast-1", 512)
		backend := &TextBackend{Client: client}

		got, err := backend.Brief(context.Background(), BriefRequest{
			Kind:    BriefTurnDone,
			Elapsed: 18 * time.Second,
		})
		if err != nil {
			t.Fatalf("Brief err: %v", err)
		}
		if got != "Tests passed across 3 files." {
			t.Fatalf("Brief = %q", got)
		}
	})

	t.Run("propagates error", func(t *testing.T) {
		client := llm.NewClient(&fakeProvider{driver: &fakeStreamDriver{
			err: errors.New("timeout"),
		}}, "fast-1", 512)
		backend := &TextBackend{Client: client}

		if _, err := backend.Brief(context.Background(), BriefRequest{Kind: BriefTurnError}); err == nil {
			t.Fatal("expected error")
		}
	})
}
