package tui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/genai-io/san/internal/app/ext"
	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/app/tui/overlay"
	"github.com/genai-io/san/internal/command"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/core/system"
	"github.com/genai-io/san/internal/cron"
	"github.com/genai-io/san/internal/group"
	"github.com/genai-io/san/internal/infra/confdir"
	"github.com/genai-io/san/internal/infra/secret"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/mcp"
	"github.com/genai-io/san/internal/persona"
	"github.com/genai-io/san/internal/plugin"
	"github.com/genai-io/san/internal/runtime"
	"github.com/genai-io/san/internal/search"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/skill"
	"github.com/genai-io/san/internal/subagent"
	"github.com/genai-io/san/internal/task"
	"github.com/genai-io/sdk-go/pkg/ai"
)

// openToggleListPanel mounts a searchable status-dot ListPanel whose Space/Enter
// action toggles the selected row and reloads the list in place.
func (h *Host) openToggleListPanel(
	glyph, title, tagline, searchHint, emptyMsg string,
	build func() []overlay.ListRow,
	toggle func(row overlay.ListRow) (status string, err error),
) {
	var panel *overlay.ListPanel
	panel = overlay.NewListPanel(build(), overlay.ListPanelOptions{
		Glyph:          glyph,
		Title:          title,
		Tagline:        tagline,
		Searchable:     true,
		ShowStatusDot:  true,
		ShowInlineDesc: true,
		SearchHint:     searchHint,
		EmptyMessage:   emptyMsg,
		Hints:          "↑/↓ navigate · Space/Enter toggle · Esc close",
		OnAction: func(row overlay.ListRow, _ string) {
			status, err := toggle(row)
			if err != nil {
				panel.SetStatus(err.Error(), true)
				return
			}
			panel.Reload(build())
			if status != "" {
				panel.SetStatus(status, false)
			}
		},
		OnCancel: h.dismissOverlay,
	})
	h.showWideCard(panel)
}

func toggleStateLabel(name string, enabled bool) string {
	if enabled {
		return name + " enabled"
	}
	return name + " disabled"
}

// ── /tree ───────────────────────────────────────────────────────────────────

func (h *Host) openTreePanel() {
	if h.session == nil {
		h.addAnnotation(chat.AnnotationWarning, "No active session.")
		return
	}
	tree := h.session.Tree()
	if tree.Root() == nil {
		h.addAnnotation(chat.AnnotationInfo, "Session tree is empty. Send a message first.")
		return
	}
	_, visibleBranches, effectiveLabels, rolledLabelSeqs := buildTreeOverlayData(tree, overlay.TreeFilterDefault)
	panel := overlay.NewTreePanel(overlay.TreePanelOptions{
		BranchCount: visibleBranches,
		BuildRows: func(mode overlay.TreeFilterMode) []overlay.TreeNodeItem {
			items, _, _, _ := buildTreeOverlayData(tree, mode)
			return items
		},
		LoadDetail: func(item overlay.TreeNodeItem) []overlay.TreeDetailSection {
			node, ok := tree.Node(item.Seq)
			if !ok || node == nil {
				return nil
			}
			return formatTreeNodeDetail(tree, node, item.IsHead, item.OnActiveBranch, item.Label, effectiveLabels)
		},
		OnLabel: func(seq uint64, label string) error {
			patch := session.ClearField[string]()
			if label != "" {
				patch = session.SetField(label)
			}
			labelsPatch := map[uint64]session.PatchField[string]{seq: patch}
			for _, hiddenSeq := range rolledLabelSeqs[seq] {
				if hiddenSeq != seq {
					labelsPatch[hiddenSeq] = session.ClearField[string]()
				}
			}
			if err := h.session.SetAttrs(context.Background(), session.AttrsPatch{
				Labels: labelsPatch,
			}); err != nil {
				return err
			}
			tree = h.session.Tree()
			_, _, effectiveLabels, rolledLabelSeqs = buildTreeOverlayData(tree, overlay.TreeFilterDefault)
			return nil
		},
		OnSwitch: func(seq uint64, summarize bool) {
			h.dismissOverlay()
			h.switchBranch(seq, summarize, "")
		},
		OnCancel: h.dismissOverlay,
	})
	h.showCardOverlaySized(panel, 98, 220, 96)
}

func (h *Host) switchBranch(target uint64, summarize bool, focus string) {
	if h.session == nil {
		return
	}
	if h.streaming || h.compacting || h.branchSummarizing {
		h.addAnnotation(chat.AnnotationWarning, "Cannot switch branches while busy.")
		return
	}
	owner := h.session
	tree := owner.Tree()
	fromHead := owner.Head()
	if summarize && len(tree.Abandoned(fromHead, target)) > 0 {
		var client *llm.Client
		if resolved, rerr := h.routeSlot(setting.SlotBranchSummary); rerr == nil {
			client = resolved.Client(h.store, 0)
		} else {
			h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Branch summary model unavailable: %v", rerr))
			return
		}
		if client != nil {
			notice := h.addAnnotation(chat.AnnotationInfo, fmt.Sprintf("Summarizing abandoned branch before switching to #%d…", target))
			sumCtx, sumCancel := context.WithCancel(context.Background())
			h.branchSummarizeSeq++
			seq := h.branchSummarizeSeq
			h.branchSummarizing = true
			h.branchSummarizeCancel = sumCancel
			if h.view != nil && h.view.Wait != nil {
				h.view.Wait.Start("Summarizing branch…")
			}
			if h.engine != nil {
				h.engine.RequestRender()
			}
			req := runtime.SummarizeBranchRequest{
				Ctx:        sumCtx,
				Owner:      owner,
				Client:     client,
				Completion: owner.Completion(session.PurposeBranchSummary),
				Target:     target,
				From:       fromHead,
				Focus:      focus,
			}
			go func() {
				res, err := req.Run()
				if h.engine == nil {
					sumCancel()
					return
				}
				h.engine.Update(func() {
					sumCancel()
					if h.branchSummarizeSeq != seq {
						return
					}
					h.branchSummarizeCancel = nil
					h.branchSummarizing = false
					if h.view != nil && h.view.Wait != nil {
						h.view.Wait.Stop()
					}
					if h.session != owner || h.streaming {
						return
					}
					if err != nil {
						if errors.Is(err, context.Canceled) {
							h.updateAnnotation(notice, chat.AnnotationInfo, "Branch summary canceled.")
							return
						}
						h.updateAnnotation(notice, chat.AnnotationError, fmt.Sprintf("Branch summary failed: %v", err))
						h.drainIdleQueues()
						return
					}
					if h.runtime != nil && h.runtime.Active() {
						h.runtime.SetMessages(res.Projection.Messages())
					}
					h.resetRecap()
					h.rebuildTranscriptFromSession()
					h.addAnnotation(chat.AnnotationSuccess, fmt.Sprintf("Switched to branch #%d with abandoned-branch summary.", target))
					h.drainIdleQueues()
				})
			}()
			return
		}
	}
	ctx := context.Background()
	if h.runtime != nil && h.runtime.Active() {
		if _, err := h.runtime.SwitchBranch(ctx, h.session, target); err != nil {
			h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Branch switch failed: %v", err))
			return
		}
	} else if err := h.session.SwitchBranch(ctx, target); err != nil {
		h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Branch switch failed: %v", err))
		return
	}
	h.resetRecap()
	h.rebuildTranscriptFromSession()
	h.addAnnotation(chat.AnnotationSuccess, fmt.Sprintf("Switched session branch to node #%d.", target))
}

var systemReminderTagRe = regexp.MustCompile(`(?s)<system-reminder(?:\s[^>]*)?>(.*?)</system-reminder>`)

func stripSystemReminders(s string) string {
	return strings.TrimSpace(systemReminderTagRe.ReplaceAllString(s, ""))
}

func splitSystemReminders(s string) (clean string, reminders []string) {
	for _, m := range systemReminderTagRe.FindAllStringSubmatch(s, -1) {
		if len(m) > 1 {
			if body := strings.TrimSpace(m[1]); body != "" {
				reminders = append(reminders, body)
			}
		}
	}
	clean = strings.TrimSpace(systemReminderTagRe.ReplaceAllString(s, ""))
	return clean, reminders
}

func buildTreeOverlayItems(tree session.Tree, mode overlay.TreeFilterMode) []overlay.TreeNodeItem {
	items, _, _, _ := buildTreeOverlayData(tree, mode)
	return items
}

func buildTreeOverlayData(tree session.Tree, mode overlay.TreeFilterMode) ([]overlay.TreeNodeItem, int, map[uint64]string, map[uint64][]uint64) {
	root := tree.Root()
	if root == nil {
		return nil, 0, nil, nil
	}
	head := tree.Head()
	onBranch := make(map[uint64]bool)
	for _, e := range tree.Path(head) {
		onBranch[e.Seq] = true
	}

	type viewNode struct {
		node       *session.Node
		children   []*viewNode
		isHead     bool
		label      string
		rolledSeqs []uint64
	}
	type compactResult struct {
		nodes       []*viewNode
		rolledHead  bool
		rolledLabel string
		rolledSeqs  []uint64
	}

	isBookkeeping := func(n *session.Node) bool {
		switch n.Event.Payload.(type) {
		case *session.SessionCreatePayload, *session.MessageAppendPayload,
			*session.ContextCompactPayload, *session.BranchSummarizePayload, *session.ContextEditPayload:
			return false
		default:
			return true
		}
	}

	showNode := func(n *session.Node, visibleKids int) bool {
		if n.Seq == 1 {
			return true
		}
		// Keep non-dialogue bookkeeping events (e.g. inference.start / inference.finish)
		// out of Default and User views; their HEAD/Label rolls up to the nearest
		// visible ancestor message node.
		if isBookkeeping(n) {
			return mode == overlay.TreeFilterAll && (n.Seq == head || n.Label != "" || visibleKids > 1)
		}
		if n.Seq == head || n.Label != "" || visibleKids > 1 {
			return true
		}
		switch p := n.Event.Payload.(type) {
		case *session.MessageAppendPayload:
			if len(p.Messages) == 0 {
				return false
			}
			m := p.Messages[0]
			if m.Role == ai.RoleUser && core.IsOutputLimitResumePrompt(m.Text()) {
				return false
			}
			if m.Role == ai.RoleUser && len(m.ToolResults()) > 0 {
				return mode == overlay.TreeFilterAll
			}
			switch mode {
			case overlay.TreeFilterUser:
				return m.Role == ai.RoleUser
			case overlay.TreeFilterDefault:
				if m.Role == ai.RoleAssistant && strings.TrimSpace(m.Text()) == "" && len(m.ToolCalls()) > 0 {
					return false
				}
				return true
			default:
				return true
			}
		case *session.ContextCompactPayload, *session.BranchSummarizePayload, *session.ContextEditPayload:
			return mode != overlay.TreeFilterUser
		default:
			return false
		}
	}

	var compact func(n *session.Node) compactResult
	compact = func(n *session.Node) compactResult {
		var kids []*viewNode
		var rolledHead bool
		var rolledLabel string
		var rolledSeqs []uint64
		for _, c := range n.Children {
			res := compact(c)
			kids = append(kids, res.nodes...)
			rolledSeqs = append(rolledSeqs, res.rolledSeqs...)
			if res.rolledHead {
				rolledHead = true
				if res.rolledLabel != "" {
					rolledLabel = res.rolledLabel
				}
			} else if res.rolledLabel != "" && rolledLabel == "" {
				rolledLabel = res.rolledLabel
			}
		}
		if showNode(n, len(kids)) {
			lbl := n.Label
			if lbl == "" {
				lbl = rolledLabel
			}
			return compactResult{
				nodes: []*viewNode{{
					node:       n,
					children:   kids,
					isHead:     n.Seq == head || rolledHead,
					label:      lbl,
					rolledSeqs: rolledSeqs,
				}},
			}
		}
		lbl := n.Label
		if lbl == "" {
			lbl = rolledLabel
		}
		if n.Label != "" {
			rolledSeqs = append(rolledSeqs, n.Seq)
		}
		return compactResult{
			nodes:       kids,
			rolledHead:  n.Seq == head || rolledHead,
			rolledLabel: lbl,
			rolledSeqs:  rolledSeqs,
		}
	}

	roots := compact(root).nodes

	// Count visible leaf branches so the header badge matches what is rendered.
	var countLeaves func(vn *viewNode) int
	countLeaves = func(vn *viewNode) int {
		if len(vn.children) == 0 {
			return 1
		}
		total := 0
		for _, c := range vn.children {
			total += countLeaves(c)
		}
		return total
	}
	branchCount := 0
	for _, r := range roots {
		branchCount += countLeaves(r)
	}

	// Build lookups of effective labels and rolled-up hidden label seqs.
	effectiveLabels := make(map[uint64]string)
	rolledLabelSeqs := make(map[uint64][]uint64)
	var collectLabels func(vn *viewNode)
	collectLabels = func(vn *viewNode) {
		if vn.label != "" {
			effectiveLabels[vn.node.Seq] = vn.label
		}
		if len(vn.rolledSeqs) > 0 {
			rolledLabelSeqs[vn.node.Seq] = vn.rolledSeqs
		}
		for _, c := range vn.children {
			collectLabels(c)
		}
	}
	for _, r := range roots {
		collectLabels(r)
	}

	var items []overlay.TreeNodeItem
	var walk func(vn *viewNode, prefix string, isLast, isRoot, forked bool)
	walk = func(vn *viewNode, prefix string, isLast, isRoot, forked bool) {
		nodePrefix, childPrefix := prefix, prefix
		if !isRoot && forked {
			if isLast {
				nodePrefix = prefix + "└─ "
				childPrefix = prefix + "   "
			} else {
				nodePrefix = prefix + "├─ "
				childPrefix = prefix + "│  "
			}
		}
		kind, preview, fullText := describeTreeEvent(tree, vn.node.Event, effectiveLabels)
		items = append(items, overlay.TreeNodeItem{
			Seq:            vn.node.Seq,
			Prefix:         nodePrefix,
			Kind:           kind,
			Label:          vn.label,
			Preview:        preview,
			FullText:       fullText,
			OnActiveBranch: onBranch[vn.node.Seq],
			IsHead:         vn.isHead,
		})
		isFork := len(vn.children) > 1
		for i, c := range vn.children {
			walk(c, childPrefix, i == len(vn.children)-1, false, isFork)
		}
	}
	isRootFork := len(roots) > 1
	for i, r := range roots {
		walk(r, "", i == len(roots)-1, true, isRootFork)
	}
	return items, max(1, branchCount), effectiveLabels, rolledLabelSeqs
}

func describeTreeEvent(tree session.Tree, e session.Event, effectiveLabels map[uint64]string) (kind, preview, fullText string) {
	clean := func(s string) string {
		return strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	}
	switch p := e.Payload.(type) {
	case *session.SessionCreatePayload:
		return "root", p.AgentID, p.AgentID
	case *session.MessageAppendPayload:
		if len(p.Messages) == 0 {
			return "msg", "", ""
		}
		m := p.Messages[0]
		switch m.Role {
		case ai.RoleUser:
			if trs := m.ToolResults(); len(trs) > 0 {
				txt := fmt.Sprintf("[%d tool result(s)]", len(trs))
				return "tool", txt, txt
			}
			raw := stripSystemReminders(m.Text())
			return "user", clean(raw), raw
		case ai.RoleAssistant:
			raw := strings.TrimSpace(m.Text())
			txt := clean(raw)
			if txt == "" && len(m.ToolCalls()) > 0 {
				txt = fmt.Sprintf("[%d tool call(s)]", len(m.ToolCalls()))
				raw = txt
			}
			return "ai", txt, raw
		default:
			raw := strings.TrimSpace(m.Text())
			return string(m.Role), clean(raw), raw
		}
	case *session.ContextCompactPayload:
		raw := strings.TrimSpace(p.Summary.Text())
		if raw == "" {
			raw = fmt.Sprintf("context compacted through #%d", p.Through)
		}
		return "compact", clean(raw), raw
	case *session.BranchSummarizePayload:
		fromTag := fmt.Sprintf("from #%d", p.From)
		if lbl := findBranchLabel(tree, p.From, effectiveLabels); lbl != "" {
			fromTag += " [" + lbl + "]"
		}
		summary := clean(p.Summary.Text())
		if summary == "" {
			return "branch", fromTag, fromTag
		}
		return "branch", fromTag + ": " + summary, fromTag + "\n" + strings.TrimSpace(p.Summary.Text())
	default:
		return string(e.Type), "", ""
	}
}

func findBranchLabel(tree session.Tree, seq uint64, effectiveLabels map[uint64]string) string {
	if lbl := effectiveLabels[seq]; lbl != "" {
		return lbl
	}
	if n, ok := tree.Node(seq); ok && n != nil && n.Label != "" {
		return n.Label
	}
	return ""
}

func formatTreeNodeDetail(tree session.Tree, n *session.Node, isHead, onActive bool, effectiveLabel string, effectiveLabels map[uint64]string) []overlay.TreeDetailSection {
	e := n.Event
	status := "other branch"
	if isHead {
		status = "HEAD (active)"
	} else if onActive {
		status = "active branch"
	}
	metaLines := []string{fmt.Sprintf("parent #%d · %s", e.Parent, status)}
	lbl := effectiveLabel
	if lbl == "" {
		lbl = n.Label
	}
	if lbl != "" {
		metaLines = append(metaLines, "label: "+lbl)
	}
	if e.Time > 0 {
		ts := time.UnixMilli(e.Time)
		if e.Time < 1e12 {
			ts = time.Unix(e.Time, 0)
		}
		metaLines = append(metaLines, "time:  "+ts.Local().Format("2006-01-02 15:04:05"))
	}
	sections := []overlay.TreeDetailSection{{
		Kind:  overlay.TreeDetailMeta,
		Title: fmt.Sprintf("Node #%d · %s", e.Seq, e.Type),
		Body:  strings.Join(metaLines, "\n"),
	}}

	prettyJSON := func(raw string) string {
		var buf bytes.Buffer
		if json.Indent(&buf, []byte(raw), "", "  ") == nil {
			return buf.String()
		}
		return raw
	}

	appendMessage := func(m ai.Message) {
		for _, b := range m.Content {
			switch b.Type {
			case ai.BlockThinking:
				if strings.TrimSpace(b.Text) != "" {
					sections = append(sections, overlay.TreeDetailSection{
						Kind:  overlay.TreeDetailThinking,
						Title: fmt.Sprintf("%s · thinking", m.Role),
						Body:  b.Text,
					})
				}
			case ai.BlockReasoning:
				if b.Reasoning != nil {
					txt := b.Reasoning.Summary
					if txt == "" {
						txt = fmt.Sprintf("(encrypted reasoning id=%s)", b.Reasoning.ID)
					}
					sections = append(sections, overlay.TreeDetailSection{
						Kind:  overlay.TreeDetailThinking,
						Title: fmt.Sprintf("%s · reasoning", m.Role),
						Body:  txt,
					})
				}
			case ai.BlockText:
				clean, reminders := splitSystemReminders(b.Text)
				if clean != "" {
					sections = append(sections, overlay.TreeDetailSection{
						Kind:  overlay.TreeDetailText,
						Title: fmt.Sprintf("%s · text", m.Role),
						Body:  clean,
					})
				}
				for _, rem := range reminders {
					sections = append(sections, overlay.TreeDetailSection{
						Kind:  overlay.TreeDetailReminder,
						Title: "system-reminder",
						Body:  rem,
					})
				}
			case ai.BlockToolCall:
				if b.ToolCall != nil {
					sections = append(sections, overlay.TreeDetailSection{
						Kind:  overlay.TreeDetailToolCall,
						Title: fmt.Sprintf("tool_call · %s (%s)", b.ToolCall.Name, b.ToolCall.ID),
						Body:  prettyJSON(b.ToolCall.Input),
					})
				}
			case ai.BlockToolResult:
				if b.ToolResult != nil {
					kind := overlay.TreeDetailToolResult
					title := fmt.Sprintf("tool_result · %s", b.ToolResult.ToolCallID)
					if b.ToolResult.IsError {
						kind = overlay.TreeDetailToolError
						title += " [ERROR]"
					}
					sections = append(sections, overlay.TreeDetailSection{
						Kind:  kind,
						Title: title,
						Body:  b.ToolResult.Content.Text(),
					})
				}
			default:
				if strings.TrimSpace(b.Text) != "" {
					sections = append(sections, overlay.TreeDetailSection{
						Kind:  overlay.TreeDetailText,
						Title: fmt.Sprintf("%s · %s", m.Role, b.Type),
						Body:  b.Text,
					})
				}
			}
		}
	}

	switch p := e.Payload.(type) {
	case *session.SessionCreatePayload:
		sections = append(sections, overlay.TreeDetailSection{
			Kind:  overlay.TreeDetailMeta,
			Title: "session.create",
			Body:  fmt.Sprintf("agent=%s", p.AgentID),
		})
	case *session.MessageAppendPayload:
		for _, m := range p.Messages {
			appendMessage(m)
		}
	case *session.ContextCompactPayload:
		info := []string{fmt.Sprintf("through: #%d", p.Through)}
		if p.Details != nil {
			if len(p.Details.ReadFiles) > 0 {
				info = append(info, "read files: "+strings.Join(p.Details.ReadFiles, ", "))
			}
			if len(p.Details.ModifiedFiles) > 0 {
				info = append(info, "modified files: "+strings.Join(p.Details.ModifiedFiles, ", "))
			}
		}
		sections = append(sections, overlay.TreeDetailSection{
			Kind:  overlay.TreeDetailSummary,
			Title: "context.compact",
			Body:  strings.Join(info, "\n"),
		})
		appendMessage(p.Summary)
	case *session.BranchSummarizePayload:
		fromLine := fmt.Sprintf("summarized from: #%d", p.From)
		if lbl := findBranchLabel(tree, p.From, effectiveLabels); lbl != "" {
			fromLine += " [" + lbl + "]"
		}
		info := []string{fromLine}
		if p.Details != nil {
			if len(p.Details.ReadFiles) > 0 {
				info = append(info, "read files: "+strings.Join(p.Details.ReadFiles, ", "))
			}
			if len(p.Details.ModifiedFiles) > 0 {
				info = append(info, "modified files: "+strings.Join(p.Details.ModifiedFiles, ", "))
			}
		}
		sections = append(sections, overlay.TreeDetailSection{
			Kind:  overlay.TreeDetailSummary,
			Title: "branch.summarize",
			Body:  strings.Join(info, "\n"),
		})
		appendMessage(p.Summary)
	default:
		if raw, err := json.MarshalIndent(e.Payload, "", "  "); err == nil {
			sections = append(sections, overlay.TreeDetailSection{
				Kind:  overlay.TreeDetailMeta,
				Title: string(e.Type),
				Body:  string(raw),
			})
		}
	}
	return sections
}

// ── /memory ─────────────────────────────────────────────────────────────────

func (h *Host) openMemoryPanel() {
	build := func() []overlay.ListRow {
		paths := system.GetAllMemoryPaths(h.cwd)
		entries := []struct {
			label string
			desc  string
			paths []string
		}{
			{"Global", "user instructions", []string{paths.Global}},
			{"Project", "repository instructions (checked in)", paths.Project},
			{"Local", "local instructions (git-ignored)", []string{paths.Local}},
		}
		rows := make([]overlay.ListRow, 0, len(entries)+1)
		for _, e := range entries {
			found := system.FindNearestMemoryFile(e.paths)
			exists := found != ""
			target := found
			if !exists && len(e.paths) > 0 {
				target = e.paths[0]
			}
			meta := "not created"
			body := "(file not created yet — use /init to create instruction files)"
			if exists {
				if info, err := os.Stat(target); err == nil {
					meta = fmt.Sprintf("%d B", info.Size())
				}
				if data, err := os.ReadFile(target); err == nil {
					body = string(data)
				}
			}
			rows = append(rows, overlay.ListRow{
				ID:          target,
				Name:        e.label,
				Meta:        meta,
				Description: chat.ShortenPathForProject(target, h.cwd) + " · " + e.desc,
				DetailBody:  body,
				Enabled:     exists,
			})
		}
		for _, ruleFile := range system.ListRulesFiles(filepath.Join(confdir.Dir(h.cwd), "rules")) {
			meta := "rule"
			body := ""
			if info, err := os.Stat(ruleFile); err == nil {
				meta = fmt.Sprintf("%d B", info.Size())
			}
			if data, err := os.ReadFile(ruleFile); err == nil {
				body = string(data)
			}
			rows = append(rows, overlay.ListRow{
				ID:          ruleFile,
				Name:        "Rule · " + filepath.Base(ruleFile),
				Meta:        meta,
				Description: chat.ShortenPathForProject(ruleFile, h.cwd) + " · project rule",
				DetailBody:  body,
				Enabled:     true,
			})
		}
		if h.settings != nil {
			scopeLabel := "default"
			switch {
			case setting.AutoMemoryAt(h.cwd, setting.ScopeProject) != nil:
				scopeLabel = "project"
			case setting.AutoMemoryAt(h.cwd, setting.ScopeUser) != nil:
				scopeLabel = "user"
			}
			rows = append(rows, overlay.ListRow{
				ID:          "auto_memory",
				Name:        "Auto Memory",
				Meta:        onOffLabel(h.settings.AutoMemory()) + " · " + scopeLabel,
				Description: "Press Space to toggle Auto Memory (configure recall/update in /reflect).",
				Enabled:     h.settings.AutoMemory(),
			})
		}
		return rows
	}

	var panel *overlay.ListPanel
	panel = overlay.NewListPanel(build(), overlay.ListPanelOptions{
		Glyph:             "▤",
		Title:             "Memory & Instructions",
		Tagline:           "AGENTS.md hierarchy and auto-memory",
		ShowStatusDot:     true,
		OpenDetailOnEnter: true,
		EmptyMessage:      "No memory files configured",
		Hints:             "↑/↓ navigate · Enter view file · Space toggle Auto Memory · Esc close",
		OnAction: func(row overlay.ListRow, _ string) {
			if row.ID == "auto_memory" && h.settings != nil {
				next := !h.settings.AutoMemory()
				scope := setting.ScopeUser
				if setting.AutoMemoryAt(h.cwd, setting.ScopeProject) != nil || setting.IsGitRepo(confdir.RepoRoot(h.cwd)) {
					scope = setting.ScopeProject
				}
				if err := setting.SaveAutoMemory(h.cwd, next, scope); err != nil {
					panel.SetStatus(err.Error(), true)
					return
				}
				_ = h.settings.Reload(h.cwd)
				h.agentReloadPending = true
				panel.Reload(build())
				if h.settings.AutoMemory() != next {
					panel.SetStatus("Saved, but a higher-precedence setting overrides Auto Memory.", true)
					return
				}
				panel.SetStatus(toggleStateLabel("Auto Memory", next), false)
			}
		},
		OnCancel: h.dismissOverlay,
	})
	h.showStandardCard(panel)
}

// ── /loop, /group panels ────────────────────────────────────────────────────

func (h *Host) openLoopPanel() {
	if h.cron == nil {
		h.addAnnotation(chat.AnnotationWarning, "Loop scheduler unavailable.")
		return
	}
	build := func() []overlay.ListRow {
		jobs := h.cron.List()
		rows := make([]overlay.ListRow, len(jobs))
		for i, j := range jobs {
			mode := "recurring"
			if !j.Recurring {
				mode = "one-shot"
			}
			rows[i] = overlay.ListRow{
				ID:          j.ID,
				Name:        j.ID + " · " + cron.Describe(j.Cron),
				Meta:        mode + " · next " + j.NextFire.Format("15:04"),
				Description: j.Prompt,
				DetailBody:  fmt.Sprintf("ID: %s\nCron: %s (%s)\nNext: %s\n\nPrompt:\n%s", j.ID, j.Cron, mode, j.NextFire.Format(time.RFC3339), j.Prompt),
				Enabled:     true,
			}
		}
		return rows
	}

	var panel *overlay.ListPanel
	panel = overlay.NewListPanel(build(), overlay.ListPanelOptions{
		Glyph:             "↻",
		Title:             "Scheduled Loops",
		Tagline:           "recurring and one-shot prompts",
		Searchable:        true,
		ShowStatusDot:     true,
		OpenDetailOnEnter: true,
		SearchHint:        "Filter loop jobs...",
		EmptyMessage:      "No scheduled loop jobs (/loop 5m <prompt>)",
		Hints:             "↑/↓ navigate · Enter inspect · Ctrl+X cancel job · Esc close",
		Shortcuts:         map[rune]string{'x': "cancel"},
		ConfirmActions:    map[string]string{"cancel": "cancel"},
		OnAction: func(row overlay.ListRow, key string) {
			if key == "cancel" {
				if err := h.cron.Delete(row.ID); err != nil {
					panel.SetStatus(err.Error(), true)
					return
				}
				panel.Reload(build())
				panel.SetStatus("Cancelled loop "+row.ID, false)
			}
		},
		OnCancel: h.dismissOverlay,
	})
	h.showStandardCard(panel)
}

func (h *Host) openGroupPanel() {
	g, self := group.Current()
	var rows []overlay.ListRow
	tagline := "session collaboration"
	if g != "" {
		tagline = fmt.Sprintf("group %q · you are @%s", g, self.Name)
		for _, m := range group.Members(g) {
			online := m.Online()
			meta := string(m.State)
			if !online {
				meta = "offline"
			}
			if m.SessionID == self.SessionID {
				meta += " · you"
			}
			desc := m.Role
			if desc == "" {
				desc = m.Cwd
			}
			rows = append(rows, overlay.ListRow{
				ID:          m.Name,
				Name:        "@" + m.Name,
				Meta:        meta,
				Description: desc,
				Enabled:     online,
				Warning:     online && m.State == group.Approval,
			})
		}
	} else {
		for _, name := range group.Groups() {
			mems := group.Members(name)
			rows = append(rows, overlay.ListRow{
				ID:          name,
				Name:        name,
				Meta:        group.MemberCount(len(mems)),
				Description: "Press Enter to join group " + name,
				Enabled:     len(mems) > 0,
			})
		}
	}
	hints := "↑/↓ navigate · Esc close (/group join [name] to join)"
	if g == "" && len(rows) > 0 {
		hints = "↑/↓ navigate · Enter join group · Esc close"
	}
	panel := overlay.NewListPanel(rows, overlay.ListPanelOptions{
		Glyph:         "◎",
		Title:         "Session Group",
		Tagline:       tagline,
		Searchable:    true,
		ShowStatusDot: true,
		SearchHint:    "Filter members or groups...",
		EmptyMessage:  "Not in a group. Run /group join to create or join one.",
		Hints:         hints,
		OnAction: func(row overlay.ListRow, _ string) {
			if g == "" {
				h.dismissOverlay()
				h.handleGroupJoin([]string{row.ID})
			}
		},
		OnCancel: h.dismissOverlay,
	})
	h.showStandardCard(panel)
}

// ── /skills, /agents, /tools, /persona, /mcp, /plugin, /search ──────────────

func skillScopeIsUser(s skill.SkillScope) bool {
	switch s {
	case skill.ScopeClaudeUser, skill.ScopeUserPlugin, skill.ScopeUser:
		return true
	}
	return false
}

func skillScopeIsPlugin(s skill.SkillScope) bool {
	return s == skill.ScopeUserPlugin || s == skill.ScopeProjectPlugin
}

func skillStateSummary(name string, st skill.SkillState) string {
	switch st {
	case skill.StateActive:
		return name + " → active (model & slash)"
	case skill.StateEnable:
		return name + " → enabled (slash only)"
	default:
		return name + " → disabled"
	}
}

func (h *Host) openSkillsPanel() {
	if h.skills == nil {
		h.addAnnotation(chat.AnnotationWarning, "Skill registry unavailable.")
		return
	}

	type skillEntry struct {
		state                  skill.SkillState
		scope                  setting.Scope
		disableModelInvocation bool
	}
	entries := make(map[string]skillEntry)

	build := func() []overlay.ListRow {
		clear(entries)
		list := h.skills.List()
		rows := make([]overlay.ListRow, 0, len(list))
		for _, sk := range list {
			name := sk.FullName()
			isUser := skillScopeIsUser(sk.Scope)
			sc := setting.ScopeProject
			tab := 0
			if isUser {
				sc = setting.ScopeUser
				tab = 1
			}
			st := sk.State
			if sk.DisableModelInvocation && st == skill.StateActive {
				st = skill.StateEnable
			}
			entries[name] = skillEntry{state: st, scope: sc, disableModelInvocation: sk.DisableModelInvocation}
			var metaParts []string
			if skillScopeIsPlugin(sk.Scope) && sk.Namespace != "" {
				metaParts = append(metaParts, "[Plugin: "+sk.Namespace+"]")
			}
			if sk.DisableModelInvocation {
				metaParts = append(metaParts, "[manual]")
			}
			meta := strings.Join(metaParts, " ")
			rows = append(rows, overlay.ListRow{
				ID:          name,
				Name:        name,
				Meta:        meta,
				Description: sk.Description,
				Hint:        sk.ArgumentHint,
				Tab:         tab,
				Enabled:     st == skill.StateActive,
				Warning:     st == skill.StateEnable,
			})
		}
		sort.Slice(rows, func(i, j int) bool { return rows[i].Name < rows[j].Name })
		return rows
	}

	var panel *overlay.ListPanel
	panel = overlay.NewListPanel(build(), overlay.ListPanelOptions{
		Glyph:          "✦",
		Title:          "Skills",
		Tagline:        "● active · ◐ enabled · ○ disabled",
		Tabs:           []string{"Project", "User"},
		Searchable:     true,
		ShowStatusDot:  true,
		ShowInlineDesc: true,
		SearchHint:     "Type to filter skills...",
		EmptyMessage:   "No skills in this scope",
		Hints:          "↑/↓ navigate · Enter/Space cycle state · Tab switch scope · Esc close",
		OnAction: func(row overlay.ListRow, _ string) {
			cur := entries[row.ID]
			next := cur.state.NextState()
			if cur.disableModelInvocation && next == skill.StateActive {
				next = skill.StateDisable
			}
			if err := h.skills.SetState(row.ID, next, cur.scope); err != nil {
				panel.SetStatus(err.Error(), true)
				return
			}
			panel.Reload(build())
			panel.SetStatus(skillStateSummary(row.Name, next), false)
			if h.reminders != nil {
				h.reminders.RequeueSystemReminders()
			}
			h.reconfigureAgentTool()
		},
		OnCancel: h.dismissOverlay,
	})
	h.showWideCard(panel)
}

func (h *Host) openAgentsPanel() {
	if h.subagents == nil {
		h.addAnnotation(chat.AnnotationWarning, "Agent registry unavailable.")
		return
	}
	h.openToggleListPanel("◈", "Agents", "predefined subagents", "Type to filter agents...", "No subagents registered",
		func() []overlay.ListRow {
			cfgs := h.subagents.ListConfigs()
			rows := make([]overlay.ListRow, len(cfgs))
			for i, cfg := range cfgs {
				meta := cfg.Model
				if meta == "" {
					meta = "inherit model"
				}
				rows[i] = overlay.ListRow{
					ID:          cfg.Name,
					Name:        cfg.Name,
					Meta:        meta,
					Description: cfg.Description,
					Enabled:     h.subagents.IsEnabled(cfg.Name),
				}
			}
			sort.Slice(rows, func(i, j int) bool { return rows[i].Name < rows[j].Name })
			return rows
		},
		func(row overlay.ListRow) (string, error) {
			next := !row.Enabled
			if err := h.subagents.SetEnabled(row.ID, next, setting.ScopeUser); err != nil {
				return "", err
			}
			return toggleStateLabel(row.Name, next), nil
		})
}

func (h *Host) openToolsPanel() {
	if h.tools == nil {
		h.addAnnotation(chat.AnnotationWarning, "Tool registry unavailable.")
		return
	}
	h.openToggleListPanel("⚒", "Tools", "built-in and MCP tools available to the model", "Type to filter tools...", "No tools registered",
		func() []overlay.ListRow {
			names := h.tools.List()
			sort.Strings(names)
			rows := make([]overlay.ListRow, 0, len(names))
			for _, name := range names {
				desc := ""
				if t, ok := h.tools.Get(name); ok && t != nil {
					desc = t.Description()
				}
				rows = append(rows, overlay.ListRow{
					ID:          name,
					Name:        name,
					Meta:        "built-in",
					Description: desc,
					Enabled:     !h.disabledTools[name],
				})
			}
			if h.mcp != nil {
				for _, schema := range h.mcp.ToolSchemas() {
					rows = append(rows, overlay.ListRow{
						ID:          schema.Name,
						Name:        schema.Name,
						Meta:        "mcp",
						Description: schema.Description,
						Enabled:     !h.disabledTools[schema.Name],
					})
				}
			}
			return rows
		},
		func(row overlay.ListRow) (string, error) {
			if h.disabledTools == nil {
				h.disabledTools = make(map[string]bool)
			}
			nowDisabled := !h.disabledTools[row.ID]
			if nowDisabled {
				h.disabledTools[row.ID] = true
			} else {
				delete(h.disabledTools, row.ID)
			}
			if h.settings != nil {
				var ptr *bool
				if nowDisabled {
					v := true
					ptr = &v
				}
				_ = h.settings.UpdateDisabledToolAt(row.ID, ptr, setting.ScopeUser)
				_ = h.settings.Reload(h.cwd)
			}
			return toggleStateLabel(row.Name, !nowDisabled), nil
		})
}

func (h *Host) openPersonaPanel() {
	if h.personas == nil {
		h.addAnnotation(chat.AnnotationWarning, "Persona registry unavailable.")
		return
	}
	activeName := ""
	if h.settings != nil {
		if snap := h.settings.Snapshot(); snap != nil {
			activeName = snap.Persona
		}
	}
	list := h.personas.List()
	rows := make([]overlay.ListRow, len(list))
	for i, p := range list {
		sel := p.Name == activeName || (activeName == "" && p.IsBuiltin())
		rows[i] = overlay.ListRow{
			ID:          p.Name,
			Name:        p.Name,
			Meta:        "[" + personaScopeLabel(p.Scope) + "]",
			Description: p.Description,
			Selected:    sel,
		}
	}
	panel := overlay.NewListPanel(rows, overlay.ListPanelOptions{
		Glyph:        "◉",
		Title:        "Persona",
		Tagline:      "switch active identity and prompt parts",
		Searchable:   true,
		RadioSelect:  true,
		SearchHint:   "Type to filter personas...",
		EmptyMessage: "No personas found",
		Hints:        "↑/↓ navigate · Enter activate · Esc close",
		OnAction: func(row overlay.ListRow, _ string) {
			h.dismissOverlay()
			h.applyPersona(row.ID)
		},
		OnCancel: h.dismissOverlay,
	})
	h.showStandardCard(panel)
}

func personaScopeLabel(s persona.Scope) string {
	switch s {
	case persona.ScopeProject:
		return "project"
	case persona.ScopeUser:
		return "user"
	default:
		return "built-in"
	}
}

func (h *Host) applyPersona(name string) {
	if h.personas != nil {
		if err := h.personas.Validate(name); err != nil {
			h.addAnnotation(chat.AnnotationError, err.Error())
			return
		}
	}
	scope := setting.ScopeUser
	if h.personas != nil {
		if p, ok := h.personas.Get(name); ok && p.Scope == persona.ScopeProject {
			scope = setting.ScopeProject
		}
	}
	if setting.PersonaAt(h.cwd, setting.ScopeProject) != "" {
		scope = setting.ScopeProject
	}
	if err := setting.SavePersonaAt(h.cwd, name, scope); err != nil {
		h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Failed to save persona: %v", err))
		return
	}
	h.personaOverride = ""
	if h.settings != nil {
		_ = h.settings.Reload(h.cwd)
	}
	h.applyPersonaSkills()
	h.applyPersonaAgents()
	if h.reminders != nil {
		h.reminders.RequeueSystemReminders()
	}
	if h.runtime != nil {
		if sys := h.runtime.System(); sys != nil {
			system.SwapPersona(sys, h.personaPrompt())
		}
	}
	h.reconfigureAgentTool()
	h.addAnnotation(chat.AnnotationSuccess, fmt.Sprintf("Switched persona to %s", name))
}

func (h *Host) openMCPPanel() {
	if h.mcp == nil {
		h.addAnnotation(chat.AnnotationWarning, "MCP service unavailable.")
		return
	}
	build := func() []overlay.ListRow {
		servers := h.mcp.List()
		rows := make([]overlay.ListRow, len(servers))
		for i, srv := range servers {
			desc := srv.Config.Command
			if desc == "" {
				desc = srv.Config.URL
			}
			if srv.Error != "" {
				desc = "Error: " + srv.Error
			}
			rows[i] = overlay.ListRow{
				ID:          srv.Config.Name,
				Name:        srv.Config.Name,
				Meta:        fmt.Sprintf("%s · %d tools", srv.Status, len(srv.Tools)),
				Description: desc,
				Enabled:     srv.Status == mcp.StatusConnected,
				Warning:     srv.Status == mcp.StatusConnecting,
				Error:       srv.Error != "",
			}
		}
		sort.Slice(rows, func(i, j int) bool { return rows[i].Name < rows[j].Name })
		return rows
	}

	var panel *overlay.ListPanel
	panel = overlay.NewListPanel(build(), overlay.ListPanelOptions{
		Glyph:          "⬡",
		Title:          "MCP Servers",
		Tagline:        "Model Context Protocol integrations",
		Searchable:     true,
		ShowStatusDot:  true,
		SearchHint:     "Type to filter servers...",
		EmptyMessage:   "No MCP servers configured",
		Hints:          "↑/↓ navigate · Enter/Ctrl+R connect · Ctrl+D disconnect · Esc close",
		Shortcuts:      map[rune]string{'r': "connect", 'd': "disconnect"},
		ConfirmActions: map[string]string{"disconnect": "disconnect"},
		OnAction: func(row overlay.ListRow, key string) {
			if key == "disconnect" {
				h.mcp.Disconnect(row.ID)
				h.syncMCPTools()
				panel.Reload(build())
				panel.SetStatus("Disconnected "+row.Name, false)
				return
			}
			panel.SetStatus("Connecting "+row.Name+"…", false)
			go func(name string) {
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				err := h.mcp.Connect(ctx, name)
				h.engine.Update(func() {
					panel.Reload(build())
					if err != nil {
						panel.SetStatus(fmt.Sprintf("%s: %v", name, err), true)
					} else {
						h.syncMCPTools()
						panel.SetStatus("✓ Connected "+name, false)
					}
					h.engine.RequestRender()
				})
			}(row.ID)
		},
		OnCancel: h.dismissOverlay,
	})
	h.showWideCard(panel)
}

func (h *Host) openPluginPanel() {
	if h.plugins == nil {
		h.addAnnotation(chat.AnnotationWarning, "Plugin registry unavailable.")
		return
	}
	h.openToggleListPanel("❖", "Plugins", "installed extensions", "Type to filter plugins...", "No plugins installed",
		func() []overlay.ListRow {
			list := h.plugins.List()
			rows := make([]overlay.ListRow, len(list))
			for i, p := range list {
				name := p.FullName()
				rows[i] = overlay.ListRow{
					ID:          name,
					Name:        name,
					Meta:        fmt.Sprintf("v%s · [%s]", p.Manifest.Version, p.Scope),
					Description: p.Manifest.Description,
					Enabled:     p.Enabled,
					Error:       len(p.Errors) > 0,
				}
			}
			sort.Slice(rows, func(i, j int) bool { return rows[i].Name < rows[j].Name })
			return rows
		},
		func(row overlay.ListRow) (string, error) {
			p, ok := h.plugins.Get(row.ID)
			if !ok {
				return "", nil
			}
			var err error
			if p.Enabled {
				err = h.plugins.Disable(row.ID, p.Scope)
			} else {
				err = h.plugins.Enable(row.ID, p.Scope)
			}
			if err != nil {
				return "", err
			}
			return "Updated " + row.Name + " (run /reload-plugins to refresh)", nil
		})
}

func (h *Host) reloadPlugins() {
	if err := plugin.Initialize(context.Background(), plugin.Options{CWD: h.cwd}); err != nil {
		h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Reload plugins failed: %v", err))
		return
	}
	source := ext.Plugin{Registry: plugin.Default()}
	skill.Initialize(skill.Options{CWD: h.cwd, PluginSkillPaths: source.SkillPaths})
	command.Initialize(command.Options{
		CWD:                h.cwd,
		PluginCommandPaths: source.CommandPaths,
		DynamicProviders:   []func() []command.Info{skillCommandInfos},
	})
	_ = subagent.Initialize(subagent.Options{CWD: h.cwd, PluginAgentPaths: source.AgentPaths})
	_ = mcp.Initialize(mcp.Options{CWD: h.cwd, PluginServers: source.MCPServers})
	h.plugins = plugin.Default()
	h.skills = skill.Default()
	h.commands = command.Default()
	h.subagents = subagent.Default()
	h.mcp = mcp.Default()
	h.wireMCPToolsChanged()
	h.syncSettingsToHookEngine()
	h.applyPersonaSkills()
	h.applyPersonaAgents()
	if h.reminders != nil {
		h.reminders.RequeueSystemReminders()
	}
	h.agentReloadPending = true
	h.reconfigureAgentTool()
	h.addAnnotation(chat.AnnotationSuccess, fmt.Sprintf("Reloaded %d plugin(s).", h.plugins.Count()))
}

func (h *Host) openSearchPanel() {
	if h.store == nil {
		h.addAnnotation(chat.AnnotationWarning, "Settings store unavailable.")
		return
	}
	cur := h.store.SearchProvider()
	providers := search.AllProviders()
	rows := make([]overlay.ListRow, 0, len(providers)+1)
	rows = append(rows, overlay.ListRow{
		ID:          "auto",
		Name:        "Auto",
		Meta:        "ready",
		Description: "Use the best configured web search provider automatically",
		Selected:    cur == "" || cur == "auto",
	})
	for _, p := range providers {
		avail := !p.RequiresAPIKey
		if p.RequiresAPIKey {
			for _, env := range p.EnvVars {
				if os.Getenv(env) != "" || secret.Default().Get(env) != "" {
					avail = true
					break
				}
			}
		}
		meta := "ready"
		desc := "No API key required"
		if p.RequiresAPIKey {
			desc = "Requires " + strings.Join(p.EnvVars, " / ")
			if !avail {
				meta = "needs key"
			}
		}
		rows = append(rows, overlay.ListRow{
			ID:          string(p.Name),
			Name:        p.DisplayName,
			Meta:        meta,
			Description: desc,
			Selected:    cur == string(p.Name),
		})
	}
	panel := overlay.NewListPanel(rows, overlay.ListPanelOptions{
		Glyph:       "⌕",
		Title:       "Search Engine",
		Tagline:     "web search provider",
		RadioSelect: true,
		Hints:       "↑/↓ navigate · Enter select · Esc close",
		OnAction: func(row overlay.ListRow, _ string) {
			h.dismissOverlay()
			if err := h.store.SetSearchProvider(row.ID); err != nil {
				h.addAnnotation(chat.AnnotationError, err.Error())
				return
			}
			if h.settings != nil {
				h.settings.SetSearchProvider(row.ID)
			}
			h.addAnnotation(chat.AnnotationSuccess, fmt.Sprintf("Web search engine set to %s", row.Name))
		},
		OnCancel: h.dismissOverlay,
	})
	h.showStandardCard(panel)
}

// ── /resume & /tasks ────────────────────────────────────────────────────────

var sessionPickerImageRefRe = regexp.MustCompile(`\[Image #(\d+): (?:[^\]]*\]|[^\]]*$)`)

func cleanSessionSnippet(raw string) string {
	s := sessionPickerImageRefRe.ReplaceAllString(raw, "[Image #$1]")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	if first, _, ok := strings.Cut(strings.TrimSpace(s), "\n"); ok {
		s = first
	}
	return strings.Join(strings.Fields(s), " ")
}

// cleanTurnPreview condenses a multi-line message into a clean single-paragraph
// excerpt suitable for wrapped display in /resume's right-hand preview pane.
func cleanTurnPreview(raw string) string {
	s := sessionPickerImageRefRe.ReplaceAllString(raw, "[Image #$1]")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	runes := []rune(s)
	if len(runes) > 320 {
		return string(runes[:320]) + "…"
	}
	return s
}

func shortenHomePath(p string) string {
	if p == "" {
		return ""
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if p == home {
			return "~"
		}
		if strings.HasPrefix(p, home+string(os.PathSeparator)) {
			return "~" + p[len(home):]
		}
	}
	return p
}

func (h *Host) openSessionPicker() {
	h.openSessionPickerFiltered(false)
}

func (h *Host) openSessionPickerFiltered(namedOnly bool) {
	if h.sessions == nil {
		h.addAnnotation(chat.AnnotationWarning, "Session store unavailable.")
		return
	}
	loadItems := func() ([]overlay.SessionItem, error) {
		currentID := ""
		if h.session != nil {
			currentID = h.session.ID()
		}
		page, err := h.sessions.List(context.Background(), session.ListQuery{Limit: 200, WithMessages: true})
		if err != nil {
			return nil, err
		}
		items := make([]overlay.SessionItem, 0, len(page.Items))
		for _, it := range page.Items {
			if it.Err != nil || it.Trashed != nil {
				continue
			}
			s := it.Overview
			// Hide internal subagent child sessions from the top-level /resume list.
			if s.Parent != "" {
				continue
			}
			named := strings.TrimSpace(it.Attrs.Title) != ""
			title := cleanSessionSnippet(it.DisplayTitle())
			preview := cleanSessionSnippet(s.LastPrompt)
			if (title == "" || title == session.UntitledTitle) && preview != "" {
				title = preview
				preview = ""
			}
			if title == "" {
				title = session.UntitledTitle
			}
			if preview == title {
				preview = ""
			}
			items = append(items, overlay.SessionItem{
				ID:         s.SessionID,
				Title:      title,
				Named:      named,
				Preview:    preview,
				Model:      s.Model,
				Messages:   s.Messages,
				Branches:   s.Branches,
				CreatedAt:  time.UnixMilli(s.CreatedAt),
				LastActive: time.UnixMilli(s.LastActive),
				Current:    currentID != "" && s.SessionID == currentID,
				Forked:     s.ForkedFrom != "",
				Workspace:  shortenHomePath(s.InitialCWD),
			})
		}
		return items, nil
	}
	items, err := loadItems()
	if err != nil {
		h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Failed to list sessions: %v", err))
		return
	}
	if len(items) == 0 {
		h.addAnnotation(chat.AnnotationInfo, "No saved sessions in this workspace.")
		return
	}
	store := h.sessions
	var picker *overlay.SessionPicker
	picker = overlay.NewSessionPicker(items, overlay.SessionPickerOptions{
		Workspace: shortenHomePath(h.cwd),
		NamedOnly: namedOnly,
		OnResume: func(item overlay.SessionItem) {
			h.dismissOverlay()
			if err := h.resumeSessionByID(context.Background(), item.ID); err != nil {
				h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Failed to resume session: %v", err))
			}
		},
		OnRename: func(item overlay.SessionItem, newName string) error {
			patch := session.AttrsPatch{Title: session.ClearField[string]()}
			if newName != "" {
				patch.Title = session.SetField(newName)
			}
			var rerr error
			if h.session != nil && h.session.ID() == item.ID {
				rerr = h.session.SetAttrs(context.Background(), patch)
			} else {
				rerr = store.SetAttrs(context.Background(), item.ID, patch)
			}
			if rerr != nil {
				return rerr
			}
			if nextItems, lerr := loadItems(); lerr == nil {
				picker.Reload(nextItems)
			}
			return nil
		},
		OnFork: func(item overlay.SessionItem) {
			forked, err := h.sessions.Fork(context.Background(), item.ID, session.ForkOptions{})
			if err != nil {
				picker.SetStatus(fmt.Sprintf("Fork failed: %v", err), true)
				return
			}
			h.dismissOverlay()
			_ = h.resumeSessionByID(context.Background(), forked.ID())
		},
		OnDelete: func(item overlay.SessionItem) {
			ctx := context.Background()
			resetCurrent := false
			if h.session != nil && h.session.ID() == item.ID {
				if h.streaming || h.compacting || h.branchSummarizing || h.autopilotDeciding {
					picker.SetStatus("Cannot delete the active session while busy", true)
					return
				}
				attrs, aerr := h.sessions.Attrs(ctx, item.ID)
				if aerr != nil {
					picker.SetStatus(fmt.Sprintf("Delete failed: %v", aerr), true)
					return
				}
				if attrs.Pinned {
					picker.SetStatus(fmt.Sprintf("Delete failed: %v", session.ErrPinned), true)
					return
				}
				h.resetConversation()
				resetCurrent = true
			}
			if err := h.sessions.Delete(ctx, item.ID, session.DeleteOptions{Permanent: true}); err != nil {
				if resetCurrent {
					if nextItems, lerr := loadItems(); lerr == nil {
						picker.Reload(nextItems)
					}
				}
				picker.SetStatus(fmt.Sprintf("Delete failed: %v", err), true)
				return
			}
			nextItems, err := loadItems()
			if err != nil || len(nextItems) == 0 {
				h.dismissOverlay()
				return
			}
			picker.Reload(nextItems)
			picker.SetStatus(fmt.Sprintf("Deleted %q", item.Title), false)
		},
		LoadPreview: func(id string, onReady func(overlay.SessionPreview)) {
			go func() {
				prev := loadSessionPreview(store, id)
				if h.engine != nil {
					h.engine.Update(func() {
						onReady(prev)
						h.engine.RequestRender()
					})
				}
			}()
		},
		OnCancel: h.dismissOverlay,
	})
	h.showLargeCard(picker)
}

func loadSessionPreview(store *session.Store, id string) overlay.SessionPreview {
	if store == nil || id == "" {
		return overlay.SessionPreview{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	proj, err := store.Read(ctx, id)
	if err != nil {
		return overlay.SessionPreview{Err: "Preview unavailable: " + err.Error()}
	}
	rows := store.ChatRows(proj)
	turns := make([]overlay.SessionTurnPreview, 0, len(rows))
	for _, msg := range rows {
		switch msg.Role {
		case core.ChatUser:
			if msg.ToolResult != nil || core.IsCompactSummary(msg.Content) || core.IsOutputLimitResumePrompt(msg.Content) || chat.IsEnvelope(msg.Content) {
				continue
			}
			raw := msg.DisplayContent
			if raw == "" {
				raw = msg.Content
			}
			txt := cleanTurnPreview(raw)
			if txt == "" && len(msg.Images) > 0 {
				txt = fmt.Sprintf("[%d image(s)]", len(msg.Images))
			}
			if txt != "" {
				turns = append(turns, overlay.SessionTurnPreview{Role: "user", Text: txt})
			}
		case core.ChatAssistant:
			txt := cleanTurnPreview(msg.Content)
			toolCount := len(msg.ToolCalls)
			if txt == "" && toolCount == 0 {
				continue
			}
			// Fold tool-call-only assistant stubs into the adjacent assistant reply
			// so previews show meaningful conversation instead of "[1 tool call]" noise.
			if n := len(turns); n > 0 && turns[n-1].Role == "assistant" {
				if turns[n-1].Text == "" {
					turns[n-1].Text = txt
					turns[n-1].ToolCount += toolCount
					continue
				}
				if txt == "" {
					turns[n-1].ToolCount += toolCount
					continue
				}
			}
			turns = append(turns, overlay.SessionTurnPreview{
				Role:      "assistant",
				Text:      txt,
				ToolCount: toolCount,
			})
		}
	}
	// Keep the opening turn + the most recent turns so users immediately recognize
	// both how the conversation started and where it left off.
	const maxTurns = 12
	if len(turns) <= maxTurns {
		return overlay.SessionPreview{Turns: turns}
	}
	omitted := len(turns) - maxTurns
	kept := make([]overlay.SessionTurnPreview, 0, maxTurns)
	kept = append(kept, turns[0])
	kept = append(kept, turns[len(turns)-(maxTurns-1):]...)
	return overlay.SessionPreview{Turns: kept, Omitted: omitted}
}

func (h *Host) openTaskViewer() {
	if h.tasks == nil {
		h.addAnnotation(chat.AnnotationInfo, "No background tasks.")
		return
	}
	build := func() []overlay.ListRow {
		raw := h.tasks.List()
		sessionID := ""
		if h.session != nil {
			sessionID = h.session.ID()
		}
		rows := make([]overlay.ListRow, 0, len(raw))
		for _, bg := range raw {
			info := bg.GetStatus()
			if sessionID != "" && info.ParentSessionID != "" && info.ParentSessionID != sessionID {
				continue
			}
			name := info.Description
			if name == "" {
				name = info.Command
			}
			if name == "" {
				name = info.ID
			}
			meta := string(info.Type) + " · " + string(info.Status)
			if !info.StartTime.IsZero() {
				d := time.Since(info.StartTime)
				if !info.EndTime.IsZero() {
					d = info.EndTime.Sub(info.StartTime)
				}
				meta += fmt.Sprintf(" · %.1fs", d.Seconds())
			}
			body := strings.TrimSpace(info.Output)
			if body == "" {
				body = strings.TrimSpace(bg.GetOutput())
			}
			if info.Progress != "" && info.Status == task.StatusRunning {
				if body != "" {
					body = "Progress: " + info.Progress + "\n\n" + body
				} else {
					body = "Progress: " + info.Progress
				}
			}
			if info.OutputFile != "" {
				if body != "" {
					body += "\n\nLog: " + info.OutputFile
				} else {
					body = "Log: " + info.OutputFile
				}
			}
			if info.Error != "" {
				if body != "" {
					body += "\n\nError: " + info.Error
				} else {
					body = "Error: " + info.Error
				}
			}
			if body == "" {
				body = fmt.Sprintf("Task %s (%s)\nCommand: %s", info.ID, info.Status, info.Command)
			}
			rows = append(rows, overlay.ListRow{
				ID:          info.ID,
				Name:        name,
				Meta:        meta,
				Description: info.Command,
				DetailBody:  body,
				Enabled:     info.Status == task.StatusCompleted,
				Warning:     info.Status == task.StatusRunning,
				Error:       info.Status == task.StatusFailed,
			})
		}
		return rows
	}
	rows := build()
	if len(rows) == 0 {
		h.addAnnotation(chat.AnnotationInfo, "No background tasks.")
		return
	}
	var viewer *overlay.ListPanel
	viewer = overlay.NewListPanel(rows, overlay.ListPanelOptions{
		Glyph:             "⚙",
		Title:             "Tasks",
		Tagline:           "background shells and agents (live refresh)",
		Searchable:        true,
		ShowStatusDot:     true,
		OpenDetailOnEnter: true,
		SearchHint:        "Type to filter tasks...",
		EmptyMessage:      "No background tasks",
		Hints:             "↑/↓ navigate · Enter inspect · Ctrl+X stop · Ctrl+R continue · Ctrl+A review approval · Esc close",
		Shortcuts:         map[rune]string{'x': "stop", 'r': "continue", 'a': "approve"},
		ConfirmActions:    map[string]string{"stop": "stop"},
		OnAction: func(row overlay.ListRow, key string) {
			switch key {
			case "stop":
				if bg, ok := h.tasks.Get(row.ID); ok {
					viewer.SetStatus("Stopping task "+row.ID+"…", false)
					go func() {
						err := bg.Stop()
						h.engine.Update(func() {
							if err != nil {
								viewer.SetStatus(fmt.Sprintf("Stop failed: %v", err), true)
								return
							}
							viewer.Reload(build())
							viewer.SetStatus("Stopped task "+row.ID, false)
							h.refreshTracker()
							h.engine.RequestRender()
						})
					}()
				}
			case "continue":
				if bg, ok := h.tasks.Get(row.ID); ok {
					info := bg.GetStatus()
					h.dismissOverlay()
					prompt := fmt.Sprintf("Continue from background task %s (%s). Inspect its output and complete any remaining work.", info.ID, row.Name)
					h.submitOrQueue(prompt)
				}
			case "approve":
				if h.promptActive() {
					h.dismissOverlay()
					h.engine.SetFocus(h.view.Prompt)
					h.engine.RequestRender()
				} else {
					viewer.SetStatus("No pending approval for "+row.ID, false)
				}
			}
		},
		OnCancel: h.dismissOverlay,
	})
	h.showWideCard(viewer)
	h.activeTaskViewer = viewer
	h.activeTaskViewerBuild = build
}
