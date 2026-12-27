package chat

import (
	"fmt"
	"strings"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
	"github.com/genai-io/tui-go/theme"
)

const contextUsageBarWidth = 40

// ContextUsage is one /context snapshot: the window being filled, the size
// measured on the last turn, and the estimated split by category.
type ContextUsage struct {
	ModelName           string
	ContextWindow       int
	ContextBudget       int
	CompactionThreshold int
	Overridden          bool
	ContextTokens       int

	SystemPrompt   int
	Tools          int
	MCPTools       int
	DeferredTools  int
	DeferredTokens int
	Skills         int
	MemoryFiles    int
	Messages       int
}

type contextCategory struct {
	label  string
	tokens int
	color  theme.Color
}

func (u ContextUsage) categories(th *theme.Theme) (prompt, conversation []contextCategory) {
	prompt = []contextCategory{
		{label: "System prompt", tokens: u.SystemPrompt, color: th.Border},
		{label: "Tools", tokens: u.Tools, color: th.Accent},
		{label: "MCP tools", tokens: u.MCPTools, color: th.Muted},
	}
	conversation = []contextCategory{
		{label: "Skills", tokens: u.Skills, color: adaptiveHex(th, "#B8C0CC", "#334155")},
		{label: "Memory files", tokens: u.MemoryFiles, color: th.Text},
		{label: "Messages", tokens: u.Messages, color: th.Focus},
	}
	return prompt, conversation
}

func totalCategoryTokens(cats []contextCategory) int {
	total := 0
	for _, c := range cats {
		total += c.tokens
	}
	return total
}

func (u ContextUsage) scaleToProvider(prompt, conversation []contextCategory) {
	total := totalCategoryTokens(prompt) + totalCategoryTokens(conversation)
	if total <= 0 {
		return
	}
	promptShare := u.ContextTokens * totalCategoryTokens(prompt) / total
	scaleCategoryGroup(prompt, promptShare)
	scaleCategoryGroup(conversation, u.ContextTokens-promptShare)
}

func scaleCategoryGroup(cats []contextCategory, total int) {
	for i, n := range apportionCategories(cats, total) {
		cats[i].tokens = n
	}
}

func apportionCategories(cats []contextCategory, total int) []int {
	shares := make([]int, len(cats))
	estimated := totalCategoryTokens(cats)
	if estimated <= 0 || total <= 0 {
		return shares
	}
	remainders := make([]float64, len(cats))
	assigned := 0
	for i, c := range cats {
		exact := float64(c.tokens) / float64(estimated) * float64(total)
		shares[i] = int(exact)
		remainders[i] = exact - float64(shares[i])
		assigned += shares[i]
	}
	for ; assigned < total; assigned++ {
		claimant := 0
		for i := range remainders {
			if remainders[i] > remainders[claimant] {
				claimant = i
			}
		}
		shares[claimant]++
		remainders[claimant] = -1
	}
	return shares
}

func contextUsageHeader(modelName string, used, limit int) string {
	parts := []string{"Context"}
	if modelName != "" {
		parts = append(parts, modelName)
	}
	if limit <= 0 {
		parts = append(parts, FormatTokenCount(used)+" / --")
	} else {
		parts = append(parts, fmt.Sprintf("%s / %s (%d%%)",
			FormatTokenCount(used), FormatTokenCount(limit), percentOf(used, limit)))
	}
	return strings.Join(parts, " · ")
}

func (u ContextUsage) limitLine() string {
	var parts []string
	if u.CompactionThreshold > 0 {
		parts = append(parts, "auto-compacts at "+FormatTokenCount(u.CompactionThreshold))
	}
	if u.ContextWindow <= 0 {
		parts = append(parts, "window unknown", "set one with /context limit <window> <output>")
	} else {
		parts = append(parts, FormatTokenCount(u.ContextWindow-u.ContextBudget)+" kept for the reply")
	}
	if u.Overridden {
		parts = append(parts, "set by hand (/context limit reset)")
	}
	return strings.Join(parts, " · ")
}

func (u ContextUsage) footer() string {
	if u.ContextTokens > 0 {
		return "total measured last turn · split estimated"
	}
	return "estimated · no turn sent yet this session"
}

func percentOf(part, whole int) int {
	return int(float64(part)/float64(whole)*100 + 0.5)
}

func barCells(cats []contextCategory, limit, width int) []int {
	target := min(int(float64(totalCategoryTokens(cats))/float64(limit)*float64(width)+0.5), width)
	return apportionCategories(cats, target)
}

// ContextUsageView renders the /context breakdown as a native tui.Node card:
// model header, compaction/reserve line, stacked bar, aligned legend, and footer.
type ContextUsageView struct {
	tui.Node
	usage ContextUsage
}

func NewContextUsageView(usage ContextUsage) *ContextUsageView {
	return &ContextUsageView{usage: usage}
}

func (v *ContextUsageView) Render(ctx tui.RenderContext, width int) []string {
	return v.Cache(ctx, width, func(cols int) []string {
		th := ctx.ThemeOrDefault()
		if cols <= 0 {
			cols = 80
		}
		innerW := max(1, cols-1)
		u := v.usage
		prompt, conversation := u.categories(th)
		used := totalCategoryTokens(prompt) + totalCategoryTokens(conversation)
		if u.ContextTokens > 0 {
			u.scaleToProvider(prompt, conversation)
			used = u.ContextTokens
		}
		cats := append(prompt, conversation...)
		free := max(u.ContextWindow-used, 0)
		freeClr := textDisabledColor(th)

		const pad = "  "
		muted := th.Style().Fg(th.Muted)
		var rows []string
		rows = append(rows, renderGutteredProseLines(pad, pad, muted, contextUsageHeader(u.ModelName, used, u.ContextWindow), innerW)...)
		if line := u.limitLine(); line != "" {
			rows = append(rows, renderGutteredProseLines(pad, pad, muted, line, innerW)...)
		}
		rows = append(rows, "")

		if u.ContextWindow > 0 {
			barW := min(contextUsageBarWidth, max(1, innerW-len(pad)))
			cells := barCells(cats, u.ContextWindow, barW)
			var bar strings.Builder
			filled := 0
			for i, c := range cats {
				if cells[i] == 0 {
					continue
				}
				bar.WriteString(th.Fg(c.color, strings.Repeat("█", cells[i])))
				filled += cells[i]
			}
			if rem := barW - filled; rem > 0 {
				bar.WriteString(th.Fg(freeClr, strings.Repeat("░", rem)))
			}
			rows = append(rows, pad+bar.String(), "")
		}

		legend := make([]contextCategory, 0, len(cats)+1)
		for _, c := range cats {
			if c.tokens > 0 {
				legend = append(legend, c)
			}
		}
		freeRow := -1
		if u.ContextWindow > 0 {
			freeRow = len(legend)
			legend = append(legend, contextCategory{label: "Free space", tokens: free, color: freeClr})
		}
		labelW := 0
		for _, r := range legend {
			labelW = max(labelW, ansi.Width(r.label))
		}
		if u.DeferredTools > 0 {
			labelW = max(labelW, ansi.Width("Deferred tools"))
		}
		for i, r := range legend {
			glyph := "█"
			if i == freeRow {
				glyph = "░"
			}
			numbers := fmt.Sprintf("%8s", FormatTokenCount(r.tokens))
			if u.ContextWindow > 0 {
				numbers += fmt.Sprintf(" %6.1f%%", float64(r.tokens)/float64(u.ContextWindow)*100)
			}
			chip := th.Fg(r.color, glyph)
			rows = append(rows, ansi.Truncate(pad+formatAlignedRow(chip, r.label, labelW+alignedRowMinGap, numbers), innerW, "…"))
		}
		if u.DeferredTools > 0 {
			defLabel := "Deferred tools"
			summary := fmt.Sprintf("%d tools · 0 in prompt (~%s saved)", u.DeferredTools, FormatTokenCount(u.DeferredTokens))
			if u.DeferredTools == 1 {
				summary = fmt.Sprintf("1 tool · 0 in prompt (~%s saved)", FormatTokenCount(u.DeferredTokens))
			}
			chip := th.Fg(th.Muted, "◌")
			rows = append(rows, ansi.Truncate(pad+formatAlignedRow(chip, defLabel, labelW+alignedRowMinGap, th.Fg(th.Muted, summary)), innerW, "…"))
		}
		rows = append(rows, renderGutteredProseLines(pad, pad, muted, u.footer(), innerW)...)
		rows = append(rows, "")
		return rows
	})
}
