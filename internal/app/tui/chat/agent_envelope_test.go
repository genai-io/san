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
}
