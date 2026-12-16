package chat

import (
	"strings"
	"testing"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
)

func TestRecapPendingAndSettled(t *testing.T) {
	ctx := tui.RenderContext{Theme: DarkTheme()}
	r := NewRecap()
	if !r.Active() {
		t.Fatal("expected pending recap active")
	}
	pending := ansi.Strip(strings.Join(r.Render(ctx, 80), "\n"))
	if !strings.Contains(pending, RecapMark) || !strings.Contains(pending, "Recapping") {
		t.Fatalf("unexpected pending recap:\n%s", pending)
	}

	r.Settle("2 files changed · 10m away", "You finished PR 1 and were about to run tests.")
	if r.Active() {
		t.Fatal("expected settled recap inactive")
	}
	settled := ansi.Strip(strings.Join(r.Render(ctx, 80), "\n"))
	if !strings.Contains(settled, RecapMark) || !strings.Contains(settled, "You finished PR 1") || !strings.Contains(settled, "2 files changed") {
		t.Fatalf("unexpected settled recap:\n%s", settled)
	}
}
