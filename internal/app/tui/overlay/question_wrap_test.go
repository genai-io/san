package overlay

import (
	"strings"
	"testing"

	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/term"
	"github.com/genai-io/tui-go/theme"
)

func TestQuestionFullWidthAndCJKMixedWrapping(t *testing.T) {
	const prompt = "提交前发现一个明确问题：新增测试 test_jira_mcp_probe.py 和文档依赖 api/jira_mcp_probe.py，但该实现文件不存在，直接全部提交会导致测试导入失败。你希望怎样处理？目前尚未创建新提交或推送。"
	q := NewQuestion(&tool.QuestionRequest{
		ID: "q1",
		Questions: []tool.Question{{
			Header:   "CHOOSE",
			Question: prompt,
			Options: []tool.QuestionOption{
				{Label: "先提交并推送知识文档及其他完整改动，探针相关改动留在本地（推荐）"},
				{Label: "先补齐探针实现并验证，再全部提交推送"},
			},
		}},
	}, nil)
	q.SetFocused(true)

	ctx := tui.RenderContext{Theme: theme.DefaultDark(), Viewport: term.Size{Width: 130, Height: 30}}
	rows := q.Render(ctx, 130).Rows

	// Find the rendered question lines between "✦ CHOOSE" and the first option row.
	var qLines []string
	inQ := false
	for _, r := range rows {
		plain := strings.TrimSpace(ansi.Strip(r))
		if strings.Contains(plain, "CHOOSE") {
			inQ = true
			continue
		}
		if inQ {
			if plain == "" {
				break
			}
			qLines = append(qLines, plain)
		}
	}
	if len(qLines) != 2 {
		t.Fatalf("expected 2 full-width wrapped lines on 130-col terminal, got %d:\n%s", len(qLines), strings.Join(qLines, "\n"))
	}
	if !strings.Contains(qLines[0], "api/jira_mcp_probe.py") {
		t.Fatalf("expected api/jira_mcp_probe.py to stay on line 1 instead of breaking prematurely:\nline 1: %s\nline 2: %s", qLines[0], qLines[1])
	}
	for i, l := range qLines {
		if w := ansi.Width(l); w > 126 {
			t.Fatalf("line %d width=%d exceeds 126: %q", i, w, l)
		}
		if strings.HasPrefix(l, "，") || strings.HasPrefix(l, "。") {
			t.Fatalf("line %d should not start with closing punctuation: %q", i, l)
		}
	}

	// Even at 96 cols, CJK-aware wrapping keeps api/jira_mcp_probe.py on line 1.
	lines96 := wrapProse(prompt, 96)
	if len(lines96) != 2 || !strings.Contains(lines96[0], "api/jira_mcp_probe.py") {
		t.Fatalf("expected 2 clean lines at width=96 with path on line 1, got %d:\n%s", len(lines96), strings.Join(lines96, "\n"))
	}
}

func TestWrapProseTypographicPunctAndLeadingSpaces(t *testing.T) {
	// Closing curly quotes (”, ’) and ellipsis (…) must stay attached to the
	// previous character instead of starting a continuation line.
	lines := wrapProse("这是一个“例子”，后面还有更多文字…继续", 14)
	for i, l := range lines {
		for _, forbidden := range []string{"”", "’", "，", "…"} {
			if strings.HasPrefix(l, forbidden) {
				t.Fatalf("line %d unexpectedly starts with %q: %#v", i, forbidden, lines)
			}
		}
	}

	// Excess leading spaces wider than width must not emit a spurious blank row.
	indented := wrapProse("          hello", 8)
	if len(indented) != 1 || indented[0] != "hello" {
		t.Fatalf("excess leading spaces = %#v, want [\"hello\"]", indented)
	}
}
