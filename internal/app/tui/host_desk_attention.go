package tui

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/app/tui/overlay"
	"github.com/genai-io/san/internal/desk"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/tui-go"
)

const (
	deskMaxEvents       = 64
	deskRecapTimeout    = 15 * time.Second
	deskSpotlightMaxLen = 220
)

type attentionKind int

const (
	attnApproval attentionKind = iota
	attnConflict
	attnFuse
	attnError
	attnWatch
	attnBroadcast
	attnReport
)

func (k attentionKind) isInterrupt() bool {
	return k <= attnError
}

func (k attentionKind) label() string {
	switch k {
	case attnApproval:
		return "APPROVAL"
	case attnConflict:
		return "CONFLICT"
	case attnFuse:
		return "PAUSED"
	case attnError:
		return "ERROR"
	case attnWatch:
		return "WATCH"
	case attnBroadcast:
		return "BROADCAST"
	case attnReport:
		return "REPORT"
	default:
		return "ATTENTION"
	}
}

type attentionItem struct {
	Key              string
	Kind             attentionKind
	Member           string
	Group            string
	TurnSeq          uint64
	CreatedAt        time.Time
	Title            string
	Detail           string
	RecapPending     bool
	RecapRequestedAt time.Time
	FallbackExcerpt  string
	Snoozed          bool
}

type deskEventEntry struct {
	At   time.Time
	Kind chat.AnnotationKind
	Text string
}

func (h *Host) recordDeskEvent(kind chat.AnnotationKind, text string, toast bool) {
	dm := h.deskMode
	if dm == nil {
		h.addAnnotation(kind, text)
		return
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	dm.events = append(dm.events, deskEventEntry{
		At:   time.Now(),
		Kind: kind,
		Text: text,
	})
	if len(dm.events) > deskMaxEvents {
		dm.events = dm.events[len(dm.events)-deskMaxEvents:]
	}
	if toast {
		first, _, _ := strings.Cut(text, "\n")
		h.showStatus(first)
	}
}

func (h *Host) canAutoFocusAttention() bool {
	dm := h.deskMode
	if dm == nil || dm.activePage != chat.DeskTargetDesk || dm.chatExpanded {
		return false
	}
	if h.view != nil && h.view.Composer != nil && h.view.Composer.Text() != "" {
		return false
	}
	if h.promptActive() || h.activeOverlay != nil {
		return false
	}
	if h.engine != nil && h.engine.Selection() != "" {
		return false
	}
	if dm.pinnedMember != "" {
		return false
	}
	return true
}

func (h *Host) sortAttentionLocked() {
	dm := h.deskMode
	if dm == nil {
		return
	}
	affinity := dm.lastHandledGroup
	slices.SortStableFunc(dm.attention, func(a, b *attentionItem) int {
		if a.Snoozed != b.Snoozed {
			if !a.Snoozed {
				return -1
			}
			return 1
		}
		if c := cmp.Compare(a.Kind, b.Kind); c != 0 {
			return c
		}
		if affinity != "" {
			aMatch := a.Group != "" && a.Group == affinity
			bMatch := b.Group != "" && b.Group == affinity
			if aMatch != bMatch {
				if aMatch {
					return -1
				}
				return 1
			}
		}
		if !a.CreatedAt.Equal(b.CreatedAt) {
			if a.CreatedAt.Before(b.CreatedAt) {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.Key, b.Key)
	})
}

func (h *Host) enqueueAttention(item *attentionItem) {
	dm := h.deskMode
	if dm == nil || item == nil || item.Key == "" {
		return
	}
	if item.CreatedAt.IsZero() {
		item.CreatedAt = time.Now()
	}
	if item.Member != "" && item.Group == "" {
		if m, ok := dm.members[item.Member]; ok {
			item.Group = m.Group
		}
	}
	if dm.snoozedKeys[item.Key] {
		item.Snoozed = true
	}
	for _, existing := range dm.attention {
		if existing.Key == item.Key {
			existing.Title = item.Title
			existing.Detail = item.Detail
			existing.Group = item.Group
			existing.Member = item.Member
			existing.TurnSeq = item.TurnSeq
			if item.RecapPending {
				existing.RecapPending = true
				if existing.RecapRequestedAt.IsZero() {
					existing.RecapRequestedAt = item.RecapRequestedAt
				}
			}
			h.sortAttentionLocked()
			return
		}
	}
	dm.attention = append(dm.attention, item)
	h.sortAttentionLocked()
	if !item.Snoozed && h.canAutoFocusAttention() {
		if cur := h.focusedAttentionItem(); cur == nil || item.Kind < cur.Kind {
			if item.Kind.isInterrupt() || cur == nil {
				dm.focusedAttentionKey = item.Key
				if item.Member != "" {
					dm.selectedBoardMember = item.Member
				}
			}
		}
	}
}

func (h *Host) removeAttentionByKey(key string) {
	dm := h.deskMode
	if dm == nil || key == "" {
		return
	}
	dm.attention = slices.DeleteFunc(dm.attention, func(it *attentionItem) bool { return it.Key == key })
	if dm.focusedAttentionKey == key {
		dm.focusedAttentionKey = ""
	}
}

func (h *Host) resolveAttentionForMember(member string, kinds ...attentionKind) {
	dm := h.deskMode
	if dm == nil || member == "" {
		return
	}
	dm.attention = slices.DeleteFunc(dm.attention, func(it *attentionItem) bool {
		if it.Member != member {
			return false
		}
		if len(kinds) == 0 {
			return true
		}
		return slices.Contains(kinds, it.Kind)
	})
	if dm.focusedAttentionKey != "" && h.findAttentionByKey(dm.focusedAttentionKey) == nil {
		dm.focusedAttentionKey = ""
	}
}

func (h *Host) findAttentionByKey(key string) *attentionItem {
	dm := h.deskMode
	if dm == nil || key == "" {
		return nil
	}
	for _, it := range dm.attention {
		if it.Key == key {
			return it
		}
	}
	return nil
}

func (h *Host) focusedAttentionItem() *attentionItem {
	dm := h.deskMode
	if dm == nil {
		return nil
	}
	if dm.focusedAttentionKey != "" {
		if it := h.findAttentionByKey(dm.focusedAttentionKey); it != nil && !it.Snoozed {
			return it
		}
		dm.focusedAttentionKey = ""
	}
	if dm.pinnedMember != "" {
		return nil
	}
	for _, it := range dm.attention {
		if !it.Snoozed && it.Kind.isInterrupt() {
			dm.focusedAttentionKey = it.Key
			return it
		}
	}
	return nil
}

func (h *Host) highestUnsnoozedAttention() *attentionItem {
	dm := h.deskMode
	if dm == nil {
		return nil
	}
	for _, it := range dm.attention {
		if !it.Snoozed {
			return it
		}
	}
	return nil
}

func (h *Host) unsnoozedAttentionCounts() (total, interrupts int) {
	dm := h.deskMode
	if dm == nil {
		return 0, 0
	}
	for _, it := range dm.attention {
		if it.Snoozed {
			continue
		}
		total++
		if it.Kind.isInterrupt() {
			interrupts++
		}
	}
	return total, interrupts
}

func (h *Host) backgroundApprovalsOnMemberPage() (firstMember string, count int) {
	dm := h.deskMode
	if dm == nil || !h.deskViewingMemberPage() {
		return "", 0
	}
	for _, name := range dm.ordered {
		m := dm.members[name]
		if !m.Online() || m.PendingApproval == nil || m.PendingApproval.ID == "" {
			continue
		}
		if dm.answeredApprovals[m.PendingApproval.ID] || m.Name == dm.activePage {
			continue
		}
		if firstMember == "" {
			firstMember = m.Name
		}
		count++
	}
	return firstMember, count
}

func (h *Host) memberHasSnoozedAttention(name string) bool {
	dm := h.deskMode
	if dm == nil || name == "" {
		return false
	}
	for _, it := range dm.attention {
		if it.Member == name && it.Snoozed {
			return true
		}
	}
	return false
}

func (h *Host) syncAttentionFromPoll(overlaps []desk.FileOverlap, now time.Time) {
	dm := h.deskMode
	if dm == nil {
		return
	}

	// 1. Reconcile approvals.
	activeApprovalKeys := map[string]bool{}
	for _, name := range dm.ordered {
		m := dm.members[name]
		if !m.Online() || m.PendingApproval == nil || m.PendingApproval.ID == "" || dm.answeredApprovals[m.PendingApproval.ID] {
			continue
		}
		key := "approval:" + m.PendingApproval.ID
		activeApprovalKeys[key] = true
		detail := m.PendingApproval.ToolName
		if m.PendingApproval.Command != "" {
			detail += ": " + m.PendingApproval.Command
		} else if m.PendingApproval.FilePath != "" {
			detail += ": " + m.PendingApproval.FilePath
		} else if m.PendingApproval.Description != "" {
			detail += ": " + m.PendingApproval.Description
		}
		h.enqueueAttention(&attentionItem{
			Key:       key,
			Kind:      attnApproval,
			Member:    m.Name,
			Group:     m.Group,
			TurnSeq:   m.TurnSeq,
			CreatedAt: now,
			Title:     fmt.Sprintf("%s awaiting approval", m.Name),
			Detail:    detail,
		})
	}
	dm.attention = slices.DeleteFunc(dm.attention, func(it *attentionItem) bool {
		if it.Kind == attnApproval && !activeApprovalKeys[it.Key] {
			delete(dm.snoozedKeys, it.Key)
			return true
		}
		return false
	})

	// 2. Reconcile file overlaps.
	activeConflictKeys := map[string]bool{}
	for _, ov := range overlaps {
		key := "conflict:" + ov.Path + "|" + strings.Join(ov.Members, ",")
		activeConflictKeys[key] = true
		primary := ""
		if len(ov.Members) > 0 {
			primary = ov.Members[0]
		}
		h.enqueueAttention(&attentionItem{
			Key:       key,
			Kind:      attnConflict,
			Member:    primary,
			CreatedAt: now,
			Title:     fmt.Sprintf("File overlap on %s", ov.Path),
			Detail:    fmt.Sprintf("Edited concurrently by %s", strings.Join(ov.Members, ", ")),
		})
	}
	dm.attention = slices.DeleteFunc(dm.attention, func(it *attentionItem) bool {
		if it.Kind == attnConflict && !activeConflictKeys[it.Key] {
			delete(dm.snoozedKeys, it.Key)
			return true
		}
		return false
	})

	// 3. Auto-resolve stale member errors & departed members; check recap arrival or fallback timeout.
	dm.attention = slices.DeleteFunc(dm.attention, func(it *attentionItem) bool {
		if it.Member == "" {
			return false
		}
		m, ok := dm.members[it.Member]
		if !ok {
			delete(dm.snoozedKeys, it.Key)
			return true
		}
		it.Group = m.Group
		if it.Kind == attnError {
			if m.State == desk.Working || (m.State == desk.Idle && m.LastOutcome == desk.OutcomeOK) || (it.TurnSeq > 0 && m.TurnSeq > it.TurnSeq) {
				delete(dm.snoozedKeys, it.Key)
				return true
			}
		}
		return false
	})

	for _, it := range dm.attention {
		if !it.RecapPending || it.Member == "" {
			continue
		}
		if rec := h.matchingMemberRecap(it.Member); rec != nil && (rec.Kind == "error" || rec.Kind == "manual" || rec.RootCause != "") {
			it.RecapPending = false
			continue
		}
		if !it.RecapRequestedAt.IsZero() && now.Sub(it.RecapRequestedAt) >= deskRecapTimeout {
			it.RecapPending = false
			if it.FallbackExcerpt == "" {
				h.loadAttentionFallbackExcerpt(it.Key, it.Member)
			}
		}
	}

	h.sortAttentionLocked()
	if dm.focusedAttentionKey != "" && h.findAttentionByKey(dm.focusedAttentionKey) == nil {
		dm.focusedAttentionKey = ""
	}
	if dm.focusedAttentionKey == "" && h.canAutoFocusAttention() {
		for _, it := range dm.attention {
			if !it.Snoozed && it.Kind.isInterrupt() {
				dm.focusedAttentionKey = it.Key
				if it.Member != "" {
					dm.selectedBoardMember = it.Member
				}
				break
			}
		}
	}
}

func (h *Host) matchingMemberRecap(name string) *desk.Recap {
	dm := h.deskMode
	if dm == nil || name == "" {
		return nil
	}
	rec := dm.recaps[name]
	if rec == nil || strings.TrimSpace(rec.Summary) == "" {
		return nil
	}
	m, ok := dm.members[name]
	if !ok {
		return nil
	}
	if m.TurnSeq > 0 && rec.TurnSeq > 0 && rec.TurnSeq != m.TurnSeq {
		return nil
	}
	return rec
}

func (h *Host) loadAttentionFallbackExcerpt(key, memberName string) {
	dm := h.deskMode
	if dm == nil {
		return
	}
	m, ok := dm.members[memberName]
	if !ok || m.SessionPath == "" {
		return
	}
	if !h.running {
		if tail, err := desk.InspectSessionTail(context.Background(), m.SessionPath, 1, 512); err == nil {
			if it := h.findAttentionByKey(key); it != nil {
				it.FallbackExcerpt = tail
			}
		}
		return
	}
	sessPath := m.SessionPath
	go func() {
		tail, err := desk.InspectSessionTail(context.Background(), sessPath, 1, 512)
		if err != nil || h.engine == nil {
			return
		}
		h.engine.Update(func() {
			if it := h.findAttentionByKey(key); it != nil {
				it.FallbackExcerpt = tail
				h.syncDeskBoard()
				h.engine.RequestRender()
			}
		})
	}()
}

func (h *Host) requestRecapForAttention(it *attentionItem, kind string) {
	dm := h.deskMode
	if dm == nil || it == nil || it.Member == "" {
		return
	}
	m, ok := dm.members[it.Member]
	if !ok || !m.Online() {
		h.loadAttentionFallbackExcerpt(it.Key, it.Member)
		return
	}
	if err := desk.SendRecapRequest(m.Name, kind, m.TurnSeq); err != nil {
		h.loadAttentionFallbackExcerpt(it.Key, it.Member)
		return
	}
	it.RecapPending = true
	it.RecapRequestedAt = time.Now()
}

func (h *Host) jumpToNextAttention() bool {
	dm := h.deskMode
	if dm == nil {
		return false
	}
	next := h.highestUnsnoozedAttention()
	if next == nil {
		h.showStatus("All clear · no pending attention items")
		return false
	}
	dm.pinnedMember = ""
	dm.focusedAttentionKey = next.Key
	if next.Member != "" {
		dm.selectedBoardMember = next.Member
	}
	if dm.activePage != chat.DeskTargetDesk {
		h.selectDeskPage(chat.DeskTargetDesk)
	}
	if dm.chatExpanded {
		h.setDeskChatExpanded(false)
	} else {
		h.syncDeskBoard()
		h.syncDeskBar()
		h.syncRemoteDeskApprovals()
		if h.engine != nil {
			h.engine.RequestRender()
		}
	}
	return true
}

func (h *Host) snoozeFocusedAttention() bool {
	dm := h.deskMode
	if dm == nil {
		return false
	}
	it := h.focusedAttentionItem()
	if it == nil {
		return false
	}
	it.Snoozed = true
	dm.snoozedKeys[it.Key] = true
	member := it.Member
	h.sortAttentionLocked()
	h.showStatus(fmt.Sprintf("Snoozed %s until its next turn", cmp.Or(member, it.Key)))
	h.advanceAfterAction(member)
	return true
}

func (h *Host) advanceAfterAction(handledMember string) {
	dm := h.deskMode
	if dm == nil {
		return
	}
	if handledMember != "" {
		if m, ok := dm.members[handledMember]; ok && m.Group != "" {
			dm.lastHandledGroup = m.Group
		}
	}
	dm.pinnedMember = ""
	if h.view != nil && h.view.Composer != nil && dm.activePage == chat.DeskTargetDesk {
		h.view.Composer.SetPromptTarget("")
	}
	h.sortAttentionLocked()
	dm.focusedAttentionKey = ""
	for _, it := range dm.attention {
		if !it.Snoozed && it.Kind.isInterrupt() {
			dm.focusedAttentionKey = it.Key
			if it.Member != "" {
				dm.selectedBoardMember = it.Member
			}
			break
		}
	}
	h.syncDeskBoard()
	h.syncDeskBar()
	h.syncRemoteDeskApprovals()
	h.refreshStatus()
	if h.engine != nil {
		h.engine.RequestRender()
	}
}

func (h *Host) applyFocusedSuggestedPrompt() bool {
	dm := h.deskMode
	if dm == nil {
		return false
	}
	it := h.focusedAttentionItem()
	if it == nil || it.Member == "" || it.Kind == attnApproval {
		return false
	}
	rec := h.matchingMemberRecap(it.Member)
	if rec == nil || strings.TrimSpace(rec.NextPrompt) == "" {
		return false
	}
	if _, err := desk.SendToWithOrigin(it.Member, desk.OriginUser, "", rec.NextPrompt); err != nil {
		h.recordDeskEvent(chat.AnnotationError, fmt.Sprintf("Failed to send suggested action to %s: %v", it.Member, err), true)
		return true
	}
	h.recordDeskEvent(chat.AnnotationInfo, fmt.Sprintf("Sent suggested fix to %s", it.Member), true)
	h.removeAttentionByKey(it.Key)
	h.advanceAfterAction(it.Member)
	return true
}

func (h *Host) handleAttentionMemberError(name string, m desk.Member) {
	dm := h.deskMode
	if dm == nil {
		return
	}
	key := fmt.Sprintf("error:%s:%d", cmp.Or(m.SessionID, name), m.TurnSeq)
	item := &attentionItem{
		Key:       key,
		Kind:      attnError,
		Member:    name,
		Group:     m.Group,
		TurnSeq:   m.TurnSeq,
		CreatedAt: time.Now(),
		Title:     fmt.Sprintf("%s finished with an error", name),
		Detail:    cmp.Or(m.StatusText, "last turn failed"),
	}
	switch dm.autonomy {
	case setting.DeskAutonomyManual:
		h.enqueueAttention(item)
		h.loadAttentionFallbackExcerpt(key, name)
	case setting.DeskAutonomyAssist:
		h.enqueueAttention(item)
		h.requestRecapForAttention(item, "error")
	case setting.DeskAutonomyAuto:
		dm.memberErrorStreak[name]++
		if dm.memberErrorStreak[name] > deskMaxMemberErrorStreak {
			if !dm.memberAutoMuted[name] {
				dm.memberAutoMuted[name] = true
				msg := fmt.Sprintf("Auto-wakeup paused for %s after %d consecutive errors", name, deskMaxMemberErrorStreak)
				h.recordDeskEvent(chat.AnnotationWarning, msg, true)
				h.enqueueAttention(&attentionItem{
					Key:       "fuse:" + name,
					Kind:      attnFuse,
					Member:    name,
					Group:     m.Group,
					TurnSeq:   m.TurnSeq,
					CreatedAt: time.Now(),
					Title:     msg,
					Detail:    "Inspect the session or reply to reset the error streak",
				})
				h.requestRecapForAttention(h.findAttentionByKey("fuse:"+name), "error")
			}
		} else {
			h.queueDeskWakeup(deskWakeEvent{
				display:     fmt.Sprintf("◉ Event · %s finished with an error", name),
				prompt:      fmt.Sprintf("<desk-event type=\"error\" member=%q>Session %s finished with an error. Inspect its recent transcript tail with DeskSession(action=\"inspect\") and briefly summarize the failure and recommended next step.</desk-event>", name, name),
				advisorOnly: false,
			})
		}
	}
}

func (h *Host) syncDeskBoard() {
	dm := h.deskMode
	if dm == nil || h.view == nil || h.view.DeskBoard == nil {
		return
	}
	now := time.Now()
	conflictMembers := map[string]bool{}
	for _, ov := range desk.FindFileOverlaps(mapsValues(dm.members)) {
		for _, n := range ov.Members {
			conflictMembers[n] = true
		}
	}
	sessions := make([]chat.DeskBoardSession, 0, len(dm.ordered))
	selectedValid := false
	selectedOnline := false
	firstOnline := ""
	activeCount := 0
	for _, name := range dm.ordered {
		m, ok := dm.members[name]
		if !ok {
			continue
		}
		online := m.Online()
		if online {
			activeCount++
			if firstOnline == "" {
				firstOnline = name
			}
		}
		if name == dm.selectedBoardMember {
			selectedValid = true
			selectedOnline = online
		}
		lastPrompt := m.LastPrompt
		recap := h.matchingMemberRecap(m.Name)
		if sent, ok := dm.lastSent[m.Name]; ok && sent.text != "" && (lastPrompt == "" || m.TurnSeq <= sent.turnSeq) {
			lastPrompt = sent.text
			recap = nil
		}
		sessions = append(sessions, chat.DeskBoardSession{
			Name:        m.Name,
			Role:        m.Role,
			Agent:       m.Agent,
			Transport:   m.Transport,
			Group:       m.Group,
			Mode:        m.Mode,
			Model:       m.Model,
			Cwd:         m.Cwd,
			Branch:      m.Branch,
			Hold:        m.Hold,
			EditedFiles: len(m.RecentFiles),
			HasConflict: conflictMembers[m.Name],
			State:       m.State,
			LastOutcome: m.LastOutcome,
			LastPrompt:  lastPrompt,
			StatusText:  m.StatusText,
			Online:      online,
			Unread:      dm.unread[m.Name],
			Snoozed:     h.memberHasSnoozedAttention(m.Name),
			StateSince:  m.StateSince,
			Live:        dm.lives[m.Name],
			Recap:       recap,
		})
	}
	if !selectedValid || (!selectedOnline && firstOnline != "" && dm.pinnedMember == "") {
		dm.selectedBoardMember = ""
		if firstOnline != "" {
			dm.selectedBoardMember = firstOnline
		} else if len(sessions) > 0 {
			dm.selectedBoardMember = sessions[0].Name
		}
	}

	var spotlight *chat.DeskBoardSpotlight
	if it := h.focusedAttentionItem(); it != nil && !(it.Kind == attnApproval && dm.activeApproval != nil) {
		severity := "info"
		switch it.Kind {
		case attnApproval, attnConflict:
			severity = "approval"
		case attnError, attnFuse:
			severity = "error"
		}
		var metaParts []string
		var canDiagnose bool
		if it.Member != "" {
			if m, ok := dm.members[it.Member]; ok {
				if m.Group != "" {
					metaParts = append(metaParts, m.Group)
				}
				if m.Mode != "" && !strings.EqualFold(m.Mode, "normal") {
					metaParts = append(metaParts, m.Mode)
				}
				if model := chat.CompactBoardModel(m.Model); model != "" {
					metaParts = append(metaParts, model)
				}
				canDiagnose = m.Online() && m.State == desk.Idle && m.Supports(desk.CapTranscript)
			}
		}
		sp := &chat.DeskBoardSpotlight{
			Kind:            it.Kind.label(),
			Severity:        severity,
			Member:          it.Member,
			Meta:            strings.Join(metaParts, " · "),
			Elapsed:         formatAttentionElapsed(it.CreatedAt, now),
			Title:           it.Title,
			Detail:          it.Detail,
			RecapLoading:    it.RecapPending,
			FallbackExcerpt: it.FallbackExcerpt,
			CanDiagnose:     canDiagnose,
		}
		if it.Kind != attnApproval {
			if rec := h.matchingMemberRecap(it.Member); rec != nil {
				sp.Summary = rec.Summary
				sp.RootCause = rec.RootCause
				sp.NextAction = rec.NextAction
				sp.HasSuggestedPrompt = strings.TrimSpace(rec.NextPrompt) != ""
			}
		}
		spotlight = sp
	}

	offlineExpanded := dm.offlineExpanded
	if !dm.offlineToggleSet {
		offlineExpanded = activeCount == 0
	}
	totalAttn, _ := h.unsnoozedAttentionCounts()
	h.view.DeskBoard.Update(chat.DeskBoardState{
		Spotlight:       spotlight,
		Sessions:        sessions,
		Selected:        dm.selectedBoardMember,
		Autonomy:        string(dm.autonomy),
		QueueCount:      totalAttn,
		OfflineExpanded: offlineExpanded,
		Now:             now,
	})
}

func formatAttentionElapsed(since, now time.Time) string {
	if since.IsZero() {
		return ""
	}
	d := now.Sub(since)
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds ago", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	default:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	}
}

func mapsValues(m map[string]desk.Member) []desk.Member {
	out := make([]desk.Member, 0, len(m))
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

func (h *Host) applyDeskInlineRename(oldName, newName, newRole string) error {
	dm := h.deskMode
	if dm == nil {
		return fmt.Errorf("desk unavailable")
	}
	newName = strings.TrimPrefix(strings.TrimSpace(newName), "@")
	newRole = strings.TrimSpace(newRole)
	if newName == oldName {
		newName = ""
	}
	curRole := ""
	if m, ok := dm.members[oldName]; ok {
		curRole = m.Role
	}
	if newRole == curRole {
		newRole = ""
	}
	patch := desk.ConfigurePatch{NewName: newName, Role: newRole}
	if patch == (desk.ConfigurePatch{}) {
		h.dismissOverlay()
		h.showStatus("No changes")
		return nil
	}
	online, err := desk.SendConfigure(oldName, patch)
	if err != nil {
		return err
	}
	h.dismissOverlay()
	if !online {
		h.applyLocalDeskMemberConfigure(oldName, patch)
		if newName != "" && dm.selectedBoardMember == oldName {
			dm.selectedBoardMember = newName
		}
		h.syncDeskBoard()
	}
	label := oldName
	if newName != "" {
		label = oldName + " → " + newName
	}
	if newRole != "" {
		label += " (" + newRole + ")"
	}
	if online {
		h.recordDeskEvent(chat.AnnotationInfo, "Renaming "+label+" (applies within 1s)", true)
	} else {
		h.recordDeskEvent(chat.AnnotationInfo, "Renamed "+label, true)
	}
	if h.engine != nil {
		h.engine.RequestRender()
	}
	return nil
}

func (h *Host) recordDeskSentPrompt(target, body string) {
	dm := h.deskMode
	if dm == nil || target == "" {
		return
	}
	clean := strings.Join(strings.Fields(strings.TrimSpace(body)), " ")
	if clean == "" {
		return
	}
	if dm.lastSent == nil {
		dm.lastSent = map[string]deskSentPrompt{}
	}
	clipped := clipRunes(clean, 100)
	dm.stateMu.Lock()
	var seq uint64
	if m, ok := dm.members[target]; ok {
		seq = m.TurnSeq
		m.LastPrompt = clipped
		dm.members[target] = m
	}
	dm.lastSent[target] = deskSentPrompt{text: clipped, turnSeq: seq}
	dm.stateMu.Unlock()
	h.syncDeskBoard()
}

func (h *Host) applyDeskInlineReply(target, body string) error {
	body = strings.TrimSpace(body)
	if body == "" {
		return fmt.Errorf("message cannot be empty")
	}
	m, err := desk.SendToWithOrigin(target, desk.OriginUser, "", body)
	if err != nil {
		return err
	}
	h.dismissOverlay()
	h.recordDeskSentPrompt(m.Name, body)
	tag := deskSendStatusTag(m)
	h.persistDeskAnnotation(chat.FormatDeskOutboundAnnotation(m.Name, body, tag))
	h.recordDeskEvent(chat.AnnotationInfo, fmt.Sprintf("Sent to %s", m.Name), true)
	h.resolveAttentionForMember(m.Name, attnError, attnReport)
	h.advanceAfterAction(m.Name)
	return nil
}

func (h *Host) openDeskSessionMenu(name string) {
	h.openDeskSessionMenuMode(name, overlay.DeskMenuActions)
}

func (h *Host) openDeskSessionMenuMode(name string, mode overlay.DeskMenuMode) {
	dm := h.deskMode
	if dm == nil || name == "" {
		return
	}
	m, ok := dm.members[name]
	if !ok {
		return
	}
	dm.selectedBoardMember = name
	h.syncDeskBoard()
	h.syncDeskBar()

	actions := []overlay.DeskMenuAction{
		{ID: "rename", Label: "Rename", Key: 'r', KeyHint: "r"},
		{ID: "drop", Label: "Drop", Key: 'd', KeyHint: "d", Warning: true},
	}
	if m.Online() {
		if m.State == desk.Working && m.Supports(desk.CapAbort) {
			actions = append(actions, overlay.DeskMenuAction{ID: "stop", Label: "Stop", Key: 's', KeyHint: "s", Warning: true})
		}
		if m.Supports(desk.CapRecap) {
			actions = append(actions, overlay.DeskMenuAction{ID: "diagnose", Label: "Recap", Key: 'i', KeyHint: "i"})
		}
	}

	tagline := ""
	glyph := "●"
	if !m.Online() {
		tagline = "offline"
		glyph = "◌"
	}
	role := m.Role
	if strings.EqualFold(role, "Untitled Session") {
		role = ""
	}
	menu := overlay.NewDeskSessionMenu(overlay.DeskSessionMenuOptions{
		Glyph:       glyph,
		Name:        m.Name,
		Role:        role,
		Tagline:     tagline,
		Actions:     actions,
		InitialMode: mode,
		OnAction: func(id string) {
			h.dismissOverlay()
			switch id {
			case "open":
				h.selectDeskPage(name)
			case "diagnose":
				if err := desk.SendRecapRequest(name, "manual", m.TurnSeq); err != nil {
					h.showStatus("Recap request failed: " + err.Error())
				} else {
					h.showStatus("Requested Worker Recap from " + name)
				}
			case "stop":
				h.handleDeskStopCommand(name)
			case "drop":
				h.handleDeskDropCommand(name)
			}
			if h.engine != nil {
				h.engine.RequestRender()
			}
		},
		OnRename: func(newName, newRole string) error {
			return h.applyDeskInlineRename(name, newName, newRole)
		},
		OnReply: func(msg string) error {
			return h.applyDeskInlineReply(name, msg)
		},
		OnCancel: h.dismissOverlay,
	})
	if h.view != nil && h.view.DeskBoard != nil && dm.activePage == chat.DeskTargetDesk {
		if x1, y1, x2, y2, ok := h.view.DeskBoard.CardRect(name); ok {
			cardW := x2 - x1
			popW := max(cardW, 38)
			if popW > 52 {
				popW = 52
			}
			offX := x1
			if termW := h.view.DeskBoard.LastWidth(); termW > 0 && offX+popW > termW-2 {
				offX = max(2, termW-popW-2)
			}
			scrollTop := 0
			vpH := 0
			if h.view.Transcript != nil {
				scrollTop = h.view.Transcript.ScrollTop()
				vpH = h.view.Transcript.ViewportHeight()
			}
			estMenuHeight := 6 + len(actions)
			switch mode {
			case overlay.DeskMenuRename:
				estMenuHeight = 11
			case overlay.DeskMenuReply:
				estMenuHeight = 8
			}
			belowY := 2 + y2 + 1 - scrollTop
			aboveY := 2 + y1 - scrollTop - estMenuHeight
			offY := belowY
			if vpH > 0 && belowY+estMenuHeight > 2+vpH {
				if aboveY >= 2 {
					offY = aboveY
				} else {
					offY = max(2, 2+vpH-estMenuHeight)
				}
			}
			if offY < 2 {
				offY = 2
			}
			h.showOverlay(menu, tui.OverlayOptions{
				Anchor:          tui.AnchorTopLeft,
				OffsetX:         offX,
				OffsetY:         offY,
				Width:           tui.Cells(popW),
				MinWidth:        36,
				MaxWidth:        52,
				MaxHeight:       tui.Percent(70),
				BackdropDim:     false,
				OnBackdropClick: h.dismissOverlay,
			})
			if h.engine != nil {
				h.engine.RequestRender()
			}
			return
		}
	}
	h.showCardOverlay(menu, 48, 52)
	if h.engine != nil {
		h.engine.RequestRender()
	}
}

func (h *Host) openBoardSession(name string) {
	dm := h.deskMode
	if dm == nil || name == "" {
		return
	}
	dm.selectedBoardMember = name
	h.selectDeskPage(name)
}

func (h *Host) handleBoardSpotlightAction(action chat.DeskBoardAction) {
	dm := h.deskMode
	if dm == nil {
		return
	}
	it := h.focusedAttentionItem()
	targetMember := dm.selectedBoardMember
	if it != nil && it.Member != "" {
		targetMember = it.Member
	}
	switch action {
	case chat.BoardActionApply:
		if !h.applyFocusedSuggestedPrompt() && targetMember != "" {
			h.selectDeskPage(targetMember)
		}
	case chat.BoardActionOpen:
		if targetMember != "" {
			h.selectDeskPage(targetMember)
		}
	case chat.BoardActionReply:
		if targetMember != "" {
			h.openDeskSessionMenuMode(targetMember, overlay.DeskMenuReply)
		}
	case chat.BoardActionDiagnose:
		if it != nil && it.Member != "" {
			h.requestRecapForAttention(it, "manual")
			h.syncDeskBoard()
			h.syncDeskBar()
			if h.engine != nil {
				h.engine.RequestRender()
			}
		} else if targetMember != "" {
			if m, ok := dm.members[targetMember]; ok && m.Online() && m.Supports(desk.CapRecap) {
				_ = desk.SendRecapRequest(m.Name, "manual", m.TurnSeq)
				h.showStatus("Requested Worker Recap from " + m.Name)
			}
		}
	case chat.BoardActionSnooze:
		h.snoozeFocusedAttention()
	case chat.BoardActionStop:
		if targetMember != "" {
			h.handleDeskStopCommand(targetMember)
		}
	case chat.BoardActionOpenOverflow:
		h.openDeskMemberPicker()
	case chat.BoardActionToggleOffline:
		cur := h.deskOfflineExpanded()
		dm.offlineExpanded = !cur
		dm.offlineToggleSet = true
		h.syncDeskBoard()
		if h.engine != nil {
			h.engine.RequestRender()
		}
	}
}

func (h *Host) deskOfflineExpanded() bool {
	dm := h.deskMode
	if dm == nil {
		return false
	}
	if dm.offlineToggleSet {
		return dm.offlineExpanded
	}
	for _, name := range dm.ordered {
		if m, ok := dm.members[name]; ok && m.Online() {
			return false
		}
	}
	return true
}

func (h *Host) moveBoardSelection(dx, dy int) bool {
	return h.moveBoardSelectionFiltered(dx, dy, false)
}

func (h *Host) moveBoardSelectionActive(delta int) bool {
	return h.moveBoardSelectionFiltered(delta, 0, true)
}

func (h *Host) moveBoardSelectionFiltered(dx, dy int, activeOnly bool) bool {
	dm := h.deskMode
	if dm == nil || dm.activePage != chat.DeskTargetDesk || dm.chatExpanded || len(dm.ordered) == 0 {
		return false
	}
	gridCols := 1
	if h.view != nil && h.view.DeskBoard != nil {
		gridCols = h.view.DeskBoard.Columns()
	}
	var active, offline []string
	for _, name := range dm.ordered {
		m, ok := dm.members[name]
		if !ok {
			continue
		}
		if m.Online() {
			active = append(active, name)
		} else if !activeOnly && h.deskOfflineExpanded() {
			offline = append(offline, name)
		}
	}
	if len(offline) > 0 {
		limit := gridCols * 2
		if len(active) == 0 {
			limit = gridCols * 3
		}
		if len(offline) > limit {
			offline = offline[:limit]
		}
	}
	visible := make([]string, 0, len(active)+len(offline))
	visible = append(visible, active...)
	visible = append(visible, offline...)
	if len(visible) == 0 {
		return false
	}
	if activeOnly && len(visible) == 1 && dm.selectedBoardMember == visible[0] {
		return false
	}
	idx := slices.Index(visible, dm.selectedBoardMember)
	if idx < 0 {
		idx = 0
	}
	rowStride := gridCols
	if idx < len(active) {
		rowStride = min(gridCols, len(active))
	} else if len(offline) > 0 {
		rowStride = min(gridCols, len(offline))
	}
	step := dx + dy*rowStride
	if step == 0 {
		return false
	}
	next := (idx + step + len(visible)) % len(visible)
	dm.selectedBoardMember = visible[next]
	dm.pinnedMember = dm.selectedBoardMember
	h.syncDeskBoard()
	h.syncDeskBar()
	if h.engine != nil {
		h.engine.RequestRender()
	}
	return true
}
