package chat

import (
	"strings"
	"testing"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
)

func TestBlinkAnnotationAndAction(t *testing.T) {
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

	ctx := tui.RenderContext{Theme: DarkTheme()}
	act := NewBlinkActionAnnotation("queued for next step")
	actOut := ansi.Strip(strings.Join(act.Render(ctx, 80), "\n"))
	if !strings.Contains(actOut, "blink") || !strings.Contains(actOut, "queued for next step") {
		t.Fatalf("action annotation render:\n%s", actOut)
	}
}
