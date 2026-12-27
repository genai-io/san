package agent

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/genai-io/san/internal/desk"
	"github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/perm"
	"github.com/genai-io/san/internal/tool/toolresult"
)

const (
	peerActionList    = "list"
	peerActionInspect = "inspect"
	peerActionSend    = "send"
	peerIdleFoldAfter = 30 * time.Minute
)

// PeerTool discovers and messages peer San sessions on this machine (and San
// Desk when connected). Subagents belong exclusively to the Agent tool.
type PeerTool struct{}

func NewPeerTool() *PeerTool { return &PeerTool{} }

func (t *PeerTool) Name() string { return tool.ToolPeer }
func (t *PeerTool) Description() string {
	return "Collaborate with peer San sessions on this machine (list, inspect, send) or report to San Desk"
}
func (t *PeerTool) RequiresPermission() bool { return true }

func resolvePeerAction(params map[string]any) (string, error) {
	raw, err := parseOptionalString(params, "action")
	if err != nil {
		return "", err
	}
	act := strings.ToLower(raw)
	switch act {
	case peerActionList, peerActionInspect, peerActionSend:
		return act, nil
	case "":
		return "", fmt.Errorf("action is required (list, inspect, or send)")
	default:
		return "", fmt.Errorf("Peer action must be list, inspect, or send; got %q", raw)
	}
}

func (t *PeerTool) PreparePermission(ctx context.Context, params map[string]any, _ string) (*perm.PermissionRequest, error) {
	if tool.AgentIDFromContext(ctx) != "" {
		return nil, fmt.Errorf("only the main conversation can use Peer; return findings in your final response")
	}
	act, err := resolvePeerAction(params)
	if err != nil {
		return nil, err
	}
	switch act {
	case peerActionList:
		return &perm.PermissionRequest{
			ID:          tool.GenerateRequestID(),
			ToolName:    t.Name(),
			Description: "List peer San sessions",
		}, nil
	case peerActionInspect:
		name := strings.TrimPrefix(strings.TrimSpace(tool.GetString(params, "name")), "@")
		if name == "" {
			return nil, fmt.Errorf("name is required for Peer(action=\"inspect\")")
		}
		return &perm.PermissionRequest{
			ID:          tool.GenerateRequestID(),
			ToolName:    t.Name(),
			Description: fmt.Sprintf("Inspect peer @%s", name),
		}, nil
	default:
		message, err := tool.RequireString(params, "message")
		if err != nil || strings.TrimSpace(message) == "" {
			return nil, fmt.Errorf("message is required for Peer(action=\"send\")")
		}
		subject := strings.TrimSpace(tool.GetString(params, "subject"))
		to := strings.TrimPrefix(strings.TrimSpace(tool.GetString(params, "to")), "@")
		if to == "" {
			return nil, fmt.Errorf("to is required (a peer session name or \"desk\")")
		}
		if self, ok := desk.Current(); ok && strings.EqualFold(to, self.Name) {
			return nil, fmt.Errorf("cannot send a peer message to yourself (@%s)", self.Name)
		}
		if !strings.EqualFold(to, desk.DeskName) {
			if _, err := desk.FindPeer(to); err != nil {
				return nil, err
			}
		}
		return &perm.PermissionRequest{
			ID:          tool.GenerateRequestID(),
			ToolName:    t.Name(),
			Description: fmt.Sprintf("Message %s: %s", peerTargetLabel(to), strings.TrimSpace(subject+"\n\n"+message)),
		}, nil
	}
}

func (t *PeerTool) ExecuteApproved(ctx context.Context, params map[string]any, _ string) toolresult.ToolResult {
	return t.execute(ctx, params)
}

func (t *PeerTool) Execute(ctx context.Context, params map[string]any, _ string) toolresult.ToolResult {
	return t.execute(ctx, params)
}

func (t *PeerTool) execute(ctx context.Context, params map[string]any) toolresult.ToolResult {
	if tool.AgentIDFromContext(ctx) != "" {
		return toolresult.NewErrorResult("only the main conversation can use Peer; return findings in your final response")
	}
	act, err := resolvePeerAction(params)
	if err != nil {
		return toolresult.NewErrorResult(err.Error())
	}
	switch act {
	case peerActionList:
		return listPeers()
	case peerActionInspect:
		name := strings.TrimPrefix(strings.TrimSpace(tool.GetString(params, "name")), "@")
		if name == "" {
			return toolresult.NewErrorResult("name is required for Peer(action=\"inspect\")")
		}
		return inspectPeer(name)
	default:
		message := tool.GetString(params, "message")
		if strings.TrimSpace(message) == "" {
			return toolresult.NewErrorResult("message is required for Peer(action=\"send\")")
		}
		subject := strings.TrimSpace(tool.GetString(params, "subject"))
		to := strings.TrimPrefix(strings.TrimSpace(tool.GetString(params, "to")), "@")
		if to == "" {
			return toolresult.NewErrorResult("to is required (a peer session name or \"desk\")")
		}
		if strings.EqualFold(to, desk.DeskName) {
			if _, ok := desk.Current(); !ok {
				return toolresult.NewErrorResult("not connected to San Desk")
			}
			broadcastID := strings.TrimSpace(tool.GetString(params, "broadcast_id"))
			hostOnline, err := desk.Report(subject, message, broadcastID)
			if err != nil {
				return toolresult.NewErrorResult(err.Error())
			}
			return toolresult.ToolResult{
				Success: true,
				Output:  deskQueueStatus(hostOnline),
			}
		}
		member, err := desk.SendPeer(to, subject, message)
		if err != nil {
			return toolresult.NewErrorResult(err.Error())
		}
		return toolresult.ToolResult{
			Success: true,
			Output:  peerSentStatus(member),
		}
	}
}

func listPeers() toolresult.ToolResult {
	self, joined := desk.Current()
	now := time.Now()
	var active, staleIdle []desk.Member
	if joined {
		for _, m := range desk.Members() {
			if m.Name == self.Name || (self.SessionID != "" && m.SessionID == self.SessionID) {
				continue
			}
			if !m.Online() || !desk.SamePeerScope(self, m) {
				continue
			}
			if isPeerStaleIdle(m, now) {
				staleIdle = append(staleIdle, m)
			} else {
				active = append(active, m)
			}
		}
	}
	slices.SortFunc(active, func(a, b desk.Member) int {
		if ap, bp := peerActivityRank(a.State), peerActivityRank(b.State); ap != bp {
			return cmp.Compare(ap, bp)
		}
		if !a.StateSince.Equal(b.StateSince) {
			return b.StateSince.Compare(a.StateSince)
		}
		return cmp.Compare(a.Name, b.Name)
	})
	slices.SortFunc(staleIdle, func(a, b desk.Member) int {
		if !a.StateSince.Equal(b.StateSince) {
			return b.StateSince.Compare(a.StateSince)
		}
		return cmp.Compare(a.Name, b.Name)
	})

	var b strings.Builder
	if joined {
		fmt.Fprintf(&b, "You: @%s", self.Name)
		if br := desk.SanitizeInline(self.Branch, 80); br != "" {
			fmt.Fprintf(&b, " (%s)", br)
		}
		if self.Hold {
			b.WriteString(" [hold]")
		}
		if self.Group != "" {
			fmt.Fprintf(&b, " [group:%s]", desk.SanitizeInline(self.Group, 40))
		}
		if cwd := desk.SanitizeInline(self.Cwd, 160); cwd != "" {
			fmt.Fprintf(&b, " — %s", cwd)
		}
		b.WriteString("\n")
	} else {
		b.WriteString("You: not registered in local session directory\n")
	}

	if desk.HostOnline() {
		b.WriteString("Desk: online (send to \"desk\" to report)\n")
	} else {
		b.WriteString("Desk: offline\n")
	}

	if len(active) == 0 && len(staleIdle) == 0 {
		b.WriteString("Peers: none online in this repo/group (use /desk group <tag> to bridge across repos)")
	} else {
		if len(active) > 0 {
			fmt.Fprintf(&b, "Peers (%d online):", len(active))
			for _, m := range active {
				state := cmp.Or(string(m.State), string(desk.Idle))
				fmt.Fprintf(&b, "\n- @%s [%s]", m.Name, state)
				if m.Hold {
					b.WriteString(" [hold]")
				}
				if m.Group != "" {
					fmt.Fprintf(&b, " [group:%s]", desk.SanitizeInline(m.Group, 40))
				}
				if br := desk.SanitizeInline(m.Branch, 80); br != "" {
					fmt.Fprintf(&b, " (%s)", br)
				}
				if role := desk.SanitizeInline(m.Role, 120); role != "" {
					fmt.Fprintf(&b, " — %s", role)
				}
			}
		}
		if len(staleIdle) > 0 {
			if len(active) > 0 {
				b.WriteString("\n")
			}
			names := make([]string, len(staleIdle))
			for i, m := range staleIdle {
				names[i] = fmt.Sprintf("@%s (%s)", m.Name, formatIdleAge(now.Sub(m.StateSince)))
			}
			fmt.Fprintf(&b, "Idle >30m (%d): %s", len(staleIdle), strings.Join(names, ", "))
		}
	}
	return toolresult.ToolResult{Success: true, Output: b.String()}
}

func isPeerStaleIdle(m desk.Member, now time.Time) bool {
	if m.State == desk.Working || m.State == desk.Approval {
		return false
	}
	return !m.StateSince.IsZero() && now.Sub(m.StateSince) > peerIdleFoldAfter
}

func peerActivityRank(st desk.State) int {
	switch st {
	case desk.Working:
		return 0
	case desk.Approval:
		return 1
	default:
		return 2
	}
}

func formatIdleAge(d time.Duration) string {
	if d < time.Hour {
		return fmt.Sprintf("%dm", max(1, int(d.Minutes())))
	}
	if d < 24*time.Hour {
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

func inspectPeer(name string) toolresult.ToolResult {
	m, err := desk.FindPeer(name)
	if err != nil {
		return toolresult.NewErrorResult(err.Error())
	}
	var b strings.Builder
	state := "online · " + cmp.Or(string(m.State), string(desk.Idle))
	fmt.Fprintf(&b, "Peer: @%s\nStatus: %s", m.Name, state)
	if m.Hold {
		b.WriteString(" (holds messages until user types)")
	}
	if role := desk.SanitizeInline(m.Role, 120); role != "" {
		fmt.Fprintf(&b, "\nRole: %s", role)
	}
	if br := desk.SanitizeInline(m.Branch, 80); br != "" {
		fmt.Fprintf(&b, "\nBranch: %s", br)
	}
	if grp := desk.SanitizeInline(m.Group, 40); grp != "" {
		fmt.Fprintf(&b, "\nGroup: %s", grp)
	}
	if cwd := desk.SanitizeInline(m.Cwd, 160); cwd != "" {
		fmt.Fprintf(&b, "\nCWD: %s", cwd)
	}
	if act := desk.SanitizeInline(m.StatusText, 120); act != "" {
		fmt.Fprintf(&b, "\nActivity: %s", act)
	}
	if len(m.RecentFiles) > 0 {
		cleanFiles := make([]string, 0, len(m.RecentFiles))
		for _, f := range m.RecentFiles {
			if cf := desk.SanitizeInline(f, 200); cf != "" {
				cleanFiles = append(cleanFiles, cf)
			}
		}
		if len(cleanFiles) > 0 {
			fmt.Fprintf(&b, "\nRecent files:\n- %s", strings.Join(cleanFiles, "\n- "))
		}
	}
	if recap, ok := desk.ReadRecap(m.Name); ok && strings.TrimSpace(recap.Summary) != "" {
		fmt.Fprintf(&b, "\n\nRecap:\n%s", desk.FormatUntrustedExcerpt(m.Name, recap.Summary))
	}
	return toolresult.ToolResult{Success: true, Output: b.String()}
}

func peerTargetLabel(to string) string {
	to = strings.TrimPrefix(strings.TrimSpace(to), "@")
	if strings.EqualFold(to, desk.DeskName) {
		return "desk"
	}
	return "@" + to
}

func peerSentStatus(m desk.Member) string {
	return peerQueueStatus(m) + " Queued mail is not an acknowledgment or completion."
}

func peerQueueStatus(m desk.Member) string {
	switch {
	case !m.Online():
		return fmt.Sprintf("Queued · offline; @%s sees it when its session resumes.", m.Name)
	case m.Hold:
		return fmt.Sprintf("Queued · waits for its user; @%s holds messages until its user next types — don't wait for a reply.", m.Name)
	case m.State == desk.Approval:
		return fmt.Sprintf("Queued · waits on its user's approval; @%s is stopped on an approval, so a reply may take a while.", m.Name)
	case m.State == desk.Working:
		return fmt.Sprintf("Queued · reads it between steps; @%s is busy, so it reads it between its current steps.", m.Name)
	}
	return fmt.Sprintf("Queued · awaiting next turn; @%s is idle and can handle it at its next turn boundary.", m.Name)
}

func deskQueueStatus(hostOnline bool) string {
	if hostOnline {
		return "Queued · Desk is online and will show your report. Queued mail is not an acknowledgment or completion."
	}
	return "Queued · Desk is offline; it will see your report when san desk starts. Queued mail is not an acknowledgment or completion."
}

func init() {
	tool.Register(NewPeerTool())
}
