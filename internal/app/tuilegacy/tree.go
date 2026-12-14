package tuilegacy

import (
	"context"
	"errors"
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	xansi "github.com/charmbracelet/x/ansi"

	"github.com/genai-io/san/internal/app/tuilegacy/chat"
	"github.com/genai-io/san/internal/app/tuilegacy/widgets"
	agentruntime "github.com/genai-io/san/internal/runtime"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/sdk-go/pkg/ai"
)

type treeFilter uint8

const (
	treeFilterAll treeFilter = iota
	treeFilterTurns
	treeFilterUser
	treeFilterLabeled
)

func (f treeFilter) String() string {
	switch f {
	case treeFilterTurns:
		return "turns"
	case treeFilterUser:
		return "user"
	case treeFilterLabeled:
		return "labeled"
	default:
		return "all"
	}
}

func (f treeFilter) next() treeFilter {
	return (f + 1) % 4
}

type treeRow struct {
	seq       uint64
	prefix    string
	kind      string
	preview   string
	toolCalls []string
	label     string
	onBranch  bool
	isHead    bool
}

type treePanel struct {
	active        bool
	owner         *model
	tree          session.Tree
	allRows       []treeRow
	turnRows      []treeRow
	turnRowsBuilt bool
	rows          []treeRow
	selected      int
	scroll        int
	width         int
	height        int
	branches      int
	editing       bool
	labelBuf      string
	searching     bool
	searchBuf     string
	filter        treeFilter
	statusMsg     string
}

type pendingBranchSummary struct {
	ctx        context.Context
	cancel     context.CancelFunc
	owner      *session.Session
	completion *session.Completion
}

type branchSummarizedMsg struct {
	ctx        context.Context
	owner      *session.Session
	target     uint64
	editorText string
	result     agentruntime.SummarizeBranchResult
	err        error
}

func (p *treePanel) IsActive() bool { return p.active }

func (p *treePanel) Resize(width, height int) {
	p.width, p.height = width, height
}

func (p *treePanel) close() {
	p.active = false
	p.tree = session.Tree{}
	p.allRows = nil
	p.turnRows = nil
	p.turnRowsBuilt = false
	p.rows = nil
	p.editing = false
	p.labelBuf = ""
	p.searching = false
	p.searchBuf = ""
	p.filter = treeFilterAll
	p.statusMsg = ""
}

func (p *treePanel) open(m *model, tree session.Tree) {
	p.close()
	p.owner = m
	p.active = true
	p.width, p.height = m.env.Width, m.env.Height
	p.rebuild(tree, displayHeadSeq(tree))
}

func (p *treePanel) rebuild(tree session.Tree, preferSeq uint64) {
	p.tree = tree
	p.branches = tree.BranchCount()
	p.allRows = flattenTree(tree, false)
	p.turnRows = nil
	p.turnRowsBuilt = false
	p.applyFilter(preferSeq)
}

func (p *treePanel) applyFilter(preferSeq uint64) {
	query := strings.ToLower(strings.TrimSpace(p.searchBuf))
	baseRows := p.allRows
	if p.filter == treeFilterTurns {
		if !p.turnRowsBuilt {
			p.turnRows = flattenTree(p.tree, true)
			p.turnRowsBuilt = true
		}
		baseRows = p.turnRows
	}
	sparse := query != "" || p.filter == treeFilterUser || p.filter == treeFilterLabeled

	p.rows = p.rows[:0]
	for _, r := range baseRows {
		switch p.filter {
		case treeFilterUser:
			if r.kind != "user" && !r.isHead {
				continue
			}
		case treeFilterLabeled:
			if r.label == "" && !r.isHead {
				continue
			}
		}
		if query != "" {
			haystack := strings.ToLower(fmt.Sprintf("#%d %s %s %s %s", r.seq, r.kind, r.label, r.preview, strings.Join(r.toolCalls, " ")))
			if !strings.Contains(haystack, query) {
				continue
			}
		}
		if sparse {
			r.prefix = ""
		}
		p.rows = append(p.rows, r)
	}
	if len(p.rows) == 0 {
		p.selected = 0
		p.scroll = 0
		return
	}
	p.selected = len(p.rows) - 1
	matched := false
	if preferSeq != 0 {
		for i, row := range p.rows {
			if row.seq == preferSeq {
				p.selected = i
				matched = true
				break
			}
		}
	}
	if !matched {
		for i, row := range p.rows {
			if row.isHead {
				p.selected = i
				break
			}
		}
	}
	p.ensureVisible()
}

func (p *treePanel) visibleRows() int {
	h := p.height
	if h <= 0 {
		h = 24
	}
	chrome := 7
	if p.selectedDetail() != "" {
		chrome += 2
	}
	return max(4, h-chrome)
}

func (p *treePanel) selectedDetail() string {
	if len(p.rows) == 0 || p.selected < 0 || p.selected >= len(p.rows) {
		return ""
	}
	row := p.rows[p.selected]
	if len(row.toolCalls) == 0 {
		return ""
	}
	if row.kind == "tool" && len(row.toolCalls) == 1 {
		return ""
	}
	return fmt.Sprintf("#%d · %s", row.seq, strings.Join(row.toolCalls, " · "))
}

func (p *treePanel) ensureVisible() {
	vis := p.visibleRows()
	if p.selected < p.scroll {
		p.scroll = p.selected
	}
	if p.selected >= p.scroll+vis {
		p.scroll = p.selected - vis + 1
	}
	if p.scroll < 0 {
		p.scroll = 0
	}
}

func (p *treePanel) HandleKeypress(msg tea.KeyMsg) tea.Cmd {
	if p.editing {
		return p.handleLabelKey(msg)
	}
	if p.searching {
		return p.handleSearchKey(msg)
	}
	switch msg.String() {
	case "esc":
		if p.searchBuf != "" || p.filter != treeFilterAll {
			p.searchBuf = ""
			p.filter = treeFilterAll
			p.applyFilter(0)
			return nil
		}
		p.close()
		return nil
	case "q":
		p.close()
		return nil
	case "up", "k":
		if p.selected > 0 {
			p.selected--
			p.ensureVisible()
		}
		return nil
	case "down", "j":
		if p.selected < len(p.rows)-1 {
			p.selected++
			p.ensureVisible()
		}
		return nil
	case "/":
		p.searching = true
		p.statusMsg = ""
		return nil
	case "f":
		var cur uint64
		if len(p.rows) > 0 && p.selected < len(p.rows) {
			cur = p.rows[p.selected].seq
		}
		p.filter = p.filter.next()
		p.applyFilter(cur)
		return nil
	case "l":
		if len(p.rows) == 0 {
			return nil
		}
		p.editing = true
		p.labelBuf = p.rows[p.selected].label
		p.statusMsg = ""
		return nil
	case "enter":
		if len(p.rows) == 0 || p.owner == nil {
			p.close()
			return nil
		}
		row := p.rows[p.selected]
		p.close()
		if row.isHead && row.kind != "user" {
			return nil
		}
		return p.owner.switchToTreeNode(row.seq, false)
	case "s":
		if len(p.rows) == 0 || p.owner == nil {
			p.close()
			return nil
		}
		row := p.rows[p.selected]
		p.close()
		if row.isHead && row.kind != "user" {
			return nil
		}
		return p.owner.switchToTreeNode(row.seq, true)
	}
	return nil
}

func (p *treePanel) handleSearchKey(msg tea.KeyMsg) tea.Cmd {
	switch msg.String() {
	case "esc":
		p.searching = false
		p.searchBuf = ""
		p.applyFilter(0)
		return nil
	case "enter":
		p.searching = false
		return nil
	case "backspace":
		runes := []rune(p.searchBuf)
		if len(runes) > 0 {
			p.searchBuf = string(runes[:len(runes)-1])
			p.applyFilter(0)
		}
		return nil
	default:
		if text := msg.Key().Text; text != "" && len(p.searchBuf) < 120 {
			p.searchBuf += text
			p.applyFilter(0)
		}
		return nil
	}
}

func (p *treePanel) handleLabelKey(msg tea.KeyMsg) tea.Cmd {
	switch msg.String() {
	case "esc":
		p.editing = false
		p.labelBuf = ""
		return nil
	case "enter":
		if len(p.rows) == 0 || p.owner == nil {
			p.editing = false
			return nil
		}
		seq := p.rows[p.selected].seq
		label := strings.TrimSpace(p.labelBuf)
		p.editing = false
		p.labelBuf = ""
		if err := p.owner.setNodeLabel(seq, label); err != nil {
			p.statusMsg = "Label failed: " + err.Error()
			return nil
		}
		if p.owner.features.Session != nil {
			p.rebuild(p.owner.features.Session.Tree(), seq)
		}
		return nil
	case "backspace":
		runes := []rune(p.labelBuf)
		if len(runes) > 0 {
			p.labelBuf = string(runes[:len(runes)-1])
		}
		return nil
	default:
		if text := msg.Key().Text; text != "" && len(p.labelBuf) < 120 {
			p.labelBuf += text
		}
		return nil
	}
}

func (p *treePanel) Render() string {
	width := p.width
	if width <= 0 {
		width = defaultWidth
	}
	titleStyle := lipgloss.NewStyle().Bold(true).Foreground(widgets.CurrentTheme.Primary)
	dimStyle := lipgloss.NewStyle().Foreground(widgets.CurrentTheme.TextDim)
	activeStyle := lipgloss.NewStyle().Bold(true).Foreground(widgets.CurrentTheme.Focus)
	labelStyle := lipgloss.NewStyle().Foreground(widgets.CurrentTheme.Warning)
	userKindStyle := lipgloss.NewStyle().Foreground(widgets.CurrentTheme.Focus)
	assistantKindStyle := lipgloss.NewStyle().Foreground(widgets.CurrentTheme.Text)
	toolKindStyle := lipgloss.NewStyle().Foreground(widgets.CurrentTheme.Muted)
	metaKindStyle := lipgloss.NewStyle().Foreground(widgets.CurrentTheme.Warning)
	branchLineStyle := lipgloss.NewStyle().Foreground(widgets.CurrentTheme.TextDisabled)
	selectedTextStyle := lipgloss.NewStyle().Bold(true).Foreground(widgets.CurrentTheme.TextBright)

	kindStyle := func(kind string, selected bool) lipgloss.Style {
		var st lipgloss.Style
		switch kind {
		case "user":
			st = userKindStyle
		case "assistant":
			st = assistantKindStyle
		case "tool":
			st = toolKindStyle
		case "branch", "compact", "edit":
			st = metaKindStyle
		default:
			st = dimStyle
		}
		if selected {
			return st.Bold(true)
		}
		return st
	}

	var b strings.Builder
	b.WriteString("\n  ")
	branches := max(1, p.branches)
	branchWord := "branches"
	if branches == 1 {
		branchWord = "branch"
	}
	heading := fmt.Sprintf("Session Tree · %d %s · %s", branches, branchWord, p.filter.String())
	if p.searchBuf != "" && !p.searching {
		heading += fmt.Sprintf(" · /%s", p.searchBuf)
	}
	b.WriteString(titleStyle.Render(widgets.TruncateText(heading, max(1, width-4))))
	b.WriteString("\n\n")

	if len(p.rows) == 0 {
		if p.searchBuf != "" || p.filter != treeFilterAll {
			b.WriteString("  " + dimStyle.Render("No matching nodes.") + "\n")
		} else {
			b.WriteString("  " + dimStyle.Render("No events yet.") + "\n")
		}
	} else {
		vis := p.visibleRows()
		end := min(len(p.rows), p.scroll+vis)
		seqWidth := 2
		for i := p.scroll; i < end; i++ {
			if w := len(fmt.Sprintf("#%d", p.rows[i].seq)); w > seqWidth {
				seqWidth = w
			}
		}
		const kindColWidth = 9
		for i := p.scroll; i < end; i++ {
			row := p.rows[i]
			selected := i == p.selected
			cursor := "  "
			if selected {
				cursor = activeStyle.Render("› ")
			}
			bullet := dimStyle.Render("○")
			if row.isHead {
				bullet = activeStyle.Render("●")
			} else if row.onBranch {
				bullet = assistantKindStyle.Render("◉")
			}
			seqText := fmt.Sprintf("%-*s", seqWidth, fmt.Sprintf("#%d", row.seq))
			kindText := fmt.Sprintf("%-*s", kindColWidth, row.kind)

			var line strings.Builder
			line.WriteString(cursor)
			if row.prefix != "" {
				line.WriteString(branchLineStyle.Render(row.prefix))
			}
			line.WriteString(bullet)
			line.WriteString(" ")
			line.WriteString(dimStyle.Render(seqText))
			line.WriteString(" ")
			line.WriteString(kindStyle(row.kind, selected).Render(kindText))

			usedWidth := 2 + 2 + lipgloss.Width(row.prefix) + 2 + seqWidth + 1 + lipgloss.Width(kindText)
			headWidth := 0
			if row.isHead {
				headWidth = 2 + lipgloss.Width("HEAD")
			}
			if row.label != "" {
				badge := "[" + row.label + "]"
				maxBadge := width - usedWidth - headWidth - 1 - 1
				if maxBadge >= 4 && lipgloss.Width(badge) > maxBadge {
					badge = "[" + widgets.TruncateText(row.label, maxBadge-2) + "]"
				}
				if maxBadge >= 4 {
					line.WriteString(" ")
					line.WriteString(labelStyle.Render(badge))
					usedWidth += 1 + lipgloss.Width(badge)
				}
			}

			previewBudget := width - usedWidth - headWidth - 2 - 1
			if row.preview != "" && previewBudget >= 4 {
				preview := widgets.TruncateText(row.preview, previewBudget)
				line.WriteString("  ")
				if selected {
					line.WriteString(selectedTextStyle.Render(preview))
				} else if row.kind == "tool" {
					line.WriteString(toolKindStyle.Render(preview))
				} else {
					line.WriteString(dimStyle.Render(preview))
				}
			}
			if row.isHead {
				line.WriteString("  ")
				line.WriteString(activeStyle.Render("HEAD"))
			}

			renderedRow := "  " + line.String()
			if lipgloss.Width(renderedRow) > width {
				renderedRow = xansi.Truncate(renderedRow, max(1, width-1), "…")
			}
			b.WriteString(renderedRow + "\n")
		}
	}

	if detail := p.selectedDetail(); detail != "" {
		b.WriteString("\n  ")
		b.WriteString(dimStyle.Render(widgets.TruncateText(detail, max(1, width-4))))
		b.WriteString("\n")
	}

	b.WriteString("\n")
	switch {
	case p.editing && p.selected >= 0 && p.selected < len(p.rows):
		b.WriteString(fmt.Sprintf("  Label #%d: %s▏  %s\n", p.rows[p.selected].seq, p.labelBuf, dimStyle.Render("(Enter save · empty clears · Esc cancel)")))
	case p.searching:
		b.WriteString(fmt.Sprintf("  Search: /%s▏  %s\n", p.searchBuf, dimStyle.Render("(Enter apply · Esc clear)")))
	default:
		if p.statusMsg != "" {
			b.WriteString("  " + p.statusMsg + "\n")
		}
		hints := fmt.Sprintf("↑↓ Select   Enter Switch   s Summary   l Label   f Filter: %s   / Search   Esc Close", p.filter.String())
		b.WriteString("  " + dimStyle.Render(widgets.TruncateText(hints, max(1, width-4))) + "\n")
	}
	return b.String()
}

// displayHeadSeq returns the deepest visible node seq along the active branch
// path, skipping trailing plumbing events such as inference.finish.
func displayHeadSeq(tree session.Tree) uint64 {
	path := tree.Path(tree.Head())
	for i := len(path) - 1; i >= 0; i-- {
		if n, ok := tree.Node(path[i].Seq); ok && showInTree(n) {
			return n.Seq
		}
	}
	return tree.Head()
}

// flattenTree builds a compact, vertical-first ASCII tree over conversational
// and structural nodes. Linear chains stay aligned in a single column and only
// indent when a node forks into multiple visible branches.
func flattenTree(tree session.Tree, hideTools bool) []treeRow {
	root := tree.Root()
	if root == nil {
		return nil
	}
	head := tree.Head()
	path := tree.Path(head)
	onBranch := make(map[uint64]bool, len(path))
	for _, e := range path {
		onBranch[e.Seq] = true
	}
	// Anchor HEAD on the deepest visible node along the active branch path so
	// trailing plumbing events like inference.finish do not leak into the tree.
	displayHead := displayHeadSeq(tree)

	// Compact away non-conversational plumbing nodes (including inference.finish
	// at tails and fork points) unless they are root or labeled.
	type viewNode struct {
		node      *session.Node
		kind      string
		preview   string
		toolCalls []string
		children  []*viewNode
	}
	var compact func(n *session.Node) []*viewNode
	compact = func(n *session.Node) []*viewNode {
		var kids []*viewNode
		for _, c := range n.Children {
			kids = append(kids, compact(c)...)
		}
		if !showInTree(n) {
			return kids
		}
		kind, preview, toolCalls := describeNode(n.Event)
		if hideTools && kind == "tool" && n.Label == "" && len(kids) <= 1 && n.Seq != displayHead {
			return kids
		}
		return []*viewNode{{
			node:      n,
			kind:      kind,
			preview:   preview,
			toolCalls: toolCalls,
			children:  kids,
		}}
	}
	roots := compact(root)
	if len(roots) == 0 {
		return nil
	}

	var rows []treeRow
	var walk func(vn *viewNode, prefix string, isForkChild bool, isLast bool)
	walk = func(vn *viewNode, prefix string, isForkChild bool, isLast bool) {
		nodePrefix := prefix
		childPrefix := prefix
		if isForkChild {
			if isLast {
				nodePrefix = prefix + "└─ "
				childPrefix = prefix + "   "
			} else {
				nodePrefix = prefix + "├─ "
				childPrefix = prefix + "│  "
			}
		}
		rows = append(rows, treeRow{
			seq:       vn.node.Seq,
			prefix:    nodePrefix,
			kind:      vn.kind,
			preview:   vn.preview,
			toolCalls: vn.toolCalls,
			label:     vn.node.Label,
			onBranch:  onBranch[vn.node.Seq],
			isHead:    vn.node.Seq == displayHead,
		})
		fork := len(vn.children) > 1
		for i, c := range vn.children {
			walk(c, childPrefix, fork, i == len(vn.children)-1)
		}
	}
	multiRoot := len(roots) > 1
	for i, r := range roots {
		walk(r, "", multiRoot, i == len(roots)-1)
	}
	return rows
}

func showInTree(n *session.Node) bool {
	if n.Seq == 1 || n.Label != "" {
		return true
	}
	switch p := n.Event.Payload.(type) {
	case *session.MessageAppendPayload:
		if len(p.Messages) == 0 {
			return false
		}
		m := p.Messages[0]
		// Skip pure tool-result envelopes to keep the tree scannable.
		return !(m.Role == ai.RoleUser && len(m.ToolResults()) > 0)
	case *session.ContextCompactPayload, *session.BranchSummarizePayload, *session.ContextEditPayload:
		return true
	default:
		return false
	}
}

func describeNode(e session.Event) (kind, preview string, toolCalls []string) {
	clean := func(s string) string {
		return strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	}
	switch p := e.Payload.(type) {
	case *session.SessionCreatePayload:
		return "root", p.AgentID, nil
	case *session.MessageAppendPayload:
		if len(p.Messages) == 0 {
			return "message", "", nil
		}
		m := p.Messages[0]
		switch m.Role {
		case ai.RoleUser:
			return "user", clean(m.Text()), nil
		case ai.RoleAssistant:
			text := clean(m.Text())
			rawCalls := m.ToolCalls()
			var formatted []string
			for _, tc := range rawCalls {
				label := clean(chat.CompactToolLabel(tc.Name, tc.Input))
				if label == "" {
					label = widgets.ToolDisplayName(tc.Name)
				}
				formatted = append(formatted, label)
			}
			if text == "" && len(formatted) > 0 {
				return "tool", summarizeToolCalls(formatted), formatted
			}
			return "assistant", text, formatted
		default:
			return string(m.Role), clean(m.Text()), nil
		}
	case *session.ContextCompactPayload:
		return "compact", fmt.Sprintf("through #%d", p.Through), nil
	case *session.BranchSummarizePayload:
		return "branch", fmt.Sprintf("summary of #%d", p.From), nil
	case *session.ContextEditPayload:
		if p.Content.Value == nil {
			return "edit", fmt.Sprintf("omitted #%d", p.Target), nil
		}
		return "edit", fmt.Sprintf("updated #%d", p.Target), nil
	default:
		return string(e.Type), "", nil
	}
}

func summarizeToolCalls(calls []string) string {
	switch len(calls) {
	case 0:
		return ""
	case 1:
		return calls[0]
	case 2:
		return calls[0] + " · " + calls[1]
	default:
		return fmt.Sprintf("%s · %s · +%d", calls[0], calls[1], len(calls)-2)
	}
}

func (m *model) treeCommand(args string) (string, tea.Cmd, error) {
	trimmed := strings.TrimSpace(args)
	if trimmed == "label" || strings.HasPrefix(trimmed, "label ") {
		rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "label"))
		if rest == "" {
			return "Usage: /tree label <name> | /tree label clear", nil, nil
		}
		opened, err := m.openCurrentSession()
		if err != nil {
			return "", nil, err
		}
		targetSeq := displayHeadSeq(opened.Tree())
		if rest == "clear" {
			if err := m.setNodeLabel(targetSeq, ""); err != nil {
				return "", nil, err
			}
			return fmt.Sprintf("Cleared label on #%d.", targetSeq), nil, nil
		}
		if err := m.setNodeLabel(targetSeq, rest); err != nil {
			return "", nil, err
		}
		return fmt.Sprintf("Labeled #%d as %q.", targetSeq, rest), nil, nil
	}
	if trimmed != "" {
		return "Usage: /tree | /tree label <name|clear>", nil, nil
	}
	if m.conv.Stream.Active || m.pendingCompaction != nil || m.pendingBranchSummary != nil {
		return "Wait for the current turn to finish before navigating the session tree.", nil, nil
	}
	opened, err := m.openCurrentSession()
	if err != nil {
		return "", nil, err
	}
	m.tree.open(m, opened.Tree())
	return "", nil, nil
}

func (m *model) cancelBranchSummary() error {
	p := m.pendingBranchSummary
	if p == nil {
		return nil
	}
	p.cancel()
	ctx, cancel := context.WithTimeout(context.Background(), agentStopTimeout)
	defer cancel()
	err := p.completion.DiscardAndWait(ctx)
	m.pendingBranchSummary = nil
	if err != nil {
		return fmt.Errorf("join branch summary: %w", err)
	}
	return nil
}

func (m *model) setNodeLabel(seq uint64, label string) error {
	opened, err := m.openCurrentSession()
	if err != nil {
		return err
	}
	field := session.ClearField[string]()
	if label != "" {
		field = session.SetField(label)
	}
	return opened.SetAttrs(context.Background(), session.AttrsPatch{
		Labels: map[uint64]session.PatchField[string]{seq: field},
	})
}

func (m *model) switchToTreeNode(seq uint64, summarize bool) tea.Cmd {
	if m.conv.Stream.Active || m.pendingCompaction != nil || m.pendingBranchSummary != nil {
		m.conv.AddNotice("Wait for the current turn to finish before switching branches.")
		return nil
	}
	opened, err := m.openCurrentSession()
	if err != nil {
		m.conv.AddNotice("Unable to access session: " + err.Error())
		return nil
	}
	tree := opened.Tree()
	target, ok := tree.ResolveTarget(seq)
	if !ok {
		m.conv.AddNotice(fmt.Sprintf("Node #%d not found.", seq))
		return nil
	}
	fromHead := opened.Head()
	if target.Head == fromHead && target.EditorText == "" {
		return nil
	}
	if summarize && len(tree.Abandoned(fromHead, target.Head)) > 0 && m.env.LLMProvider != nil {
		ctx, cancel := context.WithCancel(context.Background())
		comp := opened.Completion(session.PurposeBranchSummary)
		m.pendingBranchSummary = &pendingBranchSummary{
			ctx:        ctx,
			cancel:     cancel,
			owner:      opened,
			completion: comp,
		}
		req := agentruntime.SummarizeBranchRequest{
			Ctx:        ctx,
			Owner:      opened,
			Client:     m.buildLLMClient(),
			Completion: comp,
			Target:     target.Head,
			From:       fromHead,
		}
		m.conv.AddNotice("Summarizing abandoned branch…")
		return func() tea.Msg {
			res, err := req.Run()
			return branchSummarizedMsg{ctx: ctx, owner: opened, target: target.Head, editorText: target.EditorText, result: res, err: err}
		}
	}
	if err := opened.SwitchBranch(context.Background(), target.Head); err != nil {
		m.conv.AddNotice("Branch switch failed: " + err.Error())
		return nil
	}
	return m.applyBranchProjection(opened.Snapshot(), target.EditorText)
}

func (m *model) handleBranchSummarized(msg branchSummarizedMsg) tea.Cmd {
	pending := m.pendingBranchSummary
	if pending == nil || pending.ctx != msg.ctx || m.features.Session != msg.owner {
		return nil
	}
	pending.cancel()
	m.pendingBranchSummary = nil
	if msg.err != nil {
		if !errors.Is(msg.err, context.Canceled) {
			m.conv.AddNotice("Branch summary failed: " + msg.err.Error())
		}
		return tea.Batch(append(m.CommitMessages(), m.sendNextQueuedInputIfIdle())...)
	}
	cmd := m.applyBranchProjection(msg.result.Projection, msg.editorText)
	return tea.Batch(cmd, m.sendNextQueuedInputIfIdle())
}

// applyBranchProjection reloads active messages, chat rows, reminders, and
// tracker todos for the selected branch. The live model and working directory
// intentionally remain as currently selected by the user.
func (m *model) applyBranchProjection(proj session.Projection, editorText string) tea.Cmd {
	active := proj.Messages()
	if m.features.Agent != nil {
		m.features.Agent.SetMessages(active)
	}
	if m.features.Reminder != nil {
		m.features.Reminder.RestoreHistory(active)
	}
	if m.features.SessionStore != nil {
		m.conv.Messages = m.features.SessionStore.ChatRows(proj)
	}
	m.conv.CommittedCount = 0
	if m.features.Tracker != nil {
		m.features.Tracker.Reset()
		if st := proj.State(); st.Todos != nil {
			m.features.Tracker.Import(*st.Todos)
		}
	}
	m.env.ResetContextDisplay()
	if editorText != "" {
		m.userInput.Textarea.SetValue(editorText)
	}
	m.conv.AddNotice(fmt.Sprintf("Switched to branch #%d.", proj.Head()))
	return m.clearScrollback(nil)
}
