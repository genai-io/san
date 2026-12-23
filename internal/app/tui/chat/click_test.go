package chat

import (
	"strings"
	"testing"
	"time"

	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/toolresult"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/term"
)

func clickAt(app *tui.App, x, y int) {
	app.DispatchEvent(tui.MouseEvent{Type: tui.MousePress, Button: tui.MouseLeft, ScreenX: x, ScreenY: y})
	app.DispatchEvent(tui.MouseEvent{Type: tui.MouseRelease, Button: tui.MouseLeft, ScreenX: x, ScreenY: y})
	app.RenderNow()
}

func dragAcross(app *tui.App, x1, y1, x2, y2 int) {
	app.DispatchEvent(tui.MouseEvent{Type: tui.MousePress, Button: tui.MouseLeft, ScreenX: x1, ScreenY: y1})
	app.DispatchEvent(tui.MouseEvent{Type: tui.MouseDrag, Button: tui.MouseLeft, ScreenX: x2, ScreenY: y2})
	app.DispatchEvent(tui.MouseEvent{Type: tui.MouseRelease, Button: tui.MouseLeft, ScreenX: x2, ScreenY: y2})
	app.RenderNow()
}

func plainScreen(ht *term.Headless) string {
	return strings.Join(ht.ScreenLines(), "\n")
}

func findRowContaining(ht *term.Headless, needle string) int {
	for i, line := range ht.ScreenLines() {
		if strings.Contains(line, needle) {
			return i
		}
	}
	return -1
}

func TestClickToExpandDeskInboundAndPreserveSelection(t *testing.T) {
	body1 := "- alpha 1\n- alpha 2\n- alpha 3\n- alpha 4\n- alpha 5\n- alpha 6"
	body2 := "- beta 1\n- beta 2\n- beta 3\n- beta 4\n- beta 5\n- beta 6"
	card1 := NewDeskInbound("api", "First", "", body1)
	card2 := NewDeskInbound("web", "Second", "", body2)
	short := NewDeskInbound("ops", "Brief", "", "one line only")

	list := tui.NewList(card1, card2, short)
	sv := tui.Scroll(list).Primary()
	ht := term.NewHeadless(80, 30)
	app := tui.New(tui.Options{Terminal: ht, Mode: tui.ModeFullscreen})
	app.SetRoot(tui.VStack(sv.Fill()))
	app.RenderNow()

	screen := plainScreen(ht)
	if strings.Contains(screen, "alpha 6") || strings.Contains(screen, "beta 6") {
		t.Fatalf("expected both long cards collapsed initially:\n%s", screen)
	}

	previewRow := findRowContaining(ht, "beta 1")
	if previewRow < 0 {
		t.Fatalf("missing beta 1 row:\n%s", screen)
	}
	clickAt(app, 4, previewRow)

	screen = plainScreen(ht)
	if strings.Contains(screen, "alpha 6") || !strings.Contains(screen, "beta 6") {
		t.Fatalf("expected only card2 to expand on click:\n%s", screen)
	}

	bodyRow := findRowContaining(ht, "beta 6")
	dragAcross(app, 0, bodyRow, 20, bodyRow)
	if !strings.Contains(app.Selection(), "beta 6") {
		t.Fatalf("expected drag selection inside expanded body, got %q", app.Selection())
	}
	if !strings.Contains(plainScreen(ht), "beta 6") {
		t.Fatalf("drag selection must not collapse expanded DeskInbound")
	}

	clickAt(app, 4, bodyRow)
	if !strings.Contains(plainScreen(ht), "beta 6") {
		t.Fatalf("clicking expanded body must not collapse DeskInbound")
	}

	headerRow := findRowContaining(ht, "web · Second")
	clickAt(app, 4, headerRow)
	if strings.Contains(plainScreen(ht), "beta 6") {
		t.Fatalf("clicking expanded header should collapse DeskInbound:\n%s", plainScreen(ht))
	}

	shortRow := findRowContaining(ht, "ops · Brief")
	clickAt(app, 4, shortRow)
	if short.expanded {
		t.Fatal("non-foldable DeskInbound must ignore clicks")
	}
}

func TestClickToExpandToolCallsIndividually(t *testing.T) {
	sh1 := NewToolCall("s1", tool.ToolBash, `{"command":"seq 1 6"}`, 2, 4)
	sh1.SetResult("s1-l1\ns1-l2\ns1-l3\ns1-l4\ns1-l5\ns1-l6\n", false, toolresult.BashDetails{
		LineCount: 6,
		Tail:      "s1-l5\ns1-l6\n",
	})
	sh2 := NewToolCall("s2", tool.ToolBash, `{"command":"seq 10 15"}`, 2, 4)
	sh2.SetResult("s2-l1\ns2-l2\ns2-l3\ns2-l4\ns2-l5\ns2-l6\n", false, toolresult.BashDetails{
		LineCount: 6,
		Tail:      "s2-l5\ns2-l6\n",
	})
	readCall := NewToolCall("r1", tool.ToolRead, `{"path":"main.go"}`, 4, 4)
	readCall.SetResult("package main\nfunc uniqueBodyToken() {}\n", false, nil)

	editCall := NewToolCall("e1", tool.ToolEdit, `{"file_path":"a.go","old_string":"oldVal","new_string":"newVal"}`, 4, 4)
	editCall.SetResult("updated", false, toolresult.FileChangeDetails{
		AddedLines:   1,
		RemovedLines: 1,
		UnifiedDiff:  "@@ -1,1 +1,1 @@\n-oldVal\n+newVal\n",
	})

	askCall := NewToolCall("q1", tool.ToolAskUserQuestion, `{"question":"Proceed?"}`, 4, 4)
	askCall.SetResult("User responses:\nProceed? → Yes", false, nil)

	list := tui.NewList(sh1, sh2, readCall, editCall, askCall)
	sv := tui.Scroll(list).Primary()
	ht := term.NewHeadless(90, 45)
	app := tui.New(tui.Options{Terminal: ht, Mode: tui.ModeFullscreen})
	app.SetRoot(tui.VStack(sv.Fill()))
	app.RenderNow()

	// Click sh2's collapsed preview — only sh2 expands.
	sh2PreviewRow := findRowContaining(ht, "s2-l5")
	if sh2PreviewRow < 0 {
		t.Fatalf("missing sh2 preview row:\n%s", plainScreen(ht))
	}
	clickAt(app, 6, sh2PreviewRow)
	screen := plainScreen(ht)
	if strings.Contains(screen, "s1-l1") || !strings.Contains(screen, "s2-l1") {
		t.Fatalf("expected only sh2 to expand:\n%s", screen)
	}

	// Clicking inside sh2's expanded output keeps it open; clicking its command header collapses it.
	sh2OutRow := findRowContaining(ht, "s2-l1")
	clickAt(app, 6, sh2OutRow)
	if !strings.Contains(plainScreen(ht), "s2-l1") {
		t.Fatal("clicking expanded shell output must not collapse tool")
	}
	sh2CmdRow := findRowContaining(ht, "seq 10 15")
	clickAt(app, 6, sh2CmdRow)
	if strings.Contains(plainScreen(ht), "s2-l1") {
		t.Fatalf("clicking expanded shell header should collapse tool:\n%s", plainScreen(ht))
	}

	// Click Read tool summary to inspect file content, then click header to collapse.
	readRow := findRowContaining(ht, "main.go")
	if readRow < 0 {
		t.Fatalf("missing Read tool row:\n%s", plainScreen(ht))
	}
	clickAt(app, 4, readRow)
	if !strings.Contains(plainScreen(ht), "uniqueBodyToken") {
		t.Fatalf("expected Read tool to expand on click:\n%s", plainScreen(ht))
	}
	readHeaderRow := findRowContaining(ht, "Read")
	clickAt(app, 4, readHeaderRow)
	if strings.Contains(plainScreen(ht), "uniqueBodyToken") {
		t.Fatalf("expected Read tool header click to collapse:\n%s", plainScreen(ht))
	}

	// Edit tool: clicking inside inline diff does not expand raw JSON input, clicking header does.
	diffRow := findRowContaining(ht, "+ newVal")
	if diffRow < 0 {
		t.Fatalf("missing Edit diff row:\n%s", plainScreen(ht))
	}
	clickAt(app, 6, diffRow)
	if editCall.expanded {
		t.Fatal("clicking Edit inline diff must not toggle raw expanded mode")
	}
	editHeaderRow := findRowContaining(ht, "a.go")
	clickAt(app, 4, editHeaderRow)
	if !editCall.expanded {
		t.Fatal("clicking Edit header should expand")
	}

	// AskUserQuestion ignores clicks.
	askRow := findRowContaining(ht, "Proceed?")
	clickAt(app, 4, askRow)
	if askCall.expanded {
		t.Fatal("AskUserQuestion must ignore clicks")
	}
}

func TestClickToExpandEnvelopeAndThinking(t *testing.T) {
	env := NewEnvelope(`<task-notification task-id="t1" status="completed" description="Run tests">All 42 specs passed</task-notification>`, nil, nil)
	msg := NewAssistantMessage(ThinkingCollapsed)
	msg.SetThinking("Checking edge cases carefully", 2*time.Second)
	msg.SetText("Here is the final answer.")
	msg.Finish(false)

	list := tui.NewList(env, msg)
	sv := tui.Scroll(list).Primary()
	ht := term.NewHeadless(90, 25)
	app := tui.New(tui.Options{Terminal: ht, Mode: tui.ModeFullscreen})
	app.SetRoot(tui.VStack(sv.Fill()))
	app.RenderNow()

	envRow := findRowContaining(ht, "Run tests")
	clickAt(app, 4, envRow)
	if !strings.Contains(plainScreen(ht), "All 42 specs passed") {
		t.Fatalf("expected Envelope to expand on click:\n%s", plainScreen(ht))
	}
	bodyRow := findRowContaining(ht, "All 42 specs passed")
	clickAt(app, 4, bodyRow)
	if !strings.Contains(plainScreen(ht), "All 42 specs passed") {
		t.Fatal("clicking Envelope body must not collapse it")
	}
	clickAt(app, 4, envRow)
	if strings.Contains(plainScreen(ht), "All 42 specs passed") {
		t.Fatal("clicking Envelope header should collapse it")
	}

	// Click "✦ Thought for 2.0s" to expand thinking; clicking answer body must not collapse it.
	thoughtRow := findRowContaining(ht, "Thought for")
	if thoughtRow < 0 {
		t.Fatalf("missing collapsed thinking row:\n%s", plainScreen(ht))
	}
	clickAt(app, 4, thoughtRow)
	if !strings.Contains(plainScreen(ht), "Checking edge cases carefully") {
		t.Fatalf("expected thinking block to expand on click:\n%s", plainScreen(ht))
	}
	answerRow := findRowContaining(ht, "Here is the final answer.")
	clickAt(app, 4, answerRow)
	if !strings.Contains(plainScreen(ht), "Checking edge cases carefully") {
		t.Fatal("clicking assistant answer body must not collapse thinking")
	}
	expandedThoughtRow := findRowContaining(ht, "Checking edge cases carefully")
	clickAt(app, 4, expandedThoughtRow)
	if strings.Contains(plainScreen(ht), "Checking edge cases carefully") {
		t.Fatal("clicking expanded thinking first row should collapse it")
	}
}
