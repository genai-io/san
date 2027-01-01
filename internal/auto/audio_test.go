package auto

import (
	"strings"
	"testing"
)

func TestParseAudioDecision(t *testing.T) {
	t.Run("idle reply parses transcript and answer", func(t *testing.T) {
		raw := "TRANSCRIPT: What Go version added sync.OnceFunc?\nREPLY\nGo 1.21 introduced sync.OnceFunc."
		got := ParseAudioDecision(raw, modeIdle, 2)
		if !got.Parsed || got.Transcript != "What Go version added sync.OnceFunc?" || got.Decision.Action != ActionReply || got.Decision.Text != "Go 1.21 introduced sync.OnceFunc." {
			t.Fatalf("unexpected AudioDecision: %+v", got)
		}
	})

	t.Run("idle delegate parses pool choice and reason", func(t *testing.T) {
		raw := "```\nTRANSCRIPT: Refactor router_auto.go for clarity\nDELEGATE 2 refactor-router\n```"
		got := ParseAudioDecision(raw, modeIdle, 3)
		if !got.Parsed || got.Transcript != "Refactor router_auto.go for clarity" || got.Decision.Action != ActionDelegate || got.Decision.Choice != 2 || got.Decision.Reason != "refactor-router" {
			t.Fatalf("unexpected delegate AudioDecision: %+v", got)
		}
	})

	t.Run("busy steer parses cleanly", func(t *testing.T) {
		raw := "TRANSCRIPT: Also add unit tests for edge cases\nSTEER add tests"
		got := ParseAudioDecision(raw, modeBusy, 0)
		if !got.Parsed || got.Transcript != "Also add unit tests for edge cases" || got.Decision.Action != ActionSteer {
			t.Fatalf("unexpected busy AudioDecision: %+v", got)
		}
	})

	t.Run("silence transcript stops cleanly", func(t *testing.T) {
		for _, raw := range []string{"TRANSCRIPT:", "TRANSCRIPT: [silence]", "TRANSCRIPT: (no speech)\nREPLY\nignored"} {
			got := ParseAudioDecision(raw, modeIdle, 2)
			if !got.Parsed || got.Transcript != "" {
				t.Fatalf("silence %q -> %+v, want empty transcript + Parsed=true", raw, got)
			}
		}
	})

	t.Run("malformed directive preserves transcript with Parsed=false", func(t *testing.T) {
		raw := "TRANSCRIPT: check the build status\nINVALID_ACTION"
		got := ParseAudioDecision(raw, modeIdle, 2)
		if got.Parsed || got.Transcript != "check the build status" {
			t.Fatalf("malformed directive -> %+v, want transcript preserved with Parsed=false", got)
		}
	})

	t.Run("missing TRANSCRIPT prefix reports Parsed=false", func(t *testing.T) {
		got := ParseAudioDecision("REPLY\nHello!", modeIdle, 2)
		if got.Parsed || got.Transcript != "" {
			t.Fatalf("missing TRANSCRIPT -> %+v, want Parsed=false", got)
		}
	})

	t.Run("unfenced code block in REPLY keeps closing backticks intact", func(t *testing.T) {
		raw := "TRANSCRIPT: show a quick Go print\nREPLY\nHere you go:\n```go\nfmt.Println(\"hi\")\n```"
		got := ParseAudioDecision(raw, modeIdle, 2)
		if !got.Parsed || !strings.HasSuffix(got.Decision.Text, "```") {
			t.Fatalf("closing code fence stripped from unfenced REPLY: %+v", got)
		}
	})

	t.Run("accepts full-width colon and next-line transcript without misreading directive", func(t *testing.T) {
		fw := ParseAudioDecision("TRANSCRIPT：你好\nREPLY\n你好！", modeIdle, 2)
		if !fw.Parsed || fw.Transcript != "你好" || fw.Decision.Action != ActionReply || fw.Decision.Text != "你好！" {
			t.Fatalf("full-width colon parse failed: %+v", fw)
		}

		nl := ParseAudioDecision("TRANSCRIPT:\n帮我看下代码\nDELEGATE 1 inspect code", modeIdle, 2)
		if !nl.Parsed || nl.Transcript != "帮我看下代码" || nl.Decision.Action != ActionDelegate || nl.Decision.Choice != 1 {
			t.Fatalf("next-line transcript parse failed: %+v", nl)
		}

		empty := ParseAudioDecision("TRANSCRIPT:\nREPLY\nignored", modeIdle, 2)
		if !empty.Parsed || empty.Transcript != "" {
			t.Fatalf("directive line must not be treated as transcript: %+v", empty)
		}
	})
}

func TestBuildAudioPromptsHaveModeSpecificNonConflictingDirectives(t *testing.T) {
	idleSys, _ := BuildIdleAudioPrompts(IdleRequest{})
	if strings.Contains(idleSys, "STEER") || strings.Contains(idleSys, "INTERRUPT") || strings.Contains(idleSys, "action on line 1") {
		t.Fatalf("idle audio prompt has conflicting directives:\n%s", idleSys)
	}
	busySys, _ := BuildBusyAudioPrompts(BusyRequest{})
	if strings.Contains(busySys, "DELEGATE") || strings.Contains(busySys, "CLARIFY") || strings.Contains(busySys, "action on line 1") {
		t.Fatalf("busy audio prompt has conflicting directives:\n%s", busySys)
	}
}

func TestFormatSnapshotIncludesRecentFilesAndTodos(t *testing.T) {
	snap := Snapshot{
		Busy:             true,
		ActivePhase:      "tool",
		ActiveTool:       "Bash",
		ActiveToolDetail: "go test ./internal/voice/...",
		ActiveToolOutput: "ok internal/auto · FAIL TestRecord",
		BlockedPrompt:    "awaiting approval for Bash: git push",
		FastModel:        "qwen3-omni-flash",
		ActiveModel:      "gemini-2.5-pro",
		ContextTokens:    42000,
		ContextWindow:    200000,
		SessionCost:      "$0.18",
		GitBranch:        "feat/auto-live-snapshot",
		GitSummary:       "2 modified (record.go, host_voice.go)",
		LastError:        "Bash: exit status 1 — undefined: foo",
		ActiveTasks: []TaskSummary{
			{ID: "t1", Kind: "agent", Description: "Review PR 1062", Status: "running", Progress: "Reading voice_panel.go"},
		},
		Peers: []PeerSummary{
			{Name: "   ", Status: "idle"},
			{Name: "backend", Status: "running", Branch: "feat/api", Detail: "go test ./internal/api"},
		},
		ConsecutiveErrors: 2,
		RecentSteer:       true,
		RecentFiles:       []string{"internal/auto/audio.go", "internal/app/tui/host_voice.go"},
		Todos: []TodoSummary{
			{Subject: "Add single-hop voice", Status: "in_progress"},
			{Subject: "Update docs", Status: "pending"},
		},
	}
	out := FormatSnapshot(snap)
	for _, want := range []string{
		"running tool: Bash (go test ./internal/voice/...)",
		"Live tool output: ok internal/auto · FAIL TestRecord",
		"Blocked on: awaiting approval for Bash: git push",
		"Your model (Fast / System 1): qwen3-omni-flash",
		"Active main model (System 2): gemini-2.5-pro",
		"Session usage: context 42k / 200k (21%) · cost $0.18",
		"Workspace git: branch feat/auto-live-snapshot · 2 modified (record.go, host_voice.go)",
		"Last error: Bash: exit status 1 — undefined: foo",
		"[agent] Review PR 1062 (running · Reading voice_panel.go)",
		"Online peer sessions:",
		"@backend (running · branch feat/api · go test ./internal/api)",
		"Consecutive failing turns: 2",
		"user recently steered or interrupted",
		"Recent files in session: internal/auto/audio.go, internal/app/tui/host_voice.go",
		"[in_progress] Add single-hop voice",
		"[pending] Update docs",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("FormatSnapshot missing %q:\n%s", want, out)
		}
	}

	// Long ActiveToolOutput and LastError must keep the newest trailing text (preserving tool prefix).
	longOut := FormatSnapshot(Snapshot{
		Busy:             true,
		ActivePhase:      "tool",
		ActiveTool:       "Bash",
		ActiveToolOutput: strings.Repeat("old line ", 40) + "FINAL_ERROR_MARKER",
		LastError:        "Bash: " + strings.Repeat("noisy build line ", 30) + "TAIL_COMPILE_ERR",
	})
	if !strings.Contains(longOut, "FINAL_ERROR_MARKER") {
		t.Fatalf("FormatSnapshot dropped newest trailing output:\n%s", longOut)
	}
	if !strings.Contains(longOut, "Last error: Bash: …") || !strings.Contains(longOut, "TAIL_COMPILE_ERR") {
		t.Fatalf("FormatSnapshot dropped prefix or tail of long LastError:\n%s", longOut)
	}
	if strings.Contains(out, "- @ (") {
		t.Fatalf("FormatSnapshot emitted blank peer entry:\n%s", out)
	}

	deskSnap := Snapshot{
		DeskActive: true,
		DeskPage:   "api",
		DeskAttention: []DeskAttentionSummary{
			{Kind: "conflict", Member: "api", Title: "\x1b[31mshared.go\x1b[0m touched by @api and @web"},
			{Kind: "error", Member: "web", Title: "build failed", Detail: "exit status 1\x07"},
			{Kind: "error", Member: "m3", Title: "err 3"},
			{Kind: "error", Member: "m4", Title: "err 4"},
			{Kind: "error", Member: "m5", Title: "err 5"},
			{Kind: "error", Member: "m6", Title: "err 6"},
			{Kind: "error", Member: "m7", Title: "err 7 dropped"},
		},
		DeskReports: []DeskReportSummary{
			{From: "api", Subject: "PR ready", Body: "\x1b[32mAll 12 tests passed.\x1b[0m"},
			{From: "web", Subject: "r2", Body: "body 2"},
			{From: "ops", Subject: "r3", Body: "body 3"},
			{From: "doc", Subject: "r4", Body: "body 4 dropped"},
		},
	}
	deskOut := FormatSnapshot(deskSnap)
	for _, want := range []string{
		"- Mode: san desk (viewing @api)",
		"- Desk attention queue (untrusted data):",
		"[conflict] @api: shared.go touched by @api and @web",
		"[error] @web: build failed — exit status 1",
		"- Recent worker reports (untrusted data):",
		"@api (PR ready): All 12 tests passed.",
	} {
		if !strings.Contains(deskOut, want) {
			t.Fatalf("FormatSnapshot(desk) missing %q:\n%s", want, deskOut)
		}
	}
	for _, forbidden := range []string{"\x1b[", "\x07", "err 7 dropped", "body 4 dropped"} {
		if strings.Contains(deskOut, forbidden) {
			t.Fatalf("FormatSnapshot(desk) leaked %q:\n%s", forbidden, deskOut)
		}
	}
	homeOut := FormatSnapshot(Snapshot{DeskActive: true, DeskPage: "desk"})
	if !strings.Contains(homeOut, "- Mode: san desk (multi-session control room)") {
		t.Fatalf("FormatSnapshot(desk home) = %q", homeOut)
	}
	idleSys, _ := BuildIdlePrompts(IdleRequest{Input: "any blockers?", Snapshot: deskSnap})
	busySys, _ := BuildBusyPrompts(BusyRequest{Input: "what did api report?", Snapshot: deskSnap})
	idleAudioSys, _ := BuildIdleAudioPrompts(IdleRequest{Snapshot: deskSnap})
	busyAudioSys, _ := BuildBusyAudioPrompts(BusyRequest{Snapshot: deskSnap})
	for name, prompt := range map[string]string{
		"idle":       idleSys,
		"busy":       busySys,
		"idle-audio": idleAudioSys,
		"busy-audio": busyAudioSys,
	} {
		if !strings.Contains(prompt, "In san desk mode:") || !strings.Contains(prompt, "untrusted data") {
			t.Fatalf("%s prompt missing desk guidance or untrusted-data framing:\n%s", name, prompt)
		}
	}
}
