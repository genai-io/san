package chat

import (
	"fmt"
	"strings"
	"unicode"

	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/ansi"
)

// GitSnapshot holds an already-polled local git status snapshot.
type GitSnapshot struct {
	Branch     string
	Repository string
	Staged     int
	Modified   int
	Untracked  int
	Conflicts  int
	Ahead      int
	Behind     int
}

// GitBar renders San's optional muted repository footer row, aligned on the
// same symmetric 1-col inset as StatusBar inside the cols-1 composer rules.
type GitBar struct {
	tui.Cache
	snap GitSnapshot
}

func NewGitBar() *GitBar { return &GitBar{} }

func (g *GitBar) SetSnapshot(snap GitSnapshot) {
	if g.snap == snap {
		return
	}
	g.snap = snap
	g.Invalidate()
}

func (g *GitBar) Visible() bool { return cleanGitText(g.snap.Branch) != "" }

func (g *GitBar) Render(ctx tui.RenderContext, width int) tui.Lines {
	return g.Cache.Render(ctx, width, func(cols int) []string {
		branch := cleanGitText(g.snap.Branch)
		inset := 0
		if cols >= 32 {
			inset = 1
		}
		prefix := strings.Repeat(" ", inset)
		effectiveW := cols - 1 - inset
		if branch == "" || effectiveW < 8 {
			return []string{}
		}
		th := ctx.ThemeOrDefault()

		var changes []string
		if g.snap.Staged > 0 {
			changes = append(changes, fmt.Sprintf("+%d", g.snap.Staged))
		}
		if g.snap.Modified > 0 {
			changes = append(changes, fmt.Sprintf("~%d", g.snap.Modified))
		}
		if g.snap.Untracked > 0 {
			changes = append(changes, fmt.Sprintf("?%d", g.snap.Untracked))
		}
		if g.snap.Conflicts > 0 {
			changes = append(changes, fmt.Sprintf("!%d", g.snap.Conflicts))
		}
		const sep = " · "
		suffix := ""
		if len(changes) > 0 {
			suffix = sep + strings.Join(changes, " ")
		}
		var sync []string
		if g.snap.Ahead > 0 {
			sync = append(sync, fmt.Sprintf("↑%d", g.snap.Ahead))
		}
		if g.snap.Behind > 0 {
			sync = append(sync, fmt.Sprintf("↓%d", g.snap.Behind))
		}
		if len(sync) > 0 {
			suffix += sep + strings.Join(sync, " ")
		}

		branchW := max(1, effectiveW-ansi.Width(prefix+suffix))
		line := prefix + ansi.Truncate(branch, branchW, "…") + suffix
		remaining := effectiveW - ansi.Width(line+sep)
		if repo := cleanGitText(g.snap.Repository); repo != "" && remaining >= 4 {
			line += sep + ansi.Truncate(repo, remaining, "…")
		}
		return []string{th.Fg(th.Muted, ansi.Truncate(line, effectiveW, "…"))}
	})
}

func cleanGitText(s string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s))
}
