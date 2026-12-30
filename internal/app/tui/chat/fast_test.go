package chat

import (
	"strings"
	"testing"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
)

func TestFastAnnotationAndAction(t *testing.T) {
	raw := FastAnnotation("Which file?", "Clarify scope?", "clarify")
	q, a, badge, ok := ParseFastAnnotation(raw)
	if !ok || q != "Which file?" || a != "Clarify scope?" || badge != "clarify" {
		t.Fatalf("ParseFastAnnotation = (%q, %q, %q, %v)", q, a, badge, ok)
	}

	rawMulti := FastAnnotation("line1\n\nline2", "answer body", "")
	qm, am, bm, okm := ParseFastAnnotation(rawMulti)
	if !okm || strings.Contains(qm, "\n\n") || am != "answer body" || bm != "" {
		t.Fatalf("multiline ParseFastAnnotation = (%q, %q, %q, %v)", qm, am, bm, okm)
	}

	rawMeta := FastAnnotationWithModel("What is goroutine?", "A lightweight thread.", "clarify", "Gemini 2.5 Flash", "low")
	qMeta, aMeta, bMeta, mMeta, eMeta, okMeta := ParseFastAnnotationWithModel(rawMeta)
	if !okMeta || qMeta != "What is goroutine?" || aMeta != "A lightweight thread." || bMeta != "clarify" || mMeta != "Gemini 2.5 Flash" || eMeta != "low" {
		t.Fatalf("ParseFastAnnotationWithModel = (%q, %q, %q, %q, %q, %v)", qMeta, aMeta, bMeta, mMeta, eMeta, okMeta)
	}

	ctx := tui.RenderContext{Theme: DarkTheme()}
	act := NewFastActionAnnotation("queued for next step")
	actOut := ansi.Strip(strings.Join(act.Render(ctx, 80), "\n"))
	if !strings.Contains(actOut, "auto") || !strings.Contains(actOut, "queued for next step") {
		t.Fatalf("action annotation render:\n%s", actOut)
	}
}
