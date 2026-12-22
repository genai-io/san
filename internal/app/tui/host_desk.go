package tui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/app/tui/overlay"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/desk"
	"github.com/genai-io/san/internal/group"
	"github.com/genai-io/san/internal/infra/git"
	"github.com/genai-io/san/internal/infra/log"
	"github.com/genai-io/san/internal/llm"
	"github.com/genai-io/san/internal/runtime/reminder"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/tool/perm"
	"go.uber.org/zap"
)

type deskWorkerState struct {
	pollStop         chan struct{}
	announced        map[string]bool
	lastOutcome      desk.Outcome
	lastStatusText   string
	roleAutoSet      bool
	oscTitleActive   bool
	hostOnline       bool
	explicit         bool
	activeApprovalID string
	resolveApproval  func(overlay.ApprovalChoice)
}

type deskWorkerPollResult struct {
	status     desk.Status
	inbox      []desk.Message
	hostOnline bool
}

func (h *Host) deskActiveForModel() bool {
	if h.runOpts.DeskHost {
		return true
	}
	_, joined := desk.Current()
	return joined && (h.dsk.explicit || h.dsk.hostOnline)
}

func (h *Host) deskReminder() string {
	if h.runOpts.DeskHost {
		return h.deskHostReminder()
	}
	if !h.deskActiveForModel() {
		return ""
	}
	if self, ok := desk.Current(); ok {
		return desk.RosterReminder(self)
	}
	return ""
}

func (h *Host) shouldAutoJoinDesk() bool {
	if h.runOpts.DeskHost || h.runOpts.NoDesk {
		return false
	}
	if h.runOpts.NoSession && !h.runOpts.Desk {
		return false
	}
	if h.runOpts.Desk {
		return true
	}
	return h.settings != nil && h.settings.DeskAutoJoin()
}

func (h *Host) autoJoinDeskIfConfigured() {
	if _, joined := desk.Current(); joined {
		return
	}
	if !h.shouldAutoJoinDesk() {
		return
	}
	if err := h.joinDesk(h.runOpts.DeskAs, "", false, false, h.runOpts.Desk); err != nil {
		log.Logger().Warn("desk auto-join failed", zap.Error(err))
	}
}

func (h *Host) currentSessionPath() string {
	if h.session == nil {
		return ""
	}
	path := h.session.Path()
	if path == "" {
		return ""
	}
	if _, err := os.Stat(path); err != nil {
		return ""
	}
	return path
}

func (h *Host) currentGitBranch() string {
	if !h.isGit {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	st, err := git.ReadGitStatus(ctx, h.cwd)
	if err != nil {
		return ""
	}
	return st.Branch
}

func (h *Host) joinDesk(preferredName, role string, hold, notify, explicit bool) error {
	if h.runOpts.DeskHost {
		return fmt.Errorf("this session is already the Desk host")
	}
	branch := h.currentGitBranch()
	name := strings.TrimPrefix(strings.TrimSpace(preferredName), "@")
	if name == "" {
		name = desk.FreeName(filepath.Base(h.cwd), branch)
	}
	role = strings.TrimSpace(role)
	roleExplicit := role != ""
	if role == "" {
		base := filepath.Base(h.cwd)
		if branch != "" && branch != "main" && branch != "master" {
			role = base + " · " + branch
		} else {
			role = base
		}
	}
	grpName, _ := group.Current()
	mem, err := desk.Join(desk.Member{
		Name:        name,
		Role:        role,
		Hold:        hold,
		SessionPath: h.currentSessionPath(),
		Cwd:         h.cwd,
		Branch:      branch,
		Group:       grpName,
		TmuxPane:    os.Getenv("TMUX_PANE"),
	})
	if err != nil {
		return err
	}
	h.dsk.roleAutoSet = roleExplicit
	h.dsk.explicit = explicit
	_, h.dsk.hostOnline = desk.HostOnline()
	if h.dsk.explicit || h.dsk.hostOnline {
		h.agentReloadPending = true
	}
	h.startDeskPolling()
	h.syncDeskState()
	h.refreshStatus()
	if notify {
		state := "Desk offline (will appear when san desk starts)"
		if h.dsk.hostOnline {
			state = "Desk online"
		}
		h.addNotice(chat.NoticeInfo, fmt.Sprintf("Joined Desk as %s · %s", mem.Name, state))
	}
	return nil
}

func (h *Host) startDeskPolling() {
	if h.runOpts.DeskHost || h.dsk.pollStop != nil {
		return
	}
	if _, ok := desk.Current(); !ok {
		return
	}
	stop := make(chan struct{})
	h.dsk.pollStop = stop
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				if h.engine == nil {
					return
				}
				res := pollDeskWorkerOffUI()
				h.engine.Update(func() {
					h.handleDeskWorkerPoll(res)
				})
			}
		}
	}()
}

func (h *Host) stopDeskPolling() {
	if h.dsk.pollStop != nil {
		close(h.dsk.pollStop)
		h.dsk.pollStop = nil
	}
}

func pollDeskWorkerOffUI() deskWorkerPollResult {
	status := desk.CheckMembership()
	_, online := desk.HostOnline()
	res := deskWorkerPollResult{status: status, hostOnline: online}
	if status != desk.Joined {
		return res
	}
	res.inbox = desk.Inbox()
	return res
}

func (h *Host) handleDeskWorkerPoll(res deskWorkerPollResult) {
	self, ok := desk.Current()
	if !ok {
		h.stopDeskPolling()
		h.refreshStatus()
		return
	}
	prevOnline := h.dsk.hostOnline
	h.dsk.hostOnline = res.hostOnline
	if prevOnline != res.hostOnline && !h.dsk.explicit {
		h.agentReloadPending = true
	}
	if res.status == desk.Removed {
		desk.Forget()
		h.stopDeskPolling()
		h.agentReloadPending = true
		h.addNotice(chat.NoticeInfo, "Disconnected from Desk")
		h.refreshStatus()
		h.engine.RequestRender()
		return
	}
	if res.status == desk.Joined && len(res.inbox) > 0 {
		h.processDeskInbox(self, res.inbox)
	}
	h.refreshStatus()
	h.engine.RequestRender()
}

func (h *Host) processDeskInbox(self desk.Member, msgs []desk.Message) {
	var directives []desk.Message
	for _, msg := range msgs {
		if msg.Kind == desk.KindControl {
			h.handleDeskControl(self, msg)
			desk.Delivered([]desk.Message{msg})
			continue
		}
		directives = append(directives, msg)
	}
	if len(directives) == 0 {
		return
	}
	if self.Hold {
		if h.dsk.announced == nil {
			h.dsk.announced = map[string]bool{}
		}
		for _, msg := range directives {
			if !h.dsk.announced[msg.File] {
				h.dsk.announced[msg.File] = true
				line := "From Desk"
				if msg.Subject != "" {
					line += ": " + msg.Subject
				}
				h.addNotice(chat.NoticeInfo, line+" · waits for you")
			}
		}
		return
	}
	h.deliverDeskMessages(directives)
}

func (h *Host) handleDeskControl(self desk.Member, msg desk.Message) {
	if msg.From != desk.DeskName {
		return
	}
	switch msg.Action {
	case desk.ActionGroupJoin:
		target := strings.TrimSpace(msg.Group)
		if target == "" {
			return
		}
		cur, _ := group.Current()
		if cur == target {
			h.syncDeskState()
			return
		}
		if cur != "" && cur != target {
			if !msg.Move {
				_, _ = desk.Report("group.join declined", fmt.Sprintf("already in group %q; pass move=true to switch to %q", cur, target), "")
				h.addNotice(chat.NoticeWarning, fmt.Sprintf("Desk asked to join group %s, but already in %s", target, cur))
				return
			}
			_ = group.Leave()
		}
		if _, err := group.Join(target, group.Member{Name: self.Name, Role: self.Role, Hold: self.Hold, Cwd: h.cwd}); err != nil {
			_, _ = desk.Report("group.join failed", fmt.Sprintf("could not join group %q: %v", target, err), "")
			h.addNotice(chat.NoticeWarning, fmt.Sprintf("Desk could not join group %s: %v", target, err))
			return
		}
		h.reconcileGroupMembership()
		h.startGroupPolling()
		h.syncGroupState()
		h.addNotice(chat.NoticeInfo, fmt.Sprintf("Desk linked this session into group %s", target))

	case desk.ActionGroupLeave:
		cur, _ := group.Current()
		if cur == "" {
			h.syncDeskState()
			return
		}
		if msg.Group != "" && cur != msg.Group {
			return
		}
		_ = group.Leave()
		h.reconcileGroupMembership()
		h.stopGroupPolling()
		h.syncDeskState()
		h.addNotice(chat.NoticeInfo, fmt.Sprintf("Desk unlinked this session from group %s", cur))

	case desk.ActionConfigure:
		h.applyDeskConfigureControl(msg)

	case desk.ActionApprovalDecision:
		if h.dsk.activeApprovalID == "" || msg.ApprovalID != h.dsk.activeApprovalID || h.dsk.resolveApproval == nil {
			return
		}
		var choice overlay.ApprovalChoice
		switch msg.Decision {
		case "allow_once":
			choice = overlay.ApprovalAllowOnce
		case "allow_session":
			choice = overlay.ApprovalAllowAlways
		case "allow_project":
			choice = overlay.ApprovalAllowProject
		default:
			choice = overlay.ApprovalReject
		}
		h.dsk.resolveApproval(choice)
	}
}

func (h *Host) publishDeskApproval(view *perm.PermissionRequest, resolve func(overlay.ApprovalChoice)) {
	if h.runOpts.DeskHost || view == nil {
		return
	}
	if _, ok := desk.Current(); !ok {
		return
	}
	h.dsk.activeApprovalID = view.ID
	h.dsk.resolveApproval = resolve
	pa := &desk.PendingApproval{
		ID:               view.ID,
		ToolName:         view.ToolName,
		FilePath:         view.FilePath,
		Description:      view.Description,
		WorkingDirectory: view.WorkingDirectory,
		AllowRules:       slices.Clone(view.AllowRules),
		OnceOnly:         view.OnceOnly,
		CreatedAt:        time.Now(),
	}
	if view.BashMeta != nil {
		pa.Command = view.BashMeta.Command
	}
	_ = desk.Update(func(m *desk.Member) {
		m.State = desk.Approval
		m.StatusText = "approval · " + view.ToolName
		m.PendingApproval = pa
	})
}

func (h *Host) clearDeskApproval(approvalID string) {
	if h.runOpts.DeskHost {
		return
	}
	if approvalID != "" && h.dsk.activeApprovalID != "" && h.dsk.activeApprovalID != approvalID {
		return
	}
	h.dsk.activeApprovalID = ""
	h.dsk.resolveApproval = nil
	if _, ok := desk.Current(); !ok {
		return
	}
	_ = desk.Update(func(m *desk.Member) {
		if m.PendingApproval != nil && (approvalID == "" || m.PendingApproval.ID == approvalID) {
			m.PendingApproval = nil
		}
	})
}

func (h *Host) applyDeskConfigureControl(msg desk.Message) {
	target := strings.TrimSpace(msg.NewName)
	role := strings.TrimSpace(msg.Role)
	modeRaw := strings.TrimSpace(msg.Mode)
	modelRaw := strings.TrimSpace(msg.Model)
	thinkRaw := strings.TrimSpace(msg.Thinking)
	if target == "" && role == "" && modeRaw == "" && modelRaw == "" && thinkRaw == "" {
		return
	}
	var parts []string
	if target != "" {
		if err := desk.Rename(target); err != nil {
			_, _ = desk.Report("configure failed", fmt.Sprintf("could not rename to %q: %v", target, err), "")
			return
		}
		if g, _ := group.Current(); g != "" {
			_ = group.Rename(target)
			h.reconcileGroupMembership()
		}
		if h.session != nil {
			_ = h.session.SetAttrs(context.Background(), session.AttrsPatch{Title: session.SetField(target)})
		}
		parts = append(parts, "name → "+target)
	}
	if role != "" {
		_ = desk.Update(func(m *desk.Member) { m.Role = role })
		h.dsk.roleAutoSet = true
		if g, _ := group.Current(); g != "" {
			_ = group.SetRole(role)
			h.reconcileGroupMembership()
		}
		parts = append(parts, "role → "+role)
	}
	if modeRaw != "" {
		nextMode := setting.OperationModeFromString(modeRaw)
		if nextMode == setting.ModeBypassPermissions && h.settings != nil && !h.settings.AllowBypass() {
			_, _ = desk.Report("configure declined", "YOLO mode is disabled by allowBypass=false", "")
		} else {
			h.applyOperationMode(nextMode)
			h.persistSessionState()
			parts = append(parts, "mode → "+nextMode.String())
		}
	}
	if modelRaw != "" {
		if err := h.applyDeskModelSwitch(modelRaw); err != nil {
			_, _ = desk.Report("configure failed", fmt.Sprintf("model %q: %v", modelRaw, err), "")
		} else {
			h.persistSessionState()
			parts = append(parts, "model → "+h.deskModelSummary())
		}
	}
	if thinkRaw != "" {
		h.handleThinkCommand(thinkRaw)
		h.persistSessionState()
		parts = append(parts, "thinking → "+h.effectiveThinkingEffort())
	}
	if len(parts) > 0 {
		h.syncDeskState()
		h.refreshStatus()
		h.addNotice(chat.NoticeInfo, fmt.Sprintf("Desk updated this session (%s)", strings.Join(parts, ", ")))
	}
}

func (h *Host) applyDeskModelSwitch(raw string) error {
	raw = strings.TrimSpace(raw)
	if setting.IsAutoModel(raw) {
		if h.runtime != nil && h.runtime.Active() && !h.streaming {
			h.stopPumps()
			_ = h.runtime.Stop(context.Background())
		}
		h.activeRoute = setting.AutoRouteName
		h.activeRouteReason = ""
		h.autoAnnounced = false
		h.routeState = llm.RouteSessionState{}
		h.agentReloadPending = true
		return nil
	}
	if h.store == nil {
		return fmt.Errorf("model store unavailable")
	}
	choices, _ := h.buildModelPickerData()
	lower := strings.ToLower(raw)
	var matched *overlay.ModelChoice
	for i := range choices {
		c := choices[i]
		ref := strings.ToLower(c.ProviderID + "/" + c.ModelID)
		if strings.EqualFold(c.ModelID, raw) || ref == lower {
			matched = &c
			break
		}
	}
	if matched == nil {
		for i := range choices {
			c := choices[i]
			if strings.Contains(strings.ToLower(c.ModelID), lower) {
				matched = &c
				break
			}
		}
	}
	if matched == nil {
		return fmt.Errorf("no connected model matching %q", raw)
	}
	h.switchModel(*matched)
	return nil
}

func (h *Host) deskModelSummary() string {
	if setting.IsAutoModel(h.activeRoute) {
		if m := h.physicalModelDisplayName(); m != "" {
			return "auto (" + m + ")"
		}
		return "auto"
	}
	return h.modelDisplayName()
}

func (h *Host) renameDeskMember(name, role string) error {
	if _, ok := desk.Current(); !ok {
		return nil
	}
	if name != "" {
		if err := desk.Rename(name); err != nil {
			return err
		}
	}
	if role != "" {
		if err := desk.Update(func(m *desk.Member) { m.Role = role }); err != nil {
			return err
		}
		h.dsk.roleAutoSet = true
	}
	h.refreshStatus()
	return nil
}

func (h *Host) deliverDeskMessages(msgs []desk.Message) {
	bodies := make([]string, len(msgs))
	for i, msg := range msgs {
		bodies[i] = desk.FormatInbound(msg)
	}
	content := strings.Join(bodies, "\n\n")
	if chat.IsAgentEnvelope(content) {
		env := chat.NewAgentEnvelope(content, h.agentIdentities, h.agentColors())
		env.SetExpanded(h.expanded)
		h.allEnvelopes = append(h.allEnvelopes, env)
		h.view.Document.Append(env)
		if h.view.Transcript.PinnedBottom() {
			h.view.Transcript.ScrollToBottom()
		}
	} else {
		h.addNotice(chat.NoticeInfo, "Message from Desk")
	}
	desk.Delivered(msgs)
	if h.provider != nil && h.currentModel != nil {
		h.deliverGroupTurnContent(content)
	}
}

func (h *Host) attachWaitingDeskMessages(input core.Message) core.Message {
	self, ok := desk.Current()
	if !ok || !self.Hold {
		return input
	}
	msgs := desk.Inbox()
	if len(msgs) == 0 {
		return input
	}
	var deliver []desk.Message
	var texts []string
	for _, msg := range msgs {
		if msg.Kind == desk.KindControl {
			h.handleDeskControl(self, msg)
			desk.Delivered([]desk.Message{msg})
			continue
		}
		deliver = append(deliver, msg)
		texts = append(texts, desk.FormatInbound(msg))
	}
	if len(deliver) == 0 {
		return input
	}
	desk.Delivered(deliver)
	h.dsk.announced = nil
	input.Content = reminder.AppendBlocks(input.Content, texts...)
	h.refreshStatus()
	return input
}

func (h *Host) deriveDeskStatusText() string {
	switch {
	case h.promptActive():
		for _, tc := range h.activeTools {
			if tc != nil && tc.Name() != "" {
				return "approval · " + tc.Name()
			}
		}
		return "awaiting approval"
	case h.streaming:
		for _, tc := range h.activeTools {
			if tc != nil && tc.Name() != "" {
				return "running " + tc.Name()
			}
		}
		return "thinking"
	case h.dsk.lastOutcome == desk.OutcomeError:
		return "last turn failed"
	default:
		return ""
	}
}

func (h *Host) syncDeskState() {
	if h.runOpts.DeskHost {
		return
	}
	self, ok := desk.Current()
	if !ok {
		return
	}
	state := desk.Idle
	switch {
	case h.promptActive():
		state = desk.Approval
	case h.streaming:
		state = desk.Working
	}
	statusText := h.deriveDeskStatusText()
	grpName, _ := group.Current()
	sessPath := h.currentSessionPath()
	outcome := h.dsk.lastOutcome
	modeName := h.mode.String()
	modelName := h.deskModelSummary()
	thinkName := h.effectiveThinkingEffort()

	var newRole string
	if !h.dsk.roleAutoSet && !h.streaming && h.session != nil {
		snap := h.session.Snapshot()
		if len(snap.AllMessages()) > 0 {
			if title := strings.TrimSpace(session.GenerateTitle(snap.AllMessages())); title != "" && !strings.EqualFold(title, "Untitled Session") {
				if utf8.RuneCountInString(title) > 60 {
					r := []rune(title)
					title = string(r[:59]) + "…"
				}
				newRole = title
				h.dsk.roleAutoSet = true
			}
		}
	}

	needUpdate := state != self.State ||
		statusText != self.StatusText ||
		grpName != self.Group ||
		modeName != self.Mode ||
		modelName != self.Model ||
		thinkName != self.Thinking ||
		(sessPath != "" && sessPath != self.SessionPath) ||
		outcome != self.LastOutcome ||
		(newRole != "" && newRole != self.Role)

	if needUpdate {
		_ = desk.Update(func(m *desk.Member) {
			m.State = state
			m.StatusText = statusText
			m.Group = grpName
			m.Mode = modeName
			m.Model = modelName
			m.Thinking = thinkName
			if sessPath != "" {
				m.SessionPath = sessPath
			}
			m.LastOutcome = outcome
			if newRole != "" {
				m.Role = newRole
			}
		})
	}
	h.dsk.lastStatusText = statusText
	h.updateDeskOSCTitle(self.Name, state == desk.Approval)
}

func (h *Host) recordDeskTurnOutcome(stopErr error, stopReason core.StopReason) {
	if h.runOpts.DeskHost {
		return
	}
	switch {
	case stopErr != nil && stopReason != core.StopCanceled:
		h.dsk.lastOutcome = desk.OutcomeError
	case stopReason == core.StopCanceled:
		h.dsk.lastOutcome = desk.OutcomeCancelled
	default:
		h.dsk.lastOutcome = desk.OutcomeOK
	}
	h.syncDeskState()
}

func (h *Host) updateDeskOSCTitle(name string, approval bool) {
	if !isTTYStdout() {
		return
	}
	if approval {
		fmt.Fprintf(os.Stdout, "\x1b]2;san · %s [approval]\x07", name)
		h.dsk.oscTitleActive = true
	} else if h.dsk.oscTitleActive {
		fmt.Fprintf(os.Stdout, "\x1b]2;san · %s\x07", name)
		h.dsk.oscTitleActive = false
	}
}

func isTTYStdout() bool {
	st, err := os.Stdout.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

func (h *Host) exitDesk() {
	if h.runOpts.DeskHost {
		h.exitDeskHost()
		return
	}
	h.stopDeskPolling()
	if h.dsk.oscTitleActive && isTTYStdout() {
		fmt.Fprint(os.Stdout, "\x1b]2;san\x07")
		h.dsk.oscTitleActive = false
	}
	if _, ok := desk.Current(); !ok {
		return
	}
	hasMessages := false
	if h.session != nil {
		snap := h.session.Snapshot()
		hasMessages = len(snap.AllMessages()) > 0
	}
	if sessPath := h.currentSessionPath(); sessPath != "" && hasMessages {
		_ = desk.Update(func(m *desk.Member) {
			m.SessionPath = sessPath
			m.PendingApproval = nil
		})
		desk.Release()
		return
	}
	_ = desk.Leave()
}

func (h *Host) releaseDeskOnSwitch() {
	if h.runOpts.DeskHost {
		return
	}
	self, ok := desk.Current()
	if !ok || self.SessionID == h.sessionID() {
		return
	}
	desk.Release()
	h.stopDeskPolling()
	h.dsk = deskWorkerState{}
	h.agentReloadPending = true
	h.refreshStatus()
}

func (h *Host) reclaimDeskOnResume() {
	if h.runOpts.DeskHost || h.runOpts.NoDesk {
		return
	}
	sid := h.sessionID()
	if sid == "" {
		return
	}
	h.releaseDeskOnSwitch()
	for _, m := range desk.Members() {
		if m.SessionID == sid {
			if reclaimed, err := desk.Reclaim(m.Name); err == nil {
				_, h.dsk.hostOnline = desk.HostOnline()
				h.agentReloadPending = true
				h.startDeskPolling()
				h.syncDeskState()
				h.addNotice(chat.NoticeInfo, fmt.Sprintf("Reconnected to Desk as %s", reclaimed.Name))
				h.refreshStatus()
			}
			return
		}
	}
	h.autoJoinDeskIfConfigured()
}

func (h *Host) deskStatusSnapshot() (selfName string, online bool) {
	if h.runOpts.DeskHost {
		return "", false
	}
	self, ok := desk.Current()
	if !ok || (!h.dsk.explicit && !h.dsk.hostOnline) {
		return "", false
	}
	return self.Name, h.dsk.hostOnline
}

func (h *Host) handleDeskCommand(rawArgs string) {
	if h.runOpts.DeskHost {
		h.handleDeskBriefCommand()
		return
	}
	fields := strings.Fields(rawArgs)
	if len(fields) == 0 {
		if self, ok := desk.Current(); ok {
			_, online := desk.HostOnline()
			status := "offline"
			if online {
				status = "online"
			}
			grp := "none"
			if self.Group != "" {
				grp = self.Group
			}
			hold := "off"
			if self.Hold {
				hold = "on"
			}
			h.addNotice(chat.NoticeInfo, fmt.Sprintf("Desk: %s · role: %s · group: %s · hold: %s · host: %s\nUse /desk off to disconnect or /desk hold on|off.",
				self.Name, self.Role, grp, hold, status))
			return
		}
		if err := h.joinDesk("", "", false, true, true); err != nil {
			h.addNotice(chat.NoticeError, fmt.Sprintf("Could not join Desk: %v", err))
		}
		return
	}

	switch fields[0] {
	case "off", "leave":
		if _, ok := desk.Current(); !ok {
			h.addNotice(chat.NoticeInfo, "Not connected to Desk.")
			return
		}
		h.stopDeskPolling()
		_ = desk.Leave()
		h.dsk = deskWorkerState{}
		h.agentReloadPending = true
		h.refreshStatus()
		h.addNotice(chat.NoticeInfo, "Disconnected from Desk (any active Group membership is unchanged).")

	case "hold":
		if _, ok := desk.Current(); !ok {
			h.addNotice(chat.NoticeWarning, "Not connected to Desk. Run /desk first.")
			return
		}
		if len(fields) < 2 || (fields[1] != "on" && fields[1] != "off") {
			h.addNotice(chat.NoticeInfo, "Usage: /desk hold on|off")
			return
		}
		hold := fields[1] == "on"
		if err := desk.Update(func(m *desk.Member) { m.Hold = hold }); err != nil {
			h.addNotice(chat.NoticeError, fmt.Sprintf("Desk update failed: %v", err))
			return
		}
		if hold {
			h.addNotice(chat.NoticeInfo, "Desk hold is on: Desk messages wait until you next type.")
		} else {
			h.addNotice(chat.NoticeInfo, "Desk hold is off: Desk messages deliver immediately.")
		}
		h.refreshStatus()

	default:
		name, role, hold := parseDeskArgs(fields)
		if _, ok := desk.Current(); ok {
			if name != "" {
				if err := desk.Rename(name); err != nil {
					h.addNotice(chat.NoticeError, fmt.Sprintf("Desk rename failed: %v", err))
					return
				}
				if g, _ := group.Current(); g != "" {
					_ = group.Rename(name)
					h.reconcileGroupMembership()
				}
			}
			if role != "" || hold {
				if err := desk.Update(func(m *desk.Member) {
					if role != "" {
						m.Role = role
						h.dsk.roleAutoSet = true
					}
					if hold {
						m.Hold = true
					}
				}); err != nil {
					h.addNotice(chat.NoticeError, fmt.Sprintf("Desk update failed: %v", err))
					return
				}
			}
			h.refreshStatus()
			h.addNotice(chat.NoticeInfo, "Updated Desk registration.")
			return
		}
		if err := h.joinDesk(name, role, hold, true, true); err != nil {
			h.addNotice(chat.NoticeError, fmt.Sprintf("Could not join Desk: %v", err))
		}
	}
}

func parseDeskArgs(args []string) (name, role string, hold bool) {
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--as":
			if i+1 < len(args) {
				i++
				name = strings.TrimPrefix(args[i], "@")
			}
		case "--hold":
			hold = true
		case "--role":
			var words []string
			for i++; i < len(args) && !strings.HasPrefix(args[i], "--"); i++ {
				words = append(words, args[i])
			}
			i--
			role = strings.Trim(strings.Join(words, " "), `"'`)
		default:
			if !strings.HasPrefix(args[i], "--") && name == "" {
				name = strings.TrimPrefix(args[i], "@")
			}
		}
	}
	return name, role, hold
}

func deskSuggestionsForHost(args string) []chat.CommandSuggestion {
	sub, rest, hasSub := strings.Cut(args, " ")
	_, joined := desk.Current()
	if !hasSub {
		var out []chat.CommandSuggestion
		for _, s := range []struct {
			sub, desc string
			show      bool
		}{
			{"off", "disconnect from Desk (keeps any Group)", joined},
			{"hold", "on: wait until you type · off: act right away", joined},
			{"--as", "NAME · join with a specific name", !joined},
			{"--role", "TEXT · describe what this session owns", true},
		} {
			if s.show && strings.HasPrefix(s.sub, sub) {
				out = append(out, chat.CommandSuggestion{Name: "/desk " + s.sub, Description: s.desc})
			}
		}
		return out
	}
	if sub == "hold" {
		var out []chat.CommandSuggestion
		for _, opt := range []struct{ val, desc string }{
			{"on", "hold incoming Desk messages until you type"},
			{"off", "deliver incoming Desk messages immediately"},
		} {
			if strings.HasPrefix(opt.val, rest) {
				out = append(out, chat.CommandSuggestion{Name: "/desk hold " + opt.val, Description: opt.desc})
			}
		}
		return out
	}
	if !joined {
		fields := strings.Fields(args)
		var out []chat.CommandSuggestion
		for _, f := range []struct{ flag, desc string }{
			{"--as", "NAME · member name in Desk"},
			{"--role", "TEXT · what this session owns"},
			{"--hold", "hold incoming Desk messages until you type"},
		} {
			if !slices.Contains(fields, f.flag) {
				out = append(out, chat.CommandSuggestion{Name: "/desk " + strings.TrimSpace(args) + " " + f.flag, Description: f.desc})
			}
		}
		return out
	}
	return nil
}
