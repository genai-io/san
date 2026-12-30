package tui

import (
	"fmt"
	"slices"
	"strings"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/tui-go"
	"github.com/genai-io/tui-go/term"
)

const (
	defaultMaxTranscriptNodes    = 300
	defaultTrimTranscriptTrigger = 400
	defaultHardTranscriptNodes   = 800
	defaultAutoCompactKeepNodes  = 24
)

func (h *Host) transcriptLimits() (maxKeep, trigger, hard int) {
	maxKeep = h.maxTranscriptNodes
	if maxKeep <= 0 {
		maxKeep = defaultMaxTranscriptNodes
	}
	trigger = h.trimTranscriptTrigger
	if trigger <= 0 {
		if h.maxTranscriptNodes > 0 {
			trigger = maxKeep
		} else {
			trigger = defaultTrimTranscriptTrigger
		}
	}
	if trigger < maxKeep {
		trigger = maxKeep
	}
	hard = h.hardTranscriptNodes
	if hard <= 0 {
		if h.maxTranscriptNodes > 0 || h.trimTranscriptTrigger > 0 {
			hard = trigger * 2
		} else {
			hard = defaultHardTranscriptNodes
		}
	}
	if hard < trigger {
		hard = trigger
	}
	return maxKeep, trigger, hard
}

func formatTrimmedNotice(n int) string {
	if n == 1 {
		return "⋯ 1 earlier item omitted from view (full history saved in session)"
	}
	return fmt.Sprintf("⋯ %d earlier items omitted from view (full history saved in session)", n)
}

func (h *Host) resetTranscriptTrimState() {
	h.trimmedNodes = 0
	h.trimNotice = nil
}

func (h *Host) isActiveDocumentNode(node tui.Component) bool {
	if node == nil {
		return false
	}
	if node == h.activeAssistant || node == h.lastFailedAssistant || node == h.recap.card {
		return true
	}
	if h.view != nil && h.view.DeskLanding != nil && node == h.view.DeskLanding {
		return true
	}
	switch n := node.(type) {
	case *chat.ToolCall:
		return h.activeTools[n.ID()] == n
	case *chat.DeskToolGroup:
		for _, tc := range n.Calls() {
			if h.activeTools[tc.ID()] == tc {
				return true
			}
		}
	case *chat.SideNote:
		return n.Active() && slices.Contains(h.activeSideNotes, n)
	}
	return false
}

func (h *Host) hasActiveSelectionOrSearch() bool {
	if h.engine == nil {
		return false
	}
	return h.engine.Selection() != "" || h.engine.SearchActive()
}

func (h *Host) clearSelectionAndSearch() {
	if h.engine == nil {
		return
	}
	h.engine.ClearSelection()
	h.engine.CloseSearch()
}

type prunedNodeSet struct {
	tools      map[*chat.ToolCall]struct{}
	groups     map[*chat.DeskToolGroup]struct{}
	envelopes  map[*chat.Envelope]struct{}
	inbounds   map[*chat.DeskInbound]struct{}
	assistants map[*chat.AssistantMessage]struct{}
	compacts   map[*chat.CompactBoundary]struct{}
	sideNotes  map[*chat.SideNote]struct{}
}

func (p *prunedNodeSet) add(node tui.Component) {
	switch n := node.(type) {
	case *chat.ToolCall:
		if p.tools == nil {
			p.tools = make(map[*chat.ToolCall]struct{})
		}
		p.tools[n] = struct{}{}
	case *chat.DeskToolGroup:
		if p.groups == nil {
			p.groups = make(map[*chat.DeskToolGroup]struct{})
		}
		p.groups[n] = struct{}{}
		for _, tc := range n.Calls() {
			if p.tools == nil {
				p.tools = make(map[*chat.ToolCall]struct{})
			}
			p.tools[tc] = struct{}{}
		}
	case *chat.Envelope:
		if p.envelopes == nil {
			p.envelopes = make(map[*chat.Envelope]struct{})
		}
		p.envelopes[n] = struct{}{}
	case *chat.DeskInbound:
		if p.inbounds == nil {
			p.inbounds = make(map[*chat.DeskInbound]struct{})
		}
		p.inbounds[n] = struct{}{}
	case *chat.AssistantMessage:
		if p.assistants == nil {
			p.assistants = make(map[*chat.AssistantMessage]struct{})
		}
		p.assistants[n] = struct{}{}
	case *chat.CompactBoundary:
		if p.compacts == nil {
			p.compacts = make(map[*chat.CompactBoundary]struct{})
		}
		p.compacts[n] = struct{}{}
	case *chat.SideNote:
		if p.sideNotes == nil {
			p.sideNotes = make(map[*chat.SideNote]struct{})
		}
		p.sideNotes[n] = struct{}{}
	}
}

func (h *Host) pruneTrackedNodes(p *prunedNodeSet) {
	if len(p.tools) > 0 {
		h.allTools = slices.DeleteFunc(h.allTools, func(tc *chat.ToolCall) bool {
			_, ok := p.tools[tc]
			return ok
		})
	}
	if len(p.groups) > 0 {
		h.allDeskToolGroups = slices.DeleteFunc(h.allDeskToolGroups, func(g *chat.DeskToolGroup) bool {
			_, ok := p.groups[g]
			return ok
		})
	}
	if len(p.envelopes) > 0 {
		h.allEnvelopes = slices.DeleteFunc(h.allEnvelopes, func(e *chat.Envelope) bool {
			_, ok := p.envelopes[e]
			return ok
		})
	}
	if len(p.inbounds) > 0 {
		h.allDeskInbounds = slices.DeleteFunc(h.allDeskInbounds, func(in *chat.DeskInbound) bool {
			_, ok := p.inbounds[in]
			return ok
		})
	}
	if len(p.assistants) > 0 {
		h.allAssistants = slices.DeleteFunc(h.allAssistants, func(am *chat.AssistantMessage) bool {
			_, ok := p.assistants[am]
			return ok
		})
	}
	if len(p.compacts) > 0 {
		h.allCompacts = slices.DeleteFunc(h.allCompacts, func(cb *chat.CompactBoundary) bool {
			_, ok := p.compacts[cb]
			return ok
		})
	}
	if len(p.sideNotes) > 0 {
		h.activeSideNotes = slices.DeleteFunc(h.activeSideNotes, func(sn *chat.SideNote) bool {
			_, ok := p.sideNotes[sn]
			return ok
		})
	}
}

func (h *Host) measureNodeRows(node tui.Component) int {
	if node == nil {
		return 0
	}
	width := h.viewportWidth()
	if width <= 0 {
		width = 80
	}
	th := chat.DarkTheme()
	var proto = tui.RenderContext{
		Theme:    th,
		Viewport: term.Size{Width: width, Height: max(24, h.termSize.Height)},
	}
	if h.engine != nil {
		if t := h.engine.Theme(); t != nil {
			proto.Theme = t
		}
		proto.ImageProtocol = h.engine.ImageProtocol()
	}
	return len(node.Render(proto, width))
}

// trimTranscript drops the oldest settled nodes from the TUI transcript once
// the Fullscreen window overflows, keeping long-running sessions bounded in
// memory and reflow cost without altering persisted session history.
func (h *Host) trimTranscript() bool {
	if h.view == nil || h.view.Document == nil {
		return false
	}
	// Never silently trim mid-turn in ModeInline: mutating rows above the
	// viewport forces inlineRenderer to emit \x1b[3J and wipe native scrollback.
	if h.engine != nil && h.engine.Mode() == tui.ModeInline {
		return false
	}

	isDesk := h.isDeskHost() && h.deskMode != nil
	viewingMember := isDesk && h.deskViewingMemberPage()
	var nodes []tui.Component
	if isDesk {
		nodes = h.deskMode.savedDeskNodes
	} else {
		nodes = h.view.Document.Children()
	}

	hadNotice := len(nodes) > 0 && h.trimNotice != nil && nodes[0] == h.trimNotice
	contentNodes := nodes
	if hadNotice {
		contentNodes = contentNodes[1:]
	}

	maxKeep, trigger, hard := h.transcriptLimits()
	if len(contentNodes) <= trigger {
		return false
	}

	pinned := h.view.Transcript == nil || h.view.Transcript.PinnedBottom()
	if viewingMember {
		pinned = h.deskMode.deskPinned
	}
	selectionOrSearch := !viewingMember && h.hasActiveSelectionOrSearch()
	if (!pinned || selectionOrSearch) && len(contentNodes) <= hard {
		return false
	}

	var oldNoticeRows int
	if !pinned && hadNotice {
		oldNoticeRows = h.measureNodeRows(h.trimNotice)
	}

	excess := len(contentNodes) - maxKeep
	kept := make([]tui.Component, 0, maxKeep+4)
	var pruned prunedNodeSet
	dropped := 0
	droppedRows := 0

	for _, node := range contentNodes {
		if dropped < excess && !h.isActiveDocumentNode(node) {
			if !pinned {
				droppedRows += h.measureNodeRows(node)
			}
			pruned.add(node)
			dropped++
			continue
		}
		kept = append(kept, node)
	}
	if dropped == 0 {
		return false
	}

	h.trimmedNodes += dropped
	if h.trimNotice == nil {
		h.trimNotice = chat.NewAnnotation(chat.AnnotationInfo, formatTrimmedNotice(h.trimmedNodes))
	} else {
		h.trimNotice.Set(chat.AnnotationInfo, formatTrimmedNotice(h.trimmedNodes))
	}

	var noticeDelta int
	if !pinned {
		noticeDelta = h.measureNodeRows(h.trimNotice) - oldNoticeRows
	}

	next := make([]tui.Component, 0, len(kept)+1)
	next = append(next, h.trimNotice)
	next = append(next, kept...)

	h.pruneTrackedNodes(&pruned)
	if !viewingMember {
		h.clearSelectionAndSearch()
	}

	if isDesk {
		h.deskMode.savedDeskNodes = next
		if viewingMember {
			if !pinned {
				h.deskMode.deskScrollTop = max(0, h.deskMode.deskScrollTop-droppedRows+noticeDelta)
			}
			return true
		}
	}

	prevScroll := 0
	if h.view.Transcript != nil {
		prevScroll = h.view.Transcript.ScrollTop()
	}
	h.view.Document.Clear()
	h.view.Document.Append(next...)
	if h.view.Transcript != nil {
		if pinned {
			h.view.Transcript.ScrollToBottom()
		} else {
			h.view.Transcript.ScrollTo(max(0, prevScroll-droppedRows+noticeDelta))
		}
	}
	return true
}

// compactTranscript applies Pi-style compaction cleanup on the TUI document:
// manual /compact clears pre-compaction settled history (keepTail == 0) and
// opens a clean chapter with the CompactBoundary card, while auto-compaction
// keeps a small recent tail for visual continuity before appending the divider.
func (h *Host) compactTranscript(info chat.CompactBoundaryInfo) *chat.CompactBoundary {
	boundary := chat.NewCompactBoundary(info)
	boundary.SetExpanded(h.expanded)
	if h.view == nil || h.view.Document == nil {
		return boundary
	}

	// In ModeInline, auto-compaction happens mid-turn: append the boundary
	// without rewriting earlier rows so native terminal scrollback stays intact.
	if info.Trigger != "manual" && h.engine != nil && h.engine.Mode() == tui.ModeInline {
		h.allCompacts = append(h.allCompacts, boundary)
		h.appendDocumentNode(boundary)
		return boundary
	}

	keepTail := 0
	if info.Trigger != "manual" {
		keepTail = defaultAutoCompactKeepNodes
		if maxKeep, _, _ := h.transcriptLimits(); keepTail > maxKeep {
			keepTail = maxKeep
		}
	}

	isDesk := h.isDeskHost() && h.deskMode != nil
	viewingMember := isDesk && h.deskViewingMemberPage()
	var nodes []tui.Component
	if isDesk {
		nodes = h.deskMode.savedDeskNodes
	} else {
		nodes = h.view.Document.Children()
	}

	contentNodes := nodes
	if len(contentNodes) > 0 && h.trimNotice != nil && contentNodes[0] == h.trimNotice {
		contentNodes = contentNodes[1:]
	}

	excess := max(0, len(contentNodes)-keepTail)
	kept := make([]tui.Component, 0, keepTail+4)
	var pruned prunedNodeSet
	dropped := 0

	for _, node := range contentNodes {
		if dropped < excess && !h.isActiveDocumentNode(node) {
			pruned.add(node)
			dropped++
			continue
		}
		kept = append(kept, node)
	}

	h.pruneTrackedNodes(&pruned)
	h.allCompacts = append(h.allCompacts, boundary)

	if keepTail == 0 {
		// Manual /compact resets the view to a clean chapter divider; no
		// redundant "omitted" banner is needed above the compaction marker.
		h.resetTranscriptTrimState()
	} else if dropped > 0 {
		h.trimmedNodes += dropped
		if h.trimNotice == nil {
			h.trimNotice = chat.NewAnnotation(chat.AnnotationInfo, formatTrimmedNotice(h.trimmedNodes))
		} else {
			h.trimNotice.Set(chat.AnnotationInfo, formatTrimmedNotice(h.trimmedNodes))
		}
	}

	next := make([]tui.Component, 0, len(kept)+2)
	if h.trimNotice != nil && h.trimmedNodes > 0 {
		next = append(next, h.trimNotice)
	}
	next = append(next, kept...)
	next = append(next, boundary)

	if dropped > 0 && !viewingMember {
		h.clearSelectionAndSearch()
	}

	if isDesk {
		h.deskMode.savedDeskNodes = next
		if viewingMember {
			h.deskMode.unread[chat.DeskTargetDesk] = true
			h.deskMode.deskPinned = true
			h.syncDeskBar()
			if h.engine != nil {
				h.engine.RequestRender()
			}
			return boundary
		}
	}

	h.view.Document.Clear()
	h.view.Document.Append(next...)
	if h.view.Transcript != nil {
		h.view.Transcript.ScrollToBottom()
	}
	if h.engine != nil {
		h.engine.RequestRender()
	}
	return boundary
}

func estimateReplayedRowNodes(msg core.ChatMessage, isDesk bool) int {
	switch msg.Role {
	case core.ChatUser:
		if msg.ToolResult != nil || core.IsOutputLimitResumePrompt(msg.Content) {
			return 0
		}
		return 1
	case core.ChatAssistant:
		n := 0
		if strings.TrimSpace(msg.Thinking) != "" || strings.TrimSpace(msg.Content) != "" {
			n++
		}
		prevDeskTool := false
		for _, call := range msg.ToolCalls {
			effName, _ := tool.ResolveToolCall(call.Name, call.Input)
			if isDesk && chat.IsDeskToolName(effName) {
				if !prevDeskTool {
					n++
					prevDeskTool = true
				}
				continue
			}
			prevDeskTool = false
			n++
		}
		return n
	case core.ChatAnnotation:
		switch {
		case msg.AgentAnnotation, msg.AutoMemoryUpdated:
			return 1
		case strings.HasPrefix(msg.Content, "/memory-recalled "):
			_, _, ok := chat.ParseMemoryRecallAnnotation(strings.TrimPrefix(msg.Content, "/memory-recalled "))
			if ok {
				return 1
			}
			return 0
		case strings.HasPrefix(msg.Content, chat.DeskInboundAnnotationPrefix):
			_, ok := chat.ParseDeskInboundAnnotation(strings.TrimPrefix(msg.Content, chat.DeskInboundAnnotationPrefix))
			if ok {
				return 1
			}
			return 0
		case strings.HasPrefix(msg.Content, chat.DeskOutboundAnnotationPrefix):
			_, ok := chat.ParseDeskOutboundAnnotation(strings.TrimPrefix(msg.Content, chat.DeskOutboundAnnotationPrefix))
			if ok {
				return 1
			}
			return 0
		default:
			return 1
		}
	default:
		return 0
	}
}

func sliceReplayedChatRows(rows []core.ChatMessage, maxKeep int, isDesk bool) (prefix, tail []core.ChatMessage, omittedNodes int) {
	if maxKeep <= 0 || len(rows) == 0 {
		return nil, rows, 0
	}
	total := 0
	for _, msg := range rows {
		total += estimateReplayedRowNodes(msg, isDesk)
	}
	if total <= maxKeep {
		return nil, rows, 0
	}

	kept := 0
	cut := len(rows)
	for i := len(rows) - 1; i >= 0; i-- {
		n := estimateReplayedRowNodes(rows[i], isDesk)
		if kept > 0 && kept+n > maxKeep {
			break
		}
		kept += n
		cut = i
	}
	return rows[:cut], rows[cut:], total - kept
}

const (
	maxLiveToolDisplayBytes     = 100_000
	liveToolDisplayPreviewBytes = 10_000
)

// capLiveToolDisplay keeps oversized live ToolEnd payloads bounded in TUI
// memory because sdk-go emits ToolEnd before PostTool truncation runs.
func capLiveToolDisplay(toolName, content string) string {
	if len(content) <= maxLiveToolDisplayBytes {
		return content
	}
	if tool.IsShellTool(toolName) {
		tail := core.UTF8Suffix(content, liveToolDisplayPreviewBytes)
		return fmt.Sprintf("[Showing last %d of %d bytes]\n\n%s", len(tail), len(content), tail)
	}
	head := core.UTF8Prefix(content, liveToolDisplayPreviewBytes)
	return fmt.Sprintf("%s\n\n[Showing first %d of %d bytes]", head, len(head), len(content))
}
