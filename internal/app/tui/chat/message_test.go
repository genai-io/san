package chat

import (
	"strings"
	"testing"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
	"github.com/genai-io/tui-go/theme"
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

	lines := am.Render(ctx, 100)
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
	tLines := blankThinking.Render(ctx, 80)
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
	keyStyle := th.Style().Fg(codeKeyColor(th))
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

func TestAssistantMessageInlineCodeCleanStylingAndNestedListIndent(t *testing.T) {
	body := strings.Join([]string{
		"**已完成 HK 2.0 PROD (`hk2-prod`)** 的更新。",
		"",
		"- 独立只读回读：",
		"  - `server_id`: `mcp-github`（`ENABLED`，版本 `1.0.0`）",
		"  - `description`:",
		"    `GitHub Enterprise personal access token with only the required scopes.`",
	}, "\n")

	for _, th := range []*theme.Theme{DarkTheme(), LightTheme()} {
		th = th.WithProfile(theme.ProfileTrueColor)
		ctx := tui.RenderContext{Theme: th, Viewport: term.Size{Width: 64, Height: 30}}
		am := NewAssistantMessage(ThinkingHidden)
		am.SetText(body)
		am.Finish(false)

		lines := am.Render(ctx, 64)
		raw := strings.Join(lines, "\n")
		plain := ansi.Strip(raw)

		if strings.Contains(raw, "48;") {
			t.Fatalf("%s theme: inline code must not render background shading:\n%q", th.Name, raw)
		}
		if strings.Contains(plain, "`") {
			t.Fatalf("%s theme: raw backticks leaked into output:\n%s", th.Name, plain)
		}
		if !strings.Contains(plain, "server_id: mcp-github（ENABLED，版本 1.0.0）") {
			t.Fatalf("%s theme: unexpected spacing around inline code:\n%s", th.Name, plain)
		}
		if !strings.Contains(raw, InlineCodeStyle(th).Render("mcp-github")) {
			t.Fatalf("%s theme: expected InlineCodeStyle foreground for mcp-github", th.Name)
		}
		if !strings.Contains(raw, InlineCodeStyle(th).Bold().Render("hk2-prod")) {
			t.Fatalf("%s theme: expected bold InlineCodeStyle for hk2-prod inside **...**", th.Name)
		}

		foundDescCont := false
		for _, line := range lines {
			p := ansi.Strip(line)
			if strings.Contains(p, "GitHub Enterprise") {
				foundDescCont = true
				// 2-col assistant gutter + 4-col nested bullet text indent = 6 spaces.
				if !strings.HasPrefix(p, "      ") {
					t.Fatalf("%s theme: nested list continuation lost indentation: %q", th.Name, p)
				}
			}
		}
		if !foundDescCont {
			t.Fatalf("%s theme: missing description continuation line:\n%s", th.Name, plain)
		}
	}
}

func TestAssistantMessageFencedCodeBlockCopyCleanAndPalette(t *testing.T) {
	body := strings.Join([]string{
		"下面是刚才实测保存的 `gemini-4-neon` 完整模型对象：",
		"",
		"```json",
		"{",
		`  "capabilities": {`,
		`    "family": "gemini-4-neon",`,
		`    "limits": {`,
		`      "max_context_window_tokens": 265536,`,
		`      "vision": true`,
		"    }",
		"  }",
		"}",
		"```",
		"",
		"```",
		"plain block",
		"```",
		"",
		"````markdown",
		"```json",
		`{"nested": true}`,
		"```",
		"````",
		"",
		"Inline triple backticks ```keep-inline``` stay inline.",
	}, "\n")

	for _, th := range []*theme.Theme{DarkTheme(), LightTheme()} {
		th = th.WithProfile(theme.ProfileTrueColor)
		ctx := tui.RenderContext{Theme: th, Viewport: term.Size{Width: 72, Height: 40}}
		am := NewAssistantMessage(ThinkingHidden)
		am.SetText(body)
		am.Finish(false)

		lines := am.Render(ctx, 72)
		raw := strings.Join(lines, "\n")
		plain := ansi.Strip(raw)

		foundOpeningBrace := false
		foundClosingBrace := false
		for _, line := range lines {
			p := ansi.Strip(line)
			if w := ansi.Width(line); w > 72 {
				t.Fatalf("%s theme: line exceeds viewport width (%d > 72): %q", th.Name, w, p)
			}
			if strings.TrimSpace(p) == "json" {
				t.Fatalf("%s theme: detached floating language label found:\n%s", th.Name, plain)
			}
			if strings.Contains(p, "│") || strings.Contains(p, "───") {
				t.Fatalf("%s theme: code block should stay minimal without border rails or rules: %q", th.Name, p)
			}
			// 2-col assistant gutter + 2-col code block indent = 4 leading spaces.
			if p == "    {" {
				foundOpeningBrace = true
			}
			if p == "    }" {
				foundClosingBrace = true
			}
		}
		if !foundOpeningBrace || !foundClosingBrace {
			t.Fatalf("%s theme: expected cleanly indented braces:\n%s", th.Name, plain)
		}

		keyStyle := th.Style().Fg(codeKeyColor(th))
		strStyle := th.Style().Fg(th.Success)
		numStyle := th.Style().Fg(th.Warning)
		kwStyle := th.Style().Fg(th.Focus).Bold()

		if !strings.Contains(raw, keyStyle.Render(`"capabilities"`)) {
			t.Fatalf("%s theme: JSON key not styled with adaptive key color:\n%q", th.Name, raw)
		}
		if th.Appearance == theme.AppearanceLight && strings.Contains(raw, th.Style().Fg(th.Accent).Render(`"capabilities"`)) {
			t.Fatalf("light theme: JSON keys must not fall back to dull slate Accent")
		}
		if !strings.Contains(raw, strStyle.Render(`"gemini-4-neon"`)) {
			t.Fatalf("%s theme: JSON string not styled with Success color", th.Name)
		}
		if !strings.Contains(raw, numStyle.Render("265536")) {
			t.Fatalf("%s theme: JSON number not styled with Warning color", th.Name)
		}
		if !strings.Contains(raw, kwStyle.Render("true")) {
			t.Fatalf("%s theme: JSON boolean not styled with Focus bold", th.Name)
		}

		// Nested 4-backtick fence keeps inner triple-backtick lines intact.
		if !strings.Contains(plain, `{"nested": true}`) {
			t.Fatalf("%s theme: 4-backtick nested fence lost inner content:\n%s", th.Name, plain)
		}
		// Inline triple-backtick code span stays inline (not opened as a code block).
		if !strings.Contains(plain, "Inline triple backticks keep-inline stay inline.") {
			t.Fatalf("%s theme: inline triple-backtick span misparsed as fenced block:\n%s", th.Name, plain)
		}
	}
}

func TestCodeBlockStreamingUnclosedAndNarrowWidth(t *testing.T) {
	th := LightTheme().WithProfile(theme.ProfileTrueColor)

	// Unclosed streaming fence renders cleanly with no leaked backticks.
	ctx := tui.RenderContext{Theme: th, Viewport: term.Size{Width: 40, Height: 20}}
	am := NewAssistantMessage(ThinkingHidden)
	am.AppendText("```json\n{\"status\": \"streaming\"")
	lines := am.Render(ctx, 40)
	plain := ansi.Strip(strings.Join(lines, "\n"))
	if strings.Contains(plain, "```") {
		t.Fatalf("raw fence leaked while streaming:\n%s", plain)
	}
	if !strings.Contains(plain, `"status": "streaming"`) {
		t.Fatalf("unexpected streaming code block render:\n%s", plain)
	}

	// Narrow width never overflows.
	for _, w := range []int{1, 2, 6, 12} {
		out := renderCodeBlock("typescript", "const x = 1", w, th)
		for _, l := range out {
			if got := ansi.Width(l); got > w {
				t.Fatalf("width=%d: line overflowed (%d > %d): %q", w, got, w, ansi.Strip(l))
			}
		}
	}
}

func TestAssistantMessageMarkdownLinkInlineAndTableFormatting(t *testing.T) {
	const prURL = "https://example.com/pull/149"
	body := strings.Join([]string{
		"PR 已提交：[**#149 — DEMO-101: Upgrade httpx to 0.29.0**](" + prURL + ")",
		"",
		"- [x] 完成 `snake_case_var` 与 __重点__ 及 \\*字面星号\\*",
		"",
		"| Field | Expr | Count |",
		"| :--- | :---: | ---: |",
		"| Union | `a | b` | 7 |",
	}, "\n")

	th := LightTheme().WithProfile(theme.ProfileTrueColor)
	ctx := tui.RenderContext{Theme: th, Viewport: term.Size{Width: 96, Height: 30}}
	am := NewAssistantMessage(ThinkingHidden)
	am.SetText(body)
	am.Finish(false)

	lines := am.Render(ctx, 96)
	raw := strings.Join(lines, "\n")
	plain := ansi.Strip(raw)

	if strings.Contains(plain, "**") {
		t.Fatalf("raw bold markers leaked inside link:\n%s", plain)
	}
	wantLink := ansi.Hyperlink(th.Style().Fg(th.Accent).Bold().Underline().Render("#149 — DEMO-101: Upgrade httpx to 0.29.0"), prURL)
	if !strings.Contains(raw, wantLink) {
		t.Fatalf("expected bold underlined OSC 8 hyperlink in output:\n%q", raw)
	}
	for _, want := range []string{
		"☑ 完成 snake_case_var 与 重点 及 *字面星号*",
		"│ Union │ a | b │     7 │",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("missing expected rendered text %q:\n%s", want, plain)
		}
	}
}

func TestAssistantMessageReleasesMarkdownCacheAfterSettling(t *testing.T) {
	ctx := tui.RenderContext{Theme: DarkTheme(), Viewport: term.Size{Width: 80, Height: 24}}
	am := NewAssistantMessage(ThinkingHidden)
	if am.md != nil {
		t.Fatal("expected lazy markdown cache allocation before first body render")
	}

	am.AppendText("Hello **world**\n\n```go\nreturn 1\n```")
	_ = am.Render(ctx, 80)
	if am.md == nil {
		t.Fatal("expected markdown cache to stay warm while streaming")
	}

	am.Finish(false)
	settled80 := am.Render(ctx, 80)
	if am.md != nil {
		t.Fatal("expected markdown cache to be released once settled")
	}

	// Resizing or switching theme after settling still re-renders cleanly without retaining md.
	settled50 := am.Render(ctx, 50)
	if am.md != nil {
		t.Fatal("expected settled resize render not to retain markdown cache")
	}
	if !strings.Contains(ansi.Strip(strings.Join(settled80, "\n")), "return 1") ||
		!strings.Contains(ansi.Strip(strings.Join(settled50, "\n")), "return 1") {
		t.Fatalf("unexpected settled renders: 80=%q 50=%q", settled80, settled50)
	}

	sn := NewBlinkNote("check?", "fast")
	sn.AppendDelta("Part 1")
	_ = sn.Render(ctx, 80)
	if sn.md == nil {
		t.Fatal("expected pending SideNote to keep markdown cache while streaming")
	}
	sn.SetAnswer("Part 1 and **Part 2**", false)
	_ = sn.Render(ctx, 80)
	if sn.md != nil {
		t.Fatal("expected settled SideNote to release markdown cache")
	}
}
