package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/genai-io/san/internal/core"
	"github.com/genai-io/san/internal/desk"
	"github.com/genai-io/san/internal/group"
	sdkagent "github.com/genai-io/sdk-go/pkg/agent"
)

type deskSessionArgs struct {
	Action   string   `json:"action" description:"status, inspect, models, update, stop, or remove"`
	Member   string   `json:"member,omitempty" description:"Single target session name (for status, inspect, update, or stop)"`
	Members  []string `json:"members,omitempty" description:"Multiple session names (for status, batch update, stop, or remove)"`
	NewName  string   `json:"new_name,omitempty" description:"New short lowercase slug name (for single-session update)"`
	Role     string   `json:"role,omitempty" description:"Short description of what the session owns (for update)"`
	Mode     string   `json:"mode,omitempty" description:"Operation mode: normal, accept-edits, autopilot, or yolo (for update)"`
	Model    string   `json:"model,omitempty" description:"Model name/ref or \"auto\" (for update; call action=models first if unsure)"`
	Thinking string   `json:"thinking,omitempty" description:"Thinking effort such as off, low, medium, high (for update)"`
	KeepOnly bool     `json:"keep_only,omitempty" description:"With action=remove: keep ONLY members and remove all other sessions from Desk"`
	MaxBytes int      `json:"max_bytes,omitempty" description:"Optional transcript byte limit for inspect (default 4096, max 8192)"`
}

type deskMessageArgs struct {
	To             []string `json:"to,omitempty" description:"Target session name(s) without @, or [\"all\"] to broadcast to all online sessions"`
	Group          string   `json:"group,omitempty" description:"Optional: broadcast to all online members in this horizontal group"`
	Except         []string `json:"except,omitempty" description:"Optional: session names to exclude when broadcasting"`
	Reply          string   `json:"reply,omitempty" description:"\"none\" (default, no reply needed) or \"report\" (request a concise SendMessage report back to desk)"`
	Subject        string   `json:"subject,omitempty" description:"Optional short subject line"`
	Message        string   `json:"message" description:"Directive or broadcast message body"`
	IncludeOffline bool     `json:"include_offline,omitempty" description:"Also queue broadcasts for offline sessions"`
}

type deskGroupArgs struct {
	Action  string   `json:"action" description:"link (create or join), unlink (remove members), or disband"`
	Group   string   `json:"group" description:"Horizontal peer group name"`
	Members []string `json:"members,omitempty" description:"Session names for link or unlink"`
	Move    bool     `json:"move,omitempty" description:"Allow moving a session that is already in another group"`
}

type deskWatchArgs struct {
	Action  string   `json:"action" description:"add, list, or cancel"`
	Source  string   `json:"source,omitempty" description:"Single session name to wait on (for add)"`
	Sources []string `json:"sources,omitempty" description:"Multiple session names for a fan-in barrier (for add; triggers once all finish)"`
	On      string   `json:"on,omitempty" description:"Trigger condition: \"ok\" (default), \"error\" (any source fails), or \"any\" (all sources finish regardless of outcome)"`
	Target  string   `json:"target,omitempty" description:"Target session name, or \"desk\" to wake Desk AI when triggered (for add)"`
	Prompt  string   `json:"prompt,omitempty" description:"Directive sent to target or Desk AI when triggered (for add)"`
	ID      string   `json:"id,omitempty" description:"Watch ID to cancel (for cancel)"`
}

func (h *Host) deskAdvisorReadOnlyActive() bool {
	return h.deskMode != nil && h.deskMode.autoTurnAdvisor.Load()
}

func isDeskAdvisorReadOnlyTool(toolName string, args map[string]any) bool {
	switch toolName {
	case "Read":
		return true
	case "DeskSession":
		act, _ := args["action"].(string)
		act = strings.ToLower(strings.TrimSpace(act))
		return act == "status" || act == "inspect" || act == "models"
	case "DeskWatch":
		act, _ := args["action"].(string)
		return strings.EqualFold(strings.TrimSpace(act), "list")
	default:
		return false
	}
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
		sdkagent.ToolFunc("DeskSession", "Check live status/recaps/recent reports (status), inspect transcript tails (inspect), list available models (models), configure (rename/role/mode/model/thinking), interrupt (stop), or remove attached Desk sessions.", h.execDeskSession),
		sdkagent.ToolFunc("DeskMessage", "Send a message to one or more Desk sessions, or broadcast to all/a group (defaults to reply=\"none\" to avoid reply storms).", h.execDeskMessage),
		sdkagent.ToolFunc("DeskGroup", "Link sessions into a horizontal peer Group, unlink members, or disband a Group.", h.execDeskGroup),
		sdkagent.ToolFunc("DeskWatch", "Manage one-shot handoff rules or multi-session fan-in barriers (can notify another session or wake \"desk\").", h.execDeskWatch),
	}
}

func (h *Host) execDeskSessionStatus(args deskSessionArgs) (sdkagent.Result, error) {
	targets := collectMemberTargets(args.Member, args.Members)
	targetSet := make(map[string]bool, len(targets))
	for _, t := range targets {
		targetSet[t] = true
	}

	members := desk.Members()
	var selected []desk.Member
	offlineCount := 0
	for _, m := range members {
		if len(targetSet) > 0 {
			if targetSet[m.Name] {
				selected = append(selected, m)
			}
			continue
		}
		if m.Online() {
			selected = append(selected, m)
		} else {
			offlineCount++
		}
	}

	var b strings.Builder
	if len(selected) == 0 {
		if len(targets) > 0 {
			return sdkagent.Result{}, fmt.Errorf("no matching Desk sessions found for: %s", strings.Join(targets, ", "))
		}
		b.WriteString("No active sessions on Desk right now.")
	} else {
		b.WriteString("Live Desk sessions:\n")
		for _, m := range selected {
			rec, _ := desk.ReadRecap(m.Name)
			line := desk.MemberSummaryWithRecap(m, rec)
			if m.Online() && m.State == desk.Working {
				if live, ok := desk.ReadLive(m.Name); ok && live.Tool != "" {
					if live.Detail != "" {
						line += fmt.Sprintf(" [live: %s(%s)]", live.Tool, live.Detail)
					} else {
						line += fmt.Sprintf(" [live: %s]", live.Tool)
					}
				}
			}
			b.WriteString("- " + line + "\n")
		}
		if overlaps := desk.FindFileOverlaps(selected); len(overlaps) > 0 {
			b.WriteString("\nActive file overlaps:\n")
			for _, ov := range overlaps {
				b.WriteString(fmt.Sprintf("- %s: %s\n", ov.Path, strings.Join(ov.Members, ", ")))
			}
		}
	}
	if offlineCount > 0 && len(targets) == 0 {
		b.WriteString(fmt.Sprintf("\nOffline sessions: %d\n", offlineCount))
	}

	if h.deskMode != nil {
		h.deskMode.stateMu.RLock()
		reports := slices.Clone(h.deskMode.recentReports)
		h.deskMode.stateMu.RUnlock()
		var filtered []desk.Message
		for _, r := range reports {
			if len(targetSet) == 0 || targetSet[r.From] {
				filtered = append(filtered, r)
			}
		}
		if len(filtered) > 0 {
			b.WriteString("\nRecent worker reports:\n")
			for _, r := range filtered {
				b.WriteString(desk.FormatReport(r) + "\n")
			}
		}
	}
	return sdkagent.TextResult(strings.TrimSpace(b.String())), nil
}

func (h *Host) execDeskSession(ctx context.Context, args deskSessionArgs) (sdkagent.Result, error) {
	act := strings.ToLower(strings.TrimSpace(args.Action))
	switch act {
	case "status":
		return h.execDeskSessionStatus(args)

	case "inspect":
		name := strings.TrimPrefix(strings.TrimSpace(args.Member), "@")
		if name == "" && len(args.Members) > 0 {
			name = strings.TrimPrefix(strings.TrimSpace(args.Members[0]), "@")
		}
		if name == "" {
			return sdkagent.Result{}, fmt.Errorf("member is required for inspect")
		}
		var target *desk.Member
		for _, m := range desk.Members() {
			if m.Name == name {
				cp := m
				target = &cp
				break
			}
		}
		if target == nil {
			return sdkagent.Result{}, fmt.Errorf("member %q not found on Desk", name)
		}
		maxBytes := args.MaxBytes
		if maxBytes <= 0 {
			maxBytes = 4096
		}
		if maxBytes > 8192 {
			maxBytes = 8192
		}
		var tail string
		if target.SessionPath == "" && target.IsExternal() {
			tail = h.externalMemberInspectSummary(*target, maxBytes)
		} else {
			var err error
			tail, err = desk.InspectSessionTail(ctx, target.SessionPath, 3, maxBytes)
			if err != nil {
				return sdkagent.Result{}, err
			}
		}
		header := fmt.Sprintf("Session: %s\nCWD: %s\n", desk.MemberSummaryLine(*target), target.Cwd)
		return sdkagent.TextResult(header + "\n" + desk.FormatInspect(target.Name, tail)), nil

	case "models":
		refs := h.autopilotModelRefs()
		lines := make([]string, 0, len(refs)+1)
		lines = append(lines, "auto (automatic router)")
		lines = append(lines, refs...)
		return sdkagent.TextResult("Available models:\n- " + strings.Join(lines, "\n- ")), nil

	case "update":
		if err := h.deskAdvisorReadOnlyError("DeskSession(update)"); err != nil {
			return sdkagent.Result{}, err
		}
		targets := collectMemberTargets(args.Member, args.Members)
		if len(targets) == 0 {
			return sdkagent.Result{}, fmt.Errorf("member or members is required for update")
		}
		if len(targets) > 1 && strings.TrimSpace(args.NewName) != "" {
			return sdkagent.Result{}, fmt.Errorf("new_name can only be set when updating a single member")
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
		var okList, errList []string
		for _, member := range targets {
			online, err := desk.SendConfigure(member, patch)
			if err != nil {
				errList = append(errList, fmt.Sprintf("%s: %v", member, err))
				continue
			}
			if !online && h.engine != nil {
				m, p := member, patch
				h.engine.Update(func() {
					h.applyLocalDeskMemberConfigure(m, p)
				})
			}
			label := member
			if patch.NewName != "" {
				label = member + " → " + patch.NewName
			}
			if online {
				okList = append(okList, label+" (applies within 1s)")
			} else {
				okList = append(okList, label+" (offline updated)")
			}
		}
		if len(okList) == 0 && len(errList) > 0 {
			return sdkagent.Result{}, fmt.Errorf("%s", strings.Join(errList, "; "))
		}
		out := "Updated: " + strings.Join(okList, ", ")
		if len(errList) > 0 {
			out += ". Errors: " + strings.Join(errList, "; ")
		}
		return sdkagent.TextResult(out), nil

	case "stop", "abort", "interrupt":
		if err := h.deskAdvisorReadOnlyError("DeskSession(stop)"); err != nil {
			return sdkagent.Result{}, err
		}
		targets := collectMemberTargets(args.Member, args.Members)
		if len(targets) == 0 {
			return sdkagent.Result{}, fmt.Errorf("member or members is required for stop")
		}
		var stopped, errs []string
		for _, name := range targets {
			if _, err := desk.SendAbort(name); err != nil {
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
		if err := h.deskAdvisorReadOnlyError("DeskSession(remove)"); err != nil {
			return sdkagent.Result{}, err
		}
		targets := collectMemberTargets(args.Member, args.Members)
		if len(targets) == 0 {
			return sdkagent.Result{}, fmt.Errorf("members are required for remove")
		}
		if args.KeepOnly {
			keep := make(map[string]bool, len(targets))
			for _, t := range targets {
				keep[t] = true
			}
			all := desk.Members()
			var kept, toRemove []string
			for _, m := range all {
				if keep[m.Name] {
					kept = append(kept, m.Name)
				} else {
					toRemove = append(toRemove, m.Name)
				}
			}
			if len(kept) == 0 {
				return sdkagent.Result{}, fmt.Errorf("none of the keep_only members matched current Desk sessions")
			}
			var removed, errs []string
			for _, name := range toRemove {
				if err := desk.RemoveMember(name); err != nil {
					errs = append(errs, fmt.Sprintf("%s: %v", name, err))
				} else {
					removed = append(removed, name)
				}
			}
			if len(removed) > 0 && h.engine != nil {
				cp := append([]string(nil), removed...)
				h.engine.Update(func() { h.removeDeskMembersLocally(cp) })
			}
			if len(removed) == 0 && len(errs) == 0 {
				return sdkagent.TextResult(fmt.Sprintf("No sessions removed; keeping: %s.", strings.Join(kept, ", "))), nil
			}
			out := fmt.Sprintf("Kept: %s. Removed from Desk: %s.", strings.Join(kept, ", "), strings.Join(removed, ", "))
			if len(errs) > 0 {
				out += " Errors: " + strings.Join(errs, "; ")
			}
			return sdkagent.TextResult(out), nil
		}
		var removed, errs []string
		for _, name := range targets {
			if err := desk.RemoveMember(name); err != nil {
				errs = append(errs, fmt.Sprintf("%s: %v", name, err))
			} else {
				removed = append(removed, name)
			}
		}
		if len(removed) > 0 && h.engine != nil {
			cp := append([]string(nil), removed...)
			h.engine.Update(func() { h.removeDeskMembersLocally(cp) })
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
		return sdkagent.Result{}, fmt.Errorf("unknown action %q (want status, inspect, models, update, stop, or remove)", act)
	}
}

func collectMemberTargets(single string, many []string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(raw string) {
		n := strings.TrimPrefix(strings.TrimSpace(raw), "@")
		if n != "" && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	add(single)
	for _, m := range many {
		add(m)
	}
	return out
}

func (h *Host) execDeskMessage(_ context.Context, args deskMessageArgs) (sdkagent.Result, error) {
	if err := h.deskAdvisorReadOnlyError("DeskMessage"); err != nil {
		return sdkagent.Result{}, err
	}
	msg := strings.TrimSpace(args.Message)
	if msg == "" {
		return sdkagent.Result{}, fmt.Errorf("message is required")
	}
	subj := strings.TrimSpace(args.Subject)
	grp := strings.TrimSpace(args.Group)
	targets := collectMemberTargets("", args.To)

	if grp == "" && len(targets) == 0 {
		return sdkagent.Result{}, fmt.Errorf("provide either to (session names or [\"all\"]) or group")
	}
	isAll := len(targets) == 1 && strings.EqualFold(targets[0], "all")
	if grp != "" && len(targets) > 0 && !isAll {
		return sdkagent.Result{}, fmt.Errorf("cannot specify both group and explicit to targets")
	}
	requireReply := strings.EqualFold(strings.TrimSpace(args.Reply), "report")
	if grp != "" || isAll {
		res, err := desk.Broadcast(desk.BroadcastOptions{
			Origin:         desk.OriginDeskAI,
			Subject:        subj,
			Content:        msg,
			RequireReply:   requireReply,
			IncludeOffline: args.IncludeOffline,
			Group:          grp,
			Except:         args.Except,
		})
		if err != nil {
			return sdkagent.Result{}, err
		}
		if requireReply {
			if recipients := broadcastOnlineRecipients(res); len(recipients) > 0 {
				h.registerBroadcastTracker(res.BroadcastID, recipients)
			}
		}
		return sdkagent.TextResult(desk.FormatBroadcastResult(res)), nil
	}

	var sent, errs []string
	for _, to := range targets {
		m, err := desk.SendToWithReply(to, desk.OriginDeskAI, subj, msg, requireReply)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", to, err))
			continue
		}
		status := "delivered"
		if !m.Online() {
			status = "queued offline"
		} else if m.Hold {
			status = "queued hold"
		} else if strings.EqualFold(strings.TrimSpace(m.Transport), desk.TransportMCP) {
			status = "queued for MCP pull"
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

func deskMembersMap() map[string]desk.Member {
	list := desk.Members()
	out := make(map[string]desk.Member, len(list))
	for _, m := range list {
		out[m.Name] = m
	}
	return out
}

func (h *Host) execDeskGroup(_ context.Context, args deskGroupArgs) (sdkagent.Result, error) {
	if err := h.deskAdvisorReadOnlyError("DeskGroup"); err != nil {
		return sdkagent.Result{}, err
	}
	act := strings.ToLower(strings.TrimSpace(args.Action))
	grpName := strings.TrimSpace(args.Group)
	if grpName == "" {
		return sdkagent.Result{}, fmt.Errorf("group is required")
	}
	switch act {
	case "link", "create", "join":
		targets := collectMemberTargets("", args.Members)
		if len(targets) == 0 {
			return sdkagent.Result{}, fmt.Errorf("members are required for link")
		}
		var okList, errList []string
		for _, m := range targets {
			if _, err := desk.SendGroupControl(m, desk.ActionGroupJoin, grpName, args.Move); err != nil {
				errList = append(errList, fmt.Sprintf("%s: %v", m, err))
			} else {
				okList = append(okList, m)
			}
		}
		if len(okList) == 0 && len(errList) > 0 {
			return sdkagent.Result{}, fmt.Errorf("%s", strings.Join(errList, "; "))
		}
		out := fmt.Sprintf("Linked into %s: %s.", grpName, strings.Join(okList, ", "))
		if len(errList) > 0 {
			out += " Errors: " + strings.Join(errList, "; ")
		}
		return sdkagent.TextResult(out), nil

	case "unlink", "leave":
		targets := collectMemberTargets("", args.Members)
		if len(targets) == 0 {
			return sdkagent.Result{}, fmt.Errorf("members are required for unlink")
		}
		members := deskMembersMap()
		var okList, errList []string
		for _, m := range targets {
			if mem, ok := members[m]; ok && !mem.Online() {
				if err := group.RemoveMember(grpName, m); err != nil {
					errList = append(errList, fmt.Sprintf("%s: %v", m, err))
				} else {
					_ = desk.ClearOfflineGroup(m, grpName)
					okList = append(okList, m+"(offline-removed)")
				}
				continue
			}
			if _, err := desk.SendGroupControl(m, desk.ActionGroupLeave, grpName, false); err != nil {
				errList = append(errList, fmt.Sprintf("%s: %v", m, err))
			} else {
				okList = append(okList, m)
			}
		}
		if len(okList) == 0 && len(errList) > 0 {
			return sdkagent.Result{}, fmt.Errorf("%s", strings.Join(errList, "; "))
		}
		out := fmt.Sprintf("Unlinked from %s: %s.", grpName, strings.Join(okList, ", "))
		if len(errList) > 0 {
			out += " Errors: " + strings.Join(errList, "; ")
		}
		return sdkagent.TextResult(out), nil

	case "disband":
		members := deskMembersMap()
		for _, gm := range group.Members(grpName) {
			if gm.Online() {
				_, _ = desk.SendGroupControl(gm.Name, desk.ActionGroupLeave, grpName, false)
			} else if _, ok := members[gm.Name]; ok {
				_ = desk.ClearOfflineGroup(gm.Name, grpName)
			}
		}
		if err := group.Disband(grpName); err != nil {
			return sdkagent.Result{}, err
		}
		return sdkagent.TextResult(fmt.Sprintf("Disbanded group %s.", grpName)), nil

	default:
		return sdkagent.Result{}, fmt.Errorf("unknown action %q (want link, unlink, or disband)", act)
	}
}

func (h *Host) execDeskWatch(_ context.Context, args deskWatchArgs) (sdkagent.Result, error) {
	dm := h.deskMode
	if dm == nil {
		return sdkagent.Result{}, fmt.Errorf("desk host state unavailable")
	}
	act := strings.ToLower(strings.TrimSpace(args.Action))
	switch act {
	case "add":
		if err := h.deskAdvisorReadOnlyError("DeskWatch(add)"); err != nil {
			return sdkagent.Result{}, err
		}
		sources := collectMemberTargets(args.Source, args.Sources)
		dst := strings.TrimPrefix(strings.TrimSpace(args.Target), "@")
		if strings.EqualFold(dst, desk.DeskName) {
			dst = desk.DeskName
		}
		prompt := strings.TrimSpace(args.Prompt)
		on := strings.ToLower(strings.TrimSpace(args.On))
		if on == "" {
			on = "ok"
		}
		if on != "ok" && on != "error" && on != "any" {
			return sdkagent.Result{}, fmt.Errorf("invalid on condition %q (want ok, error, or any)", on)
		}
		if len(sources) == 0 || dst == "" || prompt == "" {
			return sdkagent.Result{}, fmt.Errorf("source(s), target, and prompt are required")
		}
		members := deskMembersMap()
		for _, src := range sources {
			if src == dst {
				return sdkagent.Result{}, fmt.Errorf("source %q and target must be different", src)
			}
			if _, ok := members[src]; !ok {
				return sdkagent.Result{}, fmt.Errorf("source session %q not found on Desk", src)
			}
		}
		if dst != desk.DeskName {
			if _, ok := members[dst]; !ok {
				return sdkagent.Result{}, fmt.Errorf("target session %q not found on Desk", dst)
			}
		}
		dm.watchMu.Lock()
		dm.nextWatch++
		id := fmt.Sprintf("w%d", dm.nextWatch)
		dm.watches = append(dm.watches, deskWatchRule{
			ID:       id,
			Sources:  sources,
			Done:     map[string]bool{},
			Outcomes: map[string]desk.Outcome{},
			On:       on,
			Target:   dst,
			Prompt:   prompt,
		})
		dm.watchMu.Unlock()
		return sdkagent.TextResult(fmt.Sprintf("Watch %s registered: when [%s] finish (%s) → %s.", id, strings.Join(sources, ", "), on, dst)), nil

	case "list":
		dm.watchMu.Lock()
		defer dm.watchMu.Unlock()
		if len(dm.watches) == 0 {
			return sdkagent.TextResult("No active watches."), nil
		}
		var b strings.Builder
		for _, w := range dm.watches {
			on := w.On
			if on == "" {
				on = "ok"
			}
			fmt.Fprintf(&b, "- %s: when [%s] (%s, %d/%d done) → %s: %s\n", w.ID, strings.Join(w.Sources, ", "), on, len(w.Done), len(w.Sources), w.Target, w.Prompt)
		}
		return sdkagent.TextResult(strings.TrimSpace(b.String())), nil

	case "cancel":
		if err := h.deskAdvisorReadOnlyError("DeskWatch(cancel)"); err != nil {
			return sdkagent.Result{}, err
		}
		id := strings.TrimSpace(args.ID)
		if id == "" {
			return sdkagent.Result{}, fmt.Errorf("id is required for cancel")
		}
		dm.watchMu.Lock()
		defer dm.watchMu.Unlock()
		for i, w := range dm.watches {
			if w.ID == id {
				dm.watches = append(dm.watches[:i], dm.watches[i+1:]...)
				return sdkagent.TextResult(fmt.Sprintf("Cancelled watch %s.", id)), nil
			}
		}
		return sdkagent.Result{}, fmt.Errorf("watch %q not found", id)

	default:
		return sdkagent.Result{}, fmt.Errorf("unknown action %q (want add, list, or cancel)", act)
	}
}

func (h *Host) externalMemberInspectSummary(m desk.Member, maxBytes int) string {
	var b strings.Builder
	if t := strings.TrimSpace(m.Transport); t != "" {
		fmt.Fprintf(&b, "External agent (%s via %s); no local San transcript.\n", m.ResolvedAgent(), t)
	} else {
		fmt.Fprintf(&b, "External agent (%s); no local San transcript.\n", m.ResolvedAgent())
	}
	if rec, ok := desk.ReadRecap(m.Name); ok && strings.TrimSpace(rec.Summary) != "" {
		fmt.Fprintf(&b, "Latest summary: %s\n", rec.Summary)
	}
	if len(m.RecentFiles) > 0 {
		fmt.Fprintf(&b, "Recent files: %s\n", strings.Join(m.RecentFiles, ", "))
	}
	if dm := h.deskMode; dm != nil {
		dm.stateMu.RLock()
		reports := slices.Clone(dm.recentReports)
		dm.stateMu.RUnlock()
		var matching []desk.Message
		for _, r := range reports {
			if r.From == m.Name {
				matching = append(matching, r)
			}
		}
		if len(matching) > 0 {
			b.WriteString("Recent reports:\n")
			for _, r := range matching {
				if r.Subject != "" {
					fmt.Fprintf(&b, "- [%s] %s\n", r.Subject, r.Content)
				} else {
					fmt.Fprintf(&b, "- %s\n", r.Content)
				}
			}
		}
	}
	out := strings.TrimSpace(b.String())
	if maxBytes > 0 && len(out) > maxBytes {
		end := maxBytes
		for end > 0 && !utf8.RuneStart(out[end]) {
			end--
		}
		out = strings.TrimSpace(out[:end]) + "…"
	}
	return out
}
