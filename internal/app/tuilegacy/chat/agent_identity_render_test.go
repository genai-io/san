package chat

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"
	"github.com/genai-io/san/internal/app/tuilegacy/widgets"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/tool/toolresult"
)

func TestAgentIdentityColorAcrossLifecycle(t *testing.T) {
	oldProfile, wasDark := lipgloss.Writer.Profile, widgets.IsDarkBackground()
	lipgloss.Writer.Profile = colorprofile.TrueColor
	t.Cleanup(func() {
		lipgloss.Writer.Profile = oldProfile
		if wasDark {
			widgets.InitTheme("dark")
		} else {
			widgets.InitTheme("light")
		}
	})
	for slot := range memberPalette {
		identity := AgentDisplay{ID: "worker-route", Name: "reviewer", ColorKey: slot}
		identities := map[string]AgentDisplay{"spawn": identity, "worker-route": identity, "native-session": identity}
		for _, theme := range []string{"light", "dark"} {
			widgets.InitTheme(theme)
			for _, width := range []int{32, 40, 100} {
				call := core.ToolCall{ID: "spawn", Name: "Agent", Input: `{"name":"reviewer","description":"Check"}`}
				params := ToolCallsParams{AgentPreviewLines: 1, ToolCalls: []core.ToolCall{call}, PendingCalls: []core.ToolCall{call}, Width: width,
					AgentIdentities: identities, ToolStartedAt: map[string]time.Time{call.ID: time.Now()}}
				header := renderAgentHeading("reviewer: Check", width, "●", memberPalette[slot])
				live := RenderToolCalls(params)
				spinner := RenderPendingToolSpinner(PendingToolSpinnerParams{
					PendingCalls: params.PendingCalls, CurrentIdx: 0, Width: width, AgentPreviewLines: params.AgentPreviewLines,
					AgentIdentities: identities, ToolStartedAt: params.ToolStartedAt,
				})
				if spinner != live {
					t.Fatalf("pending spinner lost identity: %q != %q", spinner, live)
				}
				label := lipgloss.NewStyle().Foreground(memberPalette[slot]).Render("reviewer")
				if !strings.Contains(strings.SplitN(live, "\n", 2)[0], label) || !strings.Contains(live, toolResultStyle.Render(": Check")) {
					t.Fatalf("%s width %d: live identity changed: %q", theme, width, live)
				}
				params.ResultMap = map[string]ToolResultData{call.ID: {ToolName: "Agent", Content: "Useful finding", Details: toolresult.AgentDetails{}}}
				finished := RenderToolCalls(params)
				if !strings.HasPrefix(finished, header+toolResultStyle.Render(" · ")+toolResultStyle.Render("Finished")+"\n") || !strings.Contains(finished, toolResultStyle.Render("Useful finding")) {
					t.Fatalf("%s width %d: completion changed color or brightened body: %q", theme, width, finished)
				}
				input := `{"to":"worker-route","subject":"Check limits","message":"Verify limits"}`
				params.ToolCalls = []core.ToolCall{{ID: "mail", Name: "SendMessage", Input: input}}
				mail := RenderToolCalls(params)
				nameStyle := lipgloss.NewStyle().Foreground(memberPalette[slot]).Bold(true)
				if strings.Contains(ansi.Strip(mail), "worker-route") || !strings.Contains(mail, nameStyle.Render("reviewer")) || params.ToolCalls[0].Input != input {
					t.Fatalf("%s width %d: message identity or routing input changed: %q", theme, width, mail)
				}
				ctx := RenderContext{Width: width, AgentIdentities: identities, Messages: []core.ChatMessage{
					{Role: core.ChatUser, Content: `<agent-message from="worker-route">Boundary safe</agent-message>`},
				}}
				received := strings.TrimPrefix(RenderMessageAt(ctx, 0, false), "\n")
				if !strings.Contains(received, nameStyle.Render("reviewer")) || !strings.Contains(ansi.Strip(received), "Boundary safe") {
					t.Fatalf("%s width %d: sender identity changed: %q", theme, width, received)
				}
				notice := parseAgentEnvelope(`<task-notification task-id="worker-route" status="failed" description="Check limits">Error: provider unavailable</task-notification>`).renderWithIdentity(ctx)
				identityStyle := lipgloss.NewStyle().Foreground(memberPalette[slot])
				if !strings.Contains(notice, identityStyle.Render("●")) || !strings.Contains(ansi.Strip(notice), "reviewer") || !strings.Contains(ansi.Strip(notice), "Failed") {
					t.Fatalf("%s width %d: failure changed identity or lost outcome: %q", theme, width, notice)
				}
				if !strings.Contains(notice, backgroundStatusStyle("failed").Render("Failed")) {
					t.Fatalf("failure lost its separate error color: %q", notice)
				}
				for _, view := range []string{mail, received, notice} {
					if strings.Count(strings.TrimSuffix(view, "\n"), "\n") != 0 || ansi.StringWidth(strings.TrimSuffix(view, "\n")) > width {
						t.Fatalf("identity message exceeds one bounded row: %q", view)
					}
				}
			}
		}
	}
}

func TestAgentIdentityPaletteExcludesRed(t *testing.T) {
	for slot, tone := range memberPalette {
		for _, hex := range []string{tone.Dark, tone.Light} {
			rgb, err := strconv.ParseUint(strings.TrimPrefix(hex, "#"), 16, 24)
			if err != nil {
				t.Fatalf("slot %d has invalid color %q: %v", slot, hex, err)
			}
			r, g, b := float64(rgb>>16), float64((rgb>>8)&255), float64(rgb&255)
			if r <= g || r <= b {
				continue
			}
			hue := 60 * (g - b) / (r - min(g, b))
			if hue < 0 {
				hue += 360
			}
			if hue < 20 || hue > 340 {
				t.Errorf("slot %d uses alert-like red %s (hue %.1f)", slot, hex, hue)
			}
		}
	}
}

func TestAgentIdentityDuplicateAndUnknownNames(t *testing.T) {
	first := AgentDisplay{ID: "worker-one", Name: "reviewer", ColorKey: 0}
	identities := map[string]AgentDisplay{"worker-one": first, "spawn-one": first}
	if got := AgentDisplayName(first, identities); got != "reviewer" {
		t.Fatalf("aliases falsely made a duplicate name: %q", got)
	}
	identities["worker-two"] = AgentDisplay{ID: "worker-two", Name: "reviewer", ColorKey: 1}
	if got := AgentDisplayName(first, identities); got != "reviewer · worker-one" {
		t.Fatalf("duplicate name lacks stable ID: %q", got)
	}
	id := "unresolved-agent-123456789abcdef"
	got := ansi.Strip(renderAgentMessageLine("●", "To", id, "Check", 32, nil, nil, nil))
	if strings.Contains(got, id) || !strings.Contains(got, shortAgentDisplayID(id)) || ansi.StringWidth(got) > 32 {
		t.Fatalf("unknown recipient lacks bounded ID fallback: %q", got)
	}
}
