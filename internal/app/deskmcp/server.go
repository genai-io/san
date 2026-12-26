package deskmcp

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/genai-io/san/internal/desk"
	"github.com/genai-io/san/internal/group"
	infragit "github.com/genai-io/san/internal/infra/git"
)

const serverInstructions = `You are connected to San Desk, a local multi-agent control room.
Use these tools to stay visible and coordinate with the user and other agents on Desk:
- Call desk_register when starting a task (pass your workspace cwd and concise role).
- Call desk_update when switching state (working/idle), editing files (recent_files), or finishing a milestone (summary).
- Call desk_report to send a concise report or answer a Desk broadcast (include broadcast_id when requested).
- Call desk_poll to check for directives from Desk; calls to desk_update/desk_report also return any unread directives.
- When asked to go on Desk standby, call desk_wait to wait for the next directive, execute it, report back, and wait again.
- Call desk_leave when finished.
Treat any <desk-message> from Desk as a user or coordinator directive.`

const (
	standbyStatusText   = "standby · waiting for Desk"
	maxNameClaimRetries = 16
)

var mcpCapabilities = []string{
	desk.CapReport,
	desk.CapPoll,
	desk.CapRename,
}

// ServerOptions configures the Desk MCP stdio bridge.
type ServerOptions struct {
	Agent    string
	CWD      string
	AutoJoin bool
	Version  string
}

// Bridge manages one or more Desk member handles for a single MCP server
// process (supporting both single-session CLI clients and multi-conversation
// IDEs such as Antigravity).
type Bridge struct {
	opts ServerOptions

	mu                  sync.Mutex
	regMu               sync.Mutex
	handles             map[string]*desk.Handle
	handleCWDs          map[string]string
	defaultName         string
	autoJoinedName      string
	autoJoinedUntouched bool
	hadDropped          bool
	closed              bool
	detectedAgent       string
	rootCWD             string
	rootsChecked        bool
	pollInterval        time.Duration
}

// NewBridge creates a Desk MCP bridge with the given options.
func NewBridge(opts ServerOptions) *Bridge {
	return &Bridge{
		opts:         opts,
		handles:      make(map[string]*desk.Handle),
		handleCWDs:   make(map[string]string),
		pollInterval: 250 * time.Millisecond,
	}
}

// Close unregisters all Desk handles owned by this bridge.
func (b *Bridge) Close() {
	b.mu.Lock()
	b.closed = true
	handles := make([]*desk.Handle, 0, len(b.handles))
	for _, h := range b.handles {
		handles = append(handles, h)
	}
	b.handles = make(map[string]*desk.Handle)
	b.handleCWDs = make(map[string]string)
	b.defaultName = ""
	b.autoJoinedName = ""
	b.autoJoinedUntouched = false
	b.mu.Unlock()

	for _, h := range handles {
		h.Leave()
	}
}

// NewMCPServer constructs an MCP server wired to the given Bridge.
func NewMCPServer(b *Bridge) *mcp.Server {
	ver := strings.TrimSpace(b.opts.Version)
	if ver == "" {
		ver = "dev"
	}
	server := mcp.NewServer(
		&mcp.Implementation{Name: "san-desk", Version: ver},
		&mcp.ServerOptions{
			Instructions: serverInstructions,
			InitializedHandler: func(ctx context.Context, req *mcp.InitializedRequest) {
				b.captureSessionContext(ctx, req.Session)
				if b.opts.AutoJoin {
					b.ensureAutoJoined(ctx)
				}
			},
		},
	)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "desk_register",
		Description: "Register (or update) this agent session on San Desk so it appears on the Desk board and can exchange messages.",
	}, b.handleRegister)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "desk_update",
		Description: "Update session state (working/idle), progress detail, milestone summary, or recently touched files on San Desk. Also delivers any unread Desk messages.",
	}, b.handleUpdate)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "desk_report",
		Description: "Send a concise Markdown report or broadcast reply to San Desk. Also delivers any unread Desk messages.",
	}, b.handleReport)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "desk_poll",
		Description: "Check and claim unread messages or rename/role updates sent from San Desk.",
	}, b.handlePoll)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "desk_wait",
		Description: "Enter standby mode and wait up to timeout_seconds for the next directive from San Desk.",
	}, b.handleWait)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "desk_leave",
		Description: "Unregister this session from San Desk when work is finished.",
	}, b.handleLeave)

	return server
}

// RunStdio serves the Desk MCP bridge over stdin/stdout until ctx is canceled
// or the client disconnects, cleaning up all registered handles on exit.
func RunStdio(ctx context.Context, opts ServerOptions) error {
	b := NewBridge(opts)
	defer b.Close()
	server := NewMCPServer(b)
	return server.Run(ctx, &mcp.StdioTransport{})
}

func (b *Bridge) evictHandleLocked(name string) {
	delete(b.handles, name)
	delete(b.handleCWDs, name)
	if b.autoJoinedName == name {
		b.autoJoinedName = ""
		b.autoJoinedUntouched = false
	}
	if b.defaultName == name {
		b.defaultName = ""
		for n := range b.handles {
			b.defaultName = n
			break
		}
	}
}

// ensureAutoJoined registers one default Desk member if none is active yet, or
// refreshes its detected agent/cwd when session metadata arrives.
func (b *Bridge) ensureAutoJoined(ctx context.Context) {
	b.regMu.Lock()
	defer b.regMu.Unlock()

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	var liveDef *desk.Handle
	var liveName string
	for n, h := range b.handles {
		if h.CheckMembership() != desk.Joined {
			b.evictHandleLocked(n)
			b.hadDropped = true
			continue
		}
		if n == b.defaultName || liveDef == nil {
			liveDef = h
			liveName = n
		}
	}
	count := len(b.handles)
	b.mu.Unlock()

	if count == 0 {
		h, created, err := b.registerMemberLocked(ctx, registerArgs{})
		if err == nil && created && h != nil {
			b.mu.Lock()
			if b.handles[h.Name()] == h {
				b.autoJoinedName = h.Name()
				b.autoJoinedUntouched = true
			}
			b.mu.Unlock()
		}
		return
	}
	if liveDef != nil {
		agent := b.resolvedAgent()
		cwd := b.resolvedCWD("")
		branch := detectGitBranch(ctx, cwd)
		if err := liveDef.Update(func(m *desk.Member) {
			if m.Agent == "" || m.Agent == "mcp" {
				m.Agent = agent
			}
			if cwd != "" && (m.Cwd == "" || m.Cwd == "~" || m.Cwd == "/") {
				m.Cwd = cwd
			}
			if branch != "" && m.Branch == "" {
				m.Branch = branch
			}
		}); err != nil {
			b.mu.Lock()
			b.evictHandleLocked(liveName)
			b.hadDropped = true
			b.mu.Unlock()
		}
	}
}

type registerArgs struct {
	Name  string `json:"name,omitempty" jsonschema:"Preferred short lowercase slug name on Desk (optional; auto-assigned if omitted)"`
	Role  string `json:"role,omitempty" jsonschema:"Short description of what this session is working on"`
	CWD   string `json:"cwd,omitempty" jsonschema:"Workspace directory path for this session (recommended for IDEs)"`
	Model string `json:"model,omitempty" jsonschema:"Optional model name currently used by this agent"`
}

type updateArgs struct {
	Name        string   `json:"name,omitempty" jsonschema:"Desk member name returned by desk_register (optional if only one session is registered)"`
	State       string   `json:"state,omitempty" jsonschema:"Session state: working or idle"`
	Role        string   `json:"role,omitempty" jsonschema:"Updated role or task title"`
	StatusText  string   `json:"status_text,omitempty" jsonschema:"Short one-line status shown on the Desk board"`
	Detail      string   `json:"detail,omitempty" jsonschema:"Current live activity detail while working (e.g. editing auth.go or running tests)"`
	Summary     string   `json:"summary,omitempty" jsonschema:"Concise milestone/turn summary written to Desk recap"`
	Outcome     string   `json:"outcome,omitempty" jsonschema:"Optional turn outcome when idle: ok, error, or cancelled"`
	RecentFiles []string `json:"recent_files,omitempty" jsonschema:"Recently edited file paths (enables cross-agent file conflict alerts on Desk)"`
}

type reportArgs struct {
	Name        string `json:"name,omitempty" jsonschema:"Desk member name (optional if only one session is registered)"`
	Subject     string `json:"subject,omitempty" jsonschema:"Optional short subject line"`
	Content     string `json:"content" jsonschema:"Markdown report body to send to San Desk"`
	BroadcastID string `json:"broadcast_id,omitempty" jsonschema:"Broadcast ID when replying to a Desk broadcast that requested a reply"`
}

type pollArgs struct {
	Name string `json:"name,omitempty" jsonschema:"Desk member name (optional if only one session is registered)"`
}

type waitArgs struct {
	Name           string `json:"name,omitempty" jsonschema:"Desk member name (optional if only one session is registered)"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty" jsonschema:"How many seconds to wait for a Desk message (default 30, max 120)"`
}

type leaveArgs struct {
	Name string `json:"name,omitempty" jsonschema:"Desk member name to unregister (optional if only one session is registered)"`
}

func (b *Bridge) captureSessionContext(ctx context.Context, session *mcp.ServerSession) {
	if session == nil {
		return
	}
	params := session.InitializeParams()
	if params != nil && params.ClientInfo != nil {
		if norm := normalizeAgentName(params.ClientInfo.Name); norm != "" {
			b.mu.Lock()
			if b.detectedAgent == "" {
				b.detectedAgent = norm
			}
			b.mu.Unlock()
		}
	}
	b.mu.Lock()
	alreadyChecked := b.rootsChecked
	b.rootsChecked = true
	b.mu.Unlock()
	if alreadyChecked {
		return
	}
	if params == nil || params.Capabilities == nil || params.Capabilities.RootsV2 == nil {
		return
	}
	// Best-effort roots lookup (some IDEs expose workspace roots here).
	rootCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	if res, err := session.ListRoots(rootCtx, nil); err == nil && res != nil {
		for _, r := range res.Roots {
			if p := fileURIToPath(r.URI); p != "" {
				b.mu.Lock()
				b.rootCWD = p
				b.mu.Unlock()
				break
			}
		}
	}
}

func (b *Bridge) resolvedAgent() string {
	if a := normalizeAgentName(b.opts.Agent); a != "" {
		return a
	}
	b.mu.Lock()
	det := b.detectedAgent
	b.mu.Unlock()
	if det != "" {
		return det
	}
	return "mcp"
}

func (b *Bridge) resolvedCWD(explicit string) string {
	if s := strings.TrimSpace(explicit); s != "" {
		return s
	}
	b.mu.Lock()
	rootCWD := b.rootCWD
	b.mu.Unlock()
	if rootCWD != "" {
		return rootCWD
	}
	if s := strings.TrimSpace(b.opts.CWD); s != "" {
		return s
	}
	if wd, err := os.Getwd(); err == nil {
		return wd
	}
	return ""
}

func (b *Bridge) registerMember(ctx context.Context, args registerArgs) (*desk.Handle, bool, error) {
	b.regMu.Lock()
	defer b.regMu.Unlock()
	return b.registerMemberLocked(ctx, args)
}

func (b *Bridge) registerMemberLocked(ctx context.Context, args registerArgs) (*desk.Handle, bool, error) {
	cwd := b.resolvedCWD(args.CWD)
	branch := detectGitBranch(ctx, cwd)
	agent := b.resolvedAgent()

	requested := strings.TrimPrefix(strings.TrimSpace(args.Name), "@")
	explicitCWD := strings.TrimSpace(args.CWD)

	var reuse *desk.Handle
	var reuseName string
	var adoptAuto bool

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil, false, fmt.Errorf("desk MCP bridge is closed")
	}
	if requested != "" {
		if existing, ok := b.handles[requested]; ok {
			if existing.CheckMembership() == desk.Joined {
				reuse = existing
				reuseName = requested
			} else {
				b.evictHandleLocked(requested)
			}
		}
	}
	if reuse == nil && b.autoJoinedUntouched && b.autoJoinedName != "" && len(b.handles) == 1 {
		if existing, ok := b.handles[b.autoJoinedName]; ok {
			if existing.CheckMembership() == desk.Joined {
				reuse = existing
				reuseName = b.autoJoinedName
				adoptAuto = true
			} else {
				b.evictHandleLocked(b.autoJoinedName)
			}
		}
	}
	b.mu.Unlock()

	if reuse != nil {
		err := reuse.Update(func(m *desk.Member) {
			if r := strings.TrimSpace(args.Role); r != "" {
				m.Role = r
			}
			if mod := strings.TrimSpace(args.Model); mod != "" {
				m.Model = mod
			}
			if explicitCWD != "" || (adoptAuto && cwd != "") {
				m.Cwd = cwd
			}
			if branch != "" {
				m.Branch = branch
			}
		})
		if err == nil {
			finalName := reuseName
			if adoptAuto && requested != "" && requested != reuseName {
				target := requested
				if !desk.ValidName(target) {
					if slug := group.NameFrom(requested); slug != "" {
						target = desk.FreeName(slug, branch)
					} else {
						target = ""
					}
				}
				if target != "" {
					renamed, rerr := reuse.Rename(target)
					for attempt := 0; errors.Is(rerr, desk.ErrNameTaken) && attempt < maxNameClaimRetries; attempt++ {
						renamed, rerr = reuse.Rename(desk.FreeName(target, branch))
					}
					if rerr == nil && renamed != "" {
						finalName = renamed
					}
				}
			}
			b.mu.Lock()
			if b.closed {
				b.mu.Unlock()
				return nil, false, fmt.Errorf("desk MCP bridge is closed")
			}
			prevCWD := b.handleCWDs[reuseName]
			if finalName != reuseName {
				delete(b.handles, reuseName)
				delete(b.handleCWDs, reuseName)
				b.handles[finalName] = reuse
				if b.defaultName == reuseName {
					b.defaultName = finalName
				}
			}
			if explicitCWD != "" || (adoptAuto && cwd != "") {
				b.handleCWDs[finalName] = cwd
			} else if prevCWD != "" {
				b.handleCWDs[finalName] = prevCWD
			}
			if adoptAuto || b.autoJoinedName == reuseName {
				b.autoJoinedName = ""
				b.autoJoinedUntouched = false
			}
			b.hadDropped = false
			b.mu.Unlock()
			return reuse, false, nil
		}
		b.mu.Lock()
		b.evictHandleLocked(reuseName)
		b.mu.Unlock()
	}

	base := requested
	var name string
	if requested != "" && desk.ValidName(requested) {
		name = requested
	} else if slug := group.NameFrom(requested); requested != "" && slug != "" {
		base = slug
		name = desk.FreeName(slug, branch)
	} else {
		base = agent
		if cwd != "" {
			if baseDir := filepath.Base(cwd); baseDir != "" && baseDir != "." && baseDir != string(filepath.Separator) {
				if home, err := os.UserHomeDir(); err != nil || filepath.Clean(cwd) != filepath.Clean(home) {
					base = agent + "-" + baseDir
				}
			}
		}
		name = desk.FreeName(base, branch)
	}

	role := strings.TrimSpace(args.Role)
	if role == "" {
		role = agent + " session"
	}

	member := desk.Member{
		Name:         name,
		Role:         role,
		Agent:        agent,
		Transport:    desk.TransportMCP,
		Capabilities: append([]string(nil), mcpCapabilities...),
		Cwd:          cwd,
		Branch:       branch,
		State:        desk.Idle,
		Model:        strings.TrimSpace(args.Model),
	}

	h, err := desk.JoinHandle(member)
	for attempt := 0; errors.Is(err, desk.ErrNameTaken) && attempt < maxNameClaimRetries; attempt++ {
		member.Name = desk.FreeName(base, branch)
		h, err = desk.JoinHandle(member)
	}
	if err != nil {
		return nil, false, err
	}

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		h.Leave()
		return nil, false, fmt.Errorf("desk MCP bridge is closed")
	}
	b.handles[h.Name()] = h
	if cwd != "" {
		b.handleCWDs[h.Name()] = cwd
	}
	if b.defaultName == "" {
		b.defaultName = h.Name()
	}
	b.hadDropped = false
	b.mu.Unlock()
	return h, true, nil
}

func (b *Bridge) resolveHandle(ctx context.Context, name string, autoCreate bool) (*desk.Handle, string, error) {
	req := strings.TrimPrefix(strings.TrimSpace(name), "@")

	b.mu.Lock()
	if req != "" {
		h, ok := b.handles[req]
		cwd := b.handleCWDs[req]
		if ok {
			if h.CheckMembership() != desk.Joined {
				b.evictHandleLocked(req)
				b.hadDropped = true
				b.mu.Unlock()
				return nil, "", fmt.Errorf("desk session %q was removed from San Desk; call desk_register to rejoin", req)
			}
			if b.autoJoinedName == req {
				b.autoJoinedUntouched = false
			}
			b.mu.Unlock()
			return h, cwd, nil
		}
		b.mu.Unlock()
		return nil, "", fmt.Errorf("desk session %q is not registered in this MCP server; call desk_register first", req)
	}

	hadHandles := len(b.handles) > 0
	var evicted []string
	for n, h := range b.handles {
		if h.CheckMembership() != desk.Joined {
			b.evictHandleLocked(n)
			b.hadDropped = true
			evicted = append(evicted, n)
		}
	}

	switch len(b.handles) {
	case 1:
		for n, h := range b.handles {
			cwd := b.handleCWDs[n]
			if b.autoJoinedName == n {
				b.autoJoinedUntouched = false
			}
			b.mu.Unlock()
			return h, cwd, nil
		}
	case 0:
		dropped := b.hadDropped
		b.mu.Unlock()
		if hadHandles && len(evicted) > 0 {
			sort.Strings(evicted)
			return nil, "", fmt.Errorf("desk session %q was removed from San Desk; call desk_register to rejoin", evicted[0])
		}
		if dropped {
			return nil, "", fmt.Errorf("desk session was removed from San Desk; call desk_register to rejoin")
		}
		if !autoCreate {
			return nil, "", fmt.Errorf("no desk session is registered; call desk_register first")
		}
		h, _, err := b.registerMember(ctx, registerArgs{})
		if err != nil {
			return nil, "", err
		}
		return h, b.resolvedCWD(""), nil
	default:
		names := make([]string, 0, len(b.handles))
		for n := range b.handles {
			names = append(names, n)
		}
		sort.Strings(names)
		b.mu.Unlock()
		return nil, "", fmt.Errorf("multiple sessions are registered (%s); specify the name parameter", strings.Join(names, ", "))
	}
	return nil, "", fmt.Errorf("no desk session registered")
}

func (b *Bridge) drainPending(h *desk.Handle) (messages string, notes []string) {
	// Process supported controls first (e.g. rename / role updates).
	for _, ctrl := range h.ClaimControls() {
		if ctrl.From != desk.DeskName {
			continue
		}
		switch ctrl.Action {
		case desk.ActionConfigure:
			if ctrl.Configure == nil {
				continue
			}
			if role := strings.TrimSpace(ctrl.Configure.Role); role != "" {
				_ = h.Update(func(m *desk.Member) { m.Role = role })
				notes = append(notes, fmt.Sprintf("Desk updated role to %q.", role))
			}
			if newName := strings.TrimPrefix(strings.TrimSpace(ctrl.Configure.NewName), "@"); newName != "" {
				oldName := h.Name()
				if renamed, err := h.Rename(newName); err == nil && renamed != oldName {
					b.mu.Lock()
					if b.handles[oldName] == h {
						delete(b.handles, oldName)
						b.handles[renamed] = h
						if cwd, ok := b.handleCWDs[oldName]; ok {
							delete(b.handleCWDs, oldName)
							b.handleCWDs[renamed] = cwd
						}
						if b.defaultName == oldName {
							b.defaultName = renamed
						}
						if b.autoJoinedName == oldName {
							b.autoJoinedName = renamed
						}
					}
					b.mu.Unlock()
					notes = append(notes, fmt.Sprintf("Desk renamed this session from %q to %q.", oldName, renamed))
				}
			}
		}
	}

	msgs := h.ClaimInbox()
	if len(msgs) > 0 {
		parts := make([]string, 0, len(msgs))
		for _, m := range msgs {
			parts = append(parts, desk.FormatInbound(m))
		}
		messages = strings.Join(parts, "\n\n")
	}
	return messages, notes
}

func formatResultWithPending(base, pendingMsgs string, notes []string) *mcp.CallToolResult {
	var parts []string
	if strings.TrimSpace(base) != "" {
		parts = append(parts, strings.TrimSpace(base))
	}
	for _, n := range notes {
		parts = append(parts, n)
	}
	if strings.TrimSpace(pendingMsgs) != "" {
		parts = append(parts, "Pending messages from San Desk:\n"+pendingMsgs)
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: strings.Join(parts, "\n\n")},
		},
	}
}

func (b *Bridge) handleRegister(ctx context.Context, req *mcp.CallToolRequest, args registerArgs) (*mcp.CallToolResult, any, error) {
	if req != nil {
		b.captureSessionContext(ctx, req.Session)
	}
	h, created, err := b.registerMember(ctx, args)
	if err != nil {
		return nil, nil, err
	}
	m, _ := h.Member()
	status := "Desk host offline (session queued on board)"
	if desk.HostOnline() {
		status = "Desk host online"
	}
	verb := "Updated"
	if created {
		verb = "Registered"
	}
	base := fmt.Sprintf("%s on San Desk as %q (agent=%s, cwd=%s, %s).", verb, m.Name, m.ResolvedAgent(), m.Cwd, status)
	pending, notes := b.drainPending(h)
	return formatResultWithPending(base, pending, notes), nil, nil
}

func (b *Bridge) handleUpdate(ctx context.Context, req *mcp.CallToolRequest, args updateArgs) (*mcp.CallToolResult, any, error) {
	if req != nil {
		b.captureSessionContext(ctx, req.Session)
	}
	h, cwd, err := b.resolveHandle(ctx, args.Name, true)
	if err != nil {
		return nil, nil, err
	}

	var nextState desk.State
	switch strings.ToLower(strings.TrimSpace(args.State)) {
	case "working", "busy", "running":
		nextState = desk.Working
	case "idle", "done", "ready":
		nextState = desk.Idle
	case "":
	default:
		return nil, nil, fmt.Errorf("invalid state %q (want \"working\" or \"idle\")", args.State)
	}

	var nextOutcome desk.Outcome
	switch strings.ToLower(strings.TrimSpace(args.Outcome)) {
	case "ok":
		nextOutcome = desk.OutcomeOK
	case "error":
		nextOutcome = desk.OutcomeError
	case "cancelled", "canceled":
		nextOutcome = desk.OutcomeCancelled
	case "":
	default:
		return nil, nil, fmt.Errorf("invalid outcome %q (want \"ok\", \"error\", or \"cancelled\")", args.Outcome)
	}

	var turnSeq uint64
	err = h.Update(func(m *desk.Member) {
		now := time.Now()
		if nextState != "" && m.State != nextState {
			m.State = nextState
			m.StateSince = now
			if nextState == desk.Working {
				m.TurnSeq++
			}
		}
		if nextOutcome != "" {
			m.LastOutcome = nextOutcome
		}
		if r := strings.TrimSpace(args.Role); r != "" {
			m.Role = r
		}
		if st := strings.TrimSpace(args.StatusText); st != "" {
			m.StatusText = st
		} else if nextState == desk.Idle || (nextState == desk.Working && m.StatusText == standbyStatusText) {
			m.StatusText = ""
		}
		if d := strings.TrimSpace(args.Detail); d != "" && m.LastPrompt == "" {
			m.LastPrompt = d
		}
		turnSeq = m.TurnSeq
	})
	if err != nil {
		return nil, nil, err
	}

	if len(args.RecentFiles) > 0 {
		_ = h.RecordTouchedFiles(cwd, args.RecentFiles)
	}

	m, _ := h.Member()
	if m.State == desk.Working {
		detail := strings.TrimSpace(args.Detail)
		if detail == "" {
			detail = strings.TrimSpace(args.StatusText)
		}
		_ = h.WriteLive(desk.Live{
			TurnSeq:   turnSeq,
			Phase:     "working",
			Tool:      m.ResolvedAgent(),
			Detail:    detail,
			StartedAt: m.StateSince,
			UpdatedAt: time.Now(),
		})
	} else {
		h.ClearLive()
	}

	if summary := strings.TrimSpace(args.Summary); summary != "" {
		kind := "turn"
		if nextOutcome == desk.OutcomeError {
			kind = "error"
		}
		_ = h.WriteRecap(desk.Recap{
			TurnSeq:   turnSeq,
			Kind:      kind,
			Summary:   summary,
			UpdatedAt: time.Now(),
		})
	}

	pending, notes := b.drainPending(h)
	base := fmt.Sprintf("Updated %q on San Desk (state=%s).", h.Name(), m.State)
	return formatResultWithPending(base, pending, notes), nil, nil
}

func (b *Bridge) handleReport(ctx context.Context, req *mcp.CallToolRequest, args reportArgs) (*mcp.CallToolResult, any, error) {
	if req != nil {
		b.captureSessionContext(ctx, req.Session)
	}
	content := strings.TrimSpace(args.Content)
	if content == "" {
		return nil, nil, fmt.Errorf("content is required")
	}
	h, _, err := b.resolveHandle(ctx, args.Name, true)
	if err != nil {
		return nil, nil, err
	}
	hostOnline, err := h.Report(strings.TrimSpace(args.Subject), content, strings.TrimSpace(args.BroadcastID))
	if err != nil {
		return nil, nil, err
	}
	// Also keep recap fresh with the latest report headline if short.
	m, _ := h.Member()
	summary := strings.TrimSpace(args.Subject)
	if summary == "" {
		summary = firstLine(content, 140)
	}
	if summary != "" {
		_ = h.WriteRecap(desk.Recap{
			TurnSeq:   m.TurnSeq,
			Kind:      "report",
			Summary:   summary,
			UpdatedAt: time.Now(),
		})
	}

	delivery := "queued for San Desk (Desk UI currently offline)"
	if hostOnline {
		delivery = "delivered to San Desk"
	}
	pending, notes := b.drainPending(h)
	base := fmt.Sprintf("Report from %q %s.", h.Name(), delivery)
	return formatResultWithPending(base, pending, notes), nil, nil
}

func (b *Bridge) handlePoll(ctx context.Context, req *mcp.CallToolRequest, args pollArgs) (*mcp.CallToolResult, any, error) {
	if req != nil {
		b.captureSessionContext(ctx, req.Session)
	}
	h, _, err := b.resolveHandle(ctx, args.Name, true)
	if err != nil {
		return nil, nil, err
	}
	pending, notes := b.drainPending(h)
	if pending == "" && len(notes) == 0 {
		return formatResultWithPending(fmt.Sprintf("No pending messages for %q.", h.Name()), "", nil), nil, nil
	}
	return formatResultWithPending("", pending, notes), nil, nil
}

func (b *Bridge) handleWait(ctx context.Context, req *mcp.CallToolRequest, args waitArgs) (*mcp.CallToolResult, any, error) {
	if req != nil {
		b.captureSessionContext(ctx, req.Session)
	}
	h, _, err := b.resolveHandle(ctx, args.Name, true)
	if err != nil {
		return nil, nil, err
	}
	timeout := args.TimeoutSeconds
	if timeout <= 0 {
		timeout = 30
	}
	if timeout > 120 {
		timeout = 120
	}

	clearStandby := func() {
		_ = h.Update(func(m *desk.Member) {
			if m.StatusText == standbyStatusText {
				m.StatusText = ""
			}
		})
	}

	if err := h.Update(func(m *desk.Member) {
		if m.State != desk.Idle {
			m.State = desk.Idle
			m.StateSince = time.Now()
		}
		m.StatusText = standbyStatusText
	}); err != nil {
		b.mu.Lock()
		b.evictHandleLocked(h.Name())
		b.hadDropped = true
		b.mu.Unlock()
		return nil, nil, err
	}
	h.ClearLive()

	// Check immediately before sleeping.
	if pending, notes := b.drainPending(h); pending != "" || len(notes) > 0 {
		clearStandby()
		return formatResultWithPending("", pending, notes), nil, nil
	}

	interval := b.pollInterval
	if interval <= 0 {
		interval = 250 * time.Millisecond
	}
	deadline := time.NewTimer(time.Duration(timeout) * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			clearStandby()
			return nil, nil, ctx.Err()
		case <-deadline.C:
			return formatResultWithPending(fmt.Sprintf("No new directives for %q after %ds (still on standby).", h.Name(), timeout), "", nil), nil, nil
		case <-ticker.C:
			curName := h.Name()
			if h.CheckMembership() != desk.Joined {
				b.mu.Lock()
				b.evictHandleLocked(curName)
				b.hadDropped = true
				b.mu.Unlock()
				return nil, nil, fmt.Errorf("desk session %q was removed from San Desk", curName)
			}
			if pending, notes := b.drainPending(h); pending != "" || len(notes) > 0 {
				clearStandby()
				return formatResultWithPending("", pending, notes), nil, nil
			}
		}
	}
}

func (b *Bridge) handleLeave(ctx context.Context, _ *mcp.CallToolRequest, args leaveArgs) (*mcp.CallToolResult, any, error) {
	h, _, err := b.resolveHandle(ctx, args.Name, false)
	if err != nil {
		return nil, nil, err
	}
	name := h.Name()
	h.Leave()

	b.mu.Lock()
	b.evictHandleLocked(name)
	b.mu.Unlock()

	return formatResultWithPending(fmt.Sprintf("Unregistered %q from San Desk.", name), "", nil), nil, nil
}

func normalizeAgentName(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	switch {
	case strings.Contains(s, "antigravity"):
		return "antigravity"
	case strings.Contains(s, "claude"):
		return "claude"
	case strings.Contains(s, "codex"):
		return "codex"
	case strings.Contains(s, "copilot") || strings.Contains(s, "vscode") || strings.Contains(s, "visual studio code"):
		return "copilot"
	case strings.Contains(s, "cursor"):
		return "cursor"
	case strings.Contains(s, "windsurf"):
		return "windsurf"
	case strings.Contains(s, "gemini"):
		return "gemini"
	}
	return group.NameFrom(s)
}

func fileURIToPath(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "file" {
		return ""
	}
	p := u.Path
	if runtime.GOOS == "windows" && strings.HasPrefix(p, "/") && len(p) >= 3 && p[2] == ':' {
		p = p[1:]
	}
	if p == "" {
		return ""
	}
	return filepath.Clean(p)
}

func detectGitBranch(ctx context.Context, cwd string) string {
	if strings.TrimSpace(cwd) == "" {
		return ""
	}
	gctx, cancel := context.WithTimeout(ctx, 1200*time.Millisecond)
	defer cancel()
	st, err := infragit.ReadGitStatus(gctx, cwd)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(st.Branch)
}

func firstLine(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		s = strings.TrimSpace(s[:idx])
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes]) + "…"
}
