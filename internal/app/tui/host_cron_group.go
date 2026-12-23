package tui

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/group"
	"github.com/genai-io/san/internal/runtime"
	"github.com/genai-io/san/internal/runtime/reminder"
)

// ── /loop Cron Scheduler Runtime ────────────────────────────────────────────

const (
	maxCronQueueSize = 100
	cronTickInterval = 30 * time.Second
)

func (h *Host) startCronLoop() {
	if h.cron == nil || h.cronStop != nil {
		return
	}
	stop := make(chan struct{})
	h.cronStop = stop
	go func() {
		// Immediate tick on startup (matching tuilegacy), then every 30s.
		if h.engine != nil {
			h.engine.Update(func() { h.handleCronTick() })
		}
		ticker := time.NewTicker(cronTickInterval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				if h.engine != nil {
					h.engine.Update(func() { h.handleCronTick() })
				}
			}
		}
	}()
}

func (h *Host) stopCronLoop() {
	if h.cronStop != nil {
		close(h.cronStop)
		h.cronStop = nil
	}
}

func (h *Host) handleCronTick() {
	if h.cron == nil || h.provider == nil || h.currentModel == nil {
		return
	}
	fired := h.cron.Tick()
	if len(fired) == 0 {
		if !h.streaming && !h.compacting && !h.branchSummarizing && len(h.cronQueue) > 0 {
			h.drainCronQueue()
		}
		return
	}
	for _, job := range fired {
		if len(h.cronQueue) < maxCronQueueSize {
			h.cronQueue = append(h.cronQueue, job.Prompt)
		}
	}
	if !h.streaming && !h.compacting && !h.branchSummarizing {
		h.drainCronQueue()
	}
}

func (h *Host) drainCronQueue() bool {
	if len(h.cronQueue) == 0 || h.streaming || h.compacting || h.branchSummarizing || h.provider == nil || h.currentModel == nil {
		return false
	}
	prompt := h.cronQueue[0]
	h.cronQueue = h.cronQueue[1:]
	h.injectCronPrompt(prompt)
	return true
}

func (h *Host) injectCronPrompt(prompt string) {
	h.addAnnotation(chat.AnnotationInfo, "Scheduled task fired")
	h.dispatchSyntheticTurn(prompt, prompt, nil)
}

// ── /group Multi-Agent Collaboration Runtime ────────────────────────────────

type groupRosterEntry struct {
	group.Member
	online bool
}

type groupPollResult struct {
	status   group.Status
	roster   map[string]groupRosterEntry
	stamp    time.Time
	fullRead time.Time
	inbox    []group.Message
}

type groupState struct {
	blob       string
	name       string
	roster     map[string]groupRosterEntry
	stamp      time.Time
	fullRead   time.Time
	announced  map[string]bool
	unattended int
	userTyped  bool
	colors     map[string]int
	pollStop   chan struct{}
}

type groupMembershipRecord struct {
	Group string `json:"group"`
	Name  string `json:"name"`
	Role  string `json:"role"`
	Hold  bool   `json:"hold,omitempty"`
}

func currentGroupMembershipBlob() string {
	g, self := group.Current()
	if g == "" {
		return ""
	}
	data, _ := json.Marshal(groupMembershipRecord{
		Group: g,
		Name:  self.Name,
		Role:  self.Role,
		Hold:  self.Hold,
	})
	return string(data)
}

func (h *Host) startGroupPolling() {
	if h.grp.pollStop != nil {
		return
	}
	if g, _ := group.Current(); g == "" {
		return
	}
	stop := make(chan struct{})
	h.grp.pollStop = stop
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				var stamp, fullRead time.Time
				var known map[string]groupRosterEntry
				done := make(chan struct{})
				if h.engine == nil {
					return
				}
				h.engine.Update(func() {
					stamp = h.grp.stamp
					fullRead = h.grp.fullRead
					known = maps.Clone(h.grp.roster)
					close(done)
				})
				select {
				case <-done:
				case <-stop:
					return
				}

				res := pollGroupOffUI(stamp, fullRead, known)
				h.engine.Update(func() {
					h.handleGroupPoll(res)
				})
			}
		}
	}()
}

func (h *Host) stopGroupPolling() {
	if h.grp.pollStop != nil {
		close(h.grp.pollStop)
		h.grp.pollStop = nil
	}
}

func pollGroupOffUI(stamp, fullRead time.Time, known map[string]groupRosterEntry) groupPollResult {
	res := groupPollResult{status: group.CheckMembership(), stamp: stamp, fullRead: fullRead}
	if res.status != group.Joined {
		return res
	}
	g, _ := group.Current()
	if s, ok := group.Stamp(g); ok && (!s.Equal(stamp) || time.Since(fullRead) >= 30*time.Second) {
		known = map[string]groupRosterEntry{}
		res.stamp = s
		res.fullRead = time.Now()
		for _, mem := range group.Members(g) {
			known[mem.SessionID] = groupRosterEntry{Member: mem}
		}
	}
	res.roster = make(map[string]groupRosterEntry, len(known))
	for id, e := range known {
		e.online = e.Online()
		res.roster[id] = e
	}
	res.inbox = group.Inbox()
	return res
}

func (h *Host) handleGroupPoll(res groupPollResult) {
	g, self := group.Current()
	if g == "" {
		h.reconcileGroupMembership()
		h.stopGroupPolling()
		h.refreshStatus()
		return
	}
	switch res.status {
	case group.Removed, group.Disbanded:
		name := h.grp.name
		group.Forget()
		h.reconcileGroupMembership()
		line := "You were removed from group " + name
		if res.status == group.Disbanded {
			line = "Group " + name + " was disbanded"
		}
		h.deliverGroupReminder(line, line+group.NoSendMessage)
	case group.Joined:
		h.reconcileGroupMembership()
		h.grp.stamp, h.grp.fullRead = res.stamp, res.fullRead
		h.syncGroupRoster(g, self, res.roster)
		if len(res.inbox) > 0 {
			h.deliverGroupMessages(self, res.inbox)
		}
	default:
		h.reconcileGroupMembership()
	}
	if cur, _ := group.Current(); cur == "" {
		h.stopGroupPolling()
	}
	h.refreshStatus()
	h.engine.RequestRender()
}

func (h *Host) syncGroupState() {
	h.syncDeskState()
	g, self := group.Current()
	if g == "" {
		return
	}
	state := group.Idle
	switch {
	case h.promptActive():
		state = group.Approval
	case h.streaming:
		state = group.Working
	}
	if state != self.State {
		_ = group.SetState(state)
	}
}

func (h *Host) groupStatusSnapshot() (grpName, selfName string, hold bool, waiting int, approval []string) {
	g, self := group.Current()
	if g == "" {
		return "", "", false, 0, nil
	}
	var awaiting []string
	for _, e := range h.grp.roster {
		if e.online && e.State == group.Approval && e.SessionID != self.SessionID {
			awaiting = append(awaiting, e.Name)
		}
	}
	slices.Sort(awaiting)
	return g, self.Name, self.Hold, len(h.grp.announced), awaiting
}

func (h *Host) syncGroupRoster(g string, self group.Member, next map[string]groupRosterEntry) {
	prev := h.grp.roster
	h.grp.roster = next
	for id, now := range next {
		if was, ok := prev[id]; ok && was.Name != now.Name {
			if slot, ok := h.grp.colors[was.Name]; ok {
				h.grp.colors[now.Name] = slot
			}
		}
	}
	if h.grp.colors == nil {
		h.grp.colors = map[string]int{}
	}
	members := slices.Collect(maps.Values(next))
	slices.SortFunc(members, func(a, b groupRosterEntry) int { return a.JoinedAt.Compare(b.JoinedAt) })
	for _, e := range members {
		if _, ok := h.grp.colors[e.Name]; !ok && e.SessionID != self.SessionID {
			h.grp.colors[e.Name] = len(h.grp.colors)
		}
	}
	if prev == nil {
		return
	}
	for _, c := range diffGroupRoster(g, self.SessionID, prev, next) {
		h.deliverGroupReminder(c.line, c.text)
	}
}

type groupRosterChange struct{ line, text string }

func diffGroupRoster(g, selfID string, prev, next map[string]groupRosterEntry) []groupRosterChange {
	var out []groupRosterChange
	say := func(line, text string) { out = append(out, groupRosterChange{line, "Group " + g + ": " + text}) }
	show := func(format string, args ...any) {
		out = append(out, groupRosterChange{line: fmt.Sprintf(format, args...)})
	}
	for id, now := range next {
		if id == selfID {
			continue
		}
		was, ok := prev[id]
		switch {
		case !ok:
			note := ""
			if now.Hold {
				note = " (holds messages)"
			}
			say(fmt.Sprintf("@%s joined — %s", now.Name, now.Role),
				fmt.Sprintf("@%s joined%s — %s (%s)", now.Name, note, now.Role, now.Cwd))
		case was.Name != now.Name:
			line := fmt.Sprintf("@%s is now @%s — %s", was.Name, now.Name, now.Role)
			say(line, line)
		case was.Role != now.Role:
			line := fmt.Sprintf("@%s now: %s", now.Name, now.Role)
			say(line, line)
		case !was.Hold && now.Hold:
			show("@%s now holds messages", now.Name)
		case was.Hold && !now.Hold:
			show("@%s stopped holding messages", now.Name)
		case was.online && !now.online:
			show("@%s went offline", now.Name)
		case !was.online && now.online:
			show("@%s came back online", now.Name)
		}
	}
	for id, was := range prev {
		if _, ok := next[id]; !ok && id != selfID {
			say("@"+was.Name+" left", "@"+was.Name+" left")
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].line < out[j].line })
	return out
}

func formatGroupMessage(msg group.Message, unattended int) string {
	subject := ""
	if msg.Subject != "" {
		subject = "Subject: " + msg.Subject + "\n"
	}
	return fmt.Sprintf("<group-message>\nFrom: @%s\nTo: @%s\n%sSent: %s\nUnattended-Turns: %d\n\n%s\n</group-message>",
		msg.From, msg.To, subject, msg.SentAt.Format("2006-01-02 15:04"), unattended, strings.TrimSpace(msg.Content))
}

func (h *Host) deliverGroupMessages(self group.Member, msgs []group.Message) {
	if self.Hold {
		if h.grp.announced == nil {
			h.grp.announced = map[string]bool{}
		}
		for _, msg := range msgs {
			if !h.grp.announced[msg.File] {
				h.grp.announced[msg.File] = true
				line := "From @" + msg.From
				if msg.Subject != "" {
					line += ": " + msg.Subject
				}
				h.addAnnotation(chat.AnnotationInfo, line+" · waits for you")
			}
		}
		return
	}
	if !h.streaming {
		h.grp.unattended++
	}
	bodies := make([]string, len(msgs))
	for i, msg := range msgs {
		bodies[i] = formatGroupMessage(msg, h.grp.unattended)
	}
	content := strings.Join(bodies, "\n\n")
	if len(msgs) > 1 {
		content = fmt.Sprintf("<group-messages count=\"%d\">\n%s\n</group-messages>", len(msgs), content)
	}
	if chat.IsEnvelope(content) {
		env := chat.NewEnvelope(content, h.agentIdentities, h.agentColors())
		env.SetExpanded(h.expanded)
		h.allEnvelopes = append(h.allEnvelopes, env)
		h.view.Document.Append(env)
		if h.view.Transcript.PinnedBottom() {
			h.view.Transcript.ScrollToBottom()
		}
	} else {
		h.addAnnotation(chat.AnnotationInfo, fmt.Sprintf("Group message from @%s", msgs[0].From))
	}
	group.Delivered(msgs)
	if h.provider != nil && h.currentModel != nil {
		h.deliverGroupTurnContent(content)
	}
}

func (h *Host) deliverGroupTurnContent(content string) {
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
		h.view.Wait.Start("")
		h.refreshTracker()
		h.syncGroupState()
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
			h.syncGroupState()
		}
		h.addAnnotation(chat.AnnotationError, fmt.Sprintf("Failed to send message: %v", err))
	}
}

func (h *Host) attachWaitingGroupMessages(input core.Message) core.Message {
	if !h.grp.userTyped {
		return input
	}
	h.grp.userTyped = false
	msgs := group.Inbox()
	if len(msgs) == 0 {
		return input
	}
	texts := make([]string, 0, len(msgs))
	for _, msg := range msgs {
		texts = append(texts, formatGroupMessage(msg, 0))
	}
	group.Delivered(msgs)
	h.grp.announced = nil
	input.Content = reminder.AppendBlocks(input.Content, texts...)
	h.refreshStatus()
	return input
}

func (h *Host) deliverGroupReminder(line, text string) {
	h.addAnnotation(chat.AnnotationInfo, line)
	if text == "" {
		return
	}
	if h.streaming && h.runtime != nil && h.runtime.Active() {
		_ = h.runtime.SendInput(runtime.PendingInput{
			Message: core.UserMessage(reminder.Wrap(text), nil),
		})
		return
	}
	if h.reminders != nil && h.reminders.Prepared() {
		h.reminders.Enqueue(text)
	}
}

func (h *Host) reconcileGroupMembership() {
	blob := currentGroupMembershipBlob()
	if blob == h.grp.blob {
		return
	}
	g, _ := group.Current()
	prevGroup := h.grp.name
	if blob == "" {
		stop := h.grp.pollStop
		h.grp = groupState{pollStop: stop}
	} else if g != h.grp.name {
		h.grp.roster, h.grp.announced = nil, nil
	}
	h.grp.blob, h.grp.name = blob, g
	if (prevGroup == "") != (g == "") {
		h.agentReloadPending = true
	}
	h.persistSessionState()
	h.syncDeskState()
	h.refreshStatus()
}

func (h *Host) exitGroup() {
	h.stopGroupPolling()
	if h.session != nil {
		if path := h.session.Path(); path != "" {
			if _, err := os.Stat(path); err == nil {
				group.Release()
				return
			}
		}
	}
	_ = group.Leave()
}

func (h *Host) releaseGroupOnSwitch() {
	g, self := group.Current()
	if g == "" || self.SessionID == h.sessionID() {
		return
	}
	group.Release()
	stop := h.grp.pollStop
	h.grp = groupState{pollStop: stop}
	h.stopGroupPolling()
	h.agentReloadPending = true
	h.addAnnotation(chat.AnnotationInfo, fmt.Sprintf("Out of group %s: @%s stays with the previous session; /resume it to return", g, self.Name))
	if h.reminders != nil && h.reminders.Prepared() {
		h.reminders.Enqueue("This session is not in group " + g + group.NoSendMessage)
	}
	h.refreshStatus()
}

func (h *Host) rejoinGroup(blob string) {
	h.releaseGroupOnSwitch()
	var ms groupMembershipRecord
	if blob != "" && json.Unmarshal([]byte(blob), &ms) == nil && ms.Group != "" {
		if self, err := group.Reclaim(ms.Group, ms.Name); err != nil {
			h.addAnnotation(chat.AnnotationWarning, fmt.Sprintf("Not rejoining group %s: %v", ms.Group, err))
		} else {
			h.grp.blob = currentGroupMembershipBlob()
			h.grp.name = ms.Group
			h.agentReloadPending = true
			h.addAnnotation(chat.AnnotationInfo, fmt.Sprintf("Rejoined group %s as @%s", ms.Group, self.Name))
			h.startGroupPolling()
			h.syncGroupState()
			h.refreshStatus()
		}
	}
}

func (h *Host) renameGroupMember(name, role string) {
	g, _ := group.Current()
	if g == "" {
		return
	}
	if name != "" {
		if err := group.Rename(name); err != nil {
			h.addAnnotation(chat.AnnotationWarning, fmt.Sprintf("Group rename failed: %v", err))
		}
	}
	if role != "" {
		if err := group.SetRole(role); err != nil {
			h.addAnnotation(chat.AnnotationWarning, fmt.Sprintf("Group role update failed: %v", err))
		}
	}
	h.reconcileGroupMembership()
}

// groupSuggestionsForHost generates context-aware /group slash suggestions
// matching tuilegacy/group.go:groupSuggestions.
func groupSuggestionsForHost(args string) []chat.CommandSuggestion {
	sub, rest, hasSub := strings.Cut(args, " ")
	if !hasSub {
		g, _ := group.Current()
		joined := g != ""
		var out []chat.CommandSuggestion
		for _, s := range []struct {
			sub, desc string
			show      bool
		}{
			{"members", "who is in your group, and what each is doing", joined},
			{"join", "join or create a group", !joined},
			{"leave", "leave your group", joined},
			{"hold", "on: keep members' messages until you type · off: act on them now", joined},
			{"kick", "remove a member", joined},
			{"list", "every group", true},
			{"disband", "remove a group; its members leave", true},
		} {
			if s.show && strings.HasPrefix(s.sub, sub) {
				out = append(out, chat.CommandSuggestion{Name: "/group " + s.sub, Description: s.desc})
			}
		}
		return out
	}
	if strings.Contains(rest, " ") {
		if sub == "join" {
			return groupJoinFlagSuggestions(rest)
		}
		return nil
	}
	var out []chat.CommandSuggestion
	add := func(value, desc string) {
		if strings.HasPrefix(value, rest) {
			out = append(out, chat.CommandSuggestion{Name: "/group " + sub + " " + value, Description: desc})
		}
	}
	switch sub {
	case "join", "disband":
		for _, g := range group.Groups() {
			members := group.Members(g)
			names := make([]string, len(members))
			for i, mem := range members {
				names[i] = "@" + mem.Name
			}
			add(g, fmt.Sprintf("%d · %s", len(members), strings.Join(names, " ")))
		}
		if sub == "join" && len(out) == 0 {
			add(group.DefaultName, "create it")
		}
	case "hold":
		add("on", "keep members' messages until you type")
		add("off", "act on members' messages right away")
	case "kick":
		g, self := group.Current()
		for _, mem := range group.Members(g) {
			if mem.SessionID != self.SessionID {
				state := "offline"
				if mem.Online() {
					state = "online"
				}
				add(mem.Name, state+" · "+mem.Role)
			}
		}
	}
	return out
}

func groupJoinFlagSuggestions(rest string) []chat.CommandSuggestion {
	i := strings.LastIndex(rest, " ")
	done, partial := rest[:i+1], rest[i+1:]
	fields := strings.Fields(done)
	var out []chat.CommandSuggestion
	for _, f := range []struct{ flag, desc string }{
		{"--hold", "keep members' messages until you type"},
		{"--as", "NAME · your member name"},
		{"--role", "TEXT · what this session owns"},
	} {
		if strings.HasPrefix(f.flag, partial) && !slices.Contains(fields, f.flag) {
			out = append(out, chat.CommandSuggestion{Name: "/group join " + done + f.flag, Description: f.desc})
		}
	}
	return out
}

func parseGroupJoinArgs(args []string) (name, member, role string, hold bool) {
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--as":
			if i+1 < len(args) {
				i++
				member = strings.TrimPrefix(args[i], "@")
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
				name = args[i]
			}
		}
	}
	return cmp.Or(name, group.DefaultName), member, role, hold
}
