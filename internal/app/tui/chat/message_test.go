package chat

import (
	"strings"
	"testing"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
)

func TestAssistantMessageNativeMarkdownAndThinkingSuppression(t *testing.T) {
	ctx := tui.RenderContext{
		Theme:    DarkTheme(),
		Viewport: term.Size{Width: 100, Height: 30},
	}

	am := NewAssistantMessage(ThinkingCollapsed)
	if !am.AppendThinking("analyzing") {
		t.Fatalf("first collapsed thinking chunk should trigger render")
	}
	if am.AppendThinking(" more tokens") {
		t.Fatalf("subsequent collapsed thinking chunks should not trigger per-token invalidation")
	}

	hidden := NewAssistantMessage(ThinkingHidden)
	if hidden.AppendThinking("secret thoughts") {
		t.Fatalf("hidden thinking mode must never trigger render")
	}

	expanded := NewAssistantMessage(ThinkingExpanded)
	if !expanded.AppendThinking("step 1") || !expanded.AppendThinking(" step 2") {
		t.Fatalf("expanded thinking mode should trigger render for every delta")
	}

	am.AppendText("### Summary\n\n使用原生 `widget.Markdown` 渲染。\n\n```go\nfunc main() { return }\n```\n\n| A | B |\n| --- | --- |\n| 1 | 2 |")
	am.Finish(false)

	lines := am.Render(ctx, 100).Rows
	raw := strings.Join(lines, "\n")
	plain := ansi.Strip(raw)
	for _, want := range []string{"✦ ", "● Summary", "widget.Markdown", "func main()", "│ A │ B │"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("AssistantMessage render missing %q:\n%s", want, plain)
		}
	}
	// Verify fenced Go code received syntax highlighting ANSI codes.
	if !strings.Contains(raw, DarkTheme().Style().Fg(DarkTheme().Focus).Bold().Render("func")) {
		t.Fatalf("expected syntax-highlighted Go keyword 'func' in fenced code block")
	}

	// Expanded thinking collapses consecutive blank lines, trims leading spaces on
	// the first line, and avoids trailing spaces on blank rows.
	blankThinking := NewAssistantMessage(ThinkingExpanded)
	blankThinking.AppendThinking("\n\n  step 1\n\n\n\u200b\nstep 2\n\n")
	blankThinking.Finish(false)
	tLines := blankThinking.Render(ctx, 80).Rows
	// Expect: "✦ step 1", "", "  step 2", "" (trailing spacer).
	if len(tLines) != 4 || ansi.Strip(tLines[0]) != "✦ step 1" || tLines[1] != "" || ansi.Strip(tLines[2]) != "  step 2" || tLines[3] != "" {
		t.Fatalf("expanded thinking blank-line normalization failed: %#v", tLines)
	}
}

func TestHighlightCodeBlockLanguages(t *testing.T) {
	th := DarkTheme()
	cases := []struct {
		lang string
		code string
		want string
	}{
		{"go", "func main() {\n\tfmt.Println(\"hi\")\n}", "func"},
		{"bash", "git status --short # check", "git"},
		{"json", `{"name": "san", "count": 42}`, `"name"`},
		{"yaml", "model: deepseek-v4-pro\nenabled: true", "model"},
		{"python", "def greet():\n    return 'hi'", "def"},
		{"sql", "SELECT id FROM sessions WHERE count > 1", "SELECT"},
	}
	for _, tc := range cases {
		out := HighlightCodeBlock(tc.lang, tc.code, th)
		joined := strings.Join(out, "\n")
		if strings.ContainsRune(joined, '\t') {
			t.Errorf("HighlightCodeBlock(%q) left raw tab characters in output: %q", tc.lang, joined)
		}
		if !strings.Contains(ansi.Strip(joined), tc.want) {
			t.Errorf("HighlightCodeBlock(%q) lost token %q: %q", tc.lang, tc.want, ansi.Strip(joined))
		}
		if joined == ansi.Strip(joined) {
			t.Errorf("HighlightCodeBlock(%q) produced unstyled output: %q", tc.lang, joined)
		}
	}
}

func TestHighlightCodeBlockEdgeCases(t *testing.T) {
	th := DarkTheme()
	keyStyle := th.Style().Fg(th.Accent)
	strStyle := th.Style().Fg(th.Success)
	kwStyle := th.Style().Fg(th.Focus).Bold()

	// Nil theme must fall back safely instead of panicking.
	if out := HighlightCodeBlock("go", "return 1", nil); len(out) != 1 || ansi.Strip(out[0]) != "return 1" {
		t.Fatalf("HighlightCodeBlock with nil theme = %#v", out)
	}

	// TOML key = value (with spaces around '=') highlights the key.
	tomlOut := strings.Join(HighlightCodeBlock("toml", `model = "san"`, th), "\n")
	if !strings.Contains(tomlOut, keyStyle.Render("model")) {
		t.Fatalf("expected TOML key 'model' to be highlighted: %q", tomlOut)
	}

	// YAML list URLs must not highlight "https" as a mapping key.
	yamlURL := strings.Join(HighlightCodeBlock("yaml", "- https://example.com/path", th), "\n")
	if strings.Contains(yamlURL, keyStyle.Render("https")) {
		t.Fatalf("YAML URL scheme must not be highlighted as a key: %q", yamlURL)
	}

	// Rust lifetimes must not open a string literal across the rest of the line,
	// while char literals still highlight as strings.
	rustLine := "fn pick<'a>(s: &'a str, c: char) -> &'static str { let _ = 'x'; s }"
	rustOut := strings.Join(HighlightCodeBlock("rust", rustLine, th), "\n")
	if !strings.Contains(rustOut, kwStyle.Render("fn")) || !strings.Contains(rustOut, kwStyle.Render("let")) {
		t.Fatalf("Rust keywords broken by lifetime highlighting: %q", rustOut)
	}
	if !strings.Contains(rustOut, strStyle.Render("'x'")) {
		t.Fatalf("expected Rust char literal 'x' to be highlighted as string: %q", rustOut)
	}
	if strings.Contains(rustOut, strStyle.Render("'a>(s: &'")) {
		t.Fatalf("Rust lifetime was misparsed as a string literal: %q", rustOut)
	}
}
