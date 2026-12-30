package chat

import (
	"fmt"
	"strings"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
)

const CompactMark = "≡"

// CompactBoundaryInfo carries optional metadata for a compaction chapter divider.
type CompactBoundaryInfo struct {
	OriginalCount int
	TokensBefore  int
	Trigger       string // "auto", "manual", or ""
	Summary       string
}

// CompactBoundary renders a quiet horizontal chapter divider marking where
// conversation history was compacted. When summary text is present, clicking
// row 0 or toggling Ctrl+O expands the cleaned Markdown summary behind San's
// standard │ / └ rail.
type CompactBoundary struct {
	tui.Node
	info     CompactBoundaryInfo
	summary  string
	expanded bool
	foldable bool
}

func NewCompactBoundary(info CompactBoundaryInfo) *CompactBoundary {
	summary := cleanCompactionSummary(info.Summary)
	return &CompactBoundary{
		info:     info,
		summary:  summary,
		foldable: summary != "",
	}
}

func (c *CompactBoundary) Foldable() bool { return c.foldable }

func (c *CompactBoundary) SetExpanded(expanded bool) {
	if !c.foldable || c.expanded == expanded {
		return
	}
	c.expanded = expanded
	c.Changed()
}

func (c *CompactBoundary) HandleClick(e tui.MouseEvent) bool {
	if !c.foldable || e.Y != 0 {
		return false
	}
	c.SetExpanded(!c.expanded)
	return true
}

func (c *CompactBoundary) headline() (title, meta string) {
	switch {
	case c.info.OriginalCount == 1:
		title = "Compacted 1 message"
	case c.info.OriginalCount > 1:
		title = fmt.Sprintf("Compacted %d messages", c.info.OriginalCount)
	default:
		title = "Conversation compacted."
	}
	if c.info.TokensBefore > 0 {
		meta = FormatTokenCount(c.info.TokensBefore) + " tokens"
	}
	return title, meta
}

func (c *CompactBoundary) Render(ctx tui.RenderContext, width int) []string {
	return c.Cache(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		effCols := max(1, cols-1)
		ruleClr := separatorColor(th)
		title, meta := c.headline()

		leadRule := th.Fg(ruleClr, "── ")
		const leadRuleW = 3
		mark := th.Fg(th.Accent, CompactMark+" ")
		const markW = 2

		labelParts := th.Fg(th.Muted, title)
		labelW := ansi.Width(title)
		if meta != "" {
			m := " · " + meta
			labelParts += th.Fg(th.Dim, m)
			labelW += ansi.Width(m)
		}

		const minTrailRule = 2
		hint := ""
		hintW := 0
		if c.foldable {
			hintText := " · ctrl+o to inspect"
			if c.expanded {
				hintText = " · ctrl+o to hide"
			}
			if leadRuleW+markW+labelW+ansi.Width(hintText)+1+minTrailRule <= effCols {
				hint = th.Style().Fg(th.Dim).Italic().Render(hintText)
				hintW = ansi.Width(hintText)
			}
		}

		usedW := leadRuleW + markW + labelW + hintW
		var header string
		if usedW+1+minTrailRule <= effCols {
			trail := strings.Repeat("─", effCols-usedW-1)
			header = leadRule + mark + labelParts + hint + " " + th.Fg(ruleClr, trail)
		} else {
			header = ansi.Truncate(leadRule+mark+labelParts, effCols, "…")
		}

		rows := []string{header}
		if c.expanded && c.summary != "" {
			leftMargin := min(2, max(0, cols-2))
			rightMargin := min(2, max(0, cols-leftMargin-3))
			effectiveOutW := max(1, cols-rightMargin)
			const outIndentW = 4 // "  │ " / "  └ "
			bodyW := max(1, effectiveOutW-outIndentW)
			contPrefix := strings.Repeat(" ", leftMargin)

			md := newChatMarkdown()
			md.SetText(c.summary)
			rendered := md.Render(ctx, bodyW)
			for len(rendered) > 0 && rendered[len(rendered)-1] == "" {
				rendered = rendered[:len(rendered)-1]
			}
			for i, line := range rendered {
				marker := "│ "
				if i == len(rendered)-1 {
					marker = "└ "
				}
				if strings.TrimSpace(ansi.Strip(line)) == "" && i < len(rendered)-1 {
					rows = append(rows, ansi.Truncate(contPrefix+th.Fg(th.Border, "│"), effectiveOutW, ""))
					continue
				}
				rows = append(rows, ansi.Truncate(contPrefix+th.Fg(th.Border, marker)+line, effectiveOutW, ""))
			}
		}
		rows = append(rows, "")
		return rows
	})
}

func cleanCompactionSummary(raw string) string {
	s := normalizeNewlines(raw)
	s = strings.TrimLeft(s, " \t\n")
	if after, ok := strings.CutPrefix(s, core.CompactSummaryPrefix); ok {
		s = after
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	for {
		start := strings.Index(s, "<system-reminder>")
		if start < 0 {
			break
		}
		end := strings.Index(s[start:], "</system-reminder>")
		if end < 0 {
			s = strings.TrimSpace(s[:start])
			break
		}
		s = strings.TrimSpace(s[:start] + "\n" + s[start+end+len("</system-reminder>"):])
	}
	if after, ok := strings.CutPrefix(s, "<summary>"); ok {
		if body, _, ok := strings.Cut(after, "</summary>"); ok {
			s = strings.TrimSpace(body)
		}
	}
	return strings.TrimSpace(s)
}
