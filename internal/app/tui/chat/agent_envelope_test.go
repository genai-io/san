package chat

import (
	"strings"
	"testing"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
)

func TestAgentEnvelopeTaskNoticeAndExpansion(t *testing.T) {
	raw := `<task-notification task-id="bg-123" status="completed" description="Run tests" output-file="/tmp/bg.log" result-truncated="true">All passed</task-notification>`
	if !IsAgentEnvelope(raw) {
		t.Fatal("expected IsAgentEnvelope true")
	}
	env := NewAgentEnvelope(raw, nil, nil)
	ctx := tui.RenderContext{Theme: DarkTheme()}

	collapsed := ansi.Strip(strings.Join(env.Render(ctx, 100), "\n"))
	if !strings.Contains(collapsed, "Run tests") || !strings.Contains(collapsed, "Completed") || !strings.Contains(collapsed, "ctrl+o to expand") {
		t.Fatalf("unexpected collapsed envelope:\n%s", collapsed)
	}
	if strings.Contains(collapsed, "All passed") {
		t.Fatalf("collapsed envelope should hide body:\n%s", collapsed)
	}

	env.SetExpanded(true)
	expanded := ansi.Strip(strings.Join(env.Render(ctx, 100), "\n"))
	if !strings.Contains(expanded, "Task ID: bg-123") || !strings.Contains(expanded, "All passed") || !strings.Contains(expanded, "Output file:") {
		t.Fatalf("unexpected expanded envelope:\n%s", expanded)
	}
}

func TestAgentEnvelopeIdentityAndGroupAndFlow(t *testing.T) {
	ctx := tui.RenderContext{Theme: LightTheme()}
	identities := map[string]AgentDisplay{
		"a1": {ID: "a1", Name: "reviewer", ColorKey: 0},
		"a2": {ID: "a2", Name: "reviewer", ColorKey: 1},
	}

	msgEnv := NewAgentEnvelope(`<agent-message from="a1" subject="From reviewer: Found a bug">details</agent-message>`, identities, nil)
	got := ansi.Strip(strings.Join(msgEnv.Render(ctx, 100), "\n"))
	if !strings.Contains(got, "From reviewer · a1: Found a bug") {
		t.Fatalf("expected disambiguated agent sender, got:\n%s", got)
	}

	groupEnv := NewAgentEnvelope("<group-message count=\"2\">\nFrom: @api\nSubject: schema ready\nUnattended-Turns: 2\n\nbody</group-message>", nil, nil)
	groupEnv.SetMemberColors(map[string]int{"api": 2})
	gotGroup := ansi.Strip(strings.Join(groupEnv.Render(ctx, 100), "\n"))
	if !strings.Contains(gotGroup, "From @api: schema ready") || !strings.Contains(gotGroup, "+1 more") {
		t.Fatalf("unexpected group envelope:\n%s", gotGroup)
	}

	flowEnv := NewAgentEnvelope(`<task-notification task-id="f1" scheduler="true" status="completed" agent-name="release" duration-ms="4000">Shipped **v2**</task-notification>`, nil, nil)
	gotFlow := ansi.Strip(strings.Join(flowEnv.Render(ctx, 100), "\n"))
	if !strings.Contains(gotFlow, "Flow · release · Completed · 4s") || !strings.Contains(gotFlow, "Shipped") {
		t.Fatalf("unexpected flow envelope:\n%s", gotFlow)
	}
}

func TestNewAgentNoticeAndAutopilotNotice(t *testing.T) {
	ctx := tui.RenderContext{Theme: DarkTheme()}
	n := NewAgentNotice("From @ops: deploy done · ok", map[string]int{"ops": 1})
	got := ansi.Strip(strings.Join(n.Render(ctx, 100), "\n"))
	if !strings.Contains(got, "From @ops: deploy done · ok") {
		t.Fatalf("unexpected agent notice:\n%s", got)
	}

	ap := NewAutopilotNotice("goal set: ship it", false)
	gotAP := ansi.Strip(strings.Join(ap.Render(ctx, 100), "\n"))
	if !strings.Contains(gotAP, "↳  autopilot · goal set: ship it") {
		t.Fatalf("unexpected autopilot notice:\n%s", gotAP)
	}

	// Long/multiline autopilot notices must wrap cleanly without embedded newlines.
	longAP := NewAutopilotNotice("goal set: line one\nline two with lots of extra detail to force wrapping", true)
	apRows := longAP.Render(ctx, 40)
	if len(apRows) < 3 {
		t.Fatalf("expected wrapped multiline autopilot notice, got %#v", apRows)
	}
	for i, row := range apRows {
		if strings.Contains(row, "\n") || ansi.Width(row) > 40 {
			t.Fatalf("autopilot row %d invalid (w=%d): %q", i, ansi.Width(row), row)
		}
	}

	// MemoryUpdateNotice must not duplicate "Memory · " and preserves 2-col hanging indent.
	memUpd := NewMemoryUpdateNotice("Memory · saved demo.md and updated very long description to trigger wrapping")
	memRows := memUpd.Render(ctx, 40)
	plainMem := ansi.Strip(strings.Join(memRows, "\n"))
	if strings.Contains(plainMem, "Memory · Memory ·") {
		t.Fatalf("duplicate Memory · prefix:\n%s", plainMem)
	}
	if !strings.HasPrefix(ansi.Strip(memRows[0]), MemoryMark+" Memory · ") || !strings.HasPrefix(ansi.Strip(memRows[1]), "  ") {
		t.Fatalf("unexpected memory update indentation: %#v", memRows)
	}

	// MemoryRecallNotice sanitizes newlines and AgentEnvelope normalizes ZWSP with "  ┊" rail.
	recRows := NewMemoryRecallNotice([]string{"note\ninjected"}, false).Render(ctx, 80)
	for i, row := range recRows {
		if strings.Contains(row, "\n") {
			t.Fatalf("memory recall row %d has embedded newline: %q", i, row)
		}
	}
	zwEnv := NewAgentEnvelope(`<task-notification task-id="t2" status="completed" description="Check">Line 1`+"\n\n\u200b\n\ufeff\nLine 2\n</task-notification>", nil, nil)
	zwEnv.SetExpanded(true)
	gotZW := ansi.Strip(strings.Join(zwEnv.Render(ctx, 80), "\n"))
	if !strings.Contains(gotZW, "  ┊ Line 1\n  ┊\n  ┊ Line 2\n") {
		t.Fatalf("AgentEnvelope failed ZWSP/rail normalization:\n%q", gotZW)
	}
}
