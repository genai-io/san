package chat

import (
	"strings"
	"testing"
	"time"

	"github.com/genai-io/san/internal/tool"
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
	if got := ansi.Strip(strings.Join(w.Render(ctx, 80), "\n")); got != "✦ On it" {
		t.Fatalf("initial render = %q, want %q", got, "✦ On it")
	}

	now = base.Add(320 * time.Millisecond)
	w.TickClock()
	if w.frame != 0 {
		t.Fatalf("TickClock advanced star frame to %d, want 0", w.frame)
	}
	if got := ansi.Strip(strings.Join(w.Render(ctx, 80), "\n")); got != "✦ On it · 320ms" {
		t.Fatalf("320ms render = %q, want %q", got, "✦ On it · 320ms")
	}

	now = base.Add(1250 * time.Millisecond)
	w.Tick()
	if w.frame != 1 {
		t.Fatalf("Tick frame = %d, want 1", w.frame)
	}
	if got := ansi.Strip(strings.Join(w.Render(ctx, 80), "\n")); got != "✦ On it · 1.2s" {
		t.Fatalf("1.25s render = %q, want %q", got, "✦ On it · 1.2s")
	}

	now = base.Add(4250 * time.Millisecond)
	w.TickClock()
	if got := ansi.Strip(strings.Join(w.Render(ctx, 80), "\n")); got != "✦ Thinking · 4.2s" {
		t.Fatalf("4.25s render = %q, want %q", got, "✦ Thinking · 4.2s")
	}

	now = base.Add(65 * time.Second)
	w.TickClock()
	if got := ansi.Strip(strings.Join(w.Render(ctx, 80), "\n")); got != "✦ Thinking · 1m 5s" {
		t.Fatalf("65s render = %q, want %q", got, "✦ Thinking · 1m 5s")
	}
}

func TestWaitIndicatorVisibilityAlignedWithLegacy(t *testing.T) {
	base := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		name           string
		active         bool
		label          string
		elapsed        time.Duration
		trackerVisible bool
		queueVisible   bool
		want           bool
	}{
		{name: "inactive", active: false, want: false},
		{name: "running task and queued prompt hide On it", active: true, elapsed: time.Second, trackerVisible: true, queueVisible: true, want: false},
		{name: "queued prompt alone hides On it", active: true, elapsed: time.Second, queueVisible: true, want: false},
		{name: "running task alone hides On it", active: true, elapsed: time.Second, trackerVisible: true, want: false},
		{name: "no other indicators shows On it", active: true, elapsed: time.Second, want: true},
		{name: "quiet Thinking yields to running task with queue", active: true, elapsed: WaitQuietAfter, trackerVisible: true, queueVisible: true, want: false},
		{name: "quiet Thinking yields to running task alone", active: true, elapsed: WaitQuietAfter, trackerVisible: true, want: false},
		{name: "quiet Thinking stays visible with queued prompt only", active: true, elapsed: WaitQuietAfter, queueVisible: true, want: true},
		{name: "quiet Thinking stays visible alone", active: true, elapsed: WaitQuietAfter, want: true},
		{name: "retrying stays visible with tasks and queue", active: true, label: "Retrying · attempt 2", elapsed: time.Second, trackerVisible: true, queueVisible: true, want: true},
		{name: "compacting stays visible with tasks", active: true, label: "Compacting context…", elapsed: time.Second, trackerVisible: true, want: true},
		{name: "tool progress stays visible with tasks", active: true, label: FormatToolProgressLabel("Bash"), elapsed: time.Second, trackerVisible: true, want: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			now := base
			w := NewWaitIndicator()
			w.now = func() time.Time { return now }
			if tc.active {
				w.Start(tc.label)
				now = base.Add(tc.elapsed)
			}
			if got := w.Visible(tc.trackerVisible, tc.queueVisible); got != tc.want {
				t.Fatalf("Visible(tracker=%v, queue=%v) = %v, want %v", tc.trackerVisible, tc.queueVisible, got, tc.want)
			}
		})
	}
}

func TestFormatToolProgressLabel(t *testing.T) {
	cases := map[string]string{
		"Bash":                   "Drafting command…",
		"PowerShell":             "Drafting command…",
		"Subagent":               "Delegating…",
		"Peer":                   "Messaging peer…",
		"Read":                   "Reading…",
		"Edit":                   "Editing…",
		"Write":                  "Writing…",
		"WebSearch":              "Searching…",
		"WebFetch":               "Fetching…",
		"AskUserQuestion":        "Drafting question…",
		"Skill":                  "Loading skill…",
		"Cron":                   "Scheduling…",
		"mcp__github__list_prs":  "Calling github…",
		"mcp__broken":            "Calling MCP…",
		"SomeCustomInternalTool": "Working…",
	}
	for toolName, want := range cases {
		if got := FormatToolProgressLabel(toolName); got != want {
			t.Errorf("FormatToolProgressLabel(%q) = %q, want %q", toolName, got, want)
		}
	}
}

func TestWaitIndicatorPhaseResetAndByteProgress(t *testing.T) {
	base := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	now := base
	w := NewWaitIndicator()
	w.now = func() time.Time { return now }
	ctx := tui.RenderContext{Theme: DarkTheme()}

	// Model spends 35s thinking in generic wait phase.
	w.Start("")
	now = base.Add(35 * time.Second)
	if got := ansi.Strip(strings.Join(w.Render(ctx, 80), "\n")); got != "✦ Thinking · 35.0s" {
		t.Fatalf("generic wait = %q, want %q", got, "✦ Thinking · 35.0s")
	}

	// Transitioning to "Drafting command…" must reset phase elapsed time rather than carrying over 35s.
	if !w.StartProgress(FormatToolProgressLabel("Bash"), 512) {
		t.Fatalf("expected initial StartProgress to report dirty")
	}
	if got := ansi.Strip(strings.Join(w.Render(ctx, 80), "\n")); got != "✦ Drafting command…" {
		t.Fatalf("fresh phase render = %q, want %q", got, "✦ Drafting command…")
	}
	// Duplicate progress below 1 KB must not force redundant re-renders.
	if w.StartProgress(FormatToolProgressLabel("Bash"), 800) {
		t.Fatalf("expected unchanged sub-KB StartProgress to skip invalidation")
	}

	// Growing payload >= 1 KB surfaces streaming size alongside phase elapsed time.
	now = base.Add(36*time.Second + 500*time.Millisecond)
	if !w.StartProgress(FormatToolProgressLabel("Bash"), 2458) {
		t.Fatalf("expected KB transition to report dirty")
	}
	if got := ansi.Strip(strings.Join(w.Render(ctx, 80), "\n")); got != "✦ Drafting command… · 2.4 KB · 1.5s" {
		t.Fatalf("byte progress render = %q, want %q", got, "✦ Drafting command… · 2.4 KB · 1.5s")
	}
}

func TestWaitIndicatorTickClockDeduplicatesAfterQuiet(t *testing.T) {
	base := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	now := base
	w := NewWaitIndicator()
	w.now = func() time.Time { return now }
	ctx := tui.RenderContext{Theme: DarkTheme()}

	w.Start("")
	// Render right before quiet threshold.
	now = base.Add(WaitQuietAfter - 100*time.Millisecond)
	_ = w.Render(ctx, 80)

	// Crossing WaitQuietAfter must invalidate to switch "On it" -> "Thinking".
	now = base.Add(WaitQuietAfter)
	if !w.TickClock() {
		t.Fatalf("expected TickClock to invalidate when transitioning to quiet Thinking")
	}
	_ = w.Render(ctx, 80)

	// Past 1 minute, elapsed text changes only once per second; sub-second ticks
	// must be deduplicated even though isQuiet(now) remains true.
	now = base.Add(65 * time.Second)
	if !w.TickClock() {
		t.Fatalf("expected TickClock to invalidate on 1m 5s transition")
	}
	now = base.Add(65*time.Second + 90*time.Millisecond)
	if w.TickClock() {
		t.Fatalf("expected unchanged 1m 5s sub-second tick to skip invalidation")
	}
}

func TestFormatToolProgressLabelDeferredAndScript(t *testing.T) {
	if got := FormatToolProgressLabel(tool.ToolToolSearch); got != "Searching tools…" {
		t.Fatalf("FormatToolProgressLabel(ToolSearch) = %q, want Searching tools…", got)
	}
	if got := FormatToolProgressLabel(tool.ToolToolScript); got != "Running script…" {
		t.Fatalf("FormatToolProgressLabel(ToolScript) = %q, want Running script…", got)
	}
}

func TestWaitIndicatorModelHint(t *testing.T) {
	w := NewWaitIndicator()
	base := time.Date(2026, 4, 14, 10, 0, 0, 0, time.UTC)
	now := base
	w.now = func() time.Time { return now }
	ctx := tui.RenderContext{Theme: DarkTheme()}

	w.SetModel("Claude Opus")
	w.Start("")
	now = base.Add(1200 * time.Millisecond)
	onIt := ansi.Strip(strings.Join(w.Render(ctx, 80), "\n"))
	if !strings.Contains(onIt, "On it · Claude Opus · 1.2s") {
		t.Fatalf("routine On it missing model hint: %q", onIt)
	}

	now = base.Add(WaitQuietAfter + 500*time.Millisecond)
	w.TickClock()
	thinking := ansi.Strip(strings.Join(w.Render(ctx, 80), "\n"))
	if !strings.Contains(thinking, "Thinking · Claude Opus · 4.5s") {
		t.Fatalf("quiet Thinking missing model hint: %q", thinking)
	}

	// Explicit labels omit the model hint so status rows stay uncluttered.
	w.Start("Compacting context…")
	comp := ansi.Strip(strings.Join(w.Render(ctx, 80), "\n"))
	if strings.Contains(comp, "Claude Opus") {
		t.Fatalf("explicit label should omit model hint: %q", comp)
	}
}
