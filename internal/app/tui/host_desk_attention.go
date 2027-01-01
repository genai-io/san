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
	"github.com/genai-io/san/internal/auto"
	"github.com/genai-io/san/internal/desk"
	"github.com/genai-io/san/internal/setting"
)

const (
	deskMaxEvents    = 64
	deskRecapTimeout = 15 * time.Second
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

func attentionKindLabel(k attentionKind) string {
	switch k {
	case attnApproval:
		return "approval"
	case attnConflict:
		return "conflict"
	case attnFuse:
		return "fuse"
	case attnError:
		return "error"
	case attnWatch:
		return "watch"
	case attnBroadcast:
		return "broadcast"
	case attnReport:
		return "report"
	default:
		return ""
	}
}

func deskAlertSummary(item *attentionItem) string {
	if item == nil {
		return ""
	}
	title := strings.TrimSpace(item.Title)
	detail := strings.TrimSpace(item.Detail)
	member := strings.TrimPrefix(strings.TrimSpace(item.Member), "@")
	switch item.Kind {
	case attnConflict:
		if title != "" {
			lower := strings.ToLower(title)
			head := title
			if !strings.HasPrefix(lower, "file conflict") && !strings.HasPrefix(lower, "file overlap") {
				head = "File conflict: " + title
			}
			if detail != "" && detail != title {
				return head + " — " + detail
			}
			return head
		}
		if detail != "" {
			return "File conflict: " + detail
		}
		return "File conflict between worker sessions"
	case attnFuse:
		if title != "" {
			if strings.Contains(strings.ToLower(title), "paused") {
				return title
			}
			return "Desk autonomy paused: " + title
		}
		return "Desk autonomy paused by safety fuse"
	case attnError:
		msg := detail
		if msg == "" {
			msg = title
		}
		if member != "" && msg != "" {
			return fmt.Sprintf("Error on %s: %s", member, msg)
		}
		if member != "" {
			return "Worker " + member + " failed"
		}
		if msg != "" {
			return "Worker error: " + msg
		}
		return "A worker session failed"
	default:
		if title != "" {
			return title
		}
		return detail
	}
}

func (h *Host) deleteAttentionLocked(pred func(*attentionItem) bool) int {
	dm := h.deskMode
	if dm == nil {
		return 0
	}
	before := len(dm.attention)
	dm.attention = slices.DeleteFunc(dm.attention, func(it *attentionItem) bool {
		if !pred(it) {
			return false
		}
		if it != nil {
			delete(dm.spokenAlerts, it.Key)
		}
		return true
	})
	if dm.focusedAttentionKey != "" && h.findAttentionByKey(dm.focusedAttentionKey) == nil {
		dm.focusedAttentionKey = ""
	}
	return before - len(dm.attention)
}

func (h *Host) flushPendingDeskAlerts() {
	dm := h.deskMode
	if dm == nil || len(dm.pendingAlerts) == 0 {
		return
	}
	batch := dm.pendingAlerts
	dm.pendingAlerts = nil
	seen := make(map[string]bool, len(batch))
	unique := make([]*attentionItem, 0, len(batch))
	for _, it := range batch {
		if it == nil || it.Key == "" || seen[it.Key] {
			continue
		}
		seen[it.Key] = true
		unique = append(unique, it)
	}
	if len(unique) == 0 {
		return
	}
	slices.SortStableFunc(unique, func(a, b *attentionItem) int {
		if c := cmp.Compare(a.Kind, b.Kind); c != 0 {
			return c
		}
		if !a.CreatedAt.Equal(b.CreatedAt) {
			if a.CreatedAt.Before(b.CreatedAt) {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.Key, b.Key)
	})
	summary := deskAlertSummary(unique[0])
	if summary == "" {
		return
	}
	if len(unique) > 1 {
		summary = fmt.Sprintf("%s (+%d more)", summary, len(unique)-1)
	}
	h.maybeSpeakProactiveBrief(auto.BriefRequest{
		Kind:         auto.BriefDeskAlert,
		AlertSummary: summary,
	})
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

func (h *Host) sortAttentionLocked() {
	dm := h.deskMode
	if dm == nil {
		return
	}
	affinity := dm.lastHandledGroup
	slices.SortStableFunc(dm.attention, func(a, b *attentionItem) int {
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
	if item.Kind == attnConflict || item.Kind == attnFuse || item.Kind == attnError {
		if dm.spokenAlerts == nil {
			dm.spokenAlerts = map[string]bool{}
		}
		if !dm.spokenAlerts[item.Key] {
			dm.spokenAlerts[item.Key] = true
			if dm.hydrating {
				return
			}
			if dm.batchingAlerts {
				dm.pendingAlerts = append(dm.pendingAlerts, item)
				return
			}
			if summary := deskAlertSummary(item); summary != "" {
				h.maybeSpeakProactiveBrief(auto.BriefRequest{
					Kind:         auto.BriefDeskAlert,
					AlertSummary: summary,
				})
			}
		}
	}
}

func (h *Host) removeAttentionByKey(key string) {
	if key == "" {
		return
	}
	h.deleteAttentionLocked(func(it *attentionItem) bool { return it.Key == key })
}

func (h *Host) resolveAttentionForMember(member string, kinds ...attentionKind) {
	if member == "" {
		return
	}
	h.deleteAttentionLocked(func(it *attentionItem) bool {
		if it.Member != member {
			return false
		}
		return len(kinds) == 0 || slices.Contains(kinds, it.Kind)
	})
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

func (h *Host) clearDeskFuseAttention() {
	if h.deleteAttentionLocked(func(it *attentionItem) bool { return it.Kind == attnFuse }) > 0 {
		h.syncDeskLanding()
		h.syncDeskBar()
	}
}

func (h *Host) highestUnsnoozedAttention() *attentionItem {
	dm := h.deskMode
	if dm == nil || len(dm.attention) == 0 {
		return nil
	}
	return dm.attention[0]
}

func (h *Host) unsnoozedAttentionCounts() (total, interrupts int) {
	dm := h.deskMode
	if dm == nil {
		return 0, 0
	}
	for _, it := range dm.attention {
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
	h.deleteAttentionLocked(func(it *attentionItem) bool {
		return it.Kind == attnApproval && !activeApprovalKeys[it.Key]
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
	h.deleteAttentionLocked(func(it *attentionItem) bool {
		return it.Kind == attnConflict && !activeConflictKeys[it.Key]
	})

	// 3. Auto-resolve stale member errors & departed members; check recap arrival or timeout.
	h.deleteAttentionLocked(func(it *attentionItem) bool {
		if it.Member == "" {
			return false
		}
		m, ok := dm.members[it.Member]
		if !ok {
			return true
		}
		it.Group = m.Group
		if it.Kind == attnError {
			if m.State == desk.Working || (m.State == desk.Idle && m.LastOutcome == desk.OutcomeOK) || (it.TurnSeq > 0 && m.TurnSeq > it.TurnSeq) {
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
		}
	}

	h.sortAttentionLocked()
	if dm.focusedAttentionKey != "" && h.findAttentionByKey(dm.focusedAttentionKey) == nil {
		dm.focusedAttentionKey = ""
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

func (h *Host) requestRecapForAttention(it *attentionItem, kind string) {
	dm := h.deskMode
	if dm == nil || it == nil || it.Member == "" {
		return
	}
	m, ok := dm.members[it.Member]
	if !ok || !m.Online() {
		return
	}
	if err := desk.SendRecapRequest(m.Name, kind, m.TurnSeq); err != nil {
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
	if dm.focusedAttentionKey == next.Key && len(dm.attention) > 1 {
		next = dm.attention[1]
	} else if dm.focusedAttentionKey != "" && len(dm.attention) > 1 {
		for i, it := range dm.attention {
			if it.Key == dm.focusedAttentionKey {
				next = dm.attention[(i+1)%len(dm.attention)]
				break
			}
		}
	}
	dm.focusedAttentionKey = next.Key
	if next.Kind == attnApproval {
		if dm.activePage != chat.DeskTargetDesk && dm.activePage != next.Member {
			h.selectDeskPage(chat.DeskTargetDesk)
		}
		h.syncDeskBar()
		h.syncRemoteDeskApprovals()
		if h.engine != nil {
			h.engine.RequestRender()
		}
		return true
	}
	switch next.Kind {
	case attnReport, attnWatch, attnBroadcast, attnFuse:
		h.removeAttentionByKey(next.Key)
	}
	if next.Member != "" {
		if _, ok := dm.members[next.Member]; ok {
			h.selectDeskPage(next.Member)
			h.syncDeskLanding()
			h.syncDeskBar()
			return true
		}
	}
	if dm.activePage != chat.DeskTargetDesk {
		h.selectDeskPage(chat.DeskTargetDesk)
	}
	if next.Title != "" {
		h.showStatus(next.Title)
	}
	h.syncDeskLanding()
	h.syncDeskBar()
	if h.engine != nil {
		h.engine.RequestRender()
	}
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
	if h.view != nil && h.view.Composer != nil && dm.activePage == chat.DeskTargetDesk {
		h.view.Composer.SetPromptTarget("")
	}
	h.sortAttentionLocked()
	dm.focusedAttentionKey = ""
	for _, it := range dm.attention {
		if it.Kind.isInterrupt() {
			dm.focusedAttentionKey = it.Key
			break
		}
	}
	h.syncDeskLanding()
	h.syncDeskBar()
	h.syncRemoteDeskApprovals()
	h.refreshStatus()
	if h.engine != nil {
		h.engine.RequestRender()
	}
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
	case setting.DeskAutonomyAssist:
		h.enqueueAttention(item)
		h.requestRecapForAttention(item, "error")
		h.queueDeskWakeup(deskWakeEvent{
			display:     fmt.Sprintf("◉ Event · %s finished with an error", name),
			prompt:      fmt.Sprintf("<desk-event type=\"error\" member=%q>Session %s finished with an error. Call SessionInspect(name=%q) to inspect the failure, summarize the root cause briefly, and use AskUserQuestion if there are clear recovery options for the user to pick. Write tools remain disabled for this entire assist turn even after AskUserQuestion returns—confirm the chosen plan concisely instead of calling them.</desk-event>", name, name, name),
			advisorOnly: true,
		})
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
				prompt:      fmt.Sprintf("<desk-event type=\"error\" member=%q>Session %s finished with an error. Call SessionInspect(name=%q) to inspect its transcript tail. If the fix is unambiguous and safe, send a targeted follow-up via SessionSend; if recovery involves a user choice or trade-off, ask via AskUserQuestion.</desk-event>", name, name, name),
				advisorOnly: false,
			})
		}
	}
}

func (h *Host) syncDeskLanding() {
	dm := h.deskMode
	if dm == nil || h.view == nil || h.view.DeskLanding == nil {
		return
	}
	activeCount, offlineCount := 0, 0
	for _, name := range dm.ordered {
		m, ok := dm.members[name]
		if !ok {
			continue
		}
		if m.Online() {
			activeCount++
		} else {
			offlineCount++
		}
	}
	totalAttn, _ := h.unsnoozedAttentionCounts()
	h.view.DeskLanding.Update(chat.DeskLandingState{
		Autonomy:     string(dm.autonomy),
		ActiveCount:  activeCount,
		OfflineCount: offlineCount,
		PendingCount: totalAttn,
	})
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
	canonical, online, isTerm, err := h.configureDeskMember(oldName, patch)
	if err != nil {
		return err
	}
	h.dismissOverlay()
	if !online || isTerm {
		h.applyLocalDeskMemberConfigure(canonical, patch)
		h.syncDeskLanding()
	}
	label := canonical
	if newName != "" {
		label = canonical + " → " + newName
	}
	if newRole != "" {
		label += " (" + newRole + ")"
	}
	if online && !isTerm {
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
	h.syncDeskLanding()
}

func (h *Host) applyDeskInlineReply(target, body string) error {
	body = strings.TrimSpace(body)
	if body == "" {
		return fmt.Errorf("message cannot be empty")
	}
	if cur, ok := h.findDeskMember(target); ok && cur.IsTerminal() && h.isRunning() {
		h.dismissOverlay()
		h.runDeskAsync(func() func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			m, _, err := h.sendToDeskMember(ctx, target, desk.OriginUser, "", body, false)
			cancel()
			return func() {
				if err != nil {
					h.recordDeskEvent(chat.AnnotationError, fmt.Sprintf("Send to %s failed: %v", target, err), true)
					return
				}
				h.recordDeskSentPrompt(m.Name, body)
				tag := deskSendStatusTag(m)
				h.persistDeskAnnotation(chat.FormatDeskOutboundAnnotation(m.Name, body, tag))
				h.recordDeskEvent(chat.AnnotationInfo, fmt.Sprintf("Sent to %s", m.Name), true)
				h.resolveAttentionForMember(m.Name, attnError, attnReport)
				h.advanceAfterAction(m.Name)
			}
		})
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	m, _, err := h.sendToDeskMember(ctx, target, desk.OriginUser, "", body, false)
	cancel()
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
	h.syncDeskBar()

	dropLabel := "Drop"
	if m.IsTerminal() {
		dropLabel = "Detach"
	}
	actions := []overlay.DeskMenuAction{
		{ID: "rename", Label: "Rename", Key: 'r', KeyHint: "r"},
		{ID: "drop", Label: dropLabel, Key: 'd', KeyHint: "d", Warning: true},
	}
	if m.Terminal != nil {
		actions = append([]overlay.DeskMenuAction{{ID: "focus", Label: "Focus in " + m.Terminal.Backend, Key: 'f', KeyHint: "f"}}, actions...)
	}
	if m.Online() {
		if m.IsTerminal() {
			actions = append(actions, overlay.DeskMenuAction{ID: "stop", Label: "Stop (Ctrl+C)", Key: 's', KeyHint: "s", Warning: true})
		} else {
			if m.State == desk.Working {
				actions = append(actions, overlay.DeskMenuAction{ID: "stop", Label: "Stop", Key: 's', KeyHint: "s", Warning: true})
			}
			actions = append(actions, overlay.DeskMenuAction{ID: "diagnose", Label: "Recap", Key: 'i', KeyHint: "i"})
		}
	}

	tagline := m.Badge()
	glyph := "●"
	if !m.Online() {
		if tagline != "" {
			tagline += " · offline"
		} else {
			tagline = "offline"
		}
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
			case "focus":
				h.handleDeskFocusCommand(name)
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
	h.showCardOverlay(menu, 48, 52)
	if h.engine != nil {
		h.engine.RequestRender()
	}
}
