package tui

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/app/tui/overlay"
	"github.com/genai-io/san/internal/auto"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/desk"
	"github.com/genai-io/san/internal/infra/git"
	"github.com/genai-io/san/internal/infra/log"
	"github.com/genai-io/san/internal/runtime"
	"github.com/genai-io/san/internal/runtime/reminder"
	"github.com/genai-io/san/internal/session"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/tool/perm"
	"github.com/genai-io/sdk-go/pkg/ai"
	"go.uber.org/zap"
)

type deskWorkerLive struct {
	startedAt time.Time
	lastWrite time.Time
	phase     string
	tool      string
	toolArgs  string
	detail    string
	snippet   string
}

type deskWorkerPrompt struct {
	local      string
	desk       string
	preferDesk bool
}

const maxUnattendedPeerTurns = 5

type deskWorkerState struct {
	pollStop               chan struct{}
	pollGen                uint64
	announced              map[string]bool
	peerUnattended         int
	peerColors             map[string]int
	cachedPeers            []auto.PeerSummary
	turnSeq                uint64
	lastOutcome            desk.Outcome
	roleLocked             bool
	oscTitleActive         bool
	oscLastTitle           string
	hostOnline             atomic.Bool
	explicit               atomic.Bool
	gitBranch              string
	prompt                 deskWorkerPrompt
	live                   deskWorkerLive
	lastRecapTurn          uint64
	lastRecapKind          string
	activeApprovalID       string
	activeApprovalTool     string
	activeApprovalOnceOnly bool
	activeApprovalHasRules bool
	resolveApproval        func(overlay.ApprovalChoice)
}

type deskWorkerPollResult struct {
	status     desk.Status
	memberName string
	sessionID  string
	controls   []desk.Control
	inbox      []desk.Message
	peers      []auto.PeerSummary
	hostOnline bool
}

func (h *Host) isDeskHost() bool { return h.runOpts.DeskMode == setting.DeskModeHost }

func (h *Host) deskActiveForModel() bool {
	if h.isDeskHost() {
		return true
	}
	_, joined := desk.Current()
	return joined && (h.dsk.explicit.Load() || h.dsk.hostOnline.Load())
}

func (h *Host) deskReminder() string {
	if h.isDeskHost() {
		return h.deskHostReminder()
	}
	if !h.deskActiveForModel() {
		return ""
	}
	if self, ok := desk.Current(); ok {
		return desk.SystemReminder(self)
	}
	return ""
}

func (h *Host) requeueDeskReminder() {
	if h.reminders != nil {
		h.reminders.RequeueProvider(reminder.ProviderDesk)
	}
}

func (h *Host) shouldAutoJoinDesk() bool {
	if h.isDeskHost() || h.runOpts.DeskMode == setting.DeskModeOff {
		return false
	}
	explicit := h.runOpts.DeskMode == setting.DeskModeJoin
	if h.runOpts.NoSession && !explicit {
		return false
	}
	if explicit {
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
	if err := h.joinDesk(h.runOpts.DeskAs, "", false, false, h.runOpts.DeskMode == setting.DeskModeJoin); err != nil {
		log.Logger().Warn("desk auto-join failed", zap.Error(err))
	}
}

func (h *Host) currentSessionPath(known string) string {
	if h.session == nil {
		return ""
	}
	path := h.session.Path()
	if path == "" {
		return ""
	}
	if known != "" && path == known {
		return path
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
	if h.isDeskHost() {
		return fmt.Errorf("this session is already the Desk host")
	}
	branch := h.currentGitBranch()
	name := strings.TrimPrefix(strings.TrimSpace(preferredName), "@")
	if name == "" {
		desk.PruneStale(desk.DefaultStaleAge)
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
	mem, err := desk.Join(desk.Member{
		Name:        name,
		Role:        role,
		Hold:        hold,
		SessionPath: h.currentSessionPath(""),
		Cwd:         h.cwd,
		Branch:      branch,
	})
	if err != nil {
		return err
	}
	h.dsk.gitBranch = branch
	h.dsk.roleLocked = roleExplicit
	h.dsk.explicit.Store(explicit)
	hostOnline := desk.HostOnline()
	h.dsk.hostOnline.Store(hostOnline)
	if explicit || hostOnline {
		h.syncDeskToolsReload()
		h.requeueDeskReminder()
	}
	h.startDeskPolling()
	h.syncDeskState()
	h.refreshStatus()
	if notify {
		state := "Desk offline (will appear when san desk starts)"
		if hostOnline {
			state = "Desk online"
		}
		h.addAnnotation(chat.AnnotationInfo, fmt.Sprintf("Joined Desk as %s · %s", mem.Name, state))
	}
	return nil
}

func (h *Host) startDeskPolling() {
	if !h.isRunning() || h.isDeskHost() || h.dsk.pollStop != nil {
		return
	}
	if _, ok := desk.Current(); !ok {
		return
	}
	stop := make(chan struct{})
	h.dsk.pollStop = stop
	h.dsk.pollGen++
	gen := h.dsk.pollGen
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
				select {
				case <-stop:
					return
				default:
				}
				h.engine.Update(func() {
					h.handleDeskWorkerPoll(gen, res)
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
	h.dsk.pollGen++
}

func (h *Host) resetDeskWorkerState() {
	h.stopDeskPolling()
	h.clearDeskOSCTitle()
	gen := h.dsk.pollGen
	h.dsk = deskWorkerState{pollGen: gen}
}

func pollDeskWorkerOffUI() deskWorkerPollResult {
	self, ok := desk.Current()
	status := desk.CheckMembership()
	online := desk.HostOnline()
	res := deskWorkerPollResult{status: status, hostOnline: online}
	if ok {
		res.memberName = self.Name
		res.sessionID = self.SessionID
	}
	if status != desk.Joined {
		return res
	}
	if ok {
		res.peers = onlinePeerSummaries(self)
	}
	res.controls = desk.Controls()
	res.inbox = desk.Inbox()
	return res
}

func onlinePeerSummaries(self desk.Member) []auto.PeerSummary {
	return summarizePeerMembers(desk.Members(), self, true)
}

func peerSummaryRank(m desk.Member) int {
	if m.PendingApproval != nil || m.State == desk.Approval {
		return 0
	}
	if m.State == desk.Working {
		return 1
	}
	return 2
}

func summarizePeerMembers(members []desk.Member, self desk.Member, filterScope bool) []auto.PeerSummary {
	var eligible []desk.Member
	for _, m := range members {
		if strings.TrimSpace(m.Name) == "" || !m.Online() {
			continue
		}
		if filterScope {
			if m.Name == self.Name || (self.SessionID != "" && m.SessionID == self.SessionID) || !desk.SamePeerScope(self, m) {
				continue
			}
		}
		eligible = append(eligible, m)
	}
	slices.SortFunc(eligible, func(a, b desk.Member) int {
		if ap, bp := peerSummaryRank(a), peerSummaryRank(b); ap != bp {
			return cmp.Compare(ap, bp)
		}
		if !a.StateSince.Equal(b.StateSince) {
			return b.StateSince.Compare(a.StateSince)
		}
		return cmp.Compare(a.Name, b.Name)
	})
	if len(eligible) > 5 {
		eligible = eligible[:5]
	}
	peers := make([]auto.PeerSummary, 0, len(eligible))
	for _, m := range eligible {
		status := string(m.State)
		if m.PendingApproval != nil {
			status = "awaiting approval"
		}
		detail := strings.TrimSpace(m.StatusText)
		if detail == "" {
			detail = strings.TrimSpace(m.LastPrompt)
		}
		peers = append(peers, auto.PeerSummary{
			Name:   m.Name,
			Status: status,
			Branch: m.Branch,
			Detail: detail,
		})
	}
	return peers
}

func (h *Host) handleDeskWorkerPoll(gen uint64, res deskWorkerPollResult) {
	if gen != 0 && gen != h.dsk.pollGen {
		return
	}
	self, ok := desk.Current()
	if !ok {
		h.dsk.cachedPeers = nil
		h.stopDeskPolling()
		h.refreshStatus()
		return
	}
	if res.memberName != "" && (res.memberName != self.Name || res.sessionID != self.SessionID) {
		return
	}
	h.dsk.cachedPeers = res.peers
	prevOnline := h.dsk.hostOnline.Swap(res.hostOnline)
	if prevOnline != res.hostOnline && !h.dsk.explicit.Load() {
		h.syncDeskToolsReload()
		h.requeueDeskReminder()
	}
	if !prevOnline && res.hostOnline && !h.dsk.live.startedAt.IsZero() {
		h.flushDeskLive(true)
	}
	if res.status == desk.Removed {
		desk.Forget()
		h.resetDeskWorkerState()
		h.syncDeskToolsReload()
		h.requeueDeskReminder()
		h.addAnnotation(chat.AnnotationInfo, "Disconnected from Desk")
		h.refreshStatus()
		h.engine.RequestRender()
		return
	}
	if res.status == desk.Joined {
		for _, ctrl := range res.controls {
			if !claimInboxFile(ctrl.File) {
				continue
			}
			h.handleDeskControl(self, ctrl)
			if cur, ok := desk.Current(); ok {
				self = cur
			}
		}
		if len(res.inbox) > 0 {
			h.processDeskInbox(self, res.inbox)
		}
	}
	h.refreshStatus()
	h.engine.RequestRender()
}

func claimInboxFile(path string) bool {
	if path == "" {
		return true
	}
	return os.Remove(path) == nil
}

func isInboundDeskOrPeer(msg desk.Message) bool {
	return msg.From == desk.DeskName || (msg.Origin == desk.OriginPeer && msg.From != "")
}

func (h *Host) peerColorSlot(name string) int {
	if name == "" {
		return 0
	}
	if h.dsk.peerColors == nil {
		h.dsk.peerColors = map[string]int{}
	}
	if slot, ok := h.dsk.peerColors[name]; ok {
		return slot
	}
	slot := len(h.dsk.peerColors)
	h.dsk.peerColors[name] = slot
	return slot
}

func (h *Host) announceHeldInbound(msg desk.Message, suffix string) {
	if h.dsk.announced == nil {
		h.dsk.announced = map[string]bool{}
	}
	if h.dsk.announced[msg.File] {
		return
	}
	h.dsk.announced[msg.File] = true
	line := "From Desk"
	if msg.Origin == desk.OriginPeer && msg.From != "" {
		line = "From @" + msg.From
	}
	if msg.Subject != "" {
		line += ": " + msg.Subject
	}
	h.addAnnotation(chat.AnnotationInfo, line+suffix)
}

func (h *Host) processDeskInbox(self desk.Member, msgs []desk.Message) {
	var valid []desk.Message
	for _, msg := range msgs {
		if !isInboundDeskOrPeer(msg) {
			_ = claimInboxFile(msg.File)
			continue
		}
		valid = append(valid, msg)
	}
	if len(valid) == 0 {
		return
	}
	if self.Hold {
		for _, msg := range valid {
			h.announceHeldInbound(msg, " · waits for you")
		}
		return
	}
	var deliver []desk.Message
	for _, msg := range valid {
		if msg.Origin == desk.OriginPeer && h.dsk.peerUnattended >= maxUnattendedPeerTurns {
			h.announceHeldInbound(msg, fmt.Sprintf(" · paused after %d unattended peer turns; type to resume", maxUnattendedPeerTurns))
			continue
		}
		deliver = append(deliver, msg)
	}
	if len(deliver) > 0 {
		h.deliverDeskMessages(deliver)
	}
}

func (h *Host) handleDeskControl(self desk.Member, ctrl desk.Control) {
	if ctrl.From != desk.DeskName {
		return
	}
	switch ctrl.Action {
	case desk.ActionConfigure:
		if ctrl.Configure != nil {
			h.applyDeskConfigureControl(*ctrl.Configure)
		}

	case desk.ActionApprovalDecision:
		if ctrl.Approval == nil || h.dsk.activeApprovalID == "" || ctrl.Approval.ID != h.dsk.activeApprovalID || h.dsk.resolveApproval == nil {
			return
		}
		var choice overlay.ApprovalChoice
		switch ctrl.Approval.Decision {
		case "allow_once":
			choice = overlay.ApprovalAllowOnce
		case "allow_session":
			if h.dsk.activeApprovalOnceOnly {
				_, _ = desk.Report("approval declined", "session grant is not offered for this once-only prompt", "")
				return
			}
			choice = overlay.ApprovalAllowAlways
		case "allow_project":
			if h.dsk.activeApprovalOnceOnly || !h.dsk.activeApprovalHasRules {
				_, _ = desk.Report("approval declined", "project allow rule is not offered for this prompt", "")
				return
			}
			choice = overlay.ApprovalAllowProject
		case "reject":
			choice = overlay.ApprovalReject
		default:
			return
		}
		h.dsk.resolveApproval(choice)

	case desk.ActionAbort:
		if !h.foregroundBusy() && h.dsk.resolveApproval == nil {
			return
		}
		h.Interrupt()
		if resolve := h.dsk.resolveApproval; resolve != nil {
			resolve(overlay.ApprovalReject)
		}
		h.dsk.lastOutcome = desk.OutcomeCancelled
		h.syncDeskState()
		h.addAnnotation(chat.AnnotationWarning, "Turn interrupted by Desk")

	case desk.ActionRecap:
		if ctrl.Recap != nil {
			h.runDeskRecapDiagnostic(ctrl.Recap)
		}
	}
}

func (h *Host) recordDeskTouchedFile(path string) {
	if h.isDeskHost() || strings.TrimSpace(path) == "" {
		return
	}
	if _, ok := desk.Current(); !ok {
		return
	}
	_ = desk.RecordTouchedFile(h.cwd, path)
}

func (h *Host) publishDeskApproval(view *perm.PermissionRequest, resolve func(overlay.ApprovalChoice)) {
	if h.isDeskHost() || view == nil {
		return
	}
	if _, ok := desk.Current(); !ok {
		return
	}
	h.dsk.activeApprovalID = view.ID
	h.dsk.activeApprovalTool = view.ToolName
	h.dsk.activeApprovalOnceOnly = view.OnceOnly
	h.dsk.activeApprovalHasRules = len(view.AllowRules) > 0
	h.dsk.resolveApproval = resolve
	pa := &desk.PendingApproval{
		ID:               view.ID,
		ToolName:         view.ToolName,
		FilePath:         view.FilePath,
		Description:      view.Description,
		WorkingDirectory: view.WorkingDirectory,
		AllowRules:       slices.Clone(view.AllowRules),
		OnceOnly:         view.OnceOnly,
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
	if h.isDeskHost() {
		return
	}
	if approvalID != "" && h.dsk.activeApprovalID != "" && h.dsk.activeApprovalID != approvalID {
		return
	}
	h.dsk.activeApprovalID = ""
	h.dsk.activeApprovalTool = ""
	h.dsk.activeApprovalOnceOnly = false
	h.dsk.activeApprovalHasRules = false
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

func (h *Host) applyDeskConfigureControl(patch desk.ConfigurePatch) {
	target := strings.TrimSpace(patch.NewName)
	role := strings.TrimSpace(patch.Role)
	groupRaw := strings.TrimSpace(patch.Group)
	modeRaw := strings.TrimSpace(patch.Mode)
	modelRaw := strings.TrimSpace(patch.Model)
	thinkRaw := strings.TrimSpace(patch.Thinking)
	if target == "" && role == "" && groupRaw == "" && modeRaw == "" && modelRaw == "" && thinkRaw == "" {
		return
	}
	var parts []string
	if target != "" {
		if err := desk.Rename(target); err != nil {
			_, _ = desk.Report("configure failed", fmt.Sprintf("could not rename to %q: %v", target, err), "")
		} else {
			if h.session != nil {
				_ = h.session.SetAttrs(context.Background(), session.AttrsPatch{Title: session.SetField(target)})
			}
			h.requeueDeskReminder()
			parts = append(parts, "name → "+target)
		}
	}
	if role != "" {
		_ = desk.Update(func(m *desk.Member) { m.Role = role })
		h.dsk.roleLocked = true
		h.requeueDeskReminder()
		parts = append(parts, "role → "+role)
	}
	if groupRaw != "" {
		if groupRaw == "-" || strings.EqualFold(groupRaw, "none") {
			_ = desk.Update(func(m *desk.Member) { m.Group = "" })
			h.requeueDeskReminder()
			parts = append(parts, "group → none")
		} else if !desk.ValidName(groupRaw) {
			_, _ = desk.Report("configure failed", fmt.Sprintf("invalid group name %q", groupRaw), "")
		} else {
			_ = desk.Update(func(m *desk.Member) { m.Group = groupRaw })
			h.requeueDeskReminder()
			parts = append(parts, "group → "+groupRaw)
		}
	}
	if modeRaw != "" {
		nextMode, valid := setting.ParseOperationMode(modeRaw)
		switch {
		case !valid || nextMode == setting.ModeReadOnly || nextMode == setting.ModeDontAsk:
			_, _ = desk.Report("configure failed", fmt.Sprintf("invalid interactive mode %q (want normal, accept-edits, autopilot, or yolo)", modeRaw), "")
		case nextMode == setting.ModeBypassPermissions && (h.settings == nil || !h.settings.AllowBypass()):
			_, _ = desk.Report("configure declined", "YOLO mode is disabled by allowBypass=false", "")
		default:
			h.applyOperationMode(nextMode)
			h.refreshAutopilotSnapshot()
			h.refreshMissionOffer()
			h.persistSessionState()
			parts = append(parts, "mode → "+nextMode.String())
		}
	}
	if modelRaw != "" {
		if h.foregroundBusy() {
			_, _ = desk.Report("configure failed", fmt.Sprintf("model %q: cannot switch model while a turn is active", modelRaw), "")
		} else if err := h.applyDeskModelSwitch(modelRaw); err != nil {
			_, _ = desk.Report("configure failed", fmt.Sprintf("model %q: %v", modelRaw, err), "")
		} else {
			h.persistSessionState()
			parts = append(parts, "model → "+h.deskModelSummary())
		}
	}
	if thinkRaw != "" {
		if h.foregroundBusy() {
			_, _ = desk.Report("configure failed", fmt.Sprintf("thinking %q: cannot change thinking effort while a turn is active", thinkRaw), "")
		} else if err := h.setThinkingEffort(thinkRaw); err != nil {
			_, _ = desk.Report("configure failed", fmt.Sprintf("thinking %q: %v", thinkRaw, err), "")
		} else {
			h.persistSessionState()
			parts = append(parts, "thinking → "+h.effectiveThinkingEffort())
		}
	}
	if len(parts) > 0 {
		h.syncDeskState()
		h.refreshStatus()
		h.addAnnotation(chat.AnnotationInfo, fmt.Sprintf("Desk updated this session (%s)", strings.Join(parts, ", ")))
	}
}

func (h *Host) applyDeskModelSwitch(raw string) error {
	raw = strings.TrimSpace(raw)
	if setting.IsAutoModel(raw) {
		return h.activateAutoMain()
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
	return h.switchModelErr(*matched)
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
		h.dsk.roleLocked = true
	}
	h.requeueDeskReminder()
	h.syncDeskState()
	h.refreshStatus()
	return nil
}

func (h *Host) deliverDeskMessages(msgs []desk.Message) {
	if h.provider == nil || h.currentModel == nil || h.routing || h.compacting || h.branchSummarizing {
		return
	}
	if h.streaming && (h.runtime == nil || !h.runtime.Active()) {
		return
	}
	var claimed []desk.Message
	hasPeer := false
	for _, msg := range msgs {
		if claimInboxFile(msg.File) {
			claimed = append(claimed, msg)
			if msg.Origin == desk.OriginPeer {
				hasPeer = true
				h.peerColorSlot(msg.From)
			}
		}
	}
	if len(claimed) == 0 {
		return
	}
	if !h.streaming && hasPeer {
		h.dsk.peerUnattended++
	}
	bodies := make([]string, len(claimed))
	for i, msg := range claimed {
		bodies[i] = h.appendInboundMessageNode(msg)
	}
	if h.view.Transcript.PinnedBottom() {
		h.view.Transcript.ScrollToBottom()
	}
	h.syncDeskState()
	for _, body := range bodies {
		h.deliverInboundTurnContent(body)
	}
}

func (h *Host) appendInboundMessageNode(msg desk.Message) string {
	if msg.From == desk.DeskName {
		if c := strings.Join(strings.Fields(strings.TrimSpace(msg.Content)), " "); c != "" {
			h.dsk.prompt.desk = clipRunes(c, 100)
			h.dsk.prompt.preferDesk = true
		}
	} else if msg.Origin == desk.OriginPeer {
		h.peerColorSlot(msg.From)
	}
	body := desk.FormatInbound(msg)
	if chat.IsEnvelope(body) {
		env := chat.NewEnvelope(body, h.agentIdentities, h.agentColors())
		if len(h.dsk.peerColors) > 0 {
			env.SetMemberColors(h.dsk.peerColors)
		}
		env.SetExpanded(h.expanded)
		h.allEnvelopes = append(h.allEnvelopes, env)
		h.appendDocumentNode(env)
	} else if msg.Origin == desk.OriginPeer {
		h.addAnnotation(chat.AnnotationInfo, fmt.Sprintf("Message from @%s", msg.From))
	} else {
		h.addAnnotation(chat.AnnotationInfo, "Message from Desk")
	}
	return body
}

func (h *Host) deliverInboundTurnContent(content string) {
	wasStreaming := h.streaming
	if !wasStreaming {
		if h.foregroundBusy() {
			return
		}
		if err := h.ensureRuntime(); err != nil {
			h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Failed to deliver message: %v", err))
			return
		}
		h.streaming = true
		h.autoFast.startMainTurn()
		h.view.Wait.Start("")
		h.runtime.SetRoute(h.backgroundTurnRouteMeta())
		h.refreshTracker()
		h.syncDeskState()
	}
	msg := core.UserMessage(content, nil)
	if h.reminders != nil {
		h.reminders.RequeueProvider(reminder.ProviderDesk)
		msg = h.reminders.PrepareInput(msg)
	}
	if err := h.runtime.SendInput(runtime.PendingInput{
		Message: msg,
	}); err != nil {
		if !wasStreaming {
			h.streaming = false
			h.view.Wait.Stop()
			h.syncDeskState()
		}
		h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Failed to send message: %v", err))
	}
}

func (h *Host) attachWaitingDeskMessages(input core.Message) core.Message {
	self, ok := desk.Current()
	if !ok {
		return input
	}
	if !self.Hold && len(h.dsk.announced) == 0 && h.dsk.peerUnattended < maxUnattendedPeerTurns {
		return input
	}
	msgs := desk.Inbox()
	if len(msgs) == 0 {
		return input
	}
	var texts []string
	renderedAny := false
	for _, msg := range msgs {
		if !isInboundDeskOrPeer(msg) {
			_ = claimInboxFile(msg.File)
			continue
		}
		if claimInboxFile(msg.File) {
			if !h.dsk.announced[msg.File] {
				texts = append(texts, h.appendInboundMessageNode(msg))
				renderedAny = true
			} else {
				texts = append(texts, desk.FormatInbound(msg))
			}
		}
	}
	if len(texts) == 0 {
		return input
	}
	if renderedAny && h.view.Transcript.PinnedBottom() {
		h.view.Transcript.ScrollToBottom()
	}
	h.dsk.announced = nil
	input.Content = reminder.AppendBlocks(input.Content, texts...)
	h.refreshStatus()
	return input
}

func (h *Host) activeToolNameSorted() string {
	var first string
	for _, tc := range h.activeTools {
		if tc == nil {
			continue
		}
		n := tc.Name()
		if n != "" && (first == "" || n < first) {
			first = n
		}
	}
	return first
}

func (h *Host) deriveDeskStatusText() string {
	switch {
	case h.dsk.activeApprovalID != "":
		if h.dsk.activeApprovalTool != "" {
			return "approval · " + h.dsk.activeApprovalTool
		}
		return "awaiting approval"
	case h.streaming:
		if toolName := h.activeToolNameSorted(); toolName != "" {
			return toolName
		}
		return "thinking"
	case h.dsk.lastOutcome == desk.OutcomeError:
		return "last turn failed"
	default:
		return ""
	}
}

func (h *Host) syncDeskState() {
	if h.isDeskHost() {
		return
	}
	self, ok := desk.Current()
	if !ok {
		return
	}
	state := desk.Idle
	switch {
	case h.dsk.activeApprovalID != "":
		state = desk.Approval
	case h.streaming:
		state = desk.Working
	}
	statusText := h.deriveDeskStatusText()
	sessPath := h.currentSessionPath(self.SessionPath)
	outcome := h.dsk.lastOutcome
	modeName := h.mode.String()
	modelName := h.deskModelSummary()
	if think := h.effectiveThinkingEffort(); think != "" && modelName != "" {
		modelName += " (" + think + ")"
	}

	var newRole string
	var lastPrompt string
	if h.session != nil {
		snap := h.session.Snapshot()
		if lp := latestDeskOrUserPrompt(snap.AllMessages()); lp != "" {
			lp = clipRunes(lp, 100)
			if lp != h.dsk.prompt.local {
				h.dsk.prompt.local = lp
				h.dsk.prompt.preferDesk = false
			}
		} else if lp := strings.TrimSpace(snap.LastUserPrompt()); lp != "" {
			lp = clipRunes(lp, 100)
			if lp != h.dsk.prompt.local {
				h.dsk.prompt.local = lp
				h.dsk.prompt.preferDesk = false
			}
		}
		if !h.dsk.roleLocked && !h.streaming && len(snap.AllMessages()) > 0 {
			if title := strings.TrimSpace(session.GenerateTitle(snap.AllMessages())); title != "" && !strings.EqualFold(title, "Untitled Session") {
				newRole = clipRunes(title, 60)
				h.dsk.roleLocked = true
			}
		}
	}
	if h.dsk.prompt.preferDesk && h.dsk.prompt.desk != "" {
		lastPrompt = h.dsk.prompt.desk
	} else if h.dsk.prompt.local != "" {
		lastPrompt = h.dsk.prompt.local
	} else {
		lastPrompt = h.dsk.prompt.desk
	}

	needUpdate := state != self.State ||
		statusText != self.StatusText ||
		modeName != self.Mode ||
		modelName != self.Model ||
		(h.dsk.gitBranch != "" && h.dsk.gitBranch != self.Branch) ||
		(sessPath != "" && sessPath != self.SessionPath) ||
		outcome != self.LastOutcome ||
		(lastPrompt != "" && lastPrompt != self.LastPrompt) ||
		h.dsk.turnSeq != self.TurnSeq ||
		(newRole != "" && newRole != self.Role)

	if needUpdate {
		stateChanged := state != self.State || self.StateSince.IsZero()
		now := time.Now()
		_ = desk.Update(func(m *desk.Member) {
			m.State = state
			if stateChanged {
				m.StateSince = now
			}
			m.TurnSeq = h.dsk.turnSeq
			m.StatusText = statusText
			m.Mode = modeName
			m.Model = modelName
			if h.dsk.gitBranch != "" {
				m.Branch = h.dsk.gitBranch
			}
			if sessPath != "" {
				m.SessionPath = sessPath
			}
			m.LastOutcome = outcome
			if lastPrompt != "" {
				m.LastPrompt = lastPrompt
			}
			if newRole != "" {
				m.Role = newRole
			}
		})
	}
	h.updateDeskOSCTitle(self.Name, state == desk.Approval)
}

func latestDeskOrUserPrompt(msgs []ai.Message) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if m.Role != ai.RoleUser || len(m.ToolResults()) != 0 {
			continue
		}
		text := strings.TrimSpace(m.Text())
		for _, b := range slices.Backward(reminder.Blocks(text)) {
			prefix, ok := strings.CutSuffix(text, b.Text)
			if !ok || prefix != "" && !strings.HasSuffix(prefix, "\n\n") {
				break
			}
			text = strings.TrimSpace(prefix)
		}
		if text == "" || core.IsOutputLimitResumePrompt(text) {
			continue
		}
		if strings.HasPrefix(text, "<desk-message") {
			if _, rest, ok := strings.Cut(text, ">"); ok {
				if end := strings.Index(rest, "</desk-message>"); end >= 0 {
					rest = rest[:end]
				}
				body := strings.Join(strings.Fields(html.UnescapeString(strings.TrimSpace(rest))), " ")
				if body != "" {
					return body
				}
			}
			continue
		}
		if chat.IsEnvelope(text) {
			continue
		}
		return strings.Join(strings.Fields(text), " ")
	}
	return ""
}

func clipRunes(s string, maxRunes int) string {
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes-1]) + "…"
}

func (h *Host) syncDeskToolsReload() {
	if h.disabledToolsSignature() != h.agentDisabledToolsSig {
		h.agentReloadPending = true
	}
}

func (h *Host) markDeskTurnStarted() {
	if h.isDeskHost() || !h.dsk.live.startedAt.IsZero() {
		return
	}
	if _, ok := desk.Current(); !ok {
		return
	}
	h.dsk.live = deskWorkerLive{
		startedAt: time.Now(),
		phase:     "thinking",
	}
	h.flushDeskLive(true)
}

func (h *Host) appendDeskLiveChunk(phase, chunk string) {
	if h.isDeskHost() || chunk == "" {
		return
	}
	if _, ok := desk.Current(); !ok {
		return
	}
	if h.dsk.live.startedAt.IsZero() {
		h.dsk.live.startedAt = time.Now()
	}
	h.dsk.live.phase = phase
	h.dsk.live.tool = ""
	h.dsk.live.toolArgs = ""
	h.dsk.live.detail = ""
	h.dsk.live.snippet += chunk
	if len(h.dsk.live.snippet) > 640 {
		s := h.dsk.live.snippet[len(h.dsk.live.snippet)-512:]
		for len(s) > 0 && !utf8.RuneStart(s[0]) {
			s = s[1:]
		}
		h.dsk.live.snippet = s
	}
	h.flushDeskLive(false)
}

func compactDeskToolDetail(rawArgs string) string {
	rawArgs = strings.TrimSpace(rawArgs)
	if rawArgs == "" {
		return ""
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(rawArgs), &m); err != nil {
		return ""
	}
	for _, key := range []string{"command", "file_path", "path", "pattern", "url", "description"} {
		if v, ok := m[key].(string); ok && strings.TrimSpace(v) != "" {
			return strings.Join(strings.Fields(v), " ")
		}
	}
	if sel, ok := m["select"].([]any); ok {
		var names []string
		for _, item := range sel {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				names = append(names, strings.Join(strings.Fields(s), " "))
			}
		}
		if len(names) > 0 {
			return strings.Join(names, ", ")
		}
	}
	for _, key := range []string{"query", "server"} {
		if v, ok := m[key].(string); ok && strings.TrimSpace(v) != "" {
			return strings.Join(strings.Fields(v), " ")
		}
	}
	return ""
}

func (h *Host) updateDeskLiveTool(toolName, rawArgs, detail, tail string, force bool) {
	if h.isDeskHost() {
		return
	}
	if _, ok := desk.Current(); !ok {
		return
	}
	if h.dsk.live.startedAt.IsZero() {
		h.dsk.live.startedAt = time.Now()
	}
	if toolName == "" {
		h.dsk.live.phase = "thinking"
		h.dsk.live.tool = ""
		h.dsk.live.toolArgs = ""
		h.dsk.live.detail = ""
	} else {
		h.dsk.live.phase = "tool"
		h.dsk.live.tool = toolName
		if rawArgs != "" {
			h.dsk.live.toolArgs = rawArgs
			h.dsk.live.snippet = ""
		}
		if detail != "" {
			h.dsk.live.detail = detail
		}
		if tail != "" {
			h.dsk.live.snippet = tail
		}
	}
	h.flushDeskLive(force)
}

func (h *Host) flushDeskLive(force bool) {
	if !h.dsk.hostOnline.Load() {
		return
	}
	now := time.Now()
	if !force && now.Sub(h.dsk.live.lastWrite) < 300*time.Millisecond {
		return
	}
	h.dsk.live.lastWrite = now
	_ = desk.WriteLive(desk.Live{
		TurnSeq:   h.dsk.turnSeq + 1,
		Phase:     h.dsk.live.phase,
		Tool:      h.dsk.live.tool,
		ToolArgs:  h.dsk.live.toolArgs,
		Detail:    h.dsk.live.detail,
		Snippet:   h.dsk.live.snippet,
		StartedAt: h.dsk.live.startedAt,
		UpdatedAt: now,
	})
}

func (h *Host) clearDeskLive() {
	if h.isDeskHost() {
		return
	}
	h.dsk.live = deskWorkerLive{}
	desk.ClearLive()
}

func (h *Host) exportDeskRecap(kind, summary, rootCause, nextAction, nextPrompt string) {
	if h.isDeskHost() || strings.TrimSpace(summary) == "" {
		return
	}
	if _, ok := desk.Current(); !ok {
		return
	}
	_ = desk.WriteRecap(desk.Recap{
		TurnSeq:    h.dsk.turnSeq,
		Kind:       kind,
		Summary:    summary,
		RootCause:  rootCause,
		NextAction: nextAction,
		NextPrompt: nextPrompt,
		UpdatedAt:  time.Now(),
	})
	h.dsk.lastRecapTurn = h.dsk.turnSeq
	h.dsk.lastRecapKind = kind
}

func (h *Host) recordDeskTurnOutcome(stopErr error, stopReason core.StopReason) {
	if h.isDeskHost() {
		return
	}
	h.clearDeskLive()
	h.dsk.turnSeq++
	if b := h.currentGitBranch(); b != "" {
		h.dsk.gitBranch = b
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

func sanitizeOSCTitle(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if !unicode.IsControl(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func (h *Host) writeOSCTitle(title string) {
	if title == h.dsk.oscLastTitle {
		return
	}
	seq := []byte("\x1b]2;" + sanitizeOSCTitle(title) + "\x07")
	if h.terminal != nil {
		_, _ = h.terminal.Write(seq)
		h.dsk.oscLastTitle = title
		return
	}
	if isTTYStdout() {
		_, _ = os.Stdout.Write(seq)
		h.dsk.oscLastTitle = title
	}
}

func (h *Host) updateDeskOSCTitle(name string, approval bool) {
	clean := sanitizeOSCTitle(name)
	if approval {
		h.writeOSCTitle("san · " + clean + " [approval]")
		h.dsk.oscTitleActive = true
	} else if h.dsk.oscTitleActive {
		h.writeOSCTitle("san · " + clean)
		h.dsk.oscTitleActive = false
	}
}

func (h *Host) clearDeskOSCTitle() {
	if h.dsk.oscTitleActive {
		h.writeOSCTitle("san")
		h.dsk.oscTitleActive = false
	}
}

func isTTYStdout() bool {
	st, err := os.Stdout.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

func (h *Host) exitDesk() {
	if h.isDeskHost() {
		h.exitDeskHost()
		return
	}
	h.stopDeskPolling()
	h.clearDeskOSCTitle()
	if _, ok := desk.Current(); !ok {
		return
	}
	hasMessages := false
	if h.session != nil {
		snap := h.session.Snapshot()
		hasMessages = len(snap.AllMessages()) > 0
	}
	if sessPath := h.currentSessionPath(""); sessPath != "" && hasMessages {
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
	if h.isDeskHost() {
		return
	}
	self, ok := desk.Current()
	if !ok || self.SessionID == h.sessionID() {
		return
	}
	if self.SessionPath == "" {
		_ = desk.Leave()
	} else {
		desk.Release()
	}
	h.resetDeskWorkerState()
	h.syncDeskToolsReload()
	h.requeueDeskReminder()
	h.refreshStatus()
}

func (h *Host) reclaimDeskOnResume() {
	if h.isDeskHost() || h.runOpts.DeskMode == setting.DeskModeOff {
		return
	}
	sid := h.sessionID()
	if sid == "" {
		return
	}
	h.releaseDeskOnSwitch()
	for _, m := range desk.Members() {
		if m.SessionID == sid {
			reclaimed, err := desk.Reclaim(m.Name)
			if err != nil {
				h.addAnnotation(chat.AnnotationWarning, fmt.Sprintf("Could not reconnect to Desk as %s: %v", m.Name, err))
				return
			}
			h.dsk.explicit.Store(h.runOpts.DeskMode == setting.DeskModeJoin)
			h.dsk.hostOnline.Store(desk.HostOnline())
			h.dsk.turnSeq = reclaimed.TurnSeq
			if strings.TrimSpace(reclaimed.Role) != "" && !strings.EqualFold(reclaimed.Role, "Untitled Session") {
				h.dsk.roleLocked = true
			}
			h.syncDeskToolsReload()
			h.requeueDeskReminder()
			h.startDeskPolling()
			h.syncDeskState()
			h.addAnnotation(chat.AnnotationInfo, fmt.Sprintf("Reconnected to Desk as %s", reclaimed.Name))
			h.refreshStatus()
			return
		}
	}
	h.autoJoinDeskIfConfigured()
}

func (h *Host) deskStatusSnapshot() (selfName string, online, hold bool, waiting int) {
	if h.isDeskHost() {
		return "", false, false, 0
	}
	self, ok := desk.Current()
	online = h.dsk.hostOnline.Load()
	waiting = len(h.dsk.announced)
	if !ok || (!h.dsk.explicit.Load() && !online && !self.Hold && waiting == 0) {
		return "", false, false, 0
	}
	return self.Name, online, self.Hold, waiting
}

func (h *Host) handleDeskCommand(rawArgs string) {
	if h.isDeskHost() {
		h.handleDeskBriefCommand()
		return
	}
	fields := strings.Fields(rawArgs)
	if len(fields) == 0 {
		if self, ok := desk.Current(); ok {
			online := desk.HostOnline()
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
			h.addAnnotation(chat.AnnotationInfo, fmt.Sprintf("Desk: %s · role: %s · group: %s · hold: %s · host: %s\nUse /desk group <tag|off>, /desk hold on|off, or /desk off.",
				self.Name, self.Role, grp, hold, status))
			return
		}
		if err := h.joinDesk("", "", false, true, true); err != nil {
			h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Could not join Desk: %v", err))
		}
		return
	}

	switch fields[0] {
	case "off", "leave":
		if _, ok := desk.Current(); !ok {
			h.addAnnotation(chat.AnnotationInfo, "Not connected to Desk.")
			return
		}
		h.resetDeskWorkerState()
		_ = desk.Leave()
		h.syncDeskToolsReload()
		h.requeueDeskReminder()
		h.refreshStatus()
		h.addAnnotation(chat.AnnotationInfo, "Disconnected from Desk.")

	case "group":
		self, ok := desk.Current()
		if !ok {
			h.addAnnotation(chat.AnnotationWarning, "Not connected to Desk. Run /desk first.")
			return
		}
		if len(fields) < 2 {
			if self.Group == "" {
				h.addAnnotation(chat.AnnotationInfo, "No group tag set. Usage: /desk group <tag> (bridge peers across repos) or /desk group off")
			} else {
				h.addAnnotation(chat.AnnotationInfo, fmt.Sprintf("Group tag: %s (use /desk group <tag> to switch or /desk group off to clear)", self.Group))
			}
			return
		}
		tag := strings.TrimSpace(fields[1])
		if tag == "-" || strings.EqualFold(tag, "off") || strings.EqualFold(tag, "none") {
			if err := desk.Update(func(m *desk.Member) { m.Group = "" }); err != nil {
				h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Desk update failed: %v", err))
				return
			}
			h.requeueDeskReminder()
			h.syncDeskState()
			h.refreshStatus()
			h.addAnnotation(chat.AnnotationInfo, "Cleared group tag (Peer scoped to current repo/worktree).")
			return
		}
		if !desk.ValidName(tag) {
			h.addAnnotation(chat.AnnotationWarning, fmt.Sprintf("Invalid group tag %q (use letters, digits, '-' or '_').", tag))
			return
		}
		if err := desk.Update(func(m *desk.Member) { m.Group = tag }); err != nil {
			h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Desk update failed: %v", err))
			return
		}
		h.requeueDeskReminder()
		h.syncDeskState()
		h.refreshStatus()
		h.addAnnotation(chat.AnnotationInfo, fmt.Sprintf("Group tag set to %s (peers with group:%s can now collaborate across repos).", tag, tag))

	case "hold":
		if _, ok := desk.Current(); !ok {
			h.addAnnotation(chat.AnnotationWarning, "Not connected to Desk. Run /desk first.")
			return
		}
		if len(fields) < 2 || (fields[1] != "on" && fields[1] != "off") {
			h.addAnnotation(chat.AnnotationInfo, "Usage: /desk hold on|off")
			return
		}
		hold := fields[1] == "on"
		if err := desk.Update(func(m *desk.Member) { m.Hold = hold }); err != nil {
			h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Desk update failed: %v", err))
			return
		}
		if hold {
			h.addAnnotation(chat.AnnotationInfo, "Hold is on: Desk and peer messages wait until you next type.")
		} else {
			h.dsk.announced = nil
			h.addAnnotation(chat.AnnotationInfo, "Hold is off: Desk and peer messages deliver immediately.")
		}
		h.requeueDeskReminder()
		h.refreshStatus()

	default:
		name, role, hold, unknown := parseDeskArgs(fields)
		if unknown != "" {
			h.addAnnotation(chat.AnnotationWarning, fmt.Sprintf("Unknown /desk flag %q. Usage: /desk [name] [--as NAME] [--role TEXT] [--hold]", unknown))
			return
		}
		if _, ok := desk.Current(); ok {
			if name == "" && role == "" && !hold {
				h.addAnnotation(chat.AnnotationInfo, "Usage: /desk [name] [--role TEXT] [--hold] | /desk off | /desk hold on|off")
				return
			}
			if name != "" {
				if err := desk.Rename(name); err != nil {
					h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Desk rename failed: %v", err))
					return
				}
			}
			if role != "" || hold {
				if err := desk.Update(func(m *desk.Member) {
					if role != "" {
						m.Role = role
						h.dsk.roleLocked = true
					}
					if hold {
						m.Hold = true
					}
				}); err != nil {
					h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Desk update failed: %v", err))
					return
				}
			}
			h.requeueDeskReminder()
			h.syncDeskState()
			h.refreshStatus()
			h.addAnnotation(chat.AnnotationInfo, "Updated Desk registration.")
			return
		}
		if err := h.joinDesk(name, role, hold, true, true); err != nil {
			h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Could not join Desk: %v", err))
		}
	}
}

func parseDeskArgs(args []string) (name, role string, hold bool, unknown string) {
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
			if strings.HasPrefix(args[i], "--") {
				return "", "", false, args[i]
			}
			if name == "" {
				name = strings.TrimPrefix(args[i], "@")
			}
		}
	}
	return name, role, hold, ""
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
			{"off", "disconnect from Desk", joined},
			{"group", "tag: bridge peers across repos · off: repo-only", joined},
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
	if sub == "hold" && joined {
		var out []chat.CommandSuggestion
		for _, opt := range []struct{ val, desc string }{
			{"on", "hold incoming Desk and peer messages until you type"},
			{"off", "deliver incoming Desk messages immediately"},
		} {
			if strings.HasPrefix(opt.val, strings.TrimSpace(rest)) {
				out = append(out, chat.CommandSuggestion{Name: "/desk hold " + opt.val, Description: opt.desc})
			}
		}
		return out
	}
	if !joined {
		trailingSpace := strings.HasSuffix(args, " ")
		fields := strings.Fields(args)
		partial := ""
		base := strings.TrimSpace(args)
		if !trailingSpace && len(fields) > 0 && strings.HasPrefix(fields[len(fields)-1], "-") {
			partial = fields[len(fields)-1]
			base = strings.Join(fields[:len(fields)-1], " ")
		}
		var out []chat.CommandSuggestion
		for _, f := range []struct{ flag, desc string }{
			{"--as", "NAME · member name in Desk"},
			{"--role", "TEXT · what this session owns"},
			{"--hold", "hold incoming Desk messages until you type"},
		} {
			if slices.Contains(fields, f.flag) {
				continue
			}
			if partial != "" && !strings.HasPrefix(f.flag, partial) {
				continue
			}
			name := "/desk " + f.flag
			if base != "" {
				name = "/desk " + base + " " + f.flag
			}
			out = append(out, chat.CommandSuggestion{Name: name, Description: f.desc})
		}
		return out
	}
	return nil
}
