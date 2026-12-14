package chat

import (
	"strings"
	"testing"
	"time"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
)

func TestFormatWaitElapsed(t *testing.T) {
	tests := []struct {
		d    time.Duration
		want string
	}{
		{0, ""},
		{9 * time.Millisecond, ""},
		{10 * time.Millisecond, "10ms"},
		{320 * time.Millisecond, "320ms"},
		{999 * time.Millisecond, "999ms"},
		{time.Second, "1.0s"},
		{1250 * time.Millisecond, "1.2s"},
		{59*time.Second + 990*time.Millisecond, "59.9s"},
		{time.Minute, "1m 0s"},
		{2*time.Minute + 5*time.Second + 800*time.Millisecond, "2m 5s"},
	}
	for _, tc := range tests {
		if got := formatWaitElapsed(tc.d); got != tc.want {
			t.Fatalf("formatWaitElapsed(%v) = %q, want %q", tc.d, got, tc.want)
		}
	}
}

func TestWaitIndicatorSubSecondRenderAndClockTick(t *testing.T) {
	base := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	now := base
	w := NewWaitIndicator()
	w.now = func() time.Time { return now }
	ctx := tui.RenderContext{Theme: DarkTheme()}

	w.Start("")
	if got := ansi.Strip(strings.Join(w.Render(ctx, 80).Rows, "\n")); got != "✦ On it" {
		t.Fatalf("initial render = %q, want %q", got, "✦ On it")
	}

	now = base.Add(320 * time.Millisecond)
	w.TickClock()
	if w.frame != 0 {
		t.Fatalf("TickClock advanced star frame to %d, want 0", w.frame)
	}
	if got := ansi.Strip(strings.Join(w.Render(ctx, 80).Rows, "\n")); got != "✦ On it · 320ms" {
		t.Fatalf("320ms render = %q, want %q", got, "✦ On it · 320ms")
	}

	now = base.Add(1250 * time.Millisecond)
	w.Tick()
	if w.frame != 1 {
		t.Fatalf("Tick frame = %d, want 1", w.frame)
	}
	if got := ansi.Strip(strings.Join(w.Render(ctx, 80).Rows, "\n")); got != "✦ On it · 1.2s" {
		t.Fatalf("1.25s render = %q, want %q", got, "✦ On it · 1.2s")
	}

	now = base.Add(4250 * time.Millisecond)
	w.TickClock()
	if got := ansi.Strip(strings.Join(w.Render(ctx, 80).Rows, "\n")); got != "✦ Waiting for model · 4.2s" {
		t.Fatalf("4.25s render = %q, want %q", got, "✦ Waiting for model · 4.2s")
	}

	now = base.Add(65 * time.Second)
	w.TickClock()
	if got := ansi.Strip(strings.Join(w.Render(ctx, 80).Rows, "\n")); got != "✦ Waiting for model · 1m 5s" {
		t.Fatalf("65s render = %q, want %q", got, "✦ Waiting for model · 1m 5s")
	}
}
