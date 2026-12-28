package tui

import (
	"context"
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
	path            string
	size            int64
	modTime         time.Time
	metaHash        string
	terminalHash    string
	termCapInFlight bool
	renderedRows    int
	headerNode      *chat.Annotation
	liveFooter      *chat.DeskLiveFooter
	pendingOutbound []tui.Component
}

type remoteDeskApproval struct {
	memberName string
	approvalID string
	prompt     *overlay.Approval
}

type deskSentPrompt struct {
	text    string
	turnSeq uint64
}

type deskHostState struct {
	activePage        string
	members           map[string]desk.Member
	lives             map[string]*desk.Live
	recaps            map[string]*desk.Recap
	ordered           []string
	unread            map[string]bool
	approvalSince     map[string]time.Time
	approvalAlerted   map[string]bool
	errorAlerted      map[string]bool
	conflictAlerted   map[string]bool
	lastNotifiedTurn  map[string]uint64
	broadcasts        map[string]*deskBroadcastTrack
	recentReports     []desk.Message
	lastSent          map[string]deskSentPrompt
	activeApproval    *remoteDeskApproval
	answeredApprovals map[string]bool

	attention           []*attentionItem
	focusedAttentionKey string
	lastHandledGroup    string
	events              []deskEventEntry

	autonomy          setting.DeskAutonomy
	autoTurnAdvisor   atomic.Bool
	autoWakeActive    bool
	batchingPoll      bool
	autoWakeTimes     []time.Time
	autoPauseNotified bool
	memberErrorStreak map[string]int
	memberAutoMuted   map[string]bool
	wakeQueue         []deskWakeEvent

	stateMu     sync.RWMutex
	watchMu     sync.Mutex
	watches     []deskWatchRule
	nextWatch   int
	broadcastMu sync.Mutex

	savedDeskNodes []tui.Component
	deskScrollTop  int
	deskPinned     bool
	memberCache    deskMemberViewCache
	memberLoadGen  uint64

	animNeeded atomic.Bool
	pollStop   chan struct{}
	animStop   chan struct{}

	termCoord     *desk.TerminalCoordinator
	termPollKick  chan struct{}
	termEventStop context.CancelFunc
}

type deskHostPollResult struct {
	members []desk.Member
	lives   map[string]*desk.Live
	recaps  map[string]*desk.Recap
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
		lives:             map[string]*desk.Live{},
		recaps:            map[string]*desk.Recap{},
		unread:            map[string]bool{},
		approvalSince:     map[string]time.Time{},
		approvalAlerted:   map[string]bool{},
		errorAlerted:      map[string]bool{},
		conflictAlerted:   map[string]bool{},
		lastNotifiedTurn:  map[string]uint64{},
		broadcasts:        map[string]*deskBroadcastTrack{},
		lastSent:          map[string]deskSentPrompt{},
		answeredApprovals: map[string]bool{},
		memberErrorStreak: map[string]int{},
		memberAutoMuted:   map[string]bool{},
		autonomy:          h.settings.DeskAutonomy(),
		deskPinned:        true,
	}
	h.deskMode = dm
	dm.termPollKick = make(chan struct{}, 1)
	h.view.enableDeskBar(h.selectDeskPage, h.openDeskSessionMenu, h.cycleDeskAutonomy)
	if h.view.StatusBar != nil {
		h.view.StatusBar.SetDeskAutonomyClick(h.cycleDeskAutonomy)
	}
	h.view.Welcome = nil
	hasHistory := false
	if h.session != nil {
		snap := h.session.Snapshot()
		hasHistory = snap.HasMessages() || (h.sessions != nil && len(h.sessions.ChatRows(snap)) > 0)
	}
	if hasHistory {
		dm.savedDeskNodes = slices.Clone(h.view.Document.Children())
	}
	h.engine.SetRoot(h.view.Root)

	initialMembers := desk.Members()
	for _, m := range initialMembers {
		dm.members[m.Name] = m
		if !m.IsTerminal() {
			if live, ok := desk.ReadLive(m.Name); ok {
				dm.lives[m.Name] = live
			}
			if rec, ok := desk.ReadRecap(m.Name); ok {
				dm.recaps[m.Name] = rec
			}
		}
		if m.Online() && m.State == desk.Approval {
			dm.approvalSince[m.Name] = time.Now()
		}
		if m.LastOutcome == desk.OutcomeError {
			dm.errorAlerted[m.Name] = true
		}
		if m.TurnSeq > 0 {
			dm.lastNotifiedTurn[m.Name] = m.TurnSeq
		}
	}
	h.syncDeskBar()
	h.syncAttentionFromPoll(desk.FindFileOverlaps(initialMembers), time.Now())
	h.syncDeskLanding()
	h.rebuildDeskHomeDocument(hasHistory)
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
		termEnabled := h.settings.DeskTerminalEnabled()
		termCfg := desk.TerminalCoordinatorConfig{
			Scope:  desk.TerminalScope(h.settings.DeskTerminalScope()),
			Agents: h.settings.DeskTerminalAgents(),
		}
		evCtx, evCancel := context.WithCancel(context.Background())
		dm.termEventStop = evCancel

		startTermWatch := func(coord *desk.TerminalCoordinator) {
			if coord == nil {
				return
			}
			go func() {
				backoff := 500 * time.Millisecond
				for {
					err := coord.WatchEvents(evCtx, func(_ desk.TerminalEvent) {
						h.kickDeskTerminalPoll()
					})
					if evCtx.Err() != nil {
						return
					}
					if err == nil {
						backoff = 500 * time.Millisecond
					}
					select {
					case <-evCtx.Done():
						return
					case <-time.After(backoff):
					}
					if backoff < 10*time.Second {
						backoff *= 2
					}
				}
			}()
		}

		go func() {
			coord := h.deskTerminalCoordinator()
			if coord == nil && termEnabled {
				probeCtx, cancel := context.WithTimeout(evCtx, 2*time.Second)
				backends := desk.DiscoverTerminalBackends(probeCtx)
				cancel()
				if len(backends) > 0 {
					coord = desk.NewMultiTerminalCoordinator(backends, termCfg)
					dm.stateMu.Lock()
					dm.termCoord = coord
					dm.stateMu.Unlock()
					h.kickDeskTerminalPoll()
				}
			}
			if coord != nil {
				startTermWatch(coord)
			}

			ticker := time.NewTicker(time.Second)
			defer ticker.Stop()
			var lastTermKick time.Time
			for {
				select {
				case <-stop:
					return
				case <-dm.termPollKick:
					if time.Since(lastTermKick) < 200*time.Millisecond {
						continue
					}
					lastTermKick = time.Now()
				case <-ticker.C:
				}
				if h.engine == nil {
					return
				}
				res := pollDeskHostOffUI(evCtx, coord)
				select {
				case <-stop:
					return
				default:
				}
				h.engine.Update(func() {
					h.handleDeskHostPoll(res)
				})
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
						if h.deskBarNeedsAnimation() && h.view != nil {
							if h.view.DeskBar != nil {
								h.view.DeskBar.AdvanceFrame()
							}
							if h.deskMode != nil {
								if h.deskMode.memberCache.liveFooter != nil {
									h.deskMode.memberCache.liveFooter.AdvanceFrame()
								}
								if h.deskMode.autoWakeActive && h.view.StatusBar != nil {
									h.view.StatusBar.AdvanceFrame()
								}
							}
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
	if h.deskMode.termEventStop != nil {
		h.deskMode.termEventStop()
		h.deskMode.termEventStop = nil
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

func (h *Host) kickDeskTerminalPoll() {
	if h.deskMode == nil || h.deskMode.termPollKick == nil {
		return
	}
	select {
	case h.deskMode.termPollKick <- struct{}{}:
	default:
	}
}

func (h *Host) deskTerminalCoordinator() *desk.TerminalCoordinator {
	if h.deskMode == nil {
		return nil
	}
	h.deskMode.stateMu.RLock()
	coord := h.deskMode.termCoord
	h.deskMode.stateMu.RUnlock()
	return coord
}

func (h *Host) deskAllMembers() []desk.Member {
	if h.deskMode != nil {
		h.deskMode.stateMu.RLock()
		if len(h.deskMode.members) > 0 {
			out := make([]desk.Member, 0, len(h.deskMode.members))
			for _, m := range h.deskMode.members {
				out = append(out, m)
			}
			h.deskMode.stateMu.RUnlock()
			sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
			return out
		}
		h.deskMode.stateMu.RUnlock()
	}
	return desk.Members()
}

func (h *Host) findDeskMember(name string) (desk.Member, bool) {
	clean := strings.TrimPrefix(strings.TrimSpace(name), "@")
	if clean == "" {
		return desk.Member{}, false
	}
	if h.deskMode != nil {
		h.deskMode.stateMu.RLock()
		if m, ok := h.deskMode.members[clean]; ok {
			h.deskMode.stateMu.RUnlock()
			return m, true
		}
		for _, m := range h.deskMode.members {
			if strings.EqualFold(m.Name, clean) {
				h.deskMode.stateMu.RUnlock()
				return m, true
			}
		}
		h.deskMode.stateMu.RUnlock()
	}
	return desk.FindMember(clean)
}

func (h *Host) exitDeskHost() {
	h.stopDeskHostLoops()
	desk.ReleaseDesk()
}

func pollDeskHostOffUI(ctx context.Context, coord *desk.TerminalCoordinator) deskHostPollResult {
	members := desk.Members()
	if coord != nil {
		syncCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		if merged, _ := coord.Sync(syncCtx, members); merged != nil {
			members = merged
		}
		cancel()
	}
	lives := make(map[string]*desk.Live, len(members))
	recaps := make(map[string]*desk.Recap, len(members))
	for _, m := range members {
		if m.IsTerminal() {
			continue
		}
		if m.Online() && m.State == desk.Working {
			if live, ok := desk.ReadLive(m.Name); ok {
				lives[m.Name] = live
			}
		}
		if rec, ok := desk.ReadRecap(m.Name); ok {
			recaps[m.Name] = rec
		}
	}
	return deskHostPollResult{
		members: members,
		lives:   lives,
		recaps:  recaps,
		inbox:   desk.DeskInbox(),
	}
}

func (h *Host) deskBarNeedsAnimation() bool {
	if h.deskMode == nil {
		return false
	}
	if h.streaming || h.routing {
		return true
	}
	for _, it := range h.deskMode.attention {
		if it.RecapPending {
			return true
		}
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
	if res.lives != nil {
		dm.lives = res.lives
	} else {
		dm.lives = map[string]*desk.Live{}
	}
	if res.recaps != nil {
		dm.recaps = res.recaps
	} else {
		dm.recaps = map[string]*desk.Recap{}
	}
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
			dm.memberCache = deskMemberViewCache{}
			dm.memberLoadGen++
			h.view.Composer.SetPromptTarget(newName)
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
	for name := range dm.lastSent {
		if _, ok := dm.members[name]; !ok {
			delete(dm.lastSent, name)
		}
	}
	for name := range dm.lastNotifiedTurn {
		if _, ok := dm.members[name]; !ok {
			delete(dm.lastNotifiedTurn, name)
		}
	}

	if h.deskViewingMemberPage() {
		if _, stillThere := dm.members[dm.activePage]; !stillThere {
			h.selectDeskPage(chat.DeskTargetDesk)
		}
	}

	reportedMembers := make(map[string]bool, len(res.inbox))
	for _, msg := range res.inbox {
		if msg.From != "" {
			reportedMembers[msg.From] = true
		}
	}

	dm.batchingPoll = true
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
				h.recordDeskEvent(chat.AnnotationWarning, fmt.Sprintf("%s has been waiting on approval for >60s", name), true)
			}
		} else {
			delete(dm.approvalSince, name)
			delete(dm.approvalAlerted, name)
		}

		if m.State == desk.Working {
			delete(dm.errorAlerted, name)
		}
		if had && (was.State == desk.Working || was.State == desk.Approval) && m.State == desk.Idle {
			firedHandoff := h.evaluateDeskWatches(name, m)
			if m.LastOutcome == desk.OutcomeOK {
				delete(dm.memberErrorStreak, name)
				delete(dm.memberAutoMuted, name)
				h.removeAttentionByKey("fuse:" + name)
				if online && !firedHandoff && !reportedMembers[name] {
					h.handleDeskTurnCompleted(name, m)
				}
			} else if m.LastOutcome == desk.OutcomeError && !dm.errorAlerted[name] {
				dm.errorAlerted[name] = true
				h.recordDeskEvent(chat.AnnotationWarning, fmt.Sprintf("%s finished with an error", name), true)
				h.handleAttentionMemberError(name, m)
			}
		}
	}

	overlaps := desk.FindFileOverlaps(res.members)
	h.checkDeskFileOverlaps(overlaps)
	h.pruneExpiredBroadcasts(now)

	if len(res.inbox) > 0 {
		h.handleDeskReports(res.inbox)
	}
	dm.batchingPoll = false
	h.drainDeskWakeQueue()

	if h.deskViewingMemberPage() {
		h.refreshActiveMemberPageIfChanged()
	}

	h.syncDeskBar()
	h.syncAttentionFromPoll(overlaps, now)
	h.syncDeskLanding()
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

	// Dismiss stale remote approval card if the worker resolved it locally
	// or if the user switched to another member's page (non-interrupting rule).
	if dm.activeApproval != nil {
		cur := dm.activeApproval
		m, ok := dm.members[cur.memberName]
		stillPending := ok && m.Online() && m.PendingApproval != nil && m.PendingApproval.ID == cur.approvalID
		blockedByOtherMemberPage := h.deskViewingMemberPage() && cur.memberName != dm.activePage
		if !stillPending || blockedByOtherMemberPage {
			dm.activeApproval = nil
			h.dismissDockedPromptIf(cur.prompt)
			h.syncDeskLanding()
		} else {
			cur.prompt.SetPendingCount(len(queue))
			return
		}
	}

	if len(queue) == 0 || h.promptActive() {
		return
	}
	if h.isRunning() && h.view.Composer != nil && h.view.Composer.Text() != "" {
		return
	}
	var chosen pendingItem
	found := false
	if h.deskViewingMemberPage() {
		for _, item := range queue {
			if item.member.Name == dm.activePage {
				chosen = item
				found = true
				break
			}
		}
		if !found {
			return
		}
	} else {
		chosen = queue[0]
		if wantID, ok := strings.CutPrefix(dm.focusedAttentionKey, "approval:"); ok && wantID != "" {
			for _, item := range queue {
				if item.approval.ID == wantID {
					chosen = item
					break
				}
			}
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
			h.recordDeskEvent(chat.AnnotationError, fmt.Sprintf("Failed to relay approval to %s: %v", target, err), true)
		} else {
			dm.answeredApprovals[pa.ID] = true
			verb := "Approved"
			if decision == "reject" {
				verb = "Rejected"
			}
			h.recordDeskEvent(chat.AnnotationInfo, fmt.Sprintf("%s %s (%s) on %s", verb, pa.ToolName, decision, target), true)
		}
		h.removeAttentionByKey("approval:" + pa.ID)
		h.advanceAfterAction(target)
	})
	prompt.SetPendingCount(len(queue))
	dm.activeApproval = &remoteDeskApproval{
		memberName: memberName,
		approvalID: pa.ID,
		prompt:     prompt,
	}
	h.showDockedPrompt(prompt)
	h.syncDeskLanding()
}

func (h *Host) handleDeskReports(msgs []desk.Message) {
	dm := h.deskMode
	if dm == nil || len(msgs) == 0 {
		return
	}
	var pendingWakeups []deskWakeEvent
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
		first, _, _ := strings.Cut(strings.TrimSpace(msg.Content), "\n")
		h.appendDocumentNode(in)
		h.persistDeskAnnotation(chat.FormatDeskInboundAnnotation(msg.From, msg.Subject, broadcastID, msg.Content))
		if broadcastID != "" {
			if ev, ok := h.recordBroadcastReply(broadcastID, msg); ok {
				pendingWakeups = append(pendingWakeups, ev)
			}
		} else if dm.autonomy == setting.DeskAutonomyAuto {
			pendingWakeups = append(pendingWakeups, deskWakeEvent{
				display:     fmt.Sprintf("◉ Event · report from %s", msg.From),
				prompt:      fmt.Sprintf("<desk-event type=\"report\" member=%q>New worker report arrived:\n%s\nReview this report, call SessionInspect if more context is needed, and either coordinate the next step via SessionSend, ask the user via AskUserQuestion if a choice is needed, or summarize briefly.</desk-event>", msg.From, desk.FormatReport(msg)),
				advisorOnly: false,
			})
		} else if dm.autonomy == setting.DeskAutonomyAssist {
			pendingWakeups = append(pendingWakeups, deskWakeEvent{
				display:     fmt.Sprintf("◉ Event · report from %s", msg.From),
				prompt:      fmt.Sprintf("<desk-event type=\"report\" member=%q>New worker report arrived:\n%s\nReview this report read-only, summarize briefly, and call AskUserQuestion if there is a user decision to gather (write tools remain disabled in this read-only wakeup; confirm the chosen plan without calling SessionSend/SessionControl).</desk-event>", msg.From, desk.FormatReport(msg)),
				advisorOnly: true,
			})
		} else {
			reportKey := "report:" + msg.File
			if msg.File == "" {
				reportKey = fmt.Sprintf("report:%s:%d", msg.From, msg.SentAt.UnixNano())
			}
			title := msg.From + " reported"
			if msg.Subject != "" {
				title = msg.From + " · " + msg.Subject
			}
			h.enqueueAttention(&attentionItem{
				Key:       reportKey,
				Kind:      attnReport,
				Member:    msg.From,
				CreatedAt: msg.SentAt,
				Title:     title,
				Detail:    first,
			})
		}
	}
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
	h.deskMode.broadcastMu.Lock()
	h.deskMode.broadcasts[id] = &deskBroadcastTrack{
		ID:       id,
		Expected: exp,
		Replies:  map[string]string{},
		SentAt:   time.Now(),
	}
	h.deskMode.broadcastMu.Unlock()
}

func (h *Host) pruneExpiredBroadcasts(now time.Time) {
	dm := h.deskMode
	if dm == nil {
		return
	}
	dm.broadcastMu.Lock()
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
	dm.broadcastMu.Unlock()
}

func (h *Host) recordBroadcastReply(broadcastID string, msg desk.Message) (deskWakeEvent, bool) {
	if h.deskMode == nil || broadcastID == "" {
		return deskWakeEvent{}, false
	}
	h.deskMode.broadcastMu.Lock()
	tr, ok := h.deskMode.broadcasts[broadcastID]
	if !ok {
		h.deskMode.broadcastMu.Unlock()
		return deskWakeEvent{}, false
	}
	if !tr.Expected[msg.From] {
		h.deskMode.broadcastMu.Unlock()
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
	h.deskMode.broadcastMu.Unlock()
	if summary != "" {
		h.recordDeskEvent(chat.AnnotationInfo, summary, true)
		if h.deskMode.autonomy != setting.DeskAutonomyAuto {
			h.enqueueAttention(&attentionItem{
				Key:       "broadcast:" + broadcastID,
				Kind:      attnBroadcast,
				CreatedAt: time.Now(),
				Title:     fmt.Sprintf("Broadcast %s complete", broadcastID),
				Detail:    summary,
			})
		}
		if h.deskMode.autonomy == setting.DeskAutonomyAssist || h.deskMode.autonomy == setting.DeskAutonomyAuto {
			return deskWakeEvent{
				display:     fmt.Sprintf("◉ Event · broadcast %s complete", broadcastID),
				prompt:      fmt.Sprintf("<desk-event type=\"broadcast_complete\" id=%q>\n%s\nSummarize the collected replies concisely and highlight any blockers or next steps.</desk-event>", broadcastID, strings.Join(untrustedLines, "\n")),
				advisorOnly: h.deskMode.autonomy == setting.DeskAutonomyAssist,
			}, true
		}
	}
	return deskWakeEvent{}, false
}

func (h *Host) checkDeskFileOverlaps(overlaps []desk.FileOverlap) {
	dm := h.deskMode
	if dm == nil {
		return
	}
	active := make(map[string]bool, len(overlaps))
	for _, ov := range overlaps {
		key := ov.Path + "|" + strings.Join(ov.Members, ",")
		active[key] = true
		if dm.conflictAlerted[key] {
			continue
		}
		dm.conflictAlerted[key] = true
		h.recordDeskEvent(chat.AnnotationWarning, fmt.Sprintf("File overlap: %s all edited %s", strings.Join(ov.Members, ", "), ov.Path), true)
		h.handleDeskFileOverlapWakeup(ov)
	}
	for k := range dm.conflictAlerted {
		if !active[k] {
			delete(dm.conflictAlerted, k)
		}
	}
}
