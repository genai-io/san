package tui

import (
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/app/tui/overlay"
	"github.com/genai-io/san/internal/desk"
	"github.com/genai-io/san/internal/setting"
	"github.com/genai-io/san/internal/tool/perm"
	"github.com/genai-io/tui-go"
)

const (
	deskApprovalAlertAfter   = 60 * time.Second
	deskBroadcastTTL         = 10 * time.Minute
	deskMaxRecentReports     = 12
	deskMaxMemberErrorStreak = 3
	deskWakeFuseWindow       = 2 * time.Minute
	deskWakeFuseLimit        = 10
	deskMaxWakeQueue         = 16
	deskWelcomeText          = "San Desk · talk naturally to coordinate sessions, @name to message directly, Tab to flip pages, / for commands"
)

type deskWatchRule struct {
	ID       string
	Sources  []string
	Done     map[string]bool
	Outcomes map[string]desk.Outcome
	On       string
	Target   string
	Prompt   string
}

type deskWakeEvent struct {
	display     string
	prompt      string
	advisorOnly bool
	fromWatch   bool
}

type deskBroadcastTrack struct {
	ID       string
	Expected map[string]bool
	Replies  map[string]string
	SentAt   time.Time
}

type deskMemberViewCache struct {
	path     string
	size     int64
	modTime  time.Time
	metaHash string
}

type remoteDeskApproval struct {
	memberName string
	approvalID string
	prompt     *overlay.Approval
}

type deskHostState struct {
	activePage        string
	members           map[string]desk.Member
	ordered           []string
	unread            map[string]bool
	approvalSince     map[string]time.Time
	approvalAlerted   map[string]bool
	errorAlerted      map[string]bool
	conflictAlerted   map[string]bool
	broadcasts        map[string]*deskBroadcastTrack
	recentReports     []desk.Message
	activeApproval    *remoteDeskApproval
	answeredApprovals map[string]bool

	autonomy          setting.DeskAutonomy
	autoTurnAdvisor   atomic.Bool
	autoWakeTimes     []time.Time
	autoPauseNotified bool
	memberErrorStreak map[string]int
	memberAutoMuted   map[string]bool
	wakeQueue         []deskWakeEvent

	stateMu   sync.RWMutex
	watchMu   sync.Mutex
	watches   []deskWatchRule
	nextWatch int
	bcastMu   sync.Mutex

	savedDeskNodes []tui.Component
	deskScrollTop  int
	deskPinned     bool
	memberCache    deskMemberViewCache
	memberLoadGen  uint64

	animNeeded atomic.Bool
	pollStop   chan struct{}
	animStop   chan struct{}
}

type deskHostPollResult struct {
	members []desk.Member
	inbox   []desk.Message
}

func (h *Host) deskViewingMemberPage() bool {
	return h.deskMode != nil && h.deskMode.activePage != chat.DeskTargetDesk
}

func (h *Host) initDeskHost() error {
	if !h.isDeskHost() {
		return nil
	}
	if err := desk.ClaimDesk(); err != nil {
		return err
	}
	_ = desk.PruneStale(desk.DefaultStaleAge)

	dm := &deskHostState{
		activePage:        chat.DeskTargetDesk,
		members:           map[string]desk.Member{},
		unread:            map[string]bool{},
		approvalSince:     map[string]time.Time{},
		approvalAlerted:   map[string]bool{},
		errorAlerted:      map[string]bool{},
		conflictAlerted:   map[string]bool{},
		broadcasts:        map[string]*deskBroadcastTrack{},
		answeredApprovals: map[string]bool{},
		memberErrorStreak: map[string]int{},
		memberAutoMuted:   map[string]bool{},
		autonomy:          h.settings.DeskAutonomy(),
		deskPinned:        true,
	}
	h.deskMode = dm
	h.view.enableDeskBar(h.selectDeskPage)
	h.view.Welcome = nil
	hasHistory := false
	if h.session != nil {
		snap := h.session.Snapshot()
		hasHistory = snap.HasMessages() || (h.sessions != nil && len(h.sessions.ChatRows(snap)) > 0)
	}
	if !hasHistory {
		h.view.Document.Clear()
		h.view.Document.Append(chat.NewAnnotation(chat.AnnotationInfo, deskWelcomeText))
	}
	h.engine.SetRoot(h.view.Root)

	for _, m := range desk.Members() {
		dm.members[m.Name] = m
		if m.Online() && m.State == desk.Approval {
			dm.approvalSince[m.Name] = time.Now()
		}
		if m.LastOutcome == desk.OutcomeError {
			dm.errorAlerted[m.Name] = true
		}
	}
	h.syncDeskBar()
	h.refreshStatus()
	h.syncRemoteDeskApprovals()
	return nil
}

func (h *Host) startDeskHostLoops() {
	if !h.isDeskHost() || h.deskMode == nil {
		return
	}
	dm := h.deskMode
	if dm.pollStop == nil {
		stop := make(chan struct{})
		dm.pollStop = stop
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
					res := pollDeskHostOffUI()
					select {
					case <-stop:
						return
					default:
					}
					h.engine.Update(func() {
						h.handleDeskHostPoll(res)
					})
				}
			}
		}()
	}
	if dm.animStop == nil {
		stop := make(chan struct{})
		dm.animStop = stop
		go func() {
			ticker := time.NewTicker(140 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-stop:
					return
				case <-ticker.C:
					if h.engine == nil {
						return
					}
					if !dm.animNeeded.Load() {
						continue
					}
					h.engine.Update(func() {
						if h.deskBarNeedsAnimation() && h.view != nil && h.view.DeskBar != nil {
							h.view.DeskBar.AdvanceFrame()
							h.engine.RequestRender()
						}
					})
				}
			}
		}()
	}
}

func (h *Host) stopDeskHostLoops() {
	if h.deskMode == nil {
		return
	}
	if h.deskMode.pollStop != nil {
		close(h.deskMode.pollStop)
		h.deskMode.pollStop = nil
	}
	if h.deskMode.animStop != nil {
		close(h.deskMode.animStop)
		h.deskMode.animStop = nil
	}
}

func (h *Host) exitDeskHost() {
	h.stopDeskHostLoops()
	desk.ReleaseDesk()
}

func pollDeskHostOffUI() deskHostPollResult {
	return deskHostPollResult{
		members: desk.Members(),
		inbox:   desk.DeskInbox(),
	}
}

func (h *Host) deskBarNeedsAnimation() bool {
	if h.deskMode == nil {
		return false
	}
	for _, m := range h.deskMode.members {
		if m.Online() && (m.State == desk.Working || m.State == desk.Approval || h.deskMode.unread[m.Name]) {
			return true
		}
	}
	return false
}

func (h *Host) handleDeskHostPoll(res deskHostPollResult) {
	dm := h.deskMode
	if dm == nil {
		return
	}
	prev := maps.Clone(dm.members)
	next := make(map[string]desk.Member, len(res.members))
	bySessionID := make(map[string]desk.Member, len(res.members))
	for _, m := range res.members {
		next[m.Name] = m
		if m.SessionID != "" {
			bySessionID[m.SessionID] = m
		}
	}
	dm.stateMu.Lock()
	dm.members = next
	dm.stateMu.Unlock()

	// Detect renames by SessionID so watches, unread flags, and activePage stay coherent.
	renamed := map[string]string{}
	for oldName, oldMem := range prev {
		if _, exists := dm.members[oldName]; exists || oldMem.SessionID == "" {
			continue
		}
		if newMem, ok := bySessionID[oldMem.SessionID]; ok && newMem.Name != oldName {
			renamed[oldName] = newMem.Name
		}
	}
	if len(renamed) > 0 {
		h.renameDeskWatches(renamed)
	}
	for oldName, newName := range renamed {
		if dm.unread[oldName] {
			dm.unread[newName] = true
		}
		if t, ok := dm.approvalSince[oldName]; ok {
			dm.approvalSince[newName] = t
		}
		if dm.approvalAlerted[oldName] {
			dm.approvalAlerted[newName] = true
		}
		if dm.errorAlerted[oldName] {
			dm.errorAlerted[newName] = true
		}
		if streak := dm.memberErrorStreak[oldName]; streak > 0 {
			dm.memberErrorStreak[newName] = streak
		}
		if dm.memberAutoMuted[oldName] {
			dm.memberAutoMuted[newName] = true
		}
		if dm.activePage == oldName {
			dm.activePage = newName
			h.view.Composer.SetPromptTarget(newName)
		}
	}
	h.pruneDeskWatchesForMissing(dm.members)

	// Prune maps for departed members so dead keys never leak or pollute reused names.
	for name := range dm.unread {
		if name != chat.DeskTargetDesk {
			if _, ok := dm.members[name]; !ok {
				delete(dm.unread, name)
			}
		}
	}
	for name := range dm.approvalSince {
		if _, ok := dm.members[name]; !ok {
			delete(dm.approvalSince, name)
		}
	}
	for name := range dm.approvalAlerted {
		if _, ok := dm.members[name]; !ok {
			delete(dm.approvalAlerted, name)
		}
	}
	for name := range dm.errorAlerted {
		if _, ok := dm.members[name]; !ok {
			delete(dm.errorAlerted, name)
		}
	}
	for name := range dm.memberErrorStreak {
		if _, ok := dm.members[name]; !ok {
			delete(dm.memberErrorStreak, name)
		}
	}
	for name := range dm.memberAutoMuted {
		if _, ok := dm.members[name]; !ok {
			delete(dm.memberAutoMuted, name)
		}
	}

	if dm.activePage != chat.DeskTargetDesk {
		if _, stillThere := dm.members[dm.activePage]; !stillThere {
			h.selectDeskPage(chat.DeskTargetDesk)
		}
	}

	now := time.Now()
	for name, m := range dm.members {
		online := m.Online()
		was, had := prev[name]
		if !had && m.SessionID != "" {
			for oldName, newName := range renamed {
				if newName == name {
					was, had = prev[oldName], true
					break
				}
			}
		}

		if online && m.State == desk.Approval {
			if _, ok := dm.approvalSince[name]; !ok {
				dm.approvalSince[name] = now
			} else if !dm.approvalAlerted[name] && now.Sub(dm.approvalSince[name]) >= deskApprovalAlertAfter {
				dm.approvalAlerted[name] = true
				h.addAnnotation(chat.AnnotationWarning, fmt.Sprintf("%s has been waiting on approval for >60s", name))
			}
		} else {
			delete(dm.approvalSince, name)
			delete(dm.approvalAlerted, name)
		}

		if m.State == desk.Working {
			delete(dm.errorAlerted, name)
		}
		if had && (was.State == desk.Working || was.State == desk.Approval) && m.State == desk.Idle {
			if m.LastOutcome == desk.OutcomeOK {
				delete(dm.memberErrorStreak, name)
				delete(dm.memberAutoMuted, name)
			} else if m.LastOutcome == desk.OutcomeError && !dm.errorAlerted[name] {
				dm.errorAlerted[name] = true
				h.addAnnotation(chat.AnnotationWarning, fmt.Sprintf("%s finished with an error · ask me to inspect %s or flip to its page", name, name))
				if dm.autonomy == setting.DeskAutonomyAssist || dm.autonomy == setting.DeskAutonomyAuto {
					dm.memberErrorStreak[name]++
					if dm.memberErrorStreak[name] > deskMaxMemberErrorStreak {
						if !dm.memberAutoMuted[name] {
							dm.memberAutoMuted[name] = true
							h.addAnnotation(chat.AnnotationWarning, fmt.Sprintf("Auto-wakeup paused for %s after %d consecutive errors · inspect %s or reply to reset", name, deskMaxMemberErrorStreak, name))
						}
					} else {
						h.queueDeskWakeup(deskWakeEvent{
							display:     fmt.Sprintf("◎ Event · %s finished with an error", name),
							prompt:      fmt.Sprintf("<desk-event type=\"error\" member=%q>Session %s finished with an error. Inspect its recent transcript tail with DeskSession(action=\"inspect\") and briefly summarize the failure and recommended next step.</desk-event>", name, name),
							advisorOnly: dm.autonomy == setting.DeskAutonomyAssist,
						})
					}
				}
			}
			h.evaluateDeskWatches(name, m)
		}
	}

	h.checkDeskFileOverlaps(res.members)
	h.pruneExpiredBroadcasts(now)

	if len(res.inbox) > 0 {
		h.handleDeskReports(res.inbox)
	}

	if dm.activePage != chat.DeskTargetDesk {
		h.refreshActiveMemberPageIfChanged()
	}

	h.syncDeskBar()
	h.refreshStatus()
	h.syncRemoteDeskApprovals()
	if h.engine != nil {
		h.engine.RequestRender()
	}
}

func (h *Host) syncRemoteDeskApprovals() {
	dm := h.deskMode
	if dm == nil || h.view == nil {
		return
	}
	type pendingItem struct {
		member   desk.Member
		approval desk.PendingApproval
	}
	var queue []pendingItem
	activeIDs := map[string]bool{}
	for _, name := range dm.ordered {
		m := dm.members[name]
		if !m.Online() || m.PendingApproval == nil || m.PendingApproval.ID == "" {
			continue
		}
		activeIDs[m.PendingApproval.ID] = true
		if dm.answeredApprovals[m.PendingApproval.ID] {
			continue
		}
		queue = append(queue, pendingItem{member: m, approval: *m.PendingApproval})
	}
	for id := range dm.answeredApprovals {
		if !activeIDs[id] {
			delete(dm.answeredApprovals, id)
		}
	}

	// Dismiss stale remote approval card if the worker resolved it locally.
	if dm.activeApproval != nil {
		cur := dm.activeApproval
		m, ok := dm.members[cur.memberName]
		stillPending := ok && m.Online() && m.PendingApproval != nil && m.PendingApproval.ID == cur.approvalID
		if !stillPending {
			dm.activeApproval = nil
			h.dismissDockedPromptIf(cur.prompt)
		} else {
			cur.prompt.SetPendingCount(len(queue))
			return
		}
	}

	if len(queue) == 0 || h.promptActive() {
		return
	}
	chosen := queue[0]
	for _, item := range queue {
		if item.member.Name == dm.activePage {
			chosen = item
			break
		}
	}
	pa := chosen.approval
	memberName := chosen.member.Name
	view := &perm.PermissionRequest{
		ID:               pa.ID,
		ToolName:         pa.ToolName,
		FilePath:         pa.FilePath,
		Description:      pa.Description,
		CallerAgent:      memberName,
		WorkingDirectory: pa.WorkingDirectory,
		AllowRules:       slices.Clone(pa.AllowRules),
		OnceOnly:         pa.OnceOnly,
	}
	if pa.Command != "" {
		view.BashMeta = &perm.BashMetadata{Command: pa.Command}
	}
	var prompt *overlay.Approval
	prompt = overlay.NewApproval(view, func(choice overlay.ApprovalChoice) {
		var decision string
		switch choice {
		case overlay.ApprovalAllowOnce:
			decision = "allow_once"
		case overlay.ApprovalAllowAlways:
			decision = "allow_session"
		case overlay.ApprovalAllowProject:
			decision = "allow_project"
		default:
			decision = "reject"
		}
		dm.activeApproval = nil
		h.dismissDockedPromptIf(prompt)
		target := memberName
		err := desk.SendApprovalDecision(target, pa.ID, decision)
		if err != nil {
			// If the worker renamed since the last poll, resolve by PendingApproval.ID and retry once.
			for _, cur := range desk.Members() {
				if cur.Online() && cur.PendingApproval != nil && cur.PendingApproval.ID == pa.ID {
					target = cur.Name
					err = desk.SendApprovalDecision(target, pa.ID, decision)
					break
				}
			}
		}
		if err != nil {
			h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Failed to relay approval to %s: %v", target, err))
		} else {
			dm.answeredApprovals[pa.ID] = true
			verb := "Approved"
			if decision == "reject" {
				verb = "Rejected"
			}
			h.addAnnotation(chat.AnnotationInfo, fmt.Sprintf("%s %s (%s) on %s", verb, pa.ToolName, decision, target))
		}
		h.syncRemoteDeskApprovals()
		if h.engine != nil {
			h.engine.RequestRender()
		}
	})
	prompt.SetPendingCount(len(queue))
	dm.activeApproval = &remoteDeskApproval{
		memberName: memberName,
		approvalID: pa.ID,
		prompt:     prompt,
	}
	h.showDockedPrompt(prompt)
}

func (h *Host) handleDeskReports(msgs []desk.Message) {
	dm := h.deskMode
	if dm == nil || len(msgs) == 0 {
		return
	}
	var pendingWakeups []deskWakeEvent
	var completedBroadcasts []string
	dm.stateMu.Lock()
	for _, msg := range msgs {
		dm.recentReports = append(dm.recentReports, msg)
		if len(dm.recentReports) > deskMaxRecentReports {
			dm.recentReports = dm.recentReports[len(dm.recentReports)-deskMaxRecentReports:]
		}
	}
	dm.stateMu.Unlock()
	desk.Delivered(msgs)

	for _, msg := range msgs {
		if dm.activePage != msg.From {
			dm.unread[msg.From] = true
		}
		broadcastID := ""
		if msg.Broadcast != nil {
			broadcastID = msg.Broadcast.ID
		}
		in := chat.NewDeskInbound(msg.From, msg.Subject, broadcastID, msg.Content)
		in.SetExpanded(h.expanded)
		h.allDeskInbounds = append(h.allDeskInbounds, in)
		h.appendDocumentNode(in)
		h.persistDeskAnnotation(chat.FormatDeskInboundAnnotation(msg.From, msg.Subject, broadcastID, msg.Content))
		if broadcastID != "" {
			if ev, ok := h.recordBroadcastReply(broadcastID, msg); ok {
				completedBroadcasts = append(completedBroadcasts, broadcastID)
				pendingWakeups = append(pendingWakeups, ev)
			}
		} else if dm.autonomy == setting.DeskAutonomyAuto {
			pendingWakeups = append(pendingWakeups, deskWakeEvent{
				display:     fmt.Sprintf("◎ Event · report from %s", msg.From),
				prompt:      fmt.Sprintf("<desk-event type=\"report\" member=%q>New worker report arrived:\n%s\nReview this report and coordinate any next step or summarize briefly for the user.</desk-event>", msg.From, desk.FormatReport(msg)),
				advisorOnly: false,
			})
		}
	}
	_ = completedBroadcasts
	for _, ev := range pendingWakeups {
		h.queueDeskWakeup(ev)
	}
}

func (h *Host) registerBroadcastTracker(id string, delivered []string) {
	if h.deskMode == nil || id == "" {
		return
	}
	exp := make(map[string]bool, len(delivered))
	for _, n := range delivered {
		exp[n] = true
	}
	h.deskMode.bcastMu.Lock()
	h.deskMode.broadcasts[id] = &deskBroadcastTrack{
		ID:       id,
		Expected: exp,
		Replies:  map[string]string{},
		SentAt:   time.Now(),
	}
	h.deskMode.bcastMu.Unlock()
}

func (h *Host) pruneExpiredBroadcasts(now time.Time) {
	dm := h.deskMode
	if dm == nil {
		return
	}
	dm.bcastMu.Lock()
	for id, tr := range dm.broadcasts {
		if now.Sub(tr.SentAt) > deskBroadcastTTL {
			delete(dm.broadcasts, id)
			continue
		}
		anyPendingOnline := false
		for name := range tr.Expected {
			if _, replied := tr.Replies[name]; replied {
				continue
			}
			if m, ok := dm.members[name]; ok && m.Online() {
				anyPendingOnline = true
				break
			}
		}
		if !anyPendingOnline {
			delete(dm.broadcasts, id)
		}
	}
	dm.bcastMu.Unlock()
}

func (h *Host) recordBroadcastReply(broadcastID string, msg desk.Message) (deskWakeEvent, bool) {
	if h.deskMode == nil || broadcastID == "" {
		return deskWakeEvent{}, false
	}
	h.deskMode.bcastMu.Lock()
	tr, ok := h.deskMode.broadcasts[broadcastID]
	if !ok {
		h.deskMode.bcastMu.Unlock()
		return deskWakeEvent{}, false
	}
	if !tr.Expected[msg.From] {
		h.deskMode.bcastMu.Unlock()
		return deskWakeEvent{}, false
	}
	tr.Replies[msg.From] = strings.TrimSpace(msg.Content)
	done := len(tr.Expected) > 0
	for name := range tr.Expected {
		if _, ok := tr.Replies[name]; !ok {
			done = false
			break
		}
	}
	var summary string
	var untrustedLines []string
	if done {
		var lines []string
		lines = append(lines, fmt.Sprintf("Broadcast %s complete (%d/%d replies):", tr.ID, len(tr.Replies), len(tr.Expected)))
		names := make([]string, 0, len(tr.Replies))
		for n := range tr.Replies {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			first, _, _ := strings.Cut(tr.Replies[n], "\n")
			lines = append(lines, fmt.Sprintf("  %s: %s", n, first))
			untrustedLines = append(untrustedLines, desk.FormatUntrustedExcerpt(n, tr.Replies[n]))
		}
		summary = strings.Join(lines, "\n")
		delete(h.deskMode.broadcasts, tr.ID)
	}
	h.deskMode.bcastMu.Unlock()
	if summary != "" {
		h.addAnnotation(chat.AnnotationInfo, summary)
		if h.deskMode.autonomy == setting.DeskAutonomyAssist || h.deskMode.autonomy == setting.DeskAutonomyAuto {
			return deskWakeEvent{
				display:     fmt.Sprintf("◎ Event · broadcast %s complete", broadcastID),
				prompt:      fmt.Sprintf("<desk-event type=\"broadcast_complete\" id=%q>\n%s\nSummarize the collected replies concisely and highlight any blockers or next steps.</desk-event>", broadcastID, strings.Join(untrustedLines, "\n")),
				advisorOnly: h.deskMode.autonomy == setting.DeskAutonomyAssist,
			}, true
		}
	}
	return deskWakeEvent{}, false
}

func (h *Host) checkDeskFileOverlaps(members []desk.Member) {
	dm := h.deskMode
	if dm == nil {
		return
	}
	overlaps := desk.FindFileOverlaps(members)
	active := make(map[string]bool, len(overlaps))
	for _, ov := range overlaps {
		key := ov.Path + "|" + strings.Join(ov.Members, ",")
		active[key] = true
		if dm.conflictAlerted[key] {
			continue
		}
		dm.conflictAlerted[key] = true
		h.addAnnotation(chat.AnnotationWarning, fmt.Sprintf("File overlap: %s all edited %s", strings.Join(ov.Members, ", "), ov.Path))
	}
	for k := range dm.conflictAlerted {
		if !active[k] {
			delete(dm.conflictAlerted, k)
		}
	}
}
