package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/app/tui/overlay"
	"github.com/genai-io/san/internal/desk"
	"github.com/genai-io/san/internal/setting"
)

func (h *Host) persistDeskAnnotation(text string) {
	if !h.isDeskHost() {
		return
	}
	h.persistAnnotation(text)
}

func deskSendStatusTag(m desk.Member) string {
	if m.IsTerminal() {
		return "sent · " + m.Terminal.Backend
	}
	if !m.Online() {
		return "queued · offline"
	}
	if m.Hold {
		return "queued · hold"
	}
	return ""
}

func (h *Host) sendToDeskMember(ctx context.Context, target, origin, subject, body string, requireReply bool) (desk.Member, string, error) {
	if m, ok := h.findDeskMember(target); ok && m.IsTerminal() {
		coord := h.deskTerminalCoordinator()
		if coord == nil {
			return m, "", fmt.Errorf("terminal backend unavailable for %q", m.Name)
		}
		if err := coord.SendText(ctx, m, body); err != nil {
			return m, "", err
		}
		h.kickDeskTerminalPoll()
		return m, "sent via " + m.Terminal.Backend, nil
	}
	var (
		m   desk.Member
		err error
	)
	if requireReply {
		m, err = desk.SendToWithReply(target, origin, subject, body, true)
	} else {
		m, err = desk.SendToWithOrigin(target, origin, subject, body)
	}
	if err != nil {
		return m, "", err
	}
	status := "delivered"
	if !m.Online() {
		status = "queued offline"
	} else if m.Hold {
		status = "queued hold"
	}
	return m, status, nil
}

func (h *Host) stopDeskMember(ctx context.Context, target string) error {
	if m, ok := h.findDeskMember(target); ok && m.IsTerminal() {
		coord := h.deskTerminalCoordinator()
		if coord == nil {
			return fmt.Errorf("terminal backend unavailable for %q", m.Name)
		}
		if err := coord.SendInterrupt(ctx, m); err != nil {
			return err
		}
		h.kickDeskTerminalPoll()
		return nil
	}
	_, err := desk.SendAbort(target)
	return err
}

func (h *Host) configureDeskMember(target string, patch desk.ConfigurePatch) (canonical string, online bool, isTerminal bool, err error) {
	m, found := h.findDeskMember(target)
	canonical = strings.TrimPrefix(strings.TrimSpace(target), "@")
	if found {
		canonical = m.Name
	}
	newName := strings.TrimPrefix(strings.TrimSpace(patch.NewName), "@")
	if newName != "" && !strings.EqualFold(newName, canonical) {
		if existing, exists := h.findDeskMember(newName); exists && !strings.EqualFold(existing.Name, canonical) {
			return canonical, found && m.Online(), found && m.IsTerminal(), fmt.Errorf("%q is already taken on desk", newName)
		}
	}
	if found && m.IsTerminal() {
		coord := h.deskTerminalCoordinator()
		if coord == nil {
			return canonical, false, true, fmt.Errorf("terminal backend unavailable for %q", m.Name)
		}
		if err := coord.Configure(m.Name, patch); err != nil {
			return canonical, true, true, err
		}
		return canonical, true, true, nil
	}
	online, err = desk.SendConfigure(canonical, patch)
	return canonical, online, false, err
}

func (h *Host) removeDeskMember(target string) (canonical string, err error) {
	m, found := h.findDeskMember(target)
	canonical = strings.TrimPrefix(strings.TrimSpace(target), "@")
	if found {
		canonical = m.Name
	}
	if found && m.IsTerminal() {
		coord := h.deskTerminalCoordinator()
		if coord == nil {
			return canonical, fmt.Errorf("terminal backend unavailable for %q", m.Name)
		}
		return canonical, coord.Detach(m.Name)
	}
	return canonical, desk.RemoveMember(canonical)
}

func (h *Host) focusDeskMember(ctx context.Context, target string) error {
	m, ok := h.findDeskMember(target)
	if !ok {
		return fmt.Errorf("session %q not found on Desk", target)
	}
	if m.Terminal == nil {
		return fmt.Errorf("session %q is not linked to a terminal pane", m.Name)
	}
	coord := h.deskTerminalCoordinator()
	if coord == nil {
		return fmt.Errorf("terminal backend unavailable")
	}
	return coord.Focus(ctx, m)
}

func (h *Host) broadcastToTerminalMembers(ctx context.Context, body, groupTag string) (sent, awaiting, errs []string) {
	coord := h.deskTerminalCoordinator()
	if coord == nil {
		return nil, nil, nil
	}
	for _, m := range h.deskAllMembers() {
		if !m.IsTerminal() || !m.Online() {
			continue
		}
		if groupTag != "" && m.Group != groupTag {
			continue
		}
		if !coord.IsKnownAgent(m.Agent) {
			continue
		}
		if m.State == desk.Approval {
			awaiting = append(awaiting, m.Name)
			continue
		}
		if err := coord.SendText(ctx, m, body); err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", m.Name, err))
			continue
		}
		sent = append(sent, m.Name)
	}
	if len(sent) > 0 {
		h.kickDeskTerminalPoll()
	}
	return sent, awaiting, errs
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
		if cur, ok := h.findDeskMember(target); ok && cur.IsTerminal() {
			h.runDeskAsync(func() func() {
				sendCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				m, _, err := h.sendToDeskMember(sendCtx, target, desk.OriginUser, "", text, false)
				cancel()
				return func() {
					if err != nil {
						if h.deskMode != nil && h.deskMode.activePage == target {
							h.view.Document.Append(chat.NewAnnotation(chat.AnnotationError, fmt.Sprintf("Send to %s failed: %v", target, err)))
							if h.view.Transcript.PinnedBottom() {
								h.view.Transcript.ScrollToBottom()
							}
							if h.engine != nil {
								h.engine.RequestRender()
							}
						} else {
							h.recordDeskEvent(chat.AnnotationError, fmt.Sprintf("Send to %s failed: %v", target, err), true)
						}
						return
					}
					h.recordDeskSentPrompt(m.Name, text)
					if h.deskMode == nil || h.deskMode.activePage != target {
						return
					}
					out := chat.NewDeskOutbound(m.Name, text, deskSendStatusTag(m))
					h.view.Document.Append(out)
					h.deskMode.memberCache.pendingOutbound = append(h.deskMode.memberCache.pendingOutbound, out)
					if h.view.Transcript.PinnedBottom() {
						h.view.Transcript.ScrollToBottom()
					}
					if h.engine != nil {
						h.engine.RequestRender()
					}
				}
			})
			return true
		}
		sendCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		m, _, err := h.sendToDeskMember(sendCtx, target, desk.OriginUser, "", text, false)
		cancel()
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
		if cur, exists := dm.members[head]; exists {
			if cur.IsTerminal() {
				h.runDeskAsync(func() func() {
					sendCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					m, _, err := h.sendToDeskMember(sendCtx, head, desk.OriginUser, "", body, false)
					cancel()
					return func() {
						if err != nil {
							h.recordDeskEvent(chat.AnnotationError, fmt.Sprintf("Send to %s failed: %v", head, err), true)
							return
						}
						h.recordDeskSentPrompt(m.Name, body)
						tag := deskSendStatusTag(m)
						h.appendDocumentNode(chat.NewDeskOutbound(m.Name, body, tag))
						h.persistDeskAnnotation(chat.FormatDeskOutboundAnnotation(m.Name, body, tag))
						if h.engine != nil {
							h.engine.RequestRender()
						}
					}
				})
				return true
			}
			sendCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			m, _, err := h.sendToDeskMember(sendCtx, head, desk.OriginUser, "", body, false)
			cancel()
			if err != nil {
				h.recordDeskEvent(chat.AnnotationError, fmt.Sprintf("Send to %s failed: %v", head, err), true)
				return true
			}
			h.recordDeskSentPrompt(m.Name, body)
			tag := deskSendStatusTag(m)
			h.appendDocumentNode(chat.NewDeskOutbound(m.Name, body, tag))
			h.persistDeskAnnotation(chat.FormatDeskOutboundAnnotation(m.Name, body, tag))
			if h.engine != nil {
				h.engine.RequestRender()
			}
			return true
		}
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
	h.runDeskAsync(func() func() {
		sendCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		termSent, termAwaiting, termErrs := h.broadcastToTerminalMembers(sendCtx, body, "")
		cancel()
		return func() {
			if len(termSent) > 0 {
				res.Delivered = append(res.Delivered, termSent...)
			}
			if len(termAwaiting) > 0 {
				res.Awaiting = append(res.Awaiting, termAwaiting...)
			}
			msg := desk.FormatBroadcastResult(res)
			if len(termErrs) > 0 {
				msg += "\n  terminal errors: " + strings.Join(termErrs, "; ")
			}
			h.addAnnotation(chat.AnnotationInfo, msg)
			if h.engine != nil {
				h.engine.RequestRender()
			}
		}
	})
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
	canonical, online, isTerm, err := h.configureDeskMember(oldName, patch)
	if err != nil {
		h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Update failed: %v", err))
		return
	}
	var desc []string
	if newName != "" {
		desc = append(desc, fmt.Sprintf("%s → %s", canonical, newName))
	} else {
		desc = append(desc, canonical)
	}
	if role != "" {
		desc = append(desc, "role: "+role)
	}
	if isTerm {
		h.applyLocalDeskMemberConfigure(canonical, patch)
		h.addAnnotation(chat.AnnotationInfo, fmt.Sprintf("Updated terminal session: %s", strings.Join(desc, " · ")))
	} else if online {
		h.addAnnotation(chat.AnnotationInfo, fmt.Sprintf("Requested update: %s (takes effect within 1s)", strings.Join(desc, " · ")))
	} else {
		h.applyLocalDeskMemberConfigure(canonical, patch)
		h.addAnnotation(chat.AnnotationInfo, fmt.Sprintf("Updated offline session: %s", strings.Join(desc, " · ")))
	}
}

func (h *Host) migrateDeskMemberState(oldName, newName string) {
	dm := h.deskMode
	if dm == nil || oldName == "" || newName == "" || oldName == newName {
		return
	}
	if dm.unread[oldName] {
		dm.unread[newName] = true
		delete(dm.unread, oldName)
	}
	if t, ok := dm.approvalSince[oldName]; ok {
		dm.approvalSince[newName] = t
		delete(dm.approvalSince, oldName)
	}
	if dm.approvalAlerted[oldName] {
		dm.approvalAlerted[newName] = true
		delete(dm.approvalAlerted, oldName)
	}
	if dm.errorAlerted[oldName] {
		dm.errorAlerted[newName] = true
		delete(dm.errorAlerted, oldName)
	}
	if streak := dm.memberErrorStreak[oldName]; streak > 0 {
		dm.memberErrorStreak[newName] = streak
		delete(dm.memberErrorStreak, oldName)
	}
	if dm.memberAutoMuted[oldName] {
		dm.memberAutoMuted[newName] = true
		delete(dm.memberAutoMuted, oldName)
	}
	if dm.activePage == oldName {
		dm.activePage = newName
		dm.memberCache = deskMemberViewCache{}
		dm.memberLoadGen++
		if h.view != nil && h.view.Composer != nil {
			h.view.Composer.SetPromptTarget(newName)
		}
	}
	if seq, ok := dm.lastNotifiedTurn[oldName]; ok {
		dm.lastNotifiedTurn[newName] = seq
		delete(dm.lastNotifiedTurn, oldName)
	}
	if sent, ok := dm.lastSent[oldName]; ok {
		dm.lastSent[newName] = sent
		delete(dm.lastSent, oldName)
	}
	for _, it := range dm.attention {
		if it.Member == oldName {
			it.Member = newName
		}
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
	if patch.Group != "" {
		if patch.Group == "-" || strings.EqualFold(patch.Group, "none") {
			m.Group = ""
		} else {
			m.Group = patch.Group
		}
	}
	if patch.NewName != "" && patch.NewName != oldName {
		dm.stateMu.Lock()
		delete(dm.members, oldName)
		m.Name = patch.NewName
		dm.members[m.Name] = m
		dm.stateMu.Unlock()
		h.renameDeskWatches(map[string]string{oldName: patch.NewName})
		h.migrateDeskMemberState(oldName, patch.NewName)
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
	h.syncDeskLanding()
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
	h.syncDeskLanding()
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
		for _, m := range h.deskAllMembers() {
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
		if canonical, err := h.removeDeskMember(name); err != nil {
			errs = append(errs, fmt.Sprintf("%s (%v)", name, err))
		} else {
			removed = append(removed, canonical)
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
	h.recordDeskEvent(chat.AnnotationInfo, strings.Join(parts, "\n"), true)
}

func (h *Host) handleDeskBriefCommand() {
	members := h.deskAllMembers()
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
	h.runDeskAsync(func() func() {
		var stopped, errs []string
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, name := range targets {
			if err := h.stopDeskMember(stopCtx, name); err != nil {
				errs = append(errs, fmt.Sprintf("%s (%v)", name, err))
			} else {
				stopped = append(stopped, name)
			}
		}
		return func() {
			var parts []string
			if len(stopped) > 0 {
				parts = append(parts, "Sent interrupt to: "+strings.Join(stopped, ", "))
			}
			if len(errs) > 0 {
				parts = append(parts, "Errors: "+strings.Join(errs, "; "))
			}
			h.recordDeskEvent(chat.AnnotationInfo, strings.Join(parts, "\n"), true)
		}
	})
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

func (h *Host) handleDeskFocusCommand(rawArgs string) {
	dm := h.deskMode
	if dm == nil || !h.isDeskHost() {
		h.addAnnotation(chat.AnnotationWarning, "/focus is only available inside san desk.")
		return
	}
	target := strings.TrimPrefix(strings.TrimSpace(rawArgs), "@")
	if target == "" && h.deskViewingMemberPage() {
		target = dm.activePage
	}
	if target == "" {
		h.addAnnotation(chat.AnnotationInfo, "Usage: /focus <member> (or /focus / Alt+F while viewing a session page)")
		return
	}
	h.runDeskAsync(func() func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := h.focusDeskMember(ctx, target)
		cancel()
		return func() {
			if err != nil {
				h.addAnnotation(chat.AnnotationWarning, fmt.Sprintf("Focus failed: %v", err))
				return
			}
			h.showStatus("Focused " + target + " in terminal")
		}
	})
}

func (h *Host) handleDeskAttachCommand(rawArgs string) {
	dm := h.deskMode
	if dm == nil || !h.isDeskHost() {
		h.addAnnotation(chat.AnnotationWarning, "/attach is only available inside san desk.")
		return
	}
	coord := h.deskTerminalCoordinator()
	if coord == nil {
		h.addAnnotation(chat.AnnotationInfo, "No terminal backend detected (start Rex or tmux to discover or attach panes).")
		return
	}
	arg := strings.TrimSpace(rawArgs)
	if arg != "" {
		if err := coord.Attach(arg); err != nil {
			h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Attach failed: %v", err))
			return
		}
		h.syncDeskTerminalNow()
		h.recordDeskEvent(chat.AnnotationInfo, fmt.Sprintf("Attached terminal pane %s", arg), true)
		return
	}

	h.runDeskAsync(func() func() {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		cands, err := coord.Candidates(ctx, desk.Members())
		cancel()
		return func() {
			if err != nil {
				h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Could not list terminal panes: %v", err))
				return
			}
			if len(cands) == 0 {
				h.addAnnotation(chat.AnnotationInfo, fmt.Sprintf("No other terminal panes found (%s).", coord.BackendName()))
				return
			}
			nativeByKey := make(map[string]string, len(cands))
			rows := make([]overlay.ListRow, 0, len(cands))
			for _, c := range cands {
				key := c.Pane.Key()
				var meta []string
				if c.Pane.Backend != "" {
					meta = append(meta, c.Pane.Backend)
				}
				if c.Pane.SessionLabel != "" {
					meta = append(meta, c.Pane.SessionLabel)
				}
				meta = append(meta, c.Agent)
				stateLabel := "pane"
				enabled := false
				switch {
				case c.NativeName != "":
					stateLabel = "native:" + c.NativeName
					nativeByKey[key] = c.NativeName
					enabled = true
				case c.Attached:
					stateLabel = "attached"
					enabled = true
				case c.AutoAgent:
					stateLabel = "auto"
					enabled = true
				}
				title := c.Pane.Title
				if title == "" {
					title = c.Pane.Label
				}
				rows = append(rows, overlay.ListRow{
					ID:          key,
					Name:        c.Agent + " (" + c.Pane.PaneID + ")",
					Meta:        strings.Join(meta, " · "),
					StateLabel:  stateLabel,
					Description: title,
					Hint:        shortenHomePath(c.Pane.CWD),
					Enabled:     enabled,
				})
			}
			panel := overlay.NewListPanel(rows, overlay.ListPanelOptions{
				Glyph:          "⊞",
				Title:          "Attach Terminal Pane",
				Tagline:        "supervise panes from " + coord.BackendName(),
				Searchable:     true,
				ShowStatusDot:  true,
				ShowInlineDesc: true,
				SearchHint:     "Filter panes…",
				EmptyMessage:   "No terminal panes found",
				Hints:          "↑/↓ navigate · Enter attach · Esc close",
				OnAction: func(row overlay.ListRow, _ string) {
					h.dismissOverlay()
					if nativeName := nativeByKey[row.ID]; nativeName != "" {
						h.selectDeskPage(nativeName)
						return
					}
					if err := coord.Attach(row.ID); err != nil {
						h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Attach failed: %v", err))
						return
					}
					h.syncDeskTerminalNow()
					h.recordDeskEvent(chat.AnnotationInfo, fmt.Sprintf("Attached terminal pane %s", row.ID), true)
				},
				OnCancel: h.dismissOverlay,
			})
			h.showCardOverlaySized(panel, 94, 136, 90)
			if h.engine != nil {
				h.engine.RequestRender()
			}
		}
	})
}

func (h *Host) syncDeskTerminalNow() {
	coord := h.deskTerminalCoordinator()
	if coord == nil {
		return
	}
	if !h.isRunning() {
		res := pollDeskHostOffUI(context.Background(), coord)
		h.handleDeskHostPoll(res)
		return
	}
	h.kickDeskTerminalPoll()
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
	h.clearDeskFuseAttention()
	switch next {
	case setting.DeskAutonomyManual:
		if dm.autoWakeActive {
			dm.autoTurnAdvisor.Store(true)
		}
		var kept []deskWakeEvent
		for _, ev := range dm.wakeQueue {
			if ev.fromWatch {
				ev.advisorOnly = true
				kept = append(kept, ev)
			}
		}
		dm.wakeQueue = kept
	case setting.DeskAutonomyAssist:
		if dm.autoWakeActive {
			dm.autoTurnAdvisor.Store(true)
		}
		for i := range dm.wakeQueue {
			dm.wakeQueue[i].advisorOnly = true
		}
	case setting.DeskAutonomyAuto:
		dm.autoTurnAdvisor.Store(false)
	}
	h.syncDeskLanding()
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
