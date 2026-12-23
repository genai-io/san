package tui

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"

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
		items = append(items, chat.DeskBarMember{
			Name:        m.Name,
			Group:       m.Group,
			State:       m.State,
			LastOutcome: m.LastOutcome,
			Online:      m.Online(),
			Unread:      dm.unread[m.Name],
		})
	}
	dm.stateMu.Lock()
	dm.ordered = chat.OrderDeskBarMembers(items)
	dm.stateMu.Unlock()
	dm.animNeeded.Store(h.deskBarNeedsAnimation())

	h.view.DeskBar.Update(chat.DeskBarState{
		ActiveTarget: dm.activePage,
		DeskUnread:   dm.unread[chat.DeskTargetDesk],
		Members:      items,
	})
}

func (h *Host) deskAutonomyLabel() string {
	if !h.isDeskHost() || h.deskMode == nil || h.deskMode.autonomy == setting.DeskAutonomyManual {
		return ""
	}
	return string(h.deskMode.autonomy)
}

func (h *Host) selectDeskPage(target string) {
	dm := h.deskMode
	if dm == nil || h.view == nil {
		return
	}
	if target == chat.DeskTargetOverflow {
		h.openDeskMemberPicker()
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
		dm.savedDeskNodes = slices.Clone(h.view.Document.Children())
		dm.deskScrollTop = h.view.Transcript.ScrollTop()
		dm.deskPinned = h.view.Transcript.PinnedBottom()
	}
	if h.engine != nil {
		h.engine.ClearSelection()
	}

	dm.activePage = target
	dm.memberLoadGen++
	if target == chat.DeskTargetDesk {
		delete(dm.unread, chat.DeskTargetDesk)
		h.view.Composer.SetPromptTarget("")
		h.view.Document.Clear()
		h.view.Document.Append(dm.savedDeskNodes...)
		dm.savedDeskNodes = nil
		if dm.deskPinned {
			h.view.Transcript.ScrollToBottom()
		} else {
			h.view.Transcript.ScrollTo(dm.deskScrollTop)
		}
	} else {
		delete(dm.unread, target)
		h.view.Composer.SetPromptTarget(target)
		dm.memberCache = deskMemberViewCache{}
		h.loadMemberPage(target, true)
	}

	h.syncDeskBar()
	h.refreshStatus()
	if h.engine != nil {
		h.engine.RequestRender()
	}
}

func memberMetaHash(m desk.Member) string {
	return fmt.Sprintf("%s|%s|%s|%s|%s|%s|%s|%v",
		m.Name, m.Role, m.Mode, m.Model, m.Group, m.State, m.StatusText, m.Online())
}

func formatMemberPageHeader(m desk.Member) string {
	var meta []string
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
	if m.Online() && m.State == desk.Approval {
		header += "\nAwaiting approval · answer the card below or in its own terminal"
	}
	header += "\nDirect message → " + m.Name + "  ·  Alt+0 Desk  ·  Tab next"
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
	if m.SessionPath == "" {
		dm.memberCache = deskMemberViewCache{metaHash: metaHash}
		h.applyMemberPageRows(m, nil, nil, scrollToBottom)
		return
	}
	if !h.running {
		var cache deskMemberViewCache
		cache.metaHash = metaHash
		if st, err := os.Stat(m.SessionPath); err == nil {
			cache.path, cache.size, cache.modTime = m.SessionPath, st.Size(), st.ModTime()
		}
		_, rows, err := session.ReadDir(context.Background(), m.SessionPath)
		dm.memberCache = cache
		h.applyMemberPageRows(m, rows, err, scrollToBottom)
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
		_, rows, err := session.ReadDir(context.Background(), sessPath)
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
			cache.metaHash = memberMetaHash(cur)
			h.deskMode.memberCache = cache
			h.applyMemberPageRows(cur, rows, err, scrollToBottom)
			h.engine.RequestRender()
		})
	}()
}

func (h *Host) applyMemberPageRows(m desk.Member, rows []core.ChatMessage, readErr error, scrollToBottom bool) {
	pinned := scrollToBottom || h.view.Transcript.PinnedBottom()
	prevScroll := h.view.Transcript.ScrollTop()

	h.view.Document.Clear()
	h.view.Document.Append(chat.NewAnnotation(chat.AnnotationInfo, formatMemberPageHeader(m)))

	switch {
	case m.SessionPath == "":
		h.view.Document.Append(chat.NewAnnotation(chat.AnnotationInfo, "No persisted transcript yet (session is new or ephemeral)."))
	case readErr != nil:
		h.view.Document.Append(chat.NewAnnotation(chat.AnnotationWarning, fmt.Sprintf("Could not read transcript: %v", readErr)))
	case len(rows) == 0:
		h.view.Document.Append(chat.NewAnnotation(chat.AnnotationInfo, "Transcript is empty."))
	default:
		h.appendReadOnlyChatRows(rows)
	}

	if pinned {
		h.view.Transcript.ScrollToBottom()
	} else {
		h.view.Transcript.ScrollTo(prevScroll)
	}
}

func (h *Host) refreshActiveMemberPageIfChanged() {
	dm := h.deskMode
	if dm == nil || dm.activePage == chat.DeskTargetDesk {
		return
	}
	if h.engine != nil && h.engine.Selection() != "" {
		return
	}
	m, ok := dm.members[dm.activePage]
	if !ok {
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
	if !h.running {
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
	h.appendReplayedChatRows(rows, false)
}

func (h *Host) cycleDeskPage(delta int) {
	dm := h.deskMode
	if dm == nil {
		return
	}
	pages := make([]string, 0, len(dm.ordered)+1)
	pages = append(pages, chat.DeskTargetDesk)
	pages = append(pages, dm.ordered...)
	if len(pages) <= 1 {
		return
	}
	idx := slices.Index(pages, dm.activePage)
	if idx < 0 {
		idx = 0
	}
	next := (idx + delta + len(pages)) % len(pages)
	h.selectDeskPage(pages[next])
}

func (h *Host) openDeskMemberPicker() {
	dm := h.deskMode
	if dm == nil {
		return
	}
	rows := []overlay.ListRow{{
		ID:          chat.DeskTargetDesk,
		Name:        "◎ Desk",
		Meta:        "control room",
		Description: "Desk AI, broadcasts, and incoming reports",
	}}
	for _, name := range dm.ordered {
		m := dm.members[name]
		meta := "offline"
		if m.Online() {
			meta = string(m.State)
			if m.Group != "" {
				meta += " · group:" + m.Group
			}
		}
		rows = append(rows, overlay.ListRow{
			ID:          m.Name,
			Name:        m.Name,
			Meta:        meta,
			Description: m.Role,
		})
	}
	panel := overlay.NewListPanel(rows, overlay.ListPanelOptions{
		Glyph:          "◎",
		Title:          "Desk Sessions",
		Tagline:        "flip to any session or return to Desk",
		Searchable:     true,
		ShowInlineDesc: true,
		SearchHint:     "Filter sessions...",
		EmptyMessage:   "No connected sessions yet",
		Hints:          "↑/↓ navigate · Enter open · Esc close",
		OnAction: func(row overlay.ListRow, _ string) {
			h.dismissOverlay()
			h.selectDeskPage(row.ID)
		},
		OnCancel: h.dismissOverlay,
	})
	h.showStandardCard(panel)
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
		h.selectDeskPage(chat.DeskTargetDesk)
		return true
	}
	if len(key) == 5 && strings.HasPrefix(key, "alt+") && key[4] >= '1' && key[4] <= '9' {
		idx := int(key[4] - '1')
		if idx < len(h.deskMode.ordered) {
			h.selectDeskPage(h.deskMode.ordered[idx])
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
	switch e.String() {
	case "tab":
		if h.view.Composer.Text() == "" && !h.view.Suggestions.Visible() {
			h.cycleDeskPage(1)
			return true
		}
	case "alt+m":
		h.openDeskMemberPicker()
		return true
	}
	return false
}
