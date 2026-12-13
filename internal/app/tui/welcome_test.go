package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/genai-io/san/internal/app/tui/widgets"
)

func TestWelcomeBannerLayoutAndScrollbackRoundTrip(t *testing.T) {
	prevDark := widgets.IsDarkBackground()
	defer func() {
		if prevDark {
			widgets.InitTheme("dark")
		} else {
			widgets.InitTheme("light")
		}
	}()

	info := welcomeInfo{
		Version: "1.25.10",
		Model:   "claude-sonnet-4-6 (high)",
		CWD:     "/workspace/genai-io/san",
		Width:   80,
	}

	plain := plainWelcome(info)
	if ansi.Strip(plain) != plain {
		t.Fatalf("plainWelcome emitted ANSI escapes: %q", plain)
	}
	if !strings.HasPrefix(plain, "\n") || strings.HasSuffix(plain, "\n") {
		t.Fatalf("plainWelcome spacing violated (want leading newline, no trailing newline): %q", plain)
	}

	plainRows := strings.Split(plain, "\n")
	if len(plainRows) != 4 { // leading blank + 3 emblem rows
		t.Fatalf("plainWelcome row count = %d, want 4:\n%s", len(plainRows), plain)
	}
	for i, row := range plainRows {
		if row != strings.TrimRight(row, " ") {
			t.Errorf("plain row %d has trailing spaces: %q", i, row)
		}
		if w := ansi.StringWidth(row); w >= info.Width {
			t.Errorf("plain row %d width = %d, want < %d", i, w, info.Width)
		}
	}

	// Colored dark and light themes must share the exact row count, adapt their
	// ANSI colors, stay within width, and round-trip through scrollback parsing
	// without wrapping or trailing padding.
	var renderedByTheme [2]string
	for idx, theme := range []string{"dark", "light"} {
		widgets.InitTheme(theme)
		got := renderWelcome(info)
		renderedByTheme[idx] = got
		if got == ansi.Strip(got) {
			t.Fatalf("%s renderWelcome emitted no ANSI styling: %q", theme, got)
		}
		rows := strings.Split(got, "\n")
		if len(rows) != len(plainRows) {
			t.Fatalf("%s colored row count = %d, want %d", theme, len(rows), len(plainRows))
		}
		for i, row := range rows {
			stripped := ansi.Strip(row)
			if stripped != strings.TrimRight(stripped, " ") {
				t.Errorf("%s row %d has trailing spaces: %q", theme, i, stripped)
			}
			if w := ansi.StringWidth(row); w >= info.Width {
				t.Errorf("%s row %d width = %d, want < %d", theme, i, w, info.Width)
			}
		}

		phys := scrollbackPhysicalLines(got, info.Width)
		if len(phys) != len(plainRows) {
			t.Fatalf("%s scrollback physical rows = %d, want %d", theme, len(phys), len(plainRows))
		}
		rebuilt := ansi.Strip(renderScrollbackLines(phys))
		for _, want := range []string{"▀▀▀▀▀▀▀▀", "▀▀▀  ▀▀▀", "▀▀ ▀▀ ▀▀", "San", "v1.25.10", "claude-sonnet-4-6 (high)", "/workspace/genai-io/san"} {
			if !strings.Contains(rebuilt, want) {
				t.Errorf("%s scrollback round-trip lost %q:\n%s", theme, want, rebuilt)
			}
		}
	}
	if renderedByTheme[0] == renderedByTheme[1] {
		t.Error("renderWelcome did not adapt colors between dark and light themes")
	}
}

func TestWelcomeBannerNarrowWidthFallbackAndTruncation(t *testing.T) {
	// Ultra-narrow terminal drops to a single-line mark.
	narrow := renderWelcome(welcomeInfo{
		Version: "1.25.10",
		Model:   "claude-sonnet-4-6-very-long-model-name",
		CWD:     "/Users/someone/Workspace/genai-io/san",
		Width:   24,
	})
	rows := strings.Split(narrow, "\n")
	if len(rows) != 2 { // leading blank + 1 line
		t.Fatalf("narrow width rows = %d, want 2: %q", len(rows), ansi.Strip(narrow))
	}
	if w := ansi.StringWidth(rows[1]); w >= 24 {
		t.Fatalf("narrow width row = %d cols, want < 24: %q", w, ansi.Strip(rows[1]))
	}

	// Medium-narrow terminal keeps the 3-row emblem and truncates long right-side
	// fields cleanly without wrapping.
	medium := renderWelcome(welcomeInfo{
		Version: "1.25.10",
		Model:   "claude-sonnet-4-6-with-very-long-suffix (high)",
		CWD:     "/Users/someone/Workspace/deeply/nested/genai-io/san",
		Width:   40,
	})
	for i, row := range strings.Split(medium, "\n") {
		if w := ansi.StringWidth(row); w >= 40 {
			t.Errorf("medium row %d width = %d, want < 40: %q", i, w, ansi.Strip(row))
		}
	}
	if !strings.Contains(ansi.Strip(medium), "san") {
		t.Errorf("medium truncated path lost leaf directory name:\n%s", ansi.Strip(medium))
	}
}

func TestWelcomePathHomeFoldingAndTruncation(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		t.Skip("no home directory available")
	}
	if got := welcomePath(home, 80); got != "~" {
		t.Errorf("welcomePath(home) = %q, want ~", got)
	}
	sub := filepath.Join(home, "Workspace", "genai-io", "san")
	wantSub := filepath.Join("~", "Workspace", "genai-io", "san")
	if got := welcomePath(sub, 80); got != wantSub {
		t.Errorf("welcomePath(sub) = %q, want %q", got, wantSub)
	}
	// Sibling directory sharing the home prefix must not fold to "~2".
	sibling := home + "2"
	if got := welcomePath(sibling, 80); got != sibling {
		t.Errorf("welcomePath(sibling) = %q, want %q", got, sibling)
	}
	// Constrained width preserves the trailing folder name.
	if got := welcomePath(sub, 16); !strings.HasSuffix(got, "san") || ansi.StringWidth(got) > 16 {
		t.Errorf("welcomePath(sub, 16) = %q, want <= 16 cols ending with san", got)
	}
}

func TestFormatWelcomeVersion(t *testing.T) {
	tests := []struct{ in, want string }{
		{"", ""},
		{"1.25.10", "v1.25.10"},
		{"v1.25.10", "v1.25.10"},
		{"dev", "dev"},
	}
	for _, tc := range tests {
		if got := formatWelcomeVersion(tc.in); got != tc.want {
			t.Errorf("formatWelcomeVersion(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
