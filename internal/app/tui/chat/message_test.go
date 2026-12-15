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
