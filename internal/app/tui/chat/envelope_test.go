package chat

import (
	"strings"
	"testing"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
)

func TestEnvelopeShellResultAndExpansion(t *testing.T) {
	raw := `<shell-result task-id="bg-123" status="completed" description="Run tests" output-file="/tmp/bg.log" result-truncated="true">All passed</shell-result>`
	if !IsEnvelope(raw) {
		t.Fatal("expected IsEnvelope true")
	}
	env := NewEnvelope(raw, nil, nil)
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

func TestEnvelopeAgentResultAndExpansion(t *testing.T) {
	raw := `<agent-result name="reviewer" status="completed" description="Review PR">No blocking issues found.</agent-result>`
	if !IsEnvelope(raw) {
		t.Fatal("expected IsEnvelope true for agent-result")
	}
	identities := map[string]AgentDisplay{
		"reviewer": {ID: "reviewer", Name: "reviewer", ColorKey: 1},
	}
	env := NewEnvelope(raw, identities, nil)
	ctx := tui.RenderContext{Theme: DarkTheme()}

	collapsed := ansi.Strip(strings.Join(env.Render(ctx, 100), "\n"))
	if !strings.Contains(collapsed, "reviewer") || !strings.Contains(collapsed, "Completed") || !strings.Contains(collapsed, "ctrl+o to expand") {
		t.Fatalf("unexpected collapsed agent-result envelope:\n%s", collapsed)
	}
	if strings.Contains(collapsed, "No blocking issues found.") {
		t.Fatalf("collapsed agent-result envelope should hide body:\n%s", collapsed)
	}

	env.SetExpanded(true)
	expanded := ansi.Strip(strings.Join(env.Render(ctx, 100), "\n"))
	if !strings.Contains(expanded, "Agent: reviewer") || !strings.Contains(expanded, "No blocking issues found.") {
		t.Fatalf("unexpected expanded agent-result envelope:\n%s", expanded)
	}

	failed := NewEnvelope(`<agent-result name="reviewer" status="failed" output-file="/tmp/reviewer.log">Error: reached max steps</agent-result>`, identities, nil)
	failed.SetExpanded(true)
	failedOut := ansi.Strip(strings.Join(failed.Render(ctx, 100), "\n"))
	if !strings.Contains(failedOut, "Output file: /tmp/reviewer.log") {
		t.Fatalf("expanded failed agent-result hid output file:\n%s", failedOut)
	}
}

func TestEnvelopeIdentityAndGroup(t *testing.T) {
	ctx := tui.RenderContext{Theme: LightTheme()}
	identities := map[string]AgentDisplay{
		"a1": {ID: "a1", Name: "reviewer", ColorKey: 0},
		"a2": {ID: "a2", Name: "reviewer", ColorKey: 1},
	}

	msgEnv := NewEnvelope(`<agent-message from="a1" subject="From reviewer: Found a bug">details</agent-message>`, identities, nil)
	got := ansi.Strip(strings.Join(msgEnv.Render(ctx, 100), "\n"))
	if !strings.Contains(got, "From reviewer · a1: Found a bug") {
		t.Fatalf("expected disambiguated agent sender, got:\n%s", got)
	}

	groupEnv := NewEnvelope("<group-message count=\"2\">\nFrom: @api\nSubject: schema ready\nUnattended-Turns: 2\n\nbody</group-message>", nil, nil)
	groupEnv.SetMemberColors(map[string]int{"api": 2})
	gotGroup := ansi.Strip(strings.Join(groupEnv.Render(ctx, 100), "\n"))
	if !strings.Contains(gotGroup, "From @api: schema ready") || !strings.Contains(gotGroup, "+1 more") {
		t.Fatalf("unexpected group envelope:\n%s", gotGroup)
	}
}

func TestNewAgentAnnotationAndAutopilotAnnotation(t *testing.T) {
	ctx := tui.RenderContext{Theme: DarkTheme()}
	n := NewAgentAnnotation("From @ops: deploy done · ok", map[string]int{"ops": 1})
	got := ansi.Strip(strings.Join(n.Render(ctx, 100), "\n"))
	if !strings.Contains(got, "From @ops: deploy done · ok") {
		t.Fatalf("unexpected agent annotation:\n%s", got)
	}

	ap := NewAutopilotAnnotation("goal set: ship it", false)
	gotAP := ansi.Strip(strings.Join(ap.Render(ctx, 100), "\n"))
	if !strings.Contains(gotAP, "↳  autopilot · goal set: ship it") {
		t.Fatalf("unexpected autopilot annotation:\n%s", gotAP)
	}

	longAP := NewAutopilotAnnotation("goal set: line one\nline two with lots of extra detail to force wrapping", true)
	apRows := longAP.Render(ctx, 40)
	if len(apRows) < 3 {
		t.Fatalf("expected wrapped multiline autopilot annotation, got %#v", apRows)
	}
	for i, row := range apRows {
		if strings.Contains(row, "\n") || ansi.Width(row) > 40 {
			t.Fatalf("autopilot row %d invalid (w=%d): %q", i, ansi.Width(row), row)
		}
	}

	memUpd := NewMemoryUpdateAnnotation("Memory · saved demo.md and updated very long description to trigger wrapping")
	memRows := memUpd.Render(ctx, 40)
	plainMem := ansi.Strip(strings.Join(memRows, "\n"))
	if strings.Contains(plainMem, "Memory · Memory ·") {
		t.Fatalf("duplicate Memory · prefix:\n%s", plainMem)
	}
	if !strings.HasPrefix(ansi.Strip(memRows[0]), MemoryMark+" Memory · ") || !strings.HasPrefix(ansi.Strip(memRows[1]), "  ") {
		t.Fatalf("unexpected memory update indentation: %#v", memRows)
	}

	recRows := NewMemoryRecallAnnotation([]string{"note\ninjected"}, false).Render(ctx, 80)
	for i, row := range recRows {
		if strings.Contains(row, "\n") {
			t.Fatalf("memory recall row %d has embedded newline: %q", i, row)
		}
	}
	zwEnv := NewEnvelope(`<shell-result task-id="t2" status="completed" description="Check">Line 1`+"\n\n\u200b\n\ufeff\nLine 2\n</shell-result>", nil, nil)
	zwEnv.SetExpanded(true)
	gotZW := ansi.Strip(strings.Join(zwEnv.Render(ctx, 80), "\n"))
	if !strings.Contains(gotZW, "  ┊ Line 1\n  ┊\n  ┊ Line 2\n") {
		t.Fatalf("Envelope failed ZWSP/rail normalization:\n%q", gotZW)
	}
}
