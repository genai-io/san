package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/genai-io/san/internal/app/tui/widgets"
	agentruntime "github.com/genai-io/san/internal/runtime"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/sdk-go/pkg/ai"
)

type treeRow struct {
	seq      uint64
	prefix   string
	kind     string
	preview  string
	label    string
	onBranch bool
	isHead   bool
}

type treePanel struct {
	active        bool
	owner         *model
	allRows       []treeRow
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
	filterLabeled bool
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
	p.editing = false
	p.labelBuf = ""
	p.searching = false
	p.searchBuf = ""
	p.filterLabeled = false
	p.statusMsg = ""
}

func (p *treePanel) open(m *model, tree session.Tree) {
	p.owner = m
	p.active = true
	p.editing = false
	p.labelBuf = ""
	p.searching = false
	p.searchBuf = ""
	p.filterLabeled = false
	p.statusMsg = ""
	p.width, p.height = m.env.Width, m.env.Height
	p.rebuild(tree)
}

func (p *treePanel) rebuild(tree session.Tree) {
	p.branches = tree.BranchCount()
	p.allRows = flattenTree(tree)
	p.applyFilter(tree.Head())
}

func (p *treePanel) applyFilter(preferSeq uint64) {
	query := strings.ToLower(strings.TrimSpace(p.searchBuf))
	p.rows = p.rows[:0]
	for _, r := range p.allRows {
		if p.filterLabeled && r.label == "" && !r.isHead {
			continue
		}
		if query != "" {
			haystack := strings.ToLower(fmt.Sprintf("#%d %s %s %s", r.seq, r.kind, r.label, r.preview))
			if !strings.Contains(haystack, query) {
				continue
			}
		}
		p.rows = append(p.rows, r)
	}
	if len(p.rows) == 0 {
		p.selected = 0
		p.scroll = 0
		return
	}
	p.selected = len(p.rows) - 1
	for i, row := range p.rows {
		if (preferSeq != 0 && row.seq == preferSeq) || (preferSeq == 0 && row.isHead) {
			p.selected = i
			break
		}
	}
	p.ensureVisible()
}

func (p *treePanel) visibleRows() int {
	h := p.height
	if h <= 0 {
		h = 24
	}
	return max(4, h-7)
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
		if p.searchBuf != "" || p.filterLabeled {
			p.searchBuf = ""
			p.filterLabeled = false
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
		p.filterLabeled = !p.filterLabeled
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
		seq := p.rows[p.selected].seq
		p.close()
		return p.owner.switchToTreeNode(seq, false)
	case "s":
		if len(p.rows) == 0 || p.owner == nil {
			p.close()
			return nil
		}
		seq := p.rows[p.selected].seq
		p.close()
		return p.owner.switchToTreeNode(seq, true)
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
			p.rebuild(p.owner.features.Session.Tree())
			for i, r := range p.rows {
				if r.seq == seq {
					p.selected = i
					break
				}
			}
			p.ensureVisible()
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
	selectedStyle := lipgloss.NewStyle().Bold(true)

	var b strings.Builder
	b.WriteString("\n  ")
	heading := fmt.Sprintf("Session Tree · %d branch(es)", max(1, p.branches))
	if p.filterLabeled {
		heading += " · labeled"
	}
	if p.searchBuf != "" && !p.searching {
		heading += fmt.Sprintf(" · /%s", p.searchBuf)
	}
	b.WriteString(titleStyle.Render(heading))
	b.WriteString("\n\n")

	if len(p.rows) == 0 {
		if p.searchBuf != "" || p.filterLabeled {
			b.WriteString("  " + dimStyle.Render("No matching nodes.") + "\n")
		} else {
			b.WriteString("  " + dimStyle.Render("No events yet.") + "\n")
		}
	} else {
		vis := p.visibleRows()
		end := min(len(p.rows), p.scroll+vis)
		maxPreview := max(16, width-32)
		for i := p.scroll; i < end; i++ {
			row := p.rows[i]
			cursor := "  "
			if i == p.selected {
				cursor = "› "
			}
			bullet := "○"
			if row.isHead {
				bullet = "●"
			} else if row.onBranch {
				bullet = "◉"
			}
			line := fmt.Sprintf("%s%s%s #%d %s", cursor, row.prefix, bullet, row.seq, row.kind)
			if row.label != "" {
				line += " " + labelStyle.Render("["+row.label+"]")
			}
			if row.preview != "" {
				preview := row.preview
				if runes := []rune(preview); len(runes) > maxPreview {
					preview = string(runes[:maxPreview-1]) + "…"
				}
				line += "  " + dimStyle.Render(preview)
			}
			if row.isHead {
				line += " " + activeStyle.Render("HEAD")
			}
			if i == p.selected {
				b.WriteString("  " + selectedStyle.Render(line) + "\n")
			} else {
				b.WriteString("  " + line + "\n")
			}
		}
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
		b.WriteString("  " + dimStyle.Render("↑↓ Select   Enter Switch   s Summary   l Label   / Search   f Labeled   Esc Close") + "\n")
	}
	return b.String()
}

// flattenTree builds a compact, human-readable ASCII tree over conversational
// and structural nodes (root, messages, compactions, branch points, labels,
// and the active head).
func flattenTree(tree session.Tree) []treeRow {
	root := tree.Root()
	if root == nil {
		return nil
	}
	head := tree.Head()
	onBranch := map[uint64]bool{}
	for _, e := range tree.Path(head) {
		onBranch[e.Seq] = true
	}

	// Compact away non-conversational plumbing nodes unless they are root,
	// active head, labeled, or fork points with >1 visible branch.
	type viewNode struct {
		node     *session.Node
		children []*viewNode
	}
	var compact func(n *session.Node) []*viewNode
	compact = func(n *session.Node) []*viewNode {
		var kids []*viewNode
		for _, c := range n.Children {
			kids = append(kids, compact(c)...)
		}
		if keepInTreeView(n, head, len(kids)) {
			return []*viewNode{{node: n, children: kids}}
		}
		return kids
	}
	roots := compact(root)
	if len(roots) == 0 {
		return nil
	}

	var rows []treeRow
	var walk func(vn *viewNode, prefix string, isLast bool, isRoot bool)
	walk = func(vn *viewNode, prefix string, isLast bool, isRoot bool) {
		nodePrefix := ""
		childPrefix := ""
		if !isRoot {
			if isLast {
				nodePrefix = prefix + "└─ "
				childPrefix = prefix + "   "
			} else {
				nodePrefix = prefix + "├─ "
				childPrefix = prefix + "│  "
			}
		}
		kind, preview := describeTreeNode(vn.node.Event)
		rows = append(rows, treeRow{
			seq:      vn.node.Seq,
			prefix:   nodePrefix,
			kind:     kind,
			preview:  preview,
			label:    vn.node.Label,
			onBranch: onBranch[vn.node.Seq],
			isHead:   vn.node.Seq == head,
		})
		for i, c := range vn.children {
			walk(c, childPrefix, i == len(vn.children)-1, false)
		}
	}
	for i, r := range roots {
		walk(r, "", i == len(roots)-1, true)
	}
	return rows
}

func keepInTreeView(n *session.Node, head uint64, visibleKids int) bool {
	if n.Seq == 1 || n.Seq == head || n.Label != "" || visibleKids > 1 {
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

func describeTreeNode(e session.Event) (kind, preview string) {
	clean := func(s string) string {
		return strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	}
	switch p := e.Payload.(type) {
	case *session.SessionCreatePayload:
		return "root", p.AgentID
	case *session.MessageAppendPayload:
		if len(p.Messages) == 0 {
			return "message", ""
		}
		m := p.Messages[0]
		switch m.Role {
		case ai.RoleUser:
			return "user", clean(m.Text())
		case ai.RoleAssistant:
			text := clean(m.Text())
			if text == "" && len(m.ToolCalls()) > 0 {
				text = fmt.Sprintf("[%d tool call(s)]", len(m.ToolCalls()))
			}
			return "assistant", text
		default:
			return string(m.Role), clean(m.Text())
		}
	case *session.ContextCompactPayload:
		return "compact", fmt.Sprintf("through #%d", p.Through)
	case *session.BranchSummarizePayload:
		return "branch", fmt.Sprintf("summary of #%d", p.From)
	case *session.ContextEditPayload:
		if p.Content.Value == nil {
			return "edit", fmt.Sprintf("omitted #%d", p.Target)
		}
		return "edit", fmt.Sprintf("updated #%d", p.Target)
	default:
		return string(e.Type), ""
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
		if rest == "clear" {
			if err := m.setNodeLabel(opened.Head(), ""); err != nil {
				return "", nil, err
			}
			return fmt.Sprintf("Cleared label on #%d.", opened.Head()), nil, nil
		}
		if err := m.setNodeLabel(opened.Head(), rest); err != nil {
			return "", nil, err
		}
		return fmt.Sprintf("Labeled #%d as %q.", opened.Head(), rest), nil, nil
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
	active := proj.ActiveMessages()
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
