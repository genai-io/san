package tui

import (
	"fmt"
	"strings"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/desk"
	"github.com/genai-io/san/internal/group"
	"github.com/genai-io/san/internal/setting"
)

func (h *Host) persistDeskAnnotation(text string) {
	if !h.isDeskHost() {
		return
	}
	h.persistAnnotation(text)
}

func deskSendStatusTag(m desk.Member) string {
	if !m.Online() {
		return "queued · offline"
	}
	if m.Hold {
		return "queued · hold"
	}
	return ""
}

func (h *Host) handleDeskDirectSubmission(text string) bool {
	dm := h.deskMode
	if !h.isDeskHost() || dm == nil {
		return false
	}
	if strings.HasPrefix(text, "/") {
		return false
	}

	if h.deskViewingMemberPage() {
		target := dm.activePage
		m, err := desk.SendToWithOrigin(target, desk.OriginUser, "", text)
		if err != nil {
			h.view.Document.Append(chat.NewAnnotation(chat.AnnotationError, fmt.Sprintf("Send to %s failed: %v", target, err)))
			return true
		}
		h.recordDeskSentPrompt(m.Name, text)
		out := chat.NewDeskOutbound(m.Name, text, deskSendStatusTag(m))
		h.view.Document.Append(out)
		dm.memberCache.pendingOutbound = append(dm.memberCache.pendingOutbound, out)
		if h.view.Transcript.PinnedBottom() {
			h.view.Transcript.ScrollToBottom()
		}
		if h.engine != nil {
			h.engine.RequestRender()
		}
		return true
	}

	if dm.activePage == chat.DeskTargetDesk && dm.replyTarget != "" {
		target := dm.replyTarget
		m, err := desk.SendToWithOrigin(target, desk.OriginUser, "", text)
		if err != nil {
			h.recordDeskEvent(chat.AnnotationError, fmt.Sprintf("Send to %s failed: %v", target, err), true)
			return true
		}
		tag := deskSendStatusTag(m)
		h.persistDeskAnnotation(chat.FormatDeskOutboundAnnotation(m.Name, text, tag))
		h.recordDeskEvent(chat.AnnotationInfo, fmt.Sprintf("Sent to %s", m.Name), true)
		h.resolveAttentionForMember(m.Name, attnError, attnReport)
		h.advanceAfterAction(m.Name)
		return true
	}

	if strings.HasPrefix(text, "@") {
		head, body, ok := strings.Cut(text[1:], " ")
		body = strings.TrimSpace(body)
		if !ok || body == "" {
			return false
		}
		if strings.EqualFold(head, "all") {
			h.runDeskBroadcast(body, false)
			return true
		}
		if _, exists := dm.members[head]; exists {
			m, err := desk.SendToWithOrigin(head, desk.OriginUser, "", body)
			if err != nil {
				h.recordDeskEvent(chat.AnnotationError, fmt.Sprintf("Send to %s failed: %v", head, err), true)
				return true
			}
			h.recordDeskSentPrompt(m.Name, body)
			tag := deskSendStatusTag(m)
			if !dm.chatExpanded {
				h.recordDeskEvent(chat.AnnotationInfo, fmt.Sprintf("Sent to %s", m.Name), true)
			} else {
				h.appendDocumentNode(chat.NewDeskOutbound(m.Name, body, tag))
			}
			h.persistDeskAnnotation(chat.FormatDeskOutboundAnnotation(m.Name, body, tag))
			if h.engine != nil {
				h.engine.RequestRender()
			}
			return true
		}
	}

	if dm.activePage == chat.DeskTargetDesk {
		dm.chatPreview = clipRunes(strings.Join(strings.Fields(text), " "), 64)
		h.setDeskChatExpanded(true)
	}
	return false
}

func broadcastOnlineRecipients(res desk.BroadcastResult) []string {
	out := make([]string, 0, len(res.Delivered)+len(res.Awaiting)+len(res.Held))
	out = append(out, res.Delivered...)
	out = append(out, res.Awaiting...)
	out = append(out, res.Held...)
	return out
}

func (h *Host) runDeskBroadcast(body string, requireReply bool) {
	body = strings.TrimSpace(body)
	if body == "" {
		h.addAnnotation(chat.AnnotationInfo, "Usage: /all <message> (FYI) or /all? <message> (request report)")
		return
	}
	res, err := desk.Broadcast(desk.BroadcastOptions{
		Origin:       desk.OriginUser,
		Content:      body,
		RequireReply: requireReply,
	})
	if err != nil {
		h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Broadcast failed: %v", err))
		return
	}
	if requireReply {
		if recipients := broadcastOnlineRecipients(res); len(recipients) > 0 {
			h.registerBroadcastTracker(res.BroadcastID, recipients)
		}
	}
	if h.deskMode != nil && !h.deskMode.chatExpanded {
		h.recordDeskEvent(chat.AnnotationInfo, desk.FormatBroadcastResult(res), true)
	} else {
		h.addAnnotation(chat.AnnotationInfo, desk.FormatBroadcastResult(res))
	}
}

func (h *Host) handleDeskLinkCommand(rawArgs string) {
	if !h.isDeskHost() {
		h.addAnnotation(chat.AnnotationWarning, "/link is only available inside san desk.")
		return
	}
	fields := strings.Fields(rawArgs)
	var move bool
	var pos []string
	for _, f := range fields {
		if f == "--move" {
			move = true
			continue
		}
		pos = append(pos, strings.TrimPrefix(f, "@"))
	}
	if len(pos) < 2 {
		h.addAnnotation(chat.AnnotationInfo, "Usage: /link <group> <member1> [member2...] [--move]")
		return
	}
	grpName := pos[0]
	var sent, errs []string
	for _, member := range pos[1:] {
		if _, err := desk.SendGroupControl(member, desk.ActionGroupJoin, grpName, move); err != nil {
			errs = append(errs, fmt.Sprintf("%s (%v)", member, err))
		} else {
			sent = append(sent, member)
		}
	}
	var parts []string
	if len(sent) > 0 {
		parts = append(parts, fmt.Sprintf("Linked %s into group %s", strings.Join(sent, ", "), grpName))
	}
	if len(errs) > 0 {
		parts = append(parts, "Errors: "+strings.Join(errs, "; "))
	}
	h.addAnnotation(chat.AnnotationInfo, strings.Join(parts, "\n"))
}

func (h *Host) handleDeskUnlinkCommand(rawArgs string) {
	if !h.isDeskHost() || h.deskMode == nil {
		h.addAnnotation(chat.AnnotationWarning, "/unlink is only available inside san desk.")
		return
	}
	fields := strings.Fields(rawArgs)
	if len(fields) == 0 {
		h.addAnnotation(chat.AnnotationInfo, "Usage: /unlink <group> [member1 member2...]")
		return
	}
	grpName := fields[0]
	if len(fields) >= 2 {
		var okList, errs []string
		for _, raw := range fields[1:] {
			member := strings.TrimPrefix(raw, "@")
			if m, ok := h.deskMode.members[member]; ok && !m.Online() {
				if err := group.RemoveMember(grpName, member); err != nil {
					errs = append(errs, fmt.Sprintf("%s (%v)", member, err))
					continue
				}
				_ = desk.ClearOfflineGroup(member, grpName)
				m.Group = ""
				h.deskMode.members[member] = m
				okList = append(okList, member+" (offline)")
				continue
			}
			if _, err := desk.SendGroupControl(member, desk.ActionGroupLeave, grpName, false); err != nil {
				errs = append(errs, fmt.Sprintf("%s (%v)", member, err))
			} else {
				okList = append(okList, member)
			}
		}
		h.syncDeskBar()
		var parts []string
		if len(okList) > 0 {
			parts = append(parts, fmt.Sprintf("Unlinked %s from group %s", strings.Join(okList, ", "), grpName))
		}
		if len(errs) > 0 {
			parts = append(parts, "Errors: "+strings.Join(errs, "; "))
		}
		h.addAnnotation(chat.AnnotationInfo, strings.Join(parts, "\n"))
		return
	}
	for _, gm := range group.Members(grpName) {
		if m, ok := h.deskMode.members[gm.Name]; ok {
			if gm.Online() {
				_, _ = desk.SendGroupControl(gm.Name, desk.ActionGroupLeave, grpName, false)
			} else {
				_ = desk.ClearOfflineGroup(gm.Name, grpName)
				m.Group = ""
				h.deskMode.members[gm.Name] = m
			}
		}
	}
	if err := group.Disband(grpName); err != nil {
		h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Disband group %s failed: %v", grpName, err))
		return
	}
	h.syncDeskBar()
	h.addAnnotation(chat.AnnotationInfo, fmt.Sprintf("Disbanded group %s", grpName))
}

func (h *Host) handleDeskRenameCommand(rawArgs string) {
	dm := h.deskMode
	if dm == nil {
		return
	}
	head, role, _ := strings.Cut(rawArgs, "--role")
	role = strings.Trim(strings.TrimSpace(role), `"'`)
	fields := strings.Fields(head)
	var oldName, newName string
	switch {
	case len(fields) == 0 && role != "" && h.deskViewingMemberPage():
		oldName = dm.activePage
	case len(fields) == 1 && h.deskViewingMemberPage():
		oldName = dm.activePage
		newName = strings.TrimPrefix(fields[0], "@")
	case len(fields) == 1 && role != "":
		oldName = strings.TrimPrefix(fields[0], "@")
	case len(fields) >= 2:
		oldName = strings.TrimPrefix(fields[0], "@")
		newName = strings.TrimPrefix(fields[1], "@")
	default:
		h.addAnnotation(chat.AnnotationInfo, "Usage: /name <old> <new> [--role TEXT] (or /name <new> [--role TEXT] while viewing a session page)")
		return
	}
	patch := desk.ConfigurePatch{NewName: newName, Role: role}
	online, err := desk.SendConfigure(oldName, patch)
	if err != nil {
		h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Update failed: %v", err))
		return
	}
	var desc []string
	if newName != "" {
		desc = append(desc, fmt.Sprintf("%s → %s", oldName, newName))
	} else {
		desc = append(desc, oldName)
	}
	if role != "" {
		desc = append(desc, "role: "+role)
	}
	if online {
		h.addAnnotation(chat.AnnotationInfo, fmt.Sprintf("Requested update: %s (takes effect within 1s)", strings.Join(desc, " · ")))
	} else {
		h.applyLocalDeskMemberConfigure(oldName, patch)
		h.addAnnotation(chat.AnnotationInfo, fmt.Sprintf("Updated offline session: %s", strings.Join(desc, " · ")))
	}
}

func (h *Host) applyLocalDeskMemberConfigure(oldName string, patch desk.ConfigurePatch) {
	dm := h.deskMode
	if dm == nil {
		return
	}
	m, ok := dm.members[oldName]
	if !ok {
		return
	}
	if patch.Role != "" {
		m.Role = patch.Role
	}
	if patch.NewName != "" && patch.NewName != oldName {
		dm.stateMu.Lock()
		delete(dm.members, oldName)
		m.Name = patch.NewName
		dm.members[m.Name] = m
		dm.stateMu.Unlock()
		h.renameDeskWatches(map[string]string{oldName: patch.NewName})
		if dm.activePage == oldName {
			dm.activePage = patch.NewName
			h.view.Composer.SetPromptTarget(patch.NewName)
		}
	} else {
		dm.stateMu.Lock()
		dm.members[m.Name] = m
		dm.stateMu.Unlock()
	}
	if dm.activePage == m.Name {
		dm.memberCache = deskMemberViewCache{}
		h.loadMemberPage(m.Name, false)
	}
	h.syncDeskBar()
}

func (h *Host) removeDeskMembersLocally(names []string) {
	dm := h.deskMode
	if dm == nil {
		return
	}
	dm.stateMu.Lock()
	for _, n := range names {
		delete(dm.members, n)
	}
	dm.stateMu.Unlock()
	for _, n := range names {
		delete(dm.unread, n)
		delete(dm.approvalSince, n)
		delete(dm.approvalAlerted, n)
		delete(dm.errorAlerted, n)
		delete(dm.memberErrorStreak, n)
		delete(dm.memberAutoMuted, n)
		if dm.activePage == n {
			h.selectDeskPage(chat.DeskTargetDesk)
		}
		h.resolveAttentionForMember(n)
	}
	h.pruneDeskWatchesForMissing(dm.members)
	h.syncDeskBar()
	h.refreshStatus()
	h.syncRemoteDeskApprovals()
	if h.engine != nil {
		h.engine.RequestRender()
	}
}

func (h *Host) handleDeskDropCommand(rawArgs string) {
	if !h.isDeskHost() || h.deskMode == nil {
		h.addAnnotation(chat.AnnotationWarning, "/drop is only available inside san desk.")
		return
	}
	fields := strings.Fields(rawArgs)
	if len(fields) == 0 {
		if h.deskViewingMemberPage() {
			fields = []string{h.deskMode.activePage}
		} else {
			h.addAnnotation(chat.AnnotationInfo, "Usage: /drop <member1> [member2...] or /drop --keep <keep1> [keep2...]")
			return
		}
	}
	var targets []string
	if fields[0] == "--keep" {
		keep := map[string]bool{}
		for _, f := range fields[1:] {
			keep[strings.TrimPrefix(f, "@")] = true
		}
		if len(keep) == 0 {
			h.addAnnotation(chat.AnnotationInfo, "Usage: /drop --keep <member1> [member2...]")
			return
		}
		matchedKeep := 0
		for _, m := range desk.Members() {
			if keep[m.Name] {
				matchedKeep++
			} else {
				targets = append(targets, m.Name)
			}
		}
		if matchedKeep == 0 {
			h.addAnnotation(chat.AnnotationWarning, "None of the --keep names match current Desk sessions; aborting drop.")
			return
		}
		if len(targets) == 0 {
			h.addAnnotation(chat.AnnotationInfo, "No other sessions to remove.")
			return
		}
	} else {
		for _, f := range fields {
			targets = append(targets, strings.TrimPrefix(f, "@"))
		}
	}

	var removed, errs []string
	for _, name := range targets {
		if err := desk.RemoveMember(name); err != nil {
			errs = append(errs, fmt.Sprintf("%s (%v)", name, err))
		} else {
			removed = append(removed, name)
		}
	}
	if len(removed) > 0 {
		h.removeDeskMembersLocally(removed)
	}
	var parts []string
	if len(removed) > 0 {
		parts = append(parts, "Removed from Desk: "+strings.Join(removed, ", "))
	}
	if len(errs) > 0 {
		parts = append(parts, "Errors: "+strings.Join(errs, "; "))
	}
	h.addAnnotation(chat.AnnotationInfo, strings.Join(parts, "\n"))
}

func (h *Host) handleDeskBriefCommand() {
	members := desk.Members()
	if len(members) == 0 {
		h.addAnnotation(chat.AnnotationInfo, "Desk is empty. Start `san` in any terminal or run `/desk` inside an existing session.")
		return
	}
	var b strings.Builder
	b.WriteString(fmt.Sprintf("Desk overview (%d sessions):\n", len(members)))
	for _, m := range members {
		b.WriteString("  " + desk.MemberSummaryLine(m) + "\n")
	}
	if h.deskMode != nil {
		b.WriteString(fmt.Sprintf("Autonomy: %s\n", h.deskMode.autonomy))
		h.deskMode.watchMu.Lock()
		nWatches := len(h.deskMode.watches)
		h.deskMode.watchMu.Unlock()
		if nWatches > 0 {
			b.WriteString(fmt.Sprintf("Active watches: %d\n", nWatches))
		}
	}
	if overlaps := desk.FindFileOverlaps(members); len(overlaps) > 0 {
		b.WriteString("File overlaps:\n")
		for _, ov := range overlaps {
			b.WriteString(fmt.Sprintf("  ! %s (%s)\n", ov.Path, strings.Join(ov.Members, ", ")))
		}
	}
	h.addAnnotation(chat.AnnotationInfo, strings.TrimSpace(b.String()))
}

func (h *Host) handleDeskStopCommand(rawArgs string) {
	dm := h.deskMode
	if dm == nil || !h.isDeskHost() {
		h.addAnnotation(chat.AnnotationWarning, "/stop is only available inside san desk.")
		return
	}
	fields := strings.Fields(rawArgs)
	var targets []string
	for _, f := range fields {
		if n := strings.TrimPrefix(strings.TrimSpace(f), "@"); n != "" {
			targets = append(targets, n)
		}
	}
	if len(targets) == 0 && h.deskViewingMemberPage() {
		targets = []string{dm.activePage}
	}
	if len(targets) == 0 {
		h.addAnnotation(chat.AnnotationInfo, "Usage: /stop <member1> [member2...] (or /stop while viewing a session page)")
		return
	}
	var stopped, errs []string
	for _, name := range targets {
		if _, err := desk.SendAbort(name); err != nil {
			errs = append(errs, fmt.Sprintf("%s (%v)", name, err))
		} else {
			stopped = append(stopped, name)
		}
	}
	var parts []string
	if len(stopped) > 0 {
		parts = append(parts, "Sent interrupt to: "+strings.Join(stopped, ", "))
	}
	if len(errs) > 0 {
		parts = append(parts, "Errors: "+strings.Join(errs, "; "))
	}
	h.addAnnotation(chat.AnnotationInfo, strings.Join(parts, "\n"))
}

func (h *Host) handleDeskAutonomyCommand(rawArgs string) {
	dm := h.deskMode
	if dm == nil || !h.isDeskHost() {
		h.addAnnotation(chat.AnnotationWarning, "/autonomy is only available inside san desk.")
		return
	}
	arg := strings.TrimSpace(rawArgs)
	if arg == "" {
		h.addAnnotation(chat.AnnotationInfo, fmt.Sprintf("Desk event autonomy: %s (manual = no background wakeups · assist = read-only diagnosis/summary · auto = active Desk coordination; separate from Auto model routing and session Autopilot)\nUsage: /autonomy manual|assist|auto", dm.autonomy))
		return
	}
	next, ok := setting.ParseDeskAutonomy(arg)
	if !ok {
		h.addAnnotation(chat.AnnotationWarning, fmt.Sprintf("Unknown autonomy mode %q (want manual, assist, or auto)", arg))
		return
	}
	h.setDeskAutonomy(next)
	h.recordDeskEvent(chat.AnnotationInfo, fmt.Sprintf("Desk autonomy · %s", next), false)
}

func (h *Host) setDeskAutonomy(next setting.DeskAutonomy) {
	dm := h.deskMode
	if dm == nil || !h.isDeskHost() {
		return
	}
	h.modeHint = false
	dm.stateMu.Lock()
	dm.autonomy = next
	dm.stateMu.Unlock()
	dm.autoWakeTimes = nil
	dm.autoPauseNotified = false
	clear(dm.memberErrorStreak)
	clear(dm.memberAutoMuted)
	switch next {
	case setting.DeskAutonomyManual:
		var kept []deskWakeEvent
		for _, ev := range dm.wakeQueue {
			if ev.fromWatch {
				ev.advisorOnly = true
				kept = append(kept, ev)
			}
		}
		dm.wakeQueue = kept
	case setting.DeskAutonomyAssist:
		for i := range dm.wakeQueue {
			dm.wakeQueue[i].advisorOnly = true
		}
	case setting.DeskAutonomyAuto:
		dm.autoTurnAdvisor.Store(false)
	}
	h.syncDeskBoard()
	h.refreshStatus()
	if h.engine != nil {
		h.engine.RequestRender()
	}
}

func (h *Host) deskAtSuggestions(text string) ([]chat.CommandSuggestion, bool) {
	if !h.isDeskHost() || h.deskMode == nil || h.deskViewingMemberPage() {
		return nil, false
	}
	if !strings.HasPrefix(text, "@") || strings.Contains(text, " ") {
		return nil, false
	}
	query := strings.ToLower(strings.TrimPrefix(text, "@"))
	var out []chat.CommandSuggestion
	if strings.HasPrefix("all", query) {
		out = append(out, chat.CommandSuggestion{
			Name:        "@all",
			Description: "broadcast FYI to all online sessions (no reply storm)",
		})
	}
	for _, name := range h.deskMode.ordered {
		if strings.HasPrefix(strings.ToLower(name), query) {
			m := h.deskMode.members[name]
			desc := m.Role
			if !m.Online() {
				desc = "offline · " + desc
			}
			out = append(out, chat.CommandSuggestion{
				Name:        "@" + name,
				Description: desc,
			})
		}
	}
	return out, true
}
