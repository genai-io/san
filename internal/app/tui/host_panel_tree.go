package tui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/app/tui/overlay"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/infra/launcher"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/runtime"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/tui-go/ansi"
)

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
	currentMode := overlay.TreeFilterDefault
	_, visibleBranches, effectiveLabels, rolledLabelSeqs := buildTreeOverlayData(tree, currentMode)
	panel := overlay.NewTreePanel(overlay.TreePanelOptions{
		BranchCount:     visibleBranches,
		BranchCountFunc: func() int { return visibleBranches },
		BuildRows: func(mode overlay.TreeFilterMode) []overlay.TreeNodeItem {
			currentMode = mode
			var items []overlay.TreeNodeItem
			items, visibleBranches, effectiveLabels, rolledLabelSeqs = buildTreeOverlayData(tree, mode)
			return items
		},
		LoadDetail: func(item overlay.TreeNodeItem) []overlay.TreeDetailSection {
			node, ok := tree.Node(item.Seq)
			if !ok || node == nil {
				return nil
			}
			return formatTreeNodeDetail(tree, node, item.IsHead, item.OnActiveBranch, item.Label, effectiveLabels)
		},
		CanSummarize: func(seq uint64) bool {
			target := seq
			if resolved, ok := tree.ResolveTarget(seq); ok {
				target = resolved.Head
			}
			return hasSummarizableEvents(tree.Abandoned(tree.Head(), target))
		},
		OnLabel: func(seq uint64, label string) error {
			if err := h.setTreeNodeLabel(seq, label, rolledLabelSeqs); err != nil {
				return err
			}
			tree = h.session.Tree()
			_, visibleBranches, effectiveLabels, rolledLabelSeqs = buildTreeOverlayData(tree, currentMode)
			return nil
		},
		OnFork: func(seq uint64) {
			h.dismissOverlay()
			forkSeq := seq
			if isEffectiveHead(tree, seq) {
				forkSeq = 0
			}
			h.forkCurrentSessionAt(forkSeq, false)
		},
		OnExport: func(seq uint64) (string, error) {
			written, err := h.exportCurrentSession(session.ExportOptions{
				Format:   session.ExportHTML,
				Seq:      seq,
				FullTree: true,
			}, "")
			if err != nil {
				return "", err
			}
			display := chat.ShortenPathForProject(written, h.cwd)
			fileURL := launcher.FileURL(written)
			h.appendDocumentNode(chat.NewLinkAnnotation(
				chat.AnnotationSuccess,
				"Exported session to ",
				display,
				fileURL,
			))
			return ansi.Hyperlink(display, fileURL), nil
		},
		OnOpenURL: func(u string) {
			_ = launcher.OpenURL(u)
		},
		OnSwitch: func(seq uint64, summarize bool, focus string) {
			h.dismissOverlay()
			if target, ok := tree.ResolveTarget(seq); ok {
				h.switchBranchWithEditor(target.Head, summarize, focus, target.EditorText)
				return
			}
			h.switchBranch(seq, summarize, focus)
		},
		OnCancel: h.dismissOverlay,
	})
	h.showCardOverlaySized(panel, 98, 220, 96)
}

func (h *Host) setTreeNodeLabel(seq uint64, label string, rolledLabelSeqs map[uint64][]uint64) error {
	if rolledLabelSeqs == nil {
		_, _, _, rolledLabelSeqs = buildTreeOverlayData(h.session.Tree(), overlay.TreeFilterDefault)
	}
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
	return h.session.SetAttrs(context.Background(), session.AttrsPatch{
		Labels: labelsPatch,
	})
}

func (h *Host) switchBranch(target uint64, summarize bool, focus string) bool {
	return h.switchBranchWithEditor(target, summarize, focus, "")
}

func (h *Host) switchBranchWithEditor(target uint64, summarize bool, focus, editorText string) bool {
	if h.session == nil {
		return false
	}
	if h.foregroundBusy() || h.autopilotDeciding {
		h.addAnnotation(chat.AnnotationWarning, "Cannot switch branches while busy.")
		return false
	}
	owner := h.session
	tree := owner.Tree()
	if target == 0 {
		h.addAnnotation(chat.AnnotationError, "Branch switch failed: invalid target node #0.")
		return false
	}
	if _, ok := tree.Node(target); !ok {
		h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Branch switch failed: node #%d is not a tree node.", target))
		return false
	}
	fromHead := owner.Head()
	if summarize && hasSummarizableEvents(tree.Abandoned(fromHead, target)) {
		var client *llm.Client
		if resolved, rerr := h.routeSlot(setting.SlotBranchSummary); rerr == nil {
			client = resolved.Client(h.store, 0)
		} else {
			h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Branch summary model unavailable: %v", rerr))
			return false
		}
		if client == nil {
			h.addAnnotation(chat.AnnotationError, "Branch summary model unavailable.")
			return false
		}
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
				changedCWD := h.syncCWDWithSessionBranch()
				h.resetRecap()
				h.rebuildTranscriptFromSession()
				if changedCWD != "" {
					h.noteUntrustedWorkspace(changedCWD)
				}
				if editorText != "" && h.view != nil && h.view.Composer != nil && strings.TrimSpace(h.view.Composer.Text()) == "" && len(h.pendingImages) == 0 {
					h.view.Composer.SetText(editorText)
				}
				if strings.TrimSpace(res.Summary.Text()) != "" {
					h.addAnnotation(chat.AnnotationSuccess, fmt.Sprintf("Switched to branch #%d with abandoned-branch summary.", target))
				} else {
					h.addAnnotation(chat.AnnotationSuccess, fmt.Sprintf("Switched session branch to node #%d (nothing to summarize).", target))
				}
				h.drainIdleQueues()
			})
		}()
		return true
	}
	ctx := context.Background()
	if h.runtime != nil && h.runtime.Active() {
		if _, err := h.runtime.SwitchBranch(ctx, h.session, target); err != nil {
			h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Branch switch failed: %v", err))
			return false
		}
	} else if err := h.session.SwitchBranch(ctx, target); err != nil {
		h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Branch switch failed: %v", err))
		return false
	}
	changedCWD := h.syncCWDWithSessionBranch()
	h.resetRecap()
	h.rebuildTranscriptFromSession()
	if changedCWD != "" {
		h.noteUntrustedWorkspace(changedCWD)
	}
	if editorText != "" && h.view != nil && h.view.Composer != nil {
		h.view.Composer.SetText(editorText)
	}
	h.addAnnotation(chat.AnnotationSuccess, fmt.Sprintf("Switched session branch to node #%d.", target))
	return true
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

func isBookkeepingEvent(e session.Event) bool {
	switch e.Payload.(type) {
	case *session.SessionCreatePayload, *session.MessageAppendPayload,
		*session.ContextCompactPayload, *session.BranchSummarizePayload, *session.ContextEditPayload:
		return false
	default:
		return true
	}
}

func isEffectiveHead(tree session.Tree, seq uint64) bool {
	head := tree.Head()
	if seq == 0 || head == 0 {
		return false
	}
	for cur := head; cur != 0; {
		if cur == seq {
			return true
		}
		n, ok := tree.Node(cur)
		if !ok || n == nil || !isBookkeepingEvent(n.Event) {
			return false
		}
		if cur == 1 {
			break
		}
		cur = n.Parent
	}
	return false
}

func hasSummarizableEvents(events []session.Event) bool {
	for _, e := range events {
		switch e.Payload.(type) {
		case *session.MessageAppendPayload, *session.ContextCompactPayload, *session.BranchSummarizePayload:
			return true
		}
	}
	return false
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
		return isBookkeepingEvent(n.Event)
	}

	showNode := func(n *session.Node, visibleKids int, hasRolledLabel bool) bool {
		if n.Seq == 1 {
			return true
		}
		// Keep non-dialogue bookkeeping events (e.g. inference.start / inference.finish)
		// out of Default, User and Labeled views; their HEAD/Label rolls up to the
		// nearest visible ancestor message node.
		if isBookkeeping(n) {
			return mode == overlay.TreeFilterAll && (n.Seq == head || n.Label != "" || visibleKids > 1)
		}
		if mode == overlay.TreeFilterLabeled {
			return n.Seq == head || n.Label != "" || hasRolledLabel || visibleKids > 1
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
		if showNode(n, len(kids), rolledLabel != "") {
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
		// Only bookkeeping nodes roll labels upward; hidden dialogue nodes
		// (e.g. assistant turns filtered out in User mode) must not transfer
		// their bookkeeping labels onto an unrelated ancestor user node.
		if !isBookkeeping(n) {
			return compactResult{
				nodes:      kids,
				rolledHead: n.Seq == head || rolledHead,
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

	toolCalls := indexTreeTools(root)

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
		desc := describeTreeEvent(tree, vn.node.Event, effectiveLabels, toolCalls)
		items = append(items, overlay.TreeNodeItem{
			Seq:            vn.node.Seq,
			Prefix:         nodePrefix,
			Kind:           desc.kind,
			Label:          vn.label,
			Preview:        desc.preview,
			Meta:           desc.meta,
			Time:           treeNodeTime(vn.node.Event.Time),
			FullText:       desc.fullText,
			OnActiveBranch: onBranch[vn.node.Seq],
			IsHead:         vn.isHead,
			HasError:       desc.hasError,
			IsToolCall:     desc.isToolCall,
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

type treeToolInfo struct {
	Name   string
	Detail string
}

type treeRowInfo struct {
	kind       string
	preview    string
	fullText   string
	meta       string
	hasError   bool
	isToolCall bool
}

func treeNodeTime(raw int64) string {
	if raw <= 0 {
		return ""
	}
	ts := time.UnixMilli(raw)
	if raw < 1e12 {
		ts = time.Unix(raw, 0)
	}
	return ts.Local().Format("15:04")
}

func indexTreeTools(root *session.Node) map[string]treeToolInfo {
	index := make(map[string]treeToolInfo)
	if root == nil {
		return index
	}
	var visit func(n *session.Node)
	visit = func(n *session.Node) {
		if p, ok := n.Event.Payload.(*session.MessageAppendPayload); ok {
			for _, m := range p.Messages {
				for _, tc := range m.ToolCalls() {
					if tc.ID != "" {
						index[tc.ID] = summarizeTreeTool(tc)
					}
				}
			}
		}
		for _, c := range n.Children {
			visit(c)
		}
	}
	visit(root)
	return index
}

func clipOneLine(s string, maxRunes int) string {
	return clipRunes(strings.Join(strings.Fields(s), " "), maxRunes)
}

func summarizeTreeTool(tc ai.ToolCall) treeToolInfo {
	effName, effInput := tool.ResolveToolCall(tc.Name, tc.Input)
	info := treeToolInfo{Name: chat.ToolDisplayName(effName)}
	var args map[string]any
	if err := json.Unmarshal([]byte(effInput), &args); err != nil || args == nil {
		return info
	}
	if effName == tool.ToolToolSearch {
		if rawSel, ok := args["select"].([]any); ok {
			var names []string
			for _, item := range rawSel {
				if s, ok := item.(string); ok {
					if trimmed := strings.TrimSpace(s); trimmed != "" {
						names = append(names, chat.ToolDisplayName(trimmed))
					}
				}
			}
			if len(names) > 0 {
				info.Detail = clipOneLine(strings.Join(names, ", "), 60)
				return info
			}
		}
	}
	if action, ok := args["action"].(string); ok {
		action = strings.TrimSpace(action)
		if action != "" {
			for _, key := range []string{"name", "target", "agent", "description", "prompt"} {
				if raw, ok := args[key].(string); ok {
					if val := clipOneLine(raw, 48); val != "" {
						info.Detail = action + " " + val
						return info
					}
				}
			}
			info.Detail = clipOneLine(action, 60)
			return info
		}
	}
	for _, key := range []string{"file_path", "path", "command", "pattern", "query", "url", "output_path", "skill", "agent", "name", "prompt", "description"} {
		if raw, ok := args[key]; ok {
			if s, ok := raw.(string); ok {
				if clean := clipOneLine(s, 60); clean != "" {
					info.Detail = clean
					return info
				}
			}
		}
	}
	return info
}

func formatTreeTool(info treeToolInfo, isErr bool) string {
	out := info.Name
	if out == "" {
		out = "tool"
	}
	if info.Detail != "" {
		out += " " + info.Detail
	}
	if isErr {
		out += " [err]"
	}
	return out
}

func joinTreeTools(parts []string) string {
	if len(parts) > 2 {
		return fmt.Sprintf("%s, %s (+%d)", parts[0], parts[1], len(parts)-2)
	}
	return strings.Join(parts, ", ")
}

func describeTreeEvent(tree session.Tree, e session.Event, effectiveLabels map[uint64]string, toolCalls map[string]treeToolInfo) treeRowInfo {
	clean := func(s string) string {
		return strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	}
	timeStr := treeNodeTime(e.Time)
	joinMeta := func(parts ...string) string {
		var out []string
		for _, p := range parts {
			if p != "" {
				out = append(out, p)
			}
		}
		return strings.Join(out, " · ")
	}
	switch p := e.Payload.(type) {
	case *session.SessionCreatePayload:
		return treeRowInfo{kind: "root", preview: p.AgentID, fullText: p.AgentID, meta: timeStr}
	case *session.MessageAppendPayload:
		if len(p.Messages) == 0 {
			return treeRowInfo{kind: "msg", meta: timeStr}
		}
		m := p.Messages[0]
		switch m.Role {
		case ai.RoleUser:
			if trs := m.ToolResults(); len(trs) > 0 {
				parts := make([]string, 0, len(trs))
				errCount := 0
				for _, tr := range trs {
					if tr.IsError {
						errCount++
					}
					info := toolCalls[tr.ToolCallID]
					if info.Name == "" && tr.ToolName != "" {
						info.Name = chat.ToolDisplayName(tr.ToolName)
					}
					part := formatTreeTool(info, false)
					if info.Detail == "" {
						if snippet := clipOneLine(tr.Content.Text(), 50); snippet != "" {
							part += ": " + snippet
						}
					}
					if tr.IsError {
						part += " [err]"
					}
					parts = append(parts, part)
				}
				countMeta := fmt.Sprintf("%d result", len(trs))
				if len(trs) > 1 {
					countMeta += "s"
				}
				if errCount > 0 {
					errWord := "error"
					if errCount > 1 {
						errWord = "errors"
					}
					countMeta += fmt.Sprintf(" (%d %s)", errCount, errWord)
				}
				return treeRowInfo{
					kind:     "tool",
					preview:  joinTreeTools(parts),
					fullText: strings.Join(parts, "\n"),
					meta:     joinMeta(timeStr, countMeta),
					hasError: errCount > 0,
				}
			}
			raw := stripSystemReminders(m.Text())
			return treeRowInfo{kind: "user", preview: clean(raw), fullText: raw, meta: timeStr}
		case ai.RoleAssistant:
			raw := strings.TrimSpace(m.Text())
			txt := clean(raw)
			tcs := m.ToolCalls()
			if txt == "" {
				if len(tcs) > 0 {
					parts := make([]string, 0, len(tcs))
					for _, tc := range tcs {
						parts = append(parts, formatTreeTool(summarizeTreeTool(tc), false))
					}
					callMeta := fmt.Sprintf("%d tool call", len(tcs))
					if len(tcs) > 1 {
						callMeta += "s"
					}
					return treeRowInfo{
						kind:       "ai",
						preview:    joinTreeTools(parts),
						fullText:   strings.Join(parts, "\n"),
						meta:       joinMeta(timeStr, callMeta),
						isToolCall: true,
					}
				}
				for _, b := range m.Content {
					switch b.Type {
					case ai.BlockThinking:
						if t := strings.TrimSpace(b.Text); t != "" {
							return treeRowInfo{kind: "ai", preview: "[thinking] " + clipOneLine(t, 80), fullText: t, meta: joinMeta(timeStr, "thinking")}
						}
					case ai.BlockReasoning:
						if b.Reasoning != nil && strings.TrimSpace(b.Reasoning.Summary) != "" {
							t := strings.TrimSpace(b.Reasoning.Summary)
							return treeRowInfo{kind: "ai", preview: "[thinking] " + clipOneLine(t, 80), fullText: t, meta: joinMeta(timeStr, "reasoning")}
						}
					}
				}
			}
			callMeta := ""
			if len(tcs) > 0 {
				callMeta = fmt.Sprintf("+%d tool call", len(tcs))
				if len(tcs) > 1 {
					callMeta += "s"
				}
			}
			return treeRowInfo{kind: "ai", preview: txt, fullText: raw, meta: joinMeta(timeStr, callMeta)}
		default:
			raw := strings.TrimSpace(m.Text())
			return treeRowInfo{kind: string(m.Role), preview: clean(raw), fullText: raw, meta: timeStr}
		}
	case *session.ContextCompactPayload:
		raw := strings.TrimSpace(p.Summary.Text())
		if raw == "" {
			raw = fmt.Sprintf("context compacted through #%d", p.Through)
		}
		return treeRowInfo{kind: "compact", preview: clean(raw), fullText: raw, meta: joinMeta(timeStr, fmt.Sprintf("through #%d", p.Through))}
	case *session.BranchSummarizePayload:
		fromTag := fmt.Sprintf("from #%d", p.From)
		if lbl := findBranchLabel(tree, p.From, effectiveLabels); lbl != "" {
			fromTag += " [" + lbl + "]"
		}
		summary := clean(p.Summary.Text())
		if summary == "" {
			return treeRowInfo{kind: "branch", preview: fromTag, fullText: fromTag, meta: joinMeta(timeStr, fromTag)}
		}
		return treeRowInfo{kind: "branch", preview: fromTag + ": " + summary, fullText: fromTag + "\n" + strings.TrimSpace(p.Summary.Text()), meta: joinMeta(timeStr, fromTag)}
	case *session.ContextEditPayload:
		action := "replaced"
		if p.Content.Value == nil {
			action = "omitted"
		}
		preview := fmt.Sprintf("#%d %s", p.Target, action)
		if p.Reason != "" {
			preview += " (" + p.Reason + ")"
		}
		return treeRowInfo{kind: "edit", preview: preview, fullText: preview, meta: timeStr}
	default:
		return treeRowInfo{kind: string(e.Type), meta: timeStr}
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
	if snap, err := tree.SnapshotAt(e.Seq); err == nil {
		active, total := len(snap.Messages()), len(snap.AllMessages())
		ctxLine := fmt.Sprintf("context: %d active / %d total msgs", active, total)
		if !isHead {
			if left := len(tree.Abandoned(tree.Head(), e.Seq)); left > 0 {
				ctxLine += fmt.Sprintf(" · switching leaves %d event(s)", left)
			}
		}
		metaLines = append(metaLines, ctxLine)
	}
	sections := []overlay.TreeDetailSection{{
		Kind:  overlay.TreeDetailMeta,
		Title: fmt.Sprintf("Node #%d · %s", e.Seq, e.Type),
		Body:  strings.Join(metaLines, "\n"),
	}}

	toolCalls := indexTreeTools(tree.Root())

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
					info := summarizeTreeTool(*b.ToolCall)
					label := formatTreeTool(info, false)
					if b.ToolCall.Name == tool.ToolToolCall && info.Name != tool.ToolToolCall {
						label = tool.ToolToolCall + " → " + label
					}
					sections = append(sections, overlay.TreeDetailSection{
						Kind:  overlay.TreeDetailToolCall,
						Title: fmt.Sprintf("tool_call · %s (%s)", label, b.ToolCall.ID),
						Body:  prettyJSON(b.ToolCall.Input),
					})
				}
			case ai.BlockToolResult:
				if b.ToolResult != nil {
					kind := overlay.TreeDetailToolResult
					info := toolCalls[b.ToolResult.ToolCallID]
					if info.Name == "" && b.ToolResult.ToolName != "" {
						info.Name = chat.ToolDisplayName(b.ToolResult.ToolName)
					}
					title := fmt.Sprintf("tool_result · %s", b.ToolResult.ToolCallID)
					if info.Name != "" {
						title = fmt.Sprintf("tool_result · %s (%s)", formatTreeTool(info, false), b.ToolResult.ToolCallID)
					}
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
	case *session.ContextEditPayload:
		action := "replaced in model context"
		if p.Content.Value == nil {
			action = "omitted from model context"
		}
		info := []string{
			fmt.Sprintf("target: #%d (%s)", p.Target, p.MessageID),
			"action: " + action,
		}
		if p.Reason != "" {
			info = append(info, "reason: "+p.Reason)
		}
		sections = append(sections, overlay.TreeDetailSection{
			Kind:  overlay.TreeDetailSummary,
			Title: "context.edit",
			Body:  strings.Join(info, "\n"),
		})
		if p.Content.Value != nil {
			if txt := strings.TrimSpace(p.Content.Value.Text()); txt != "" {
				sections = append(sections, overlay.TreeDetailSection{
					Kind:  overlay.TreeDetailText,
					Title: "replacement content",
					Body:  txt,
				})
			}
		}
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
