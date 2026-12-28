package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/genai-io/san/internal/app/tui/chat"
	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/desk"
	"github.com/genai-io/san/internal/tool"
	sdkagent "github.com/genai-io/sdk-go/pkg/agent"
)

type sessionInspectArgs struct {
	Name string `json:"name,omitempty" description:"Session name without @. Omit to list all active sessions, recaps, file overlaps, recent reports, and active handoffs; set to read that session's recent transcript tail."`
}

type sessionSendArgs struct {
	To      []string `json:"to" description:"Target session name(s) without @, [\"all\"] for all online sessions, or [\"group:<tag>\"] for a group"`
	Message string   `json:"message" description:"Directive or broadcast message body"`
	Report  bool     `json:"report,omitempty" description:"Request a concise report back to desk (default false to avoid reply storms)"`
}

type sessionControlArgs struct {
	Action   string   `json:"action" description:"update, group, ungroup, stop, or remove"`
	Names    []string `json:"names,omitempty" description:"Target session name(s) without @"`
	Group    string   `json:"group,omitempty" description:"Group tag to assign (for group)"`
	NewName  string   `json:"new_name,omitempty" description:"New lowercase slug name (single-session update)"`
	Role     string   `json:"role,omitempty" description:"Short description of what the session owns (update)"`
	Mode     string   `json:"mode,omitempty" description:"normal, accept-edits, autopilot, or yolo (update)"`
	Model    string   `json:"model,omitempty" description:"Model name/ref, \"auto\", or \"?\" to list available models (update)"`
	Thinking string   `json:"thinking,omitempty" description:"Thinking effort: off, low, medium, high (update)"`
}

type sessionHandoffArgs struct {
	Action  string   `json:"action" description:"add or cancel (active handoffs appear in SessionInspect)"`
	After   []string `json:"after,omitempty" description:"Session name(s) to wait for (1 = handoff, 2+ = fan-in barrier; for add)"`
	To      string   `json:"to,omitempty" description:"Target session name or \"desk\" to wake Desk AI (for add)"`
	Message string   `json:"message,omitempty" description:"Directive sent when triggered (for add)"`
	On      string   `json:"on,omitempty" description:"Trigger condition: \"ok\" (default), \"error\", or \"any\" (use \"any\" for tmux panes, which lack structured exit outcomes; for add)"`
	ID      string   `json:"id,omitempty" description:"Handoff ID to cancel (for cancel)"`
}

func (h *Host) deskAdvisorReadOnlyActive() bool {
	return h.deskMode != nil && h.deskMode.autoTurnAdvisor.Load()
}

func isDeskAdvisorReadOnlyTool(toolName string, _ map[string]any) bool {
	return toolName == "Read" || toolName == "SessionInspect" || toolName == tool.ToolAskUserQuestion
}

func (h *Host) deskAdvisorReadOnlyError(toolName string) error {
	if h.deskAdvisorReadOnlyActive() {
		return fmt.Errorf("%s is disabled during a read-only Desk assist wakeup; summarize your recommendation for the user instead", toolName)
	}
	return nil
}

func (h *Host) deskNativeTools() []core.Tool {
	if !h.isDeskHost() {
		return nil
	}
	return []core.Tool{
		sdkagent.ToolFunc("SessionInspect", "Read-only inspection: omit name to list active sessions, recaps, overlaps, recent reports, and active handoffs; pass name to read a session's recent transcript tail.", h.execSessionInspect),
		sdkagent.ToolFunc("SessionSend", "Send a message to one or more sessions, [\"all\"], or [\"group:<tag>\"] (defaults to report=false to avoid reply storms).", h.execSessionSend),
		sdkagent.ToolFunc("SessionControl", "Manage sessions: update (rename/role/mode/model/thinking, or model=\"?\" to list models), group/ungroup, stop, or remove from Desk.", h.execSessionControl),
		sdkagent.ToolFunc("SessionHandoff", "Schedule or cancel one-shot handoffs when upstream session(s) finish (1 = handoff, 2+ = fan-in barrier; can notify another session or wake \"desk\").", h.execSessionHandoff),
	}
}

func deskInspectSessionSnapshot(m desk.Member, rec *desk.Recap, live *desk.Live, hasConflict bool) chat.DeskInspectSession {
	s := chat.DeskInspectSession{
		Name:        m.Name,
		Role:        m.Role,
		Group:       m.Group,
		Branch:      m.Branch,
		Cwd:         m.Cwd,
		Mode:        m.Mode,
		Model:       m.Model,
		State:       m.State,
		LastOutcome: m.LastOutcome,
		StatusText:  m.StatusText,
		LastPrompt:  m.LastPrompt,
		EditedFiles: len(m.RecentFiles),
		HasConflict: hasConflict,
		Online:      m.Online(),
		StateSince:  m.StateSince,
	}
	if rec != nil && strings.TrimSpace(rec.Summary) != "" && (m.TurnSeq == 0 || rec.TurnSeq == 0 || rec.TurnSeq == m.TurnSeq) {
		s.Recap = rec.Summary
	}
	if live != nil {
		s.LiveTool = live.Tool
		s.LiveDetail = live.Detail
	}
	return s
}

func (h *Host) execSessionInspect(ctx context.Context, args sessionInspectArgs) (sdkagent.Result, error) {
	name := strings.TrimPrefix(strings.TrimSpace(args.Name), "@")
	if name != "" {
		target, ok := h.findDeskMember(name)
		if !ok {
			return sdkagent.Result{}, fmt.Errorf("session %q not found on Desk", name)
		}
		var (
			tail string
			err  error
			rec  *desk.Recap
			live *desk.Live
		)
		if target.IsTerminal() {
			coord := h.deskTerminalCoordinator()
			if coord == nil {
				return sdkagent.Result{}, fmt.Errorf("terminal backend unavailable for %q", target.Name)
			}
			tail, err = coord.Capture(ctx, target, 120, 4096)
			if err != nil {
				return sdkagent.Result{}, err
			}
			if tail == "" {
				tail = "(empty terminal screen)"
			}
		} else {
			tail, err = desk.InspectSessionTail(ctx, target.SessionPath, 3, 4096)
			if err != nil {
				return sdkagent.Result{}, err
			}
			rec, _ = desk.ReadRecap(target.Name)
			if target.Online() && target.State == desk.Working {
				live, _ = desk.ReadLive(target.Name)
			}
		}
		hasConflict := false
		for _, ov := range desk.FindFileOverlaps(h.deskAllMembers()) {
			if slices.Contains(ov.Members, target.Name) {
				hasConflict = true
				break
			}
		}
		header := fmt.Sprintf("Session: %s\nCWD: %s\n", desk.MemberSummaryLine(target), target.Cwd)
		res := sdkagent.TextResult(header + "\n" + desk.FormatInspect(target.Name, tail))
		res.Details = chat.DeskInspectOneDetails{
			Session: deskInspectSessionSnapshot(target, rec, live, hasConflict),
			Tail:    tail,
		}
		return res, nil
	}

	members := h.deskAllMembers()
	var online []desk.Member
	offlineCount := 0
	for _, m := range members {
		if m.Online() {
			online = append(online, m)
		} else {
			offlineCount++
		}
	}

	overlaps := desk.FindFileOverlaps(online)
	conflictMembers := map[string]bool{}
	for _, ov := range overlaps {
		for _, n := range ov.Members {
			conflictMembers[n] = true
		}
	}

	listDetails := chat.DeskInspectListDetails{
		OfflineCount: offlineCount,
		Overlaps:     overlaps,
	}

	var b strings.Builder
	if len(online) == 0 {
		b.WriteString("No active sessions on Desk right now.")
	} else {
		b.WriteString("Live Desk sessions:\n")
		for _, m := range online {
			var (
				rec  *desk.Recap
				live *desk.Live
			)
			if !m.IsTerminal() {
				rec, _ = desk.ReadRecap(m.Name)
				if m.State == desk.Working {
					live, _ = desk.ReadLive(m.Name)
				}
			}
			listDetails.Sessions = append(listDetails.Sessions, deskInspectSessionSnapshot(m, rec, live, conflictMembers[m.Name]))
			line := desk.MemberSummaryWithRecap(m, rec)
			if live != nil && live.Tool != "" {
				if live.Detail != "" {
					line += fmt.Sprintf(" [live: %s(%s)]", live.Tool, live.Detail)
				} else {
					line += fmt.Sprintf(" [live: %s]", live.Tool)
				}
			}
			b.WriteString("- " + line + "\n")
		}
		if len(overlaps) > 0 {
			b.WriteString("\nActive file overlaps:\n")
			for _, ov := range overlaps {
				fmt.Fprintf(&b, "- %s: %s\n", ov.Path, strings.Join(ov.Members, ", "))
			}
		}
	}
	if offlineCount > 0 {
		fmt.Fprintf(&b, "\nOffline sessions: %d\n", offlineCount)
	}

	if h.deskMode != nil {
		h.deskMode.stateMu.RLock()
		reports := slices.Clone(h.deskMode.recentReports)
		h.deskMode.stateMu.RUnlock()
		if len(reports) > 0 {
			b.WriteString("\nRecent worker reports:\n")
			for _, r := range reports {
				b.WriteString(desk.FormatReport(r) + "\n")
			}
		}
		h.deskMode.watchMu.Lock()
		handoffLines := make([]string, 0, len(h.deskMode.watches))
		for _, w := range h.deskMode.watches {
			on := w.On
			if on == "" {
				on = "ok"
			}
			handoffLines = append(handoffLines, fmt.Sprintf("%s: after [%s] (%s, %d/%d done) → %s: %s", w.ID, strings.Join(w.Sources, ", "), on, len(w.Done), len(w.Sources), w.Target, w.Prompt))
		}
		h.deskMode.watchMu.Unlock()
		if len(handoffLines) > 0 {
			b.WriteString("\nActive handoffs:\n")
			for _, hLine := range handoffLines {
				listDetails.Handoffs = append(listDetails.Handoffs, hLine)
				fmt.Fprintf(&b, "- %s\n", hLine)
			}
		}
	}
	res := sdkagent.TextResult(strings.TrimSpace(b.String()))
	res.Details = listDetails
	return res, nil
}

func (h *Host) execSessionSend(ctx context.Context, args sessionSendArgs) (sdkagent.Result, error) {
	if err := h.deskAdvisorReadOnlyError("SessionSend"); err != nil {
		return sdkagent.Result{}, err
	}
	msg := strings.TrimSpace(args.Message)
	if msg == "" {
		return sdkagent.Result{}, fmt.Errorf("message is required")
	}
	targets := normalizeSessionNames(args.To)
	if len(targets) == 0 {
		return sdkagent.Result{}, fmt.Errorf("to is required (session name(s), [\"all\"], or [\"group:<tag>\"])")
	}

	var isAll bool
	var groupTag string
	for _, t := range targets {
		if strings.EqualFold(t, "all") {
			isAll = true
		} else if len(t) > len("group:") && strings.EqualFold(t[:len("group:")], "group:") {
			groupTag = strings.TrimSpace(t[len("group:"):])
		}
	}
	if (isAll || groupTag != "") && len(targets) > 1 {
		return sdkagent.Result{}, fmt.Errorf("cannot combine \"all\" or \"group:<tag>\" with other targets")
	}
	if isAll || groupTag != "" {
		res, err := desk.Broadcast(desk.BroadcastOptions{
			Origin:       desk.OriginDeskAI,
			Content:      msg,
			RequireReply: args.Report,
			Group:        groupTag,
		})
		if err != nil {
			return sdkagent.Result{}, err
		}
		if args.Report {
			if recipients := broadcastOnlineRecipients(res); len(recipients) > 0 {
				h.registerBroadcastTracker(res.BroadcastID, recipients)
			}
		}
		termSent, termAwaiting, termErrs := h.broadcastToTerminalMembers(ctx, msg, groupTag)
		if len(termSent) > 0 {
			res.Delivered = append(res.Delivered, termSent...)
		}
		if len(termAwaiting) > 0 {
			res.Awaiting = append(res.Awaiting, termAwaiting...)
		}
		totalDelivered := len(res.Delivered) + len(res.Held) + len(res.Awaiting) + len(res.OfflineQueued)
		if totalDelivered == 0 && len(termErrs) > 0 {
			return sdkagent.Result{}, fmt.Errorf("%s", strings.Join(termErrs, "; "))
		}
		out := desk.FormatBroadcastResult(res)
		if len(termErrs) > 0 {
			out += "\n  terminal errors: " + strings.Join(termErrs, "; ")
		}
		return sdkagent.TextResult(out), nil
	}

	var sent, errs []string
	for _, to := range targets {
		m, status, err := h.sendToDeskMember(ctx, to, desk.OriginDeskAI, "", msg, args.Report)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", to, err))
			continue
		}
		sent = append(sent, fmt.Sprintf("%s (%s)", m.Name, status))
	}
	if len(sent) == 0 && len(errs) > 0 {
		return sdkagent.Result{}, fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	out := "Sent to: " + strings.Join(sent, ", ")
	if len(errs) > 0 {
		out += ". Errors: " + strings.Join(errs, "; ")
	}
	return sdkagent.TextResult(out), nil
}

func (h *Host) applySessionConfigurePatch(targets []string, patch desk.ConfigurePatch) (okList, errList []string) {
	for _, member := range targets {
		canonical, online, isTerm, err := h.configureDeskMember(member, patch)
		if err != nil {
			errList = append(errList, fmt.Sprintf("%s: %v", member, err))
			continue
		}
		if !online || isTerm {
			if h.isRunning() && h.engine != nil {
				m, p := canonical, patch
				h.engine.Update(func() {
					h.applyLocalDeskMemberConfigure(m, p)
				})
			} else if !h.wasStarted.Load() {
				h.applyLocalDeskMemberConfigure(canonical, patch)
			}
		}
		label := canonical
		if patch.NewName != "" {
			label = canonical + " → " + patch.NewName
		}
		switch {
		case isTerm:
			okList = append(okList, label+" (updated)")
		case online:
			okList = append(okList, label+" (applies within 1s)")
		default:
			okList = append(okList, label+" (offline updated)")
		}
	}
	return okList, errList
}

func (h *Host) execSessionControl(ctx context.Context, args sessionControlArgs) (sdkagent.Result, error) {
	act := strings.ToLower(strings.TrimSpace(args.Action))
	if err := h.deskAdvisorReadOnlyError("SessionControl(" + act + ")"); err != nil {
		return sdkagent.Result{}, err
	}
	targets := normalizeSessionNames(args.Names)

	switch act {
	case "update":
		if strings.TrimSpace(args.Model) == "?" {
			refs := h.autopilotModelRefs()
			lines := make([]string, 0, len(refs)+1)
			lines = append(lines, "auto (automatic router)")
			lines = append(lines, refs...)
			return sdkagent.TextResult("Available models:\n- " + strings.Join(lines, "\n- ")), nil
		}
		if len(targets) == 0 {
			return sdkagent.Result{}, fmt.Errorf("names is required for update")
		}
		if strings.TrimSpace(args.Group) != "" {
			return sdkagent.Result{}, fmt.Errorf("use action=\"group\" or action=\"ungroup\" to change group membership")
		}
		if len(targets) > 1 && strings.TrimSpace(args.NewName) != "" {
			return sdkagent.Result{}, fmt.Errorf("new_name can only be set when updating a single session")
		}
		patch := desk.ConfigurePatch{
			NewName:  strings.TrimPrefix(strings.TrimSpace(args.NewName), "@"),
			Role:     strings.TrimSpace(args.Role),
			Mode:     strings.TrimSpace(args.Mode),
			Model:    strings.TrimSpace(args.Model),
			Thinking: strings.TrimSpace(args.Thinking),
		}
		if patch == (desk.ConfigurePatch{}) {
			return sdkagent.Result{}, fmt.Errorf("provide at least one field to update (new_name, role, mode, model, or thinking)")
		}
		okList, errList := h.applySessionConfigurePatch(targets, patch)
		if len(okList) == 0 && len(errList) > 0 {
			return sdkagent.Result{}, fmt.Errorf("%s", strings.Join(errList, "; "))
		}
		out := "Updated: " + strings.Join(okList, ", ")
		if len(errList) > 0 {
			out += ". Errors: " + strings.Join(errList, "; ")
		}
		return sdkagent.TextResult(out), nil

	case "group":
		if len(targets) == 0 {
			return sdkagent.Result{}, fmt.Errorf("names is required for group")
		}
		tag := strings.TrimSpace(args.Group)
		if tag == "" {
			return sdkagent.Result{}, fmt.Errorf("group tag is required for group")
		}
		if tag == "-" || strings.EqualFold(tag, "none") {
			return sdkagent.Result{}, fmt.Errorf("use action=\"ungroup\" to remove sessions from a group")
		}
		okList, errList := h.applySessionConfigurePatch(targets, desk.ConfigurePatch{Group: tag})
		if len(okList) == 0 && len(errList) > 0 {
			return sdkagent.Result{}, fmt.Errorf("%s", strings.Join(errList, "; "))
		}
		out := fmt.Sprintf("Grouped into %s: %s", tag, strings.Join(okList, ", "))
		if len(errList) > 0 {
			out += ". Errors: " + strings.Join(errList, "; ")
		}
		return sdkagent.TextResult(out), nil

	case "ungroup":
		if len(targets) == 0 {
			return sdkagent.Result{}, fmt.Errorf("names is required for ungroup")
		}
		prevGroupByName := map[string]string{}
		for _, m := range h.deskAllMembers() {
			prevGroupByName[m.Name] = m.Group
		}
		okList, errList := h.applySessionConfigurePatch(targets, desk.ConfigurePatch{Group: "-"})
		if len(okList) == 0 && len(errList) > 0 {
			return sdkagent.Result{}, fmt.Errorf("%s", strings.Join(errList, "; "))
		}
		commonGroup := ""
		allSameGroup := len(okList) > 0
		for _, entry := range okList {
			name, _, _ := strings.Cut(entry, " (")
			grp := prevGroupByName[name]
			if grp == "" || (commonGroup != "" && commonGroup != grp) {
				allSameGroup = false
				break
			}
			commonGroup = grp
		}
		out := "Removed from group: " + strings.Join(okList, ", ")
		if allSameGroup && commonGroup != "" {
			out = fmt.Sprintf("Removed from group %s: %s", commonGroup, strings.Join(okList, ", "))
		}
		if len(errList) > 0 {
			out += ". Errors: " + strings.Join(errList, "; ")
		}
		return sdkagent.TextResult(out), nil

	case "stop", "abort", "interrupt":
		if len(targets) == 0 {
			return sdkagent.Result{}, fmt.Errorf("names is required for stop")
		}
		var stopped, errs []string
		for _, name := range targets {
			if err := h.stopDeskMember(ctx, name); err != nil {
				errs = append(errs, fmt.Sprintf("%s: %v", name, err))
			} else {
				stopped = append(stopped, name)
			}
		}
		if len(stopped) == 0 && len(errs) > 0 {
			return sdkagent.Result{}, fmt.Errorf("%s", strings.Join(errs, "; "))
		}
		out := "Sent interrupt to: " + strings.Join(stopped, ", ") + "."
		if len(errs) > 0 {
			out += " Errors: " + strings.Join(errs, "; ")
		}
		return sdkagent.TextResult(out), nil

	case "remove":
		if len(targets) == 0 {
			return sdkagent.Result{}, fmt.Errorf("names is required for remove")
		}
		var removed, errs []string
		for _, name := range targets {
			if canonical, err := h.removeDeskMember(name); err != nil {
				errs = append(errs, fmt.Sprintf("%s: %v", name, err))
			} else {
				removed = append(removed, canonical)
			}
		}
		if len(removed) > 0 {
			if h.isRunning() && h.engine != nil {
				cp := append([]string(nil), removed...)
				h.engine.Update(func() { h.removeDeskMembersLocally(cp) })
			} else if !h.wasStarted.Load() {
				h.removeDeskMembersLocally(removed)
			}
		}
		if len(removed) == 0 && len(errs) > 0 {
			return sdkagent.Result{}, fmt.Errorf("%s", strings.Join(errs, "; "))
		}
		out := fmt.Sprintf("Removed from Desk: %s.", strings.Join(removed, ", "))
		if len(errs) > 0 {
			out += " Errors: " + strings.Join(errs, "; ")
		}
		return sdkagent.TextResult(out), nil

	default:
		return sdkagent.Result{}, fmt.Errorf("unknown action %q (want update, group, ungroup, stop, or remove)", act)
	}
}

func (h *Host) execSessionHandoff(_ context.Context, args sessionHandoffArgs) (sdkagent.Result, error) {
	dm := h.deskMode
	if dm == nil {
		return sdkagent.Result{}, fmt.Errorf("desk host state unavailable")
	}
	act := strings.ToLower(strings.TrimSpace(args.Action))
	if err := h.deskAdvisorReadOnlyError("SessionHandoff(" + act + ")"); err != nil {
		return sdkagent.Result{}, err
	}
	switch act {
	case "add":
		sources := normalizeSessionNames(args.After)
		dst := strings.TrimPrefix(strings.TrimSpace(args.To), "@")
		if strings.EqualFold(dst, desk.DeskName) {
			dst = desk.DeskName
		}
		msg := strings.TrimSpace(args.Message)
		on := strings.ToLower(strings.TrimSpace(args.On))
		if on == "" {
			on = "ok"
		}
		if on != "ok" && on != "error" && on != "any" {
			return sdkagent.Result{}, fmt.Errorf("invalid on condition %q (want ok, error, or any)", on)
		}
		if len(sources) == 0 || dst == "" || msg == "" {
			return sdkagent.Result{}, fmt.Errorf("after, to, and message are required")
		}
		members := h.deskMembersMap()
		for _, src := range sources {
			if src == dst {
				return sdkagent.Result{}, fmt.Errorf("after session %q and target must be different", src)
			}
			if _, ok := members[src]; !ok {
				return sdkagent.Result{}, fmt.Errorf("session %q not found on Desk", src)
			}
		}
		if dst != desk.DeskName {
			if _, ok := members[dst]; !ok {
				return sdkagent.Result{}, fmt.Errorf("target session %q not found on Desk", dst)
			}
		}
		dm.watchMu.Lock()
		dm.nextWatch++
		id := fmt.Sprintf("h%d", dm.nextWatch)
		dm.watches = append(dm.watches, deskWatchRule{
			ID:       id,
			Sources:  sources,
			Done:     map[string]bool{},
			Outcomes: map[string]desk.Outcome{},
			On:       on,
			Target:   dst,
			Prompt:   msg,
		})
		dm.watchMu.Unlock()
		return sdkagent.TextResult(fmt.Sprintf("Handoff %s registered: after [%s] finish (%s) → %s.", id, strings.Join(sources, ", "), on, dst)), nil

	case "cancel":
		id := strings.TrimSpace(args.ID)
		if id == "" {
			return sdkagent.Result{}, fmt.Errorf("id is required for cancel")
		}
		dm.watchMu.Lock()
		defer dm.watchMu.Unlock()
		for i, w := range dm.watches {
			if w.ID == id {
				dm.watches = append(dm.watches[:i], dm.watches[i+1:]...)
				return sdkagent.TextResult(fmt.Sprintf("Cancelled handoff %s.", id)), nil
			}
		}
		return sdkagent.Result{}, fmt.Errorf("handoff %q not found", id)

	default:
		return sdkagent.Result{}, fmt.Errorf("unknown action %q (want add or cancel)", act)
	}
}

func normalizeSessionNames(many []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, raw := range many {
		n := strings.TrimPrefix(strings.TrimSpace(raw), "@")
		if n != "" && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out
}

func (h *Host) deskMembersMap() map[string]desk.Member {
	list := h.deskAllMembers()
	out := make(map[string]desk.Member, len(list))
	for _, m := range list {
		out[m.Name] = m
	}
	return out
}
