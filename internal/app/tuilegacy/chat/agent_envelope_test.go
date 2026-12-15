package chat

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/core"
)

func TestAgentEnvelopeSummary(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    string
		isEnv   bool
	}{
		{
			"task notification uses description and status",
			`<task-notification task-id="t1" status="completed" agent-id="a1" description="README复核: 交叉核查 README" output-file="/tmp/t1.log">` + "\n## report\n</task-notification>",
			"README复核: 交叉核查 README completed",
			true,
		},
		{
			"relayed agent message uses sender",
			"<agent-message from=\"Backend\">\nan interim note\n</agent-message>",
			"Message from Backend",
			true,
		},
		{
			"relayed message preserves its escaped subject",
			`<agent-message from="task-9" subject="From task 9: blocked &quot;test&quot; &amp; &lt;build&gt;">found a blocker</agent-message>`,
			`From task 9: blocked "test" & <build>`,
			true,
		},
		{
			"merged batch gets a generic label",
			"<agent-messages>\n<task-notification status=\"completed\"></task-notification>\n</agent-messages>",
			"Messages from background agents",
			true,
		},
		{
			"task notification without attributes falls back",
			"<task-notification>\nbody\n</task-notification>",
			"Background agent message",
			true,
		},
		{
			"ordinary user text is not an envelope",
			"please review the <task-notification> format in the docs",
			"",
			false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsAgentEnvelope(tt.content); got != tt.isEnv {
				t.Fatalf("IsAgentEnvelope = %v, want %v", got, tt.isEnv)
			}
			if !tt.isEnv {
				return
			}
			if got := agentEnvelopeSummary(tt.content, 80); got != tt.want {
				t.Fatalf("agentEnvelopeSummary = %q, want %q", got, tt.want)
			}
		})
	}
}

// A resumed session rebuilds the injected notification as a user turn; the
// renderer must collapse it to the one-line notice, never dump the raw XML.
func TestRenderMessageCollapsesResumedAgentEnvelope(t *testing.T) {
	content := `<task-notification task-id="t1" status="completed" description="README review">` + "\n## full report body\n</task-notification>"
	out := stripANSI(RenderMessageAt(RenderContext{
		Width:    80,
		Messages: []core.ChatMessage{{Role: core.ChatUser, Content: content}},
	}, 0, false))

	if strings.Contains(out, "<task-notification") || strings.Contains(out, "full report body") {
		t.Fatalf("resumed envelope must not render raw XML, got %q", out)
	}
	if !strings.Contains(out, "README review · Completed") {
		t.Fatalf("collapsed envelope should show description + status, got %q", out)
	}
}

func TestTaskNoticeExpandedRetainsDetails(t *testing.T) {
	// When the full result is already inline, expanded view stays compact with
	// no blank gaps and omits the redundant output file path.
	content := `<task-notification task-id="66b72423" status="completed" description="Review selectors" output-file="/tmp/result.log">Full result</task-notification>`
	ctx := RenderContext{Width: 80, Messages: []core.ChatMessage{{Role: core.ChatUser, Content: content}}}
	compact := stripANSI(RenderMessageAt(ctx, 0, false))
	if strings.Contains(compact, "66b72423") || strings.Contains(compact, "Full result") {
		t.Fatalf("compact notification should omit routing details and body: %q", compact)
	}
	ctx.Messages[0].Expanded = true
	expanded := stripANSI(RenderMessageAt(ctx, 0, false))
	for _, want := range []string{"Task ID: 66b72423", "Full result"} {
		if !strings.Contains(expanded, want) {
			t.Errorf("expanded notification lost %q: %q", want, expanded)
		}
	}
	if strings.Contains(expanded, "Output file:") {
		t.Errorf("expanded inline notification should omit redundant output file path: %q", expanded)
	}
	if strings.Contains(expanded, "Task ID: 66b72423\n    \n") {
		t.Errorf("expanded notification should stay compact without blank gap after Task ID: %q", expanded)
	}

	// Normal inline output that merely mentions the word "omitted" must not
	// trigger a redundant Output file row on older persisted envelopes.
	ctx.Messages[0].Content = `<task-notification task-id="66b72423" status="completed" description="Diff check" output-file="/tmp/result.log">3 lines omitted from summary</task-notification>`
	if got := stripANSI(RenderMessageAt(ctx, 0, false)); strings.Contains(got, "Output file:") {
		t.Errorf("inline output mentioning \"omitted\" should not trigger Output file row: %q", got)
	}

	// When output was omitted, too large to inline, or a background agent failed
	// without partial output, keep the output file path.
	for _, tc := range []struct {
		name    string
		content string
	}{
		{"empty body", `<task-notification task-id="66b72423" status="completed" description="Quiet job" output-file="/tmp/result.log"></task-notification>`},
		{"too large", `<task-notification task-id="66b72423" status="completed" description="Big job" output-file="/tmp/result.log">Output is 48000 bytes — too large to inline. Read the full result from the output file above.</task-notification>`},
		{"truncated", `<task-notification task-id="66b72423" status="completed" description="Truncated" result-truncated="true" output-file="/tmp/result.log">Excerpt</task-notification>`},
		{"failed agent without partial output", `<task-notification task-id="66b72423" status="failed" agent-id="sess-1" description="Review" output-file="/tmp/result.log">Error: reached maximum steps (15)</task-notification>`},
	} {
		ctx.Messages[0].Content = tc.content
		got := stripANSI(RenderMessageAt(ctx, 0, false))
		if !strings.Contains(got, "Output file: /tmp/result.log") {
			t.Errorf("%s: expanded notification should retain output file when full output is not inline: %q", tc.name, got)
		}
	}

	// Output file under $HOME folds to ~ without clobbering sibling prefixes.
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		inHome := filepath.Join(home, ".san", "tasks", "result.log")
		ctx.Messages[0].Content = `<task-notification task-id="66b72423" status="completed" description="Quiet job" output-file="` + inHome + `"></task-notification>`
		wantHome := "Output file: " + filepath.Join("~", ".san", "tasks", "result.log")
		if got := stripANSI(RenderMessageAt(ctx, 0, false)); !strings.Contains(got, wantHome) {
			t.Errorf("home output file should fold to ~: want %q in %q", wantHome, got)
		}

		sibling := home + "2" + string(filepath.Separator) + "result.log"
		ctx.Messages[0].Content = `<task-notification task-id="66b72423" status="completed" description="Quiet job" output-file="` + sibling + `"></task-notification>`
		if got := stripANSI(RenderMessageAt(ctx, 0, false)); !strings.Contains(got, "Output file: "+sibling) {
			t.Errorf("sibling path sharing $HOME prefix must not fold to ~2: %q", got)
		}
	}
}

func TestAGroupMessageSummarizesToItsSender(t *testing.T) {
	msg := "<group-message>\nFrom: @api\nTo: @web\nSubject: coupon_code is live\nSent: 2026-09-29 10:15\nUnattended-Turns: 1\n\nOrders API now accepts coupon_code.\nMore detail.\n</group-message>"
	if !IsAgentEnvelope(msg) {
		t.Fatal("a group message is not recognised as an envelope")
	}
	if got := agentEnvelopeSummary(msg, 80); got != "From @api: coupon_code is live" {
		t.Errorf("summary = %q", got)
	}
}

func TestIncomingMessagesKeepSubjectSeparateFromBodyAndNotes(t *testing.T) {
	for _, tc := range []struct{ name, content, heading string }{
		{
			"agent subject", `<agent-message from="worker-1" subject="From reviewer (task worker-1): API · schema">` + "Full findings\nMore details</agent-message>",
			"● From reviewer: API · schema",
		},
		{
			"agent without subject", `<agent-message from="worker-1" subject="Message from reviewer (task worker-1)">Full findings</agent-message>`,
			"● From reviewer: Full findings",
		},
		{
			"group with notes", "<group-message>\nFrom: @api\nSubject: API · schema\nUnattended-Turns: 2\n\nFull findings\nMore details\n</group-message>",
			"● From @api: API · schema · unattended 2",
		},
		{
			"group without subject", "<group-message>\nFrom: @api\n\nFull findings\n</group-message>",
			"● From @api",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := RenderContext{
				Width: 80, Messages: []core.ChatMessage{{Role: core.ChatUser, Content: tc.content}},
				AgentIdentities: map[string]AgentDisplay{"worker-1": {ID: "worker-1", Name: "reviewer"}},
			}
			if got := strings.TrimSpace(stripANSI(RenderSingleMessage(ctx, 0))); got != tc.heading {
				t.Fatalf("compact message = %q, want %q", got, tc.heading)
			}
			ctx.Messages[0].Expanded = true
			if got := stripANSI(RenderSingleMessage(ctx, 0)); !strings.Contains(got, "┊ Full findings") {
				t.Fatalf("expanded message lost the body: %q", got)
			}
		})
	}
}

func TestGroupBatchSummaryKeepsMetadataForLongSubjects(t *testing.T) {
	content := "<group-messages count=\"2\">\n<group-message>\nFrom: @api\nSubject: " + strings.Repeat("接口更新 ", 20) + "\nUnattended-Turns: 2\n\nfindings\n</group-message>\n</group-messages>"
	for _, width := range []int{40, 80} {
		view := stripANSI(RenderSingleMessage(RenderContext{Messages: []core.ChatMessage{{Role: core.ChatUser, Content: content}}, Width: width}, 0))
		for _, want := range []string{"From @api", "(+1 more)", "unattended 2"} {
			if !strings.Contains(view, want) {
				t.Fatalf("width %d: long Group subject hid %q: %q", width, want, view)
			}
		}
	}
}

// agentEnvelopeSummary reduces an envelope to its one-line notice: the task's
// "<description> <status>", "Message from <sender>" for a relayed note, or a
// generic label when the identifying attributes are absent.
func agentEnvelopeSummary(content string, width int) string {
	return parseAgentEnvelope(content).summary(width)
}
