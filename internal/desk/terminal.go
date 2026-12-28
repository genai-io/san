package desk

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

var DefaultTerminalAgents = []string{
	"claude",
	"codex",
	"agy",
	"opencode",
	"pi",
	"aider",
	"gemini",
}

var terminalCapabilities = []string{
	CapCapture,
	CapSend,
	CapAbort,
	CapFocus,
	CapRename,
	CapGroup,
}

type TerminalScope string

const (
	TerminalScopeAll     TerminalScope = "all"
	TerminalScopeCurrent TerminalScope = "current"
)

type TerminalPane struct {
	Backend       string
	SessionID     string
	SessionLabel  string
	WindowID      string
	PaneID        string
	Label         string
	Title         string
	PID           int
	AncestorPIDs  []int
	ProcessName   string
	InvokedPath   string
	Argv0         string
	CandidateCmds []string
	ProgramApp    string
	CWD           string
	State         State
	Outcome       Outcome
	StatusText    string
	Alive         bool
}

func (p TerminalPane) Key() string {
	return p.Backend + ":" + p.PaneID
}

func (p TerminalPane) Ref() *TerminalRef {
	return &TerminalRef{
		Backend:      p.Backend,
		SessionID:    p.SessionID,
		SessionLabel: p.SessionLabel,
		WindowID:     p.WindowID,
		PaneID:       p.PaneID,
		Label:        p.Label,
	}
}

type TerminalEvent struct {
	Backend   string
	SessionID string
	PaneID    string
	Kind      string
	State     State
	Outcome   Outcome
	Message   string
	At        time.Time
}

type TerminalBackend interface {
	Name() string
	Available(ctx context.Context) bool
	ListPanes(ctx context.Context, scope TerminalScope) ([]TerminalPane, error)
	Capture(ctx context.Context, paneID string, maxLines, maxBytes int) (string, error)
	SendText(ctx context.Context, paneID, text string) error
	SendInterrupt(ctx context.Context, paneID string) error
	Focus(ctx context.Context, sessionID, paneID string) error
	WatchEvents(ctx context.Context, scope TerminalScope, onEvent func(TerminalEvent)) error
}

func defaultTerminalBackends() []TerminalBackend {
	return []TerminalBackend{
		NewRexBackend(),
		NewTmuxBackend(),
	}
}

// DiscoverTerminalBackends probes all built-in terminal backends concurrently
// and returns every backend that is installed and reachable, preserving
// priority order (e.g. rex before tmux).
func DiscoverTerminalBackends(ctx context.Context) []TerminalBackend {
	candidates := defaultTerminalBackends()
	ok := make([]bool, len(candidates))
	var wg sync.WaitGroup
	for i, b := range candidates {
		wg.Add(1)
		go func(idx int, backend TerminalBackend) {
			defer wg.Done()
			ok[idx] = backend.Available(ctx)
		}(i, b)
	}
	wg.Wait()
	var avail []TerminalBackend
	for i, b := range candidates {
		if ok[i] {
			avail = append(avail, b)
		}
	}
	return avail
}

type TerminalCoordinatorConfig struct {
	Scope               TerminalScope
	Agents              []string
	Now                 func() time.Time
	EventPollInterval   time.Duration
	ScreenProbeInterval time.Duration
}

type terminalPaneOverride struct {
	Name  string
	Role  string
	Group string
}

type terminalPaneMeta struct {
	AssignedName string
	JoinedAt     time.Time
	State        State
	StateSince   time.Time
	Outcome      Outcome
	LastEventMsg string
	LastEventAt  time.Time
}

type TerminalPaneCandidate struct {
	Pane       TerminalPane
	Agent      string
	Attached   bool
	AutoAgent  bool
	NativeName string
	MemberName string
}

// TerminalCoordinator reconciles panes reported by one or more TerminalBackends
// against native Desk members, deduplicating native san processes by PID,
// enriching native members with TerminalRef for focus jump, and projecting
// discovered or manually attached panes as virtual Desk members.
type TerminalCoordinator struct {
	backends            []TerminalBackend
	byBackend           map[string]TerminalBackend
	scope               TerminalScope
	agents              map[string]bool
	nowFn               func() time.Time
	eventPollInterval   time.Duration
	screenProbeInterval time.Duration

	mu                  sync.Mutex
	panes               map[string]TerminalPane
	meta                map[string]*terminalPaneMeta
	overrides           map[string]terminalPaneOverride
	attached            map[string]bool
	hidden              map[string]bool
	byName              map[string]string
	lastPanesByBackend  map[string][]TerminalPane
	consecutiveSyncErrs map[string]int
	watching            map[string]bool
	dirty               map[string]bool
	lastListAt          map[string]time.Time
	lastProbeAt         map[string]time.Time
	probedState         map[string]probedPaneState
}

func NewTerminalCoordinator(backend TerminalBackend, cfg TerminalCoordinatorConfig) *TerminalCoordinator {
	if backend == nil {
		return NewMultiTerminalCoordinator(nil, cfg)
	}
	return NewMultiTerminalCoordinator([]TerminalBackend{backend}, cfg)
}

func NewMultiTerminalCoordinator(backends []TerminalBackend, cfg TerminalCoordinatorConfig) *TerminalCoordinator {
	scope := cfg.Scope
	if scope != TerminalScopeCurrent {
		scope = TerminalScopeAll
	}
	agents := make(map[string]bool, len(DefaultTerminalAgents)+len(cfg.Agents))
	for _, a := range DefaultTerminalAgents {
		if norm := normalizeProcessToken(a); norm != "" {
			agents[norm] = true
		}
	}
	for _, a := range cfg.Agents {
		if norm := normalizeProcessToken(a); norm != "" {
			agents[norm] = true
		}
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	clean := make([]TerminalBackend, 0, len(backends))
	byBackend := make(map[string]TerminalBackend, len(backends))
	for _, b := range backends {
		if b == nil || b.Name() == "" {
			continue
		}
		if _, dup := byBackend[b.Name()]; dup {
			continue
		}
		clean = append(clean, b)
		byBackend[b.Name()] = b
	}
	eventPollInterval := cfg.EventPollInterval
	if eventPollInterval <= 0 {
		eventPollInterval = defaultEventPollInterval
	}
	screenProbeInterval := cfg.ScreenProbeInterval
	if screenProbeInterval <= 0 {
		screenProbeInterval = defaultScreenProbeInterval
	}
	return &TerminalCoordinator{
		backends:            clean,
		byBackend:           byBackend,
		scope:               scope,
		agents:              agents,
		nowFn:               nowFn,
		eventPollInterval:   eventPollInterval,
		screenProbeInterval: screenProbeInterval,
		panes:               map[string]TerminalPane{},
		meta:                map[string]*terminalPaneMeta{},
		overrides:           map[string]terminalPaneOverride{},
		attached:            map[string]bool{},
		hidden:              map[string]bool{},
		byName:              map[string]string{},
		lastPanesByBackend:  map[string][]TerminalPane{},
		consecutiveSyncErrs: map[string]int{},
		watching:            map[string]bool{},
		dirty:               map[string]bool{},
		lastListAt:          map[string]time.Time{},
		lastProbeAt:         map[string]time.Time{},
		probedState:         map[string]probedPaneState{},
	}
}

func (c *TerminalCoordinator) BackendName() string {
	if c == nil || len(c.backends) == 0 {
		return ""
	}
	names := make([]string, len(c.backends))
	for i, b := range c.backends {
		names[i] = b.Name()
	}
	return strings.Join(names, ", ")
}

func (c *TerminalCoordinator) setWatching(backend string, active bool) {
	if c == nil || backend == "" {
		return
	}
	c.mu.Lock()
	if active {
		c.watching[backend] = true
	} else {
		delete(c.watching, backend)
	}
	c.mu.Unlock()
}

func (c *TerminalCoordinator) markDirtyLocked(backend string) {
	if backend != "" {
		c.dirty[backend] = true
		return
	}
	for _, b := range c.backends {
		c.dirty[b.Name()] = true
	}
}

func (c *TerminalCoordinator) WatchEvents(ctx context.Context, onNotify func(TerminalEvent)) error {
	if c == nil || len(c.backends) == 0 {
		return nil
	}
	runOne := func(backend TerminalBackend) error {
		if isEventStreaming(backend) {
			c.setWatching(backend.Name(), true)
			defer c.setWatching(backend.Name(), false)
		}
		return backend.WatchEvents(ctx, c.scope, func(ev TerminalEvent) {
			if ev.Backend == "" {
				ev.Backend = backend.Name()
			}
			c.recordEvent(ev)
			if onNotify != nil {
				onNotify(ev)
			}
		})
	}
	if len(c.backends) == 1 {
		return runOne(c.backends[0])
	}
	var wg sync.WaitGroup
	for _, b := range c.backends {
		wg.Add(1)
		go func(backend TerminalBackend) {
			defer wg.Done()
			backoff := 500 * time.Millisecond
			for {
				err := runOne(backend)
				if ctx.Err() != nil {
					return
				}
				if err == nil {
					backoff = 500 * time.Millisecond
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(backoff):
				}
				if backoff < 10*time.Second {
					backoff *= 2
				}
			}
		}(b)
	}
	wg.Wait()
	return ctx.Err()
}

func (c *TerminalCoordinator) IsKnownAgent(agent string) bool {
	if c == nil {
		return false
	}
	tok := normalizeProcessToken(agent)
	return tok != "" && c.agents[tok]
}

func (c *TerminalCoordinator) recordEvent(ev TerminalEvent) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.markDirtyLocked(ev.Backend)
	if ev.PaneID == "" {
		return
	}
	key := ev.Backend + ":" + ev.PaneID
	now := ev.At
	if now.IsZero() {
		now = c.nowFn()
	}
	m := c.meta[key]
	if m == nil {
		m = &terminalPaneMeta{JoinedAt: now, StateSince: now}
		c.meta[key] = m
	}
	m.LastEventAt = now
	if ev.Kind == "program_status_removed" {
		m.State = ""
		m.Outcome = ""
		m.LastEventMsg = ""
		m.StateSince = now
		return
	}
	if ev.State != "" && ev.State != m.State {
		m.State = ev.State
		m.StateSince = now
		if ev.State == Working {
			m.Outcome = ""
			if strings.TrimSpace(ev.Message) == "" {
				m.LastEventMsg = ""
			}
		}
	}
	if ev.Outcome != "" {
		m.Outcome = ev.Outcome
	}
	if msg := strings.TrimSpace(ev.Message); msg != "" {
		m.LastEventMsg = msg
	}
}

func (c *TerminalCoordinator) MatchAgent(p TerminalPane) (string, bool) {
	if c == nil {
		return "", false
	}
	for _, raw := range []string{p.ProgramApp, p.ProcessName, baseProcessToken(p.InvokedPath), baseProcessToken(p.Argv0)} {
		if tok := normalizeProcessToken(raw); tok != "" && c.agents[tok] {
			return tok, true
		}
	}
	for _, raw := range p.CandidateCmds {
		if tok := baseProcessToken(raw); tok != "" && c.agents[tok] {
			return tok, true
		}
	}
	proc := normalizeProcessToken(p.ProcessName)
	if isScriptRuntime(proc) {
		for _, field := range strings.FieldsFunc(strings.ToLower(p.Title), func(r rune) bool {
			return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' && r != '_'
		}) {
			if c.agents[field] {
				return field, true
			}
		}
	}
	return "", false
}

func normalizeProcessToken(raw string) string {
	s := strings.TrimSpace(strings.ToLower(raw))
	s = strings.TrimPrefix(s, "-")
	s = strings.TrimSuffix(s, ".exe")
	return s
}

func baseProcessToken(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	return normalizeProcessToken(filepath.Base(s))
}

func isScriptRuntime(proc string) bool {
	switch proc {
	case "node", "bun", "deno", "python", "python3", "ruby":
		return true
	default:
		return false
	}
}

const maxTransientSyncErrors = 3

func (c *TerminalCoordinator) defaultBackendName() string {
	if c != nil && len(c.backends) > 0 {
		return c.backends[0].Name()
	}
	return ""
}

func (c *TerminalCoordinator) Sync(ctx context.Context, native []Member) ([]Member, error) {
	if c == nil || len(c.backends) == 0 {
		return native, nil
	}
	type backendRes struct {
		name   string
		panes  []TerminalPane
		err    error
		cached bool
	}
	now := c.nowFn()
	results := make([]backendRes, len(c.backends))
	var wg sync.WaitGroup
	c.mu.Lock()
	for i, b := range c.backends {
		name := b.Name()
		if isEventStreaming(b) && c.watching[name] && !c.dirty[name] &&
			c.consecutiveSyncErrs[name] == 0 && !c.lastListAt[name].IsZero() &&
			now.Sub(c.lastListAt[name]) < c.eventPollInterval {
			results[i] = backendRes{
				name:   name,
				panes:  slices.Clone(c.lastPanesByBackend[name]),
				cached: true,
			}
			continue
		}
		delete(c.dirty, name)
		wg.Add(1)
		go func(idx int, backend TerminalBackend) {
			defer wg.Done()
			panes, err := backend.ListPanes(ctx, c.scope)
			for j := range panes {
				if panes[j].Backend == "" {
					panes[j].Backend = backend.Name()
				}
			}
			results[idx] = backendRes{name: backend.Name(), panes: panes, err: err}
		}(i, b)
	}
	c.mu.Unlock()
	wg.Wait()

	var firstErr error
	var combined []TerminalPane
	doneAt := c.nowFn()
	c.mu.Lock()
	for _, r := range results {
		if r.cached {
			combined = append(combined, r.panes...)
			continue
		}
		if r.err == nil {
			c.consecutiveSyncErrs[r.name] = 0
			c.lastPanesByBackend[r.name] = r.panes
			c.lastListAt[r.name] = doneAt
			combined = append(combined, r.panes...)
			continue
		}
		if firstErr == nil {
			firstErr = r.err
		}
		c.consecutiveSyncErrs[r.name]++
		if c.consecutiveSyncErrs[r.name] < maxTransientSyncErrors {
			if prev := c.lastPanesByBackend[r.name]; len(prev) > 0 {
				combined = append(combined, prev...)
			} else {
				for _, p := range c.panes {
					if p.Backend == r.name {
						combined = append(combined, p)
					}
				}
			}
		} else {
			delete(c.lastPanesByBackend, r.name)
			delete(c.lastListAt, r.name)
		}
	}
	c.mu.Unlock()
	c.probeNonStreamingPanes(ctx, native, combined)
	return c.Reconcile(native, combined), firstErr
}

// Reconcile merges a fresh pane listing with native Desk members without
// performing I/O. Native members matching a pane PID are enriched with
// TerminalRef and never duplicated.
func (c *TerminalCoordinator) Reconcile(native []Member, panes []TerminalPane) []Member {
	out := make([]Member, len(native))
	copy(out, native)
	if c == nil {
		return out
	}

	now := c.nowFn()
	nativeByPID := make(map[int]int, len(out))
	taken := map[string]bool{DeskName: true}
	for i := range out {
		taken[out[i].Name] = true
		if out[i].Online() && out[i].PID > 0 {
			nativeByPID[out[i].PID] = i
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	liveKeys := make(map[string]bool, len(panes))
	newPanes := make(map[string]TerminalPane, len(panes))
	for _, p := range panes {
		if p.PaneID == "" {
			continue
		}
		if p.Backend == "" {
			p.Backend = c.defaultBackendName()
		}
		key := p.Key()
		liveKeys[key] = true
		newPanes[key] = p
	}
	c.panes = newPanes

	// Prune state maps independently so unmaterialized keys cannot leak.
	for k := range c.meta {
		if !liveKeys[k] {
			delete(c.meta, k)
		}
	}
	for k := range c.attached {
		if !liveKeys[k] {
			delete(c.attached, k)
		}
	}
	for k := range c.hidden {
		if !liveKeys[k] {
			delete(c.hidden, k)
		}
	}
	for k := range c.overrides {
		if !liveKeys[k] {
			delete(c.overrides, k)
		}
	}
	for k := range c.lastProbeAt {
		if !liveKeys[k] {
			delete(c.lastProbeAt, k)
		}
	}
	for k := range c.probedState {
		if !liveKeys[k] {
			delete(c.probedState, k)
		}
	}

	sortedPanes := slices.Clone(panes)
	sort.Slice(sortedPanes, func(i, j int) bool {
		if sortedPanes[i].Backend != sortedPanes[j].Backend {
			return sortedPanes[i].Backend < sortedPanes[j].Backend
		}
		if sortedPanes[i].SessionLabel != sortedPanes[j].SessionLabel {
			return sortedPanes[i].SessionLabel < sortedPanes[j].SessionLabel
		}
		return sortedPanes[i].PaneID < sortedPanes[j].PaneID
	})

	// Pre-reserve surviving materialized panes' names (explicit overrides first,
	// then prior assigned names) so newly opened panes with earlier sort keys
	// cannot steal them, while detached or exited-to-shell panes release theirs.
	reserved := map[string]string{}
	for _, p := range sortedPanes {
		if p.Backend == "" {
			p.Backend = c.defaultBackendName()
		}
		if _, ok := c.materializedAgentLocked(p, nativeByPID); !ok {
			continue
		}
		key := p.Key()
		if ovName := c.overrides[key].Name; ovName != "" && ValidName(ovName) && !taken[ovName] {
			reserved[key] = ovName
			taken[ovName] = true
		}
	}
	for _, p := range sortedPanes {
		if p.Backend == "" {
			p.Backend = c.defaultBackendName()
		}
		if _, ok := c.materializedAgentLocked(p, nativeByPID); !ok {
			continue
		}
		key := p.Key()
		if reserved[key] != "" {
			continue
		}
		if m := c.meta[key]; m != nil && m.AssignedName != "" && ValidName(m.AssignedName) && !taken[m.AssignedName] {
			reserved[key] = m.AssignedName
			taken[m.AssignedName] = true
		}
	}

	newByName := map[string]string{}
	var virtual []Member
	for _, p := range sortedPanes {
		if p.PaneID == "" {
			continue
		}
		if p.Backend == "" {
			p.Backend = c.defaultBackendName()
		}
		if idx, matched := matchNativeByPID(p, nativeByPID); matched {
			if out[idx].Terminal == nil {
				out[idx].Terminal = p.Ref()
			}
			continue
		}
		agent, ok := c.materializedAgentLocked(p, nativeByPID)
		if !ok {
			continue
		}
		key := p.Key()

		meta := c.meta[key]
		if meta == nil {
			meta = &terminalPaneMeta{JoinedAt: now, StateSince: now}
			c.meta[key] = meta
		}
		state := p.State
		if state == "" {
			if meta.State != "" && !meta.LastEventAt.IsZero() && now.Sub(meta.LastEventAt) < 2*time.Minute {
				state = meta.State
			} else {
				state = Idle
			}
		}
		if meta.State != state {
			meta.State = state
			meta.StateSince = now
		}
		var outcome Outcome
		switch {
		case state == Working:
			meta.Outcome = ""
		case p.Outcome != "":
			outcome = p.Outcome
			meta.Outcome = p.Outcome
		case p.State != "":
			meta.Outcome = ""
		case !meta.LastEventAt.IsZero() && now.Sub(meta.LastEventAt) < 2*time.Minute:
			outcome = meta.Outcome
		default:
			meta.Outcome = ""
		}

		ov := c.overrides[key]
		name := reserved[key]
		if name == "" {
			base := terminalMemberBaseName(agent, p)
			name = allocateUniqueName(base, taken)
			taken[name] = true
		}
		meta.AssignedName = name
		newByName[name] = key

		role := strings.TrimSpace(ov.Role)
		if role == "" {
			role = firstNonEmpty(strings.TrimSpace(p.Title), strings.TrimSpace(p.SessionLabel), agent+" pane")
		}
		statusText := strings.TrimSpace(p.StatusText)
		if statusText == "" && meta.LastEventMsg != "" && !meta.LastEventAt.IsZero() && now.Sub(meta.LastEventAt) < 2*time.Minute {
			statusText = meta.LastEventMsg
		}
		repoRoot := ""
		if p.CWD != "" {
			repoRoot = ResolveRepoRoot(p.CWD)
		}

		virtual = append(virtual, Member{
			Name:          name,
			Role:          role,
			Agent:         agent,
			Transport:     TransportTerminal,
			Capabilities:  slices.Clone(terminalCapabilities),
			Terminal:      p.Ref(),
			TerminalAlive: p.Alive,
			SessionID:     "term:" + key,
			PID:           p.PID,
			Cwd:           homeRelative(p.CWD),
			RepoRoot:      repoRoot,
			State:         state,
			JoinedAt:      meta.JoinedAt,
			StateSince:    meta.StateSince,
			LastOutcome:   outcome,
			StatusText:    statusText,
			Group:         strings.TrimSpace(ov.Group),
		})
	}
	c.byName = newByName
	return append(out, virtual...)
}

func (c *TerminalCoordinator) materializedAgentLocked(p TerminalPane, nativeByPID map[int]int) (string, bool) {
	if p.PaneID == "" {
		return "", false
	}
	if _, matched := matchNativeByPID(p, nativeByPID); matched {
		return "", false
	}
	key := p.Key()
	if normalizeProcessToken(p.ProcessName) == "san" || baseProcessToken(p.InvokedPath) == "san" {
		if !c.attached[key] {
			return "", false
		}
	}
	if c.hidden[key] && !c.attached[key] {
		return "", false
	}
	agent, isAgent := c.MatchAgent(p)
	if !isAgent && !c.attached[key] {
		return "", false
	}
	if agent == "" {
		agent = firstNonEmpty(normalizeProcessToken(p.ProcessName), baseProcessToken(p.InvokedPath), p.Label, "shell")
	}
	return agent, true
}

func matchNativeByPID(p TerminalPane, nativeByPID map[int]int) (int, bool) {
	if p.PID > 0 {
		if idx, ok := nativeByPID[p.PID]; ok {
			return idx, true
		}
	}
	for _, apid := range p.AncestorPIDs {
		if idx, ok := nativeByPID[apid]; ok {
			return idx, true
		}
	}
	return 0, false
}

func terminalMemberBaseName(agent string, p TerminalPane) string {
	dirSlug := ""
	if p.CWD != "" {
		base := filepath.Base(filepath.Clean(p.CWD))
		if base != "" && base != "." && base != string(filepath.Separator) {
			dirSlug = NameFrom(base)
		}
	}
	if dirSlug == "" && p.SessionLabel != "" {
		dirSlug = NameFrom(p.SessionLabel)
	}
	if dirSlug != "" && dirSlug != agent {
		if candidate := NameFrom(agent + "-" + dirSlug); candidate != "" {
			return candidate
		}
	}
	if candidate := NameFrom(agent); candidate != "" {
		return candidate
	}
	return "pane"
}

func allocateUniqueName(base string, taken map[string]bool) string {
	if ValidName(base) && !taken[base] {
		return base
	}
	for i := 2; ; i++ {
		candidate := fmt.Sprintf("%s-%d", base, i)
		if ValidName(candidate) && !taken[candidate] {
			return candidate
		}
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func (c *TerminalCoordinator) Candidates(ctx context.Context, native []Member) ([]TerminalPaneCandidate, error) {
	if c == nil || len(c.backends) == 0 {
		return nil, fmt.Errorf("no terminal backend available")
	}
	type backendRes struct {
		panes []TerminalPane
		err   error
	}
	results := make([]backendRes, len(c.backends))
	var wg sync.WaitGroup
	for i, b := range c.backends {
		wg.Add(1)
		go func(idx int, backend TerminalBackend) {
			defer wg.Done()
			list, err := backend.ListPanes(ctx, c.scope)
			for j := range list {
				if list[j].Backend == "" {
					list[j].Backend = backend.Name()
				}
			}
			results[idx] = backendRes{panes: list, err: err}
		}(i, b)
	}
	wg.Wait()

	var (
		panes    []TerminalPane
		firstErr error
	)
	for _, r := range results {
		if r.err != nil {
			if firstErr == nil {
				firstErr = r.err
			}
			continue
		}
		panes = append(panes, r.panes...)
	}
	if len(panes) == 0 && firstErr != nil {
		return nil, firstErr
	}
	nativeByPID := make(map[int]string, len(native))
	for _, m := range native {
		if m.Online() && m.PID > 0 {
			nativeByPID[m.PID] = m.Name
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	for _, p := range panes {
		if p.PaneID != "" {
			c.panes[p.Key()] = p
		}
	}
	nameByKey := make(map[string]string, len(c.byName))
	for name, key := range c.byName {
		nameByKey[key] = name
	}

	out := make([]TerminalPaneCandidate, 0, len(panes))
	for _, p := range panes {
		if p.PaneID == "" {
			continue
		}
		key := p.Key()
		agent, autoAgent := c.MatchAgent(p)
		if agent == "" {
			agent = firstNonEmpty(normalizeProcessToken(p.ProcessName), baseProcessToken(p.InvokedPath), p.Label, "shell")
		}
		nativeName := ""
		if p.PID > 0 && nativeByPID[p.PID] != "" {
			nativeName = nativeByPID[p.PID]
		} else {
			for _, apid := range p.AncestorPIDs {
				if nativeByPID[apid] != "" {
					nativeName = nativeByPID[apid]
					break
				}
			}
		}
		out = append(out, TerminalPaneCandidate{
			Pane:       p,
			Agent:      agent,
			Attached:   c.attached[key],
			AutoAgent:  autoAgent && !c.hidden[key],
			NativeName: nativeName,
			MemberName: nameByKey[key],
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Pane.Backend != out[j].Pane.Backend {
			return out[i].Pane.Backend < out[j].Pane.Backend
		}
		if out[i].Pane.SessionLabel != out[j].Pane.SessionLabel {
			return out[i].Pane.SessionLabel < out[j].Pane.SessionLabel
		}
		return out[i].Pane.PaneID < out[j].Pane.PaneID
	})
	return out, nil
}

func (c *TerminalCoordinator) Attach(paneID string) error {
	if c == nil || len(c.backends) == 0 {
		return fmt.Errorf("no terminal backend available")
	}
	paneID = strings.TrimSpace(paneID)
	if paneID == "" {
		return fmt.Errorf("pane ID is required")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	key := ""
	if _, ok := c.panes[paneID]; ok {
		key = paneID
	} else {
		var matches []string
		for k, p := range c.panes {
			if p.PaneID == paneID {
				matches = append(matches, k)
			}
		}
		if len(matches) == 1 {
			key = matches[0]
		} else if len(matches) > 1 {
			return fmt.Errorf("ambiguous pane ID %q across backends; pass <backend>:%s", paneID, paneID)
		} else if len(c.panes) > 0 {
			return fmt.Errorf("terminal pane %q not found", paneID)
		} else if prefix, rest, ok := strings.Cut(paneID, ":"); ok && rest != "" && c.byBackend[prefix] != nil {
			key = paneID
		} else {
			def := c.defaultBackendName()
			key = def + ":" + paneID
		}
	}
	c.attached[key] = true
	delete(c.hidden, key)
	if backend, _, ok := strings.Cut(key, ":"); ok {
		c.markDirtyLocked(backend)
	}
	return nil
}

func (c *TerminalCoordinator) Detach(memberName string) error {
	if c == nil {
		return fmt.Errorf("no terminal backend available")
	}
	clean := strings.TrimPrefix(strings.TrimSpace(memberName), "@")
	c.mu.Lock()
	defer c.mu.Unlock()
	key, ok := c.byName[clean]
	if !ok {
		return fmt.Errorf("terminal session %q not found", clean)
	}
	delete(c.attached, key)
	c.hidden[key] = true
	delete(c.byName, clean)
	if backend, _, ok := strings.Cut(key, ":"); ok {
		c.markDirtyLocked(backend)
	}
	return nil
}

func (c *TerminalCoordinator) Configure(memberName string, patch ConfigurePatch) error {
	if c == nil {
		return fmt.Errorf("no terminal backend available")
	}
	clean := strings.TrimPrefix(strings.TrimSpace(memberName), "@")
	patch.NewName = strings.TrimPrefix(strings.TrimSpace(patch.NewName), "@")
	patch.Role = strings.TrimSpace(patch.Role)
	patch.Group = strings.TrimSpace(patch.Group)
	patch.Mode = strings.TrimSpace(patch.Mode)
	patch.Model = strings.TrimSpace(patch.Model)
	patch.Thinking = strings.TrimSpace(patch.Thinking)

	c.mu.Lock()
	defer c.mu.Unlock()
	key, ok := c.byName[clean]
	if !ok {
		return fmt.Errorf("terminal session %q not found", clean)
	}
	p := c.panes[key]
	backendName := firstNonEmpty(p.Backend, c.defaultBackendName())
	agent := firstNonEmpty(normalizeProcessToken(p.ProcessName), backendName)
	if patch.Mode != "" || patch.Model != "" || patch.Thinking != "" {
		return fmt.Errorf("%q (%s via %s) does not support remote mode/model/thinking changes", clean, agent, backendName)
	}
	if patch.NewName != "" && !ValidName(patch.NewName) {
		return fmt.Errorf("invalid desk member name %q", patch.NewName)
	}
	if patch.Group != "" && patch.Group != "-" && !strings.EqualFold(patch.Group, "none") && !ValidName(patch.Group) {
		return fmt.Errorf("invalid group tag %q", patch.Group)
	}
	if patch.NewName != "" && !strings.EqualFold(patch.NewName, clean) {
		for existing := range c.byName {
			if strings.EqualFold(existing, patch.NewName) {
				return fmt.Errorf("%q is already taken on desk", patch.NewName)
			}
		}
	}
	ov := c.overrides[key]
	if patch.NewName != "" && patch.NewName != clean {
		ov.Name = patch.NewName
		delete(c.byName, clean)
		c.byName[patch.NewName] = key
		if m := c.meta[key]; m != nil {
			m.AssignedName = patch.NewName
		}
	}
	if patch.Role != "" {
		ov.Role = patch.Role
	}
	if patch.Group != "" {
		if patch.Group == "-" || strings.EqualFold(patch.Group, "none") {
			ov.Group = ""
		} else {
			ov.Group = patch.Group
		}
	}
	c.overrides[key] = ov
	return nil
}

func (c *TerminalCoordinator) backendFor(m Member) (TerminalBackend, error) {
	if c == nil || m.Terminal == nil {
		return nil, fmt.Errorf("terminal backend unavailable for %q", m.Name)
	}
	if b, ok := c.byBackend[m.Terminal.Backend]; ok && b != nil {
		return b, nil
	}
	if len(c.backends) == 1 {
		return c.backends[0], nil
	}
	return nil, fmt.Errorf("terminal backend %q unavailable for %q", m.Terminal.Backend, m.Name)
}

func (c *TerminalCoordinator) Capture(ctx context.Context, m Member, maxLines, maxBytes int) (string, error) {
	b, err := c.backendFor(m)
	if err != nil {
		return "", err
	}
	return b.Capture(ctx, m.Terminal.PaneID, maxLines, maxBytes)
}

func (c *TerminalCoordinator) SendText(ctx context.Context, m Member, text string) error {
	if !m.Supports(CapSend) {
		return fmt.Errorf("%q does not support terminal input", m.Name)
	}
	b, err := c.backendFor(m)
	if err != nil {
		return err
	}
	if err := b.SendText(ctx, m.Terminal.PaneID, text); err != nil {
		return err
	}
	c.invalidatePaneFreshness(b.Name(), m.Terminal.PaneID)
	return nil
}

func (c *TerminalCoordinator) SendInterrupt(ctx context.Context, m Member) error {
	if !m.Supports(CapAbort) {
		return fmt.Errorf("%q does not support remote interrupt", m.Name)
	}
	b, err := c.backendFor(m)
	if err != nil {
		return err
	}
	if err := b.SendInterrupt(ctx, m.Terminal.PaneID); err != nil {
		return err
	}
	c.invalidatePaneFreshness(b.Name(), m.Terminal.PaneID)
	return nil
}

func (c *TerminalCoordinator) invalidatePaneFreshness(backend, paneID string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.markDirtyLocked(backend)
	delete(c.lastProbeAt, backend+":"+paneID)
	c.mu.Unlock()
}

func (c *TerminalCoordinator) Focus(ctx context.Context, m Member) error {
	if m.Terminal == nil {
		return fmt.Errorf("session %q is not attached to a terminal pane", m.Name)
	}
	b, err := c.backendFor(m)
	if err != nil {
		return err
	}
	return b.Focus(ctx, m.Terminal.SessionID, m.Terminal.PaneID)
}

func trimCaptureTail(raw string, maxLines, maxBytes int) string {
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	lines := strings.Split(s, "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " \t")
	}
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if maxLines > 0 && len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	s = strings.Join(lines, "\n")
	if maxBytes > 0 && len(s) > maxBytes {
		start := len(s) - maxBytes
		for start < len(s) && !utf8.RuneStart(s[start]) {
			start++
		}
		s = s[start:]
	}
	return strings.TrimSpace(s)
}
