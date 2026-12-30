package tui

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/app/tui/overlay"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/desk"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/tui-go/term"
)

func (h *Host) syncDeskBar() {
	if h.deskMode == nil || h.view == nil || h.view.DeskBar == nil {
		return
	}
	dm := h.deskMode
	items := make([]chat.DeskBarMember, 0, len(dm.members))
	for _, m := range dm.members {
		online := m.Online()
		sortAt := m.JoinedAt
		if !online {
			sortAt = m.StateSince
		}
		items = append(items, chat.DeskBarMember{
			Name:        m.Name,
			Group:       m.Group,
			State:       m.State,
			LastOutcome: m.LastOutcome,
			Online:      online,
			Unread:      dm.unread[m.Name],
			SortAt:      sortAt,
		})
	}
	slices.SortFunc(items, func(a, b chat.DeskBarMember) int {
		return cmp.Compare(a.Name, b.Name)
	})
	dm.stateMu.Lock()
	dm.ordered = chat.OrderDeskBarMembers(items)
	dm.stateMu.Unlock()
	dm.animNeeded.Store(h.deskBarNeedsAnimation())

	totalAttn, _ := h.unsnoozedAttentionCounts()
	bgMember, bgCount := h.backgroundApprovalsOnMemberPage()
	h.view.DeskBar.Update(chat.DeskBarState{
		ActiveTarget:     dm.activePage,
		DeskUnread:       dm.unread[chat.DeskTargetDesk],
		DeskStreaming:    h.streaming || h.routing,
		AttentionCount:   totalAttn,
		BgApprovalMember: bgMember,
		BgApprovalCount:  bgCount,
		Members:          items,
	})
}

func (h *Host) deskAutonomyLabel() string {
	if !h.isDeskHost() || h.deskMode == nil {
		return ""
	}
	if h.deskMode.autonomy == "" {
		return string(setting.DeskAutonomyManual)
	}
	return string(h.deskMode.autonomy)
}

func (h *Host) cycleDeskAutonomy() {
	if !h.isDeskHost() || h.deskMode == nil {
		return
	}
	var next setting.DeskAutonomy
	switch h.deskMode.autonomy {
	case setting.DeskAutonomyAssist:
		next = setting.DeskAutonomyAuto
	case setting.DeskAutonomyAuto:
		next = setting.DeskAutonomyManual
	default:
		next = setting.DeskAutonomyAssist
	}
	h.setDeskAutonomy(next)
}

func (h *Host) rebuildDeskHomeDocument(scrollToBottom bool) {
	dm := h.deskMode
	if dm == nil || h.view == nil || dm.activePage != chat.DeskTargetDesk {
		return
	}
	h.syncDeskLanding()
	h.view.Document.Clear()
	if len(dm.savedDeskNodes) == 0 {
		if h.view.DeskLanding != nil {
			h.view.Document.Append(h.view.DeskLanding)
		}
		h.view.Transcript.ScrollToTop()
		return
	}
	h.view.Document.Append(dm.savedDeskNodes...)
	if scrollToBottom {
		h.view.Transcript.ScrollToBottom()
	} else {
		h.view.Transcript.ScrollToTop()
	}
}

func (h *Host) selectDeskPage(target string) {
	dm := h.deskMode
	if dm == nil || h.view == nil {
		return
	}
	if target == chat.DeskTargetOverflow || target == chat.DeskTargetOffline {
		h.openDeskMemberPicker()
		return
	}
	if target == chat.DeskTargetAttention {
		h.jumpToNextAttention()
		return
	}
	if target == "" {
		target = chat.DeskTargetDesk
	}
	if target == dm.activePage {
		return
	}
	if target != chat.DeskTargetDesk {
		if _, ok := dm.members[target]; !ok {
			h.showStatus("Unknown session: " + target)
			return
		}
	}

	if dm.activePage == chat.DeskTargetDesk {
		dm.deskScrollTop = h.view.Transcript.ScrollTop()
		dm.deskPinned = h.view.Transcript.PinnedBottom()
	}
	if h.engine != nil {
		h.engine.ClearSelection()
	}

	dm.activePage = target
	dm.memberLoadGen++
	if target == chat.DeskTargetDesk {
		h.view.Composer.SetPromptTarget("")
		delete(dm.unread, chat.DeskTargetDesk)
		h.syncDeskLanding()
		h.rebuildDeskHomeDocument(len(dm.savedDeskNodes) > 0 && dm.deskPinned)
		if len(dm.savedDeskNodes) > 0 && !dm.deskPinned {
			h.view.Transcript.ScrollTo(dm.deskScrollTop)
		}
	} else {
		delete(dm.unread, target)
		h.view.Composer.SetPromptTarget(target)
		dm.memberCache = deskMemberViewCache{}
		h.loadMemberPage(target, true)
	}

	h.syncDeskBar()
	h.syncRemoteDeskApprovals()
	h.refreshStatus()
	if h.engine != nil {
		h.engine.RequestRender()
	}
}

func memberMetaHash(m desk.Member) string {
	pane := ""
	if m.Terminal != nil {
		pane = m.Terminal.Backend + ":" + m.Terminal.PaneID
	}
	return fmt.Sprintf("%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%v",
		m.Name, m.Agent, m.Transport, pane, m.Role, m.Mode, m.Model, m.Group, m.State, m.StatusText, m.Online())
}

func formatMemberPageHeader(m desk.Member) string {
	var meta []string
	if badge := m.Badge(); badge != "" {
		meta = append(meta, badge)
	}
	if m.Role != "" && !strings.EqualFold(m.Role, "Untitled Session") {
		meta = append(meta, m.Role)
	}
	if m.Mode != "" {
		meta = append(meta, m.Mode)
	}
	if m.Model != "" {
		meta = append(meta, m.Model)
	}
	if m.Group != "" {
		meta = append(meta, "group:"+m.Group)
	}
	if !m.Online() {
		meta = append(meta, "offline")
	} else if m.StatusText != "" {
		meta = append(meta, m.StatusText)
	} else if m.State != "" {
		meta = append(meta, string(m.State))
	}
	header := m.Name
	if len(meta) > 0 {
		header += "  ·  " + strings.Join(meta, " · ")
	}
	if m.IsTerminal() {
		if m.Cwd != "" {
			header += "\n" + m.Cwd
		}
		header += "\nDirect input → " + m.Name + " (" + m.Terminal.Backend + ")  ·  Alt+F focus  ·  /stop sends Ctrl+C  ·  Esc back"
		return header
	}
	if m.Online() && m.State == desk.Approval {
		header += "\nAwaiting approval · answer the card below or in its own terminal"
	}
	if m.Terminal != nil {
		header += "\nDirect message → " + m.Name + "  ·  Alt+F focus in " + m.Terminal.Backend + "  ·  Esc back"
	} else {
		header += "\nDirect message → " + m.Name + "  ·  Esc back"
	}
	return header
}

func (h *Host) loadMemberPage(name string, scrollToBottom bool) {
	dm := h.deskMode
	if dm == nil {
		return
	}
	m, ok := dm.members[name]
	if !ok {
		return
	}
	metaHash := memberMetaHash(m)
	prevCache := dm.memberCache
	if m.IsTerminal() {
		h.loadTerminalMemberPage(m, metaHash, prevCache, scrollToBottom)
		return
	}
	if m.SessionPath == "" {
		dm.memberCache = deskMemberViewCache{metaHash: metaHash}
		h.applyMemberPageRows(m, nil, nil, nil, scrollToBottom, prevCache)
		return
	}
	if !h.isRunning() {
		var cache deskMemberViewCache
		cache.metaHash = metaHash
		if st, err := os.Stat(m.SessionPath); err == nil {
			cache.path, cache.size, cache.modTime = m.SessionPath, st.Size(), st.ModTime()
		}
		proj, rows, err := session.ReadDirPreview(context.Background(), m.SessionPath)
		cache.renderedRows = len(rows)
		dm.memberCache = cache
		h.applyMemberPageRows(m, rows, compactionTokensBySummaryID(&proj), err, scrollToBottom, prevCache)
		return
	}
	dm.memberLoadGen++
	gen := dm.memberLoadGen
	sessPath := m.SessionPath
	go func() {
		var cache deskMemberViewCache
		cache.metaHash = metaHash
		if st, err := os.Stat(sessPath); err == nil {
			cache.path, cache.size, cache.modTime = sessPath, st.Size(), st.ModTime()
		}
		proj, rows, err := session.ReadDirPreview(context.Background(), sessPath)
		compactTokens := compactionTokensBySummaryID(&proj)
		if h.engine == nil {
			return
		}
		h.engine.Update(func() {
			if h.deskMode == nil || h.deskMode.activePage != name || h.deskMode.memberLoadGen != gen {
				return
			}
			if !scrollToBottom && h.engine.Selection() != "" {
				return
			}
			cur, ok := h.deskMode.members[name]
			if !ok {
				return
			}
			prior := h.deskMode.memberCache
			cache.metaHash = memberMetaHash(cur)
			cache.renderedRows = len(rows)
			h.deskMode.memberCache = cache
			h.applyMemberPageRows(cur, rows, compactTokens, err, scrollToBottom, prior)
			h.engine.RequestRender()
		})
	}()
}

func (h *Host) loadTerminalMemberPage(m desk.Member, metaHash string, prev deskMemberViewCache, scrollToBottom bool) {
	dm := h.deskMode
	coord := h.deskTerminalCoordinator()
	if !scrollToBottom && dm != nil && dm.memberCache.termCapInFlight {
		return
	}
	render := func(cur desk.Member, screen string, capErr error, prior deskMemberViewCache) {
		screenHash := screen
		if capErr != nil {
			screenHash = "err:" + capErr.Error()
		}
		if dm != nil {
			dm.memberCache.termCapInFlight = false
		}
		if !scrollToBottom && prior.headerNode != nil && prior.metaHash == memberMetaHash(cur) && prior.terminalHash == screenHash {
			return
		}
		pinned := scrollToBottom || h.view.Transcript.PinnedBottom()
		prevScroll := h.view.Transcript.ScrollTop()
		h.view.Document.Clear()
		header := chat.NewAnnotation(chat.AnnotationInfo, formatMemberPageHeader(cur))
		h.view.Document.Append(header)
		if capErr != nil {
			h.view.Document.Append(chat.NewAnnotation(chat.AnnotationWarning, fmt.Sprintf("Could not capture terminal screen: %v", capErr)))
		} else if strings.TrimSpace(screen) == "" {
			h.view.Document.Append(chat.NewAnnotation(chat.AnnotationInfo, "(terminal screen is empty)"))
		} else {
			backend := ""
			if cur.Terminal != nil {
				backend = cur.Terminal.Backend
			}
			h.view.Document.Append(chat.NewDeskTerminalSnapshot(backend, screen))
		}
		if dm != nil {
			dm.memberCache = deskMemberViewCache{
				metaHash:     memberMetaHash(cur),
				terminalHash: screenHash,
				headerNode:   header,
			}
		}
		if pinned {
			h.view.Transcript.ScrollToBottom()
		} else {
			h.view.Transcript.ScrollTo(prevScroll)
		}
	}

	if coord == nil {
		render(m, "", fmt.Errorf("terminal backend unavailable"), prev)
		return
	}
	if !h.isRunning() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		screen, err := coord.Capture(ctx, m, 80, 12288)
		cancel()
		render(m, screen, err, prev)
		return
	}
	if dm != nil {
		dm.memberCache.termCapInFlight = true
	}
	dm.memberLoadGen++
	gen := dm.memberLoadGen
	name := m.Name
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		screen, err := coord.Capture(ctx, m, 80, 12288)
		cancel()
		if h.engine == nil || !h.isRunning() {
			return
		}
		h.engine.Update(func() {
			if h.deskMode == nil || h.deskMode.activePage != name || h.deskMode.memberLoadGen != gen {
				return
			}
			if !scrollToBottom && h.engine.Selection() != "" {
				h.deskMode.memberCache.termCapInFlight = false
				return
			}
			cur, ok := h.deskMode.members[name]
			if !ok {
				h.deskMode.memberCache.termCapInFlight = false
				return
			}
			render(cur, screen, err, h.deskMode.memberCache)
			h.engine.RequestRender()
		})
	}()
}

func (h *Host) applyMemberPageRows(m desk.Member, rows []core.ChatMessage, compactTokens map[string]int, readErr error, scrollToBottom bool, prev deskMemberViewCache) {
	dm := h.deskMode
	pinned := scrollToBottom || h.view.Transcript.PinnedBottom()
	prevScroll := h.view.Transcript.ScrollTop()

	canAppend := !scrollToBottom &&
		readErr == nil &&
		m.SessionPath != "" &&
		prev.path == m.SessionPath &&
		prev.headerNode != nil &&
		prev.renderedRows > 0 &&
		len(rows) >= prev.renderedRows &&
		(dm == nil || dm.memberCache.size >= prev.size)

	if canAppend {
		if prev.liveFooter != nil {
			h.view.Document.Remove(prev.liveFooter)
		}
		header := chat.NewAnnotation(chat.AnnotationInfo, formatMemberPageHeader(m))
		if prev.metaHash != memberMetaHash(m) {
			children := h.view.Document.Children()
			if len(children) > 0 && children[0] == prev.headerNode {
				h.view.Document.Remove(prev.headerNode)
				rest := slices.Clone(h.view.Document.Children())
				h.view.Document.Clear()
				h.view.Document.Append(header)
				h.view.Document.Append(rest...)
				if dm != nil {
					dm.memberCache.headerNode = header
				}
			}
		} else if dm != nil {
			dm.memberCache.headerNode = prev.headerNode
		}
		if len(rows) > prev.renderedRows {
			for _, pending := range prev.pendingOutbound {
				h.view.Document.Remove(pending)
			}
			if dm != nil {
				dm.memberCache.pendingOutbound = nil
			}
			h.appendReadOnlyChatRowsWithMeta(rows[prev.renderedRows:], compactTokens)
		} else if dm != nil {
			dm.memberCache.pendingOutbound = prev.pendingOutbound
		}
		h.syncMemberLiveFooter(m)
	} else {
		h.view.Document.Clear()
		header := chat.NewAnnotation(chat.AnnotationInfo, formatMemberPageHeader(m))
		h.view.Document.Append(header)
		if dm != nil {
			dm.memberCache.headerNode = header
			dm.memberCache.liveFooter = nil
			dm.memberCache.pendingOutbound = nil
		}

		switch {
		case m.SessionPath == "":
			h.view.Document.Append(chat.NewAnnotation(chat.AnnotationInfo, "No persisted transcript yet (session is new or ephemeral)."))
		case readErr != nil:
			h.view.Document.Append(chat.NewAnnotation(chat.AnnotationWarning, fmt.Sprintf("Could not read transcript: %v", readErr)))
		case len(rows) == 0:
			h.view.Document.Append(chat.NewAnnotation(chat.AnnotationInfo, "Transcript is empty."))
		default:
			maxKeep, _, _ := h.transcriptLimits()
			if _, tail, omitted := sliceReplayedChatRows(rows, maxKeep, false); omitted > 0 {
				h.view.Document.Append(chat.NewAnnotation(chat.AnnotationInfo, formatTrimmedNotice(omitted)))
				rows = tail
			}
			h.appendReadOnlyChatRowsWithMeta(rows, compactTokens)
		}
		h.syncMemberLiveFooter(m)
	}

	if pinned {
		h.view.Transcript.ScrollToBottom()
	} else {
		h.view.Transcript.ScrollTo(prevScroll)
	}
}

func (h *Host) syncMemberLiveFooter(m desk.Member) {
	dm := h.deskMode
	if dm == nil || h.view == nil {
		return
	}
	var live *desk.Live
	if m.Online() && m.State == desk.Working {
		live = dm.lives[m.Name]
	}
	if live == nil {
		if dm.memberCache.liveFooter != nil {
			h.view.Document.Remove(dm.memberCache.liveFooter)
			dm.memberCache.liveFooter = nil
		}
		return
	}
	if dm.memberCache.liveFooter == nil {
		f := chat.NewDeskLiveFooter(m.Name, live, time.Now())
		dm.memberCache.liveFooter = f
		h.view.Document.Append(f)
		return
	}
	dm.memberCache.liveFooter.Update(live, time.Now())
}

func (h *Host) refreshActiveMemberPageIfChanged() {
	dm := h.deskMode
	if dm == nil || !h.deskViewingMemberPage() {
		return
	}
	if h.engine != nil && h.engine.Selection() != "" {
		return
	}
	m, ok := dm.members[dm.activePage]
	if !ok {
		return
	}
	h.syncMemberLiveFooter(m)
	if h.view.Transcript.PinnedBottom() && dm.memberCache.liveFooter != nil {
		h.view.Transcript.ScrollToBottom()
	}
	if m.IsTerminal() {
		h.loadMemberPage(dm.activePage, false)
		return
	}
	metaChanged := dm.memberCache.metaHash != memberMetaHash(m)
	if m.SessionPath == "" {
		if dm.memberCache.path != "" || metaChanged {
			h.loadMemberPage(dm.activePage, false)
		}
		return
	}
	if metaChanged {
		h.loadMemberPage(dm.activePage, false)
		return
	}
	if !h.isRunning() {
		st, err := os.Stat(m.SessionPath)
		if err != nil {
			return
		}
		if dm.memberCache.path == m.SessionPath && dm.memberCache.size == st.Size() && dm.memberCache.modTime.Equal(st.ModTime()) {
			return
		}
		h.loadMemberPage(dm.activePage, false)
		return
	}
	name := dm.activePage
	sessPath := m.SessionPath
	prevCache := dm.memberCache
	gen := dm.memberLoadGen
	go func() {
		st, err := os.Stat(sessPath)
		if err != nil {
			return
		}
		if prevCache.path == sessPath && prevCache.size == st.Size() && prevCache.modTime.Equal(st.ModTime()) {
			return
		}
		if h.engine == nil {
			return
		}
		h.engine.Update(func() {
			if h.deskMode == nil || h.deskMode.activePage != name || h.deskMode.memberLoadGen != gen {
				return
			}
			if h.engine.Selection() != "" {
				return
			}
			h.loadMemberPage(name, false)
		})
	}()
}

func (h *Host) appendReadOnlyChatRows(rows []core.ChatMessage) {
	h.appendReplayedChatRowsWithMeta(rows, false, nil)
}

func (h *Host) appendReadOnlyChatRowsWithMeta(rows []core.ChatMessage, compactTokens map[string]int) {
	h.appendReplayedChatRowsWithMeta(rows, false, compactTokens)
}

func (h *Host) deskActiveOrder() []string {
	dm := h.deskMode
	if dm == nil {
		return nil
	}
	active := make([]string, 0, len(dm.ordered))
	for _, name := range dm.ordered {
		if m, ok := dm.members[name]; ok && m.Online() {
			active = append(active, name)
		}
	}
	return active
}

func (h *Host) cycleDeskPage(delta int) {
	dm := h.deskMode
	if dm == nil {
		return
	}
	active := h.deskActiveOrder()
	pages := make([]string, 0, len(active)+1)
	pages = append(pages, chat.DeskTargetDesk)
	pages = append(pages, active...)
	if len(pages) <= 1 {
		if dm.activePage != chat.DeskTargetDesk {
			h.selectDeskPage(chat.DeskTargetDesk)
		}
		return
	}
	idx := slices.Index(pages, dm.activePage)
	if idx < 0 {
		h.selectDeskPage(chat.DeskTargetDesk)
		return
	}
	next := (idx + delta + len(pages)) % len(pages)
	h.selectDeskPage(pages[next])
}

func (h *Host) buildDeskPickerRows() []overlay.ListRow {
	dm := h.deskMode
	if dm == nil {
		return nil
	}
	const (
		tabActive  = 0
		tabOffline = 1
		tabAll     = 2
	)
	makeRow := func(tab int, m desk.Member) overlay.ListRow {
		online := m.Online()
		var metaParts []string
		if badge := m.Badge(); badge != "" {
			metaParts = append(metaParts, badge)
		}
		if m.Group != "" {
			metaParts = append(metaParts, m.Group)
		}
		if model := chat.CompactBoardModel(m.Model); model != "" {
			metaParts = append(metaParts, model)
		}
		if m.Branch != "" {
			metaParts = append(metaParts, m.Branch)
		}
		stateLabel := "offline"
		enabled, warning, isErr := false, false, false
		if online {
			switch {
			case m.State == desk.Approval:
				stateLabel = "approval"
				warning = true
			case m.State == desk.Working:
				stateLabel = "running"
				enabled = true
			case m.LastOutcome == desk.OutcomeError:
				stateLabel = "error"
				isErr = true
			default:
				stateLabel = "ready"
				enabled = true
			}
		}
		desc := strings.TrimSpace(m.LastPrompt)
		if rec := h.matchingMemberRecap(m.Name); rec != nil && strings.TrimSpace(rec.Summary) != "" {
			desc = strings.TrimSpace(rec.Summary)
		}
		if desc == "" && m.Role != "" && !strings.EqualFold(m.Role, "Untitled Session") {
			desc = m.Role
		}
		return overlay.ListRow{
			ID:          m.Name,
			Name:        m.Name,
			Meta:        strings.Join(metaParts, " · "),
			StateLabel:  stateLabel,
			Description: desc,
			Hint:        shortenHomePath(m.Cwd),
			Tab:         tab,
			Enabled:     enabled,
			Warning:     warning,
			Error:       isErr,
		}
	}

	var rows []overlay.ListRow
	deskRow := func(tab int) overlay.ListRow {
		return overlay.ListRow{
			ID:          chat.DeskTargetDesk,
			Name:        "⊞ Desk",
			Meta:        "session cards & AI chat",
			StateLabel:  "home",
			Description: "Conversation-native session cards and Desk AI chat",
			Tab:         tab,
			Enabled:     true,
		}
	}
	rows = append(rows, deskRow(tabActive))
	for _, name := range dm.ordered {
		m := dm.members[name]
		if m.Online() {
			rows = append(rows, makeRow(tabActive, m))
		} else {
			rows = append(rows, makeRow(tabOffline, m))
		}
	}
	rows = append(rows, deskRow(tabAll))
	for _, name := range dm.ordered {
		rows = append(rows, makeRow(tabAll, dm.members[name]))
	}
	return rows
}

func (h *Host) openDeskMemberPicker() {
	dm := h.deskMode
	if dm == nil {
		return
	}
	var panel *overlay.ListPanel
	panel = overlay.NewListPanel(h.buildDeskPickerRows(), overlay.ListPanelOptions{
		Glyph:          "⊞",
		Title:          "Sessions",
		Tagline:        "switch sessions or manage Desk",
		Tabs:           []string{"Active", "Offline", "All"},
		Searchable:     true,
		ShowStatusDot:  true,
		ShowInlineDesc: true,
		SearchHint:     "Filter sessions…",
		EmptyMessage:   "No sessions in this view",
		Hints:          "↑/↓ navigate · Tab view · Enter open · Ctrl+R rename · Ctrl+D drop · Esc close",
		Shortcuts: map[rune]string{
			'r': "rename",
			'd': "drop",
		},
		ConfirmActions: map[string]string{
			"drop": "drop",
		},
		OnAction: func(row overlay.ListRow, action string) {
			switch action {
			case "rename":
				if row.ID == chat.DeskTargetDesk {
					return
				}
				h.dismissOverlay()
				h.openDeskSessionMenuMode(row.ID, overlay.DeskMenuRename)
			case "drop":
				if row.ID == chat.DeskTargetDesk {
					return
				}
				h.handleDeskDropCommand(row.ID)
				if panel != nil {
					panel.Reload(h.buildDeskPickerRows())
					panel.SetStatus("Dropped "+row.ID, false)
				}
				if h.engine != nil {
					h.engine.RequestRender()
				}
			default:
				h.dismissOverlay()
				h.selectDeskPage(row.ID)
			}
		},
		OnCancel: h.dismissOverlay,
	})
	h.showCardOverlaySized(panel, 94, 136, 90)
	h.engine.RequestRender()
}

func (h *Host) handleDeskPromptActiveKey(e term.KeyEvent) bool {
	if !h.isDeskHost() || h.deskMode == nil {
		return false
	}
	key := e.String()
	switch key {
	case "ctrl+right", "alt+]":
		h.cycleDeskPage(1)
		return true
	case "ctrl+left", "alt+[":
		h.cycleDeskPage(-1)
		return true
	case "alt+0":
		if h.deskMode.activePage != chat.DeskTargetDesk {
			h.selectDeskPage(chat.DeskTargetDesk)
		}
		return true
	case "alt+n":
		h.jumpToNextAttention()
		return true
	}
	if len(key) == 5 && strings.HasPrefix(key, "alt+") && key[4] >= '1' && key[4] <= '9' {
		active := h.deskActiveOrder()
		idx := int(key[4] - '1')
		if idx < len(active) {
			h.selectDeskPage(active[idx])
			return true
		}
	}
	return false
}

func (h *Host) handleDeskGlobalKey(e term.KeyEvent) bool {
	if !h.isDeskHost() || h.deskMode == nil {
		return false
	}
	if h.handleDeskPromptActiveKey(e) {
		return true
	}
	dm := h.deskMode
	emptyComposer := h.view != nil && h.view.Composer != nil && h.view.Composer.Text() == "" && !h.view.Suggestions.Visible()
	switch e.String() {
	case "tab":
		if emptyComposer {
			h.cycleDeskPage(1)
			return true
		}
	case "alt+m":
		h.openDeskMemberPicker()
		return true
	case "ctrl+r":
		if emptyComposer && h.deskViewingMemberPage() {
			h.openDeskSessionMenuMode(dm.activePage, overlay.DeskMenuRename)
			return true
		}
	case "alt+f":
		if emptyComposer && h.deskViewingMemberPage() {
			h.handleDeskFocusCommand(dm.activePage)
			return true
		}
	case "esc":
		if emptyComposer && !h.streaming && h.deskViewingMemberPage() {
			h.selectDeskPage(chat.DeskTargetDesk)
			return true
		}
	}
	return false
}
