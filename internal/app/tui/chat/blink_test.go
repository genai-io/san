package chat

import (
	"strings"
	"testing"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
)

func TestBlinkSideNoteStreamingAndReplay(t *testing.T) {
	note := NewBlinkNote("What Go version added sync.OnceFunc?", "")
	note.AppendDelta("Go 1.21 ")
	note.AppendDelta("introduced it.")

	ctx := tui.RenderContext{Theme: DarkTheme()}
	pendingOut := ansi.Strip(strings.Join(note.Render(ctx, 80), "\n"))
	if !strings.Contains(pendingOut, "blink") || !strings.Contains(pendingOut, "Go 1.21 introduced it.") {
		t.Fatalf("pending streaming render missing content:\n%s", pendingOut)
	}

	note.SetAnswer("Go 1.21 introduced it.", false)
	settledOut := ansi.Strip(strings.Join(note.Render(ctx, 80), "\n"))
	if !strings.Contains(settledOut, "blink") || !strings.Contains(settledOut, "Go 1.21 introduced it.") {
		t.Fatalf("settled render missing content:\n%s", settledOut)
	}

	raw := BlinkAnnotation("Which file?", "Clarify scope?", "clarify")
	q, a, badge, ok := ParseBlinkAnnotation(raw)
	if !ok || q != "Which file?" || a != "Clarify scope?" || badge != "clarify" {
		t.Fatalf("ParseBlinkAnnotation = (%q, %q, %q, %v)", q, a, badge, ok)
	}

	rawMulti := BlinkAnnotation("line1\n\nline2", "answer body", "")
	qm, am, bm, okm := ParseBlinkAnnotation(rawMulti)
	if !okm || strings.Contains(qm, "\n\n") || am != "answer body" || bm != "" {
		t.Fatalf("multiline ParseBlinkAnnotation = (%q, %q, %q, %v)", qm, am, bm, okm)
	}

	replayed := NewBlinkNoteSettled(q, a, badge)
	repOut := ansi.Strip(strings.Join(replayed.Render(ctx, 80), "\n"))
	if !strings.Contains(repOut, "clarify") || !strings.Contains(repOut, "Clarify scope?") {
		t.Fatalf("replayed clarify render missing content:\n%s", repOut)
	}

	act := NewBlinkActionAnnotation("queued for next step")
	actOut := ansi.Strip(strings.Join(act.Render(ctx, 80), "\n"))
	if !strings.Contains(actOut, "blink") || !strings.Contains(actOut, "queued for next step") {
		t.Fatalf("action annotation render:\n%s", actOut)
	}
}
