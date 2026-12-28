package desk

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/genai-io/san/internal/infra/process"
)

type fakeTermBackend struct {
	name         string
	panes        []TerminalPane
	captured     map[string]string
	sent         []string
	interrupted  []string
	focused      []string
	captureErr   error
	sendErr      error
	interruptErr error
	focusErr     error
}

func (f *fakeTermBackend) Name() string                   { return f.name }
func (f *fakeTermBackend) Available(context.Context) bool { return true }
func (f *fakeTermBackend) ListPanes(context.Context, TerminalScope) ([]TerminalPane, error) {
	return append([]TerminalPane(nil), f.panes...), nil
}
func (f *fakeTermBackend) Capture(_ context.Context, paneID string, maxLines, maxBytes int) (string, error) {
	if f.captureErr != nil {
		return "", f.captureErr
	}
	return trimCaptureTail(f.captured[paneID], maxLines, maxBytes), nil
}
func (f *fakeTermBackend) SendText(_ context.Context, paneID, text string) error {
	if f.sendErr != nil {
		return f.sendErr
	}
	f.sent = append(f.sent, paneID+":"+text)
	return nil
}
func (f *fakeTermBackend) SendInterrupt(_ context.Context, paneID string) error {
	if f.interruptErr != nil {
		return f.interruptErr
	}
	f.interrupted = append(f.interrupted, paneID)
	return nil
}
func (f *fakeTermBackend) Focus(_ context.Context, sessionID, paneID string) error {
	if f.focusErr != nil {
		return f.focusErr
	}
	f.focused = append(f.focused, sessionID+"/"+paneID)
	return nil
}
func (f *fakeTermBackend) WatchEvents(ctx context.Context, _ TerminalScope, _ func(TerminalEvent)) error {
	<-ctx.Done()
	return ctx.Err()
}

func TestTerminalCoordinatorReconcileDedupAttachAndConfigure(t *testing.T) {
	selfPID := os.Getpid()
	selfStart, _ := process.StartTime(selfPID)
	native := []Member{
		{
			Name:      "api",
			Role:      "API server",
			PID:       selfPID,
			ProcStart: selfStart,
			State:     Idle,
		},
	}

	backend := &fakeTermBackend{
		name: "rex",
		panes: []TerminalPane{
			{
				Backend:      "rex",
				SessionID:    "session:1",
				SessionLabel: "San",
				PaneID:       "block:native",
				PID:          selfPID,
				ProcessName:  "san",
				CWD:          "/tmp/api",
				Alive:        true,
			},
			{
				Backend:      "rex",
				SessionID:    "session:1",
				SessionLabel: "San",
				PaneID:       "block:claude",
				PID:          99001,
				ProcessName:  "node",
				Title:        "Claude Code · checkout",
				CWD:          "/tmp/web",
				State:        Working,
				StatusText:   "Running tests",
				Alive:        true,
			},
			{
				Backend:      "rex",
				SessionID:    "session:2",
				SessionLabel: "Tools",
				PaneID:       "block:shell",
				PID:          99002,
				ProcessName:  "zsh",
				Title:        "dev server",
				CWD:          "/tmp/srv",
				Alive:        true,
			},
			{
				Backend:      "rex",
				SessionID:    "session:2",
				SessionLabel: "Tools",
				PaneID:       "block:unjoined-san",
				PID:          99003,
				ProcessName:  "san",
				CWD:          "/tmp/other",
				Alive:        true,
			},
		},
	}

	coord := NewTerminalCoordinator(backend, TerminalCoordinatorConfig{Scope: TerminalScopeAll})
	merged := coord.Reconcile(native, backend.panes)
	if len(merged) != 2 {
		t.Fatalf("merged len = %d, want 2 (1 native + 1 auto claude): %+v", len(merged), merged)
	}
	if merged[0].Name != "api" || merged[0].Terminal == nil || merged[0].Terminal.PaneID != "block:native" {
		t.Fatalf("expected native member enriched with Rex TerminalRef, got %+v", merged[0])
	}
	claude := merged[1]
	if claude.Name != "claude-web" || !claude.IsTerminal() || claude.ResolvedAgent() != "claude" || !claude.Online() {
		t.Fatalf("unexpected auto-discovered terminal member: %+v", claude)
	}
	if claude.Badge() != "rex/claude" || claude.State != Working || claude.StatusText != "Running tests" {
		t.Fatalf("unexpected badge/state: badge=%q state=%q status=%q", claude.Badge(), claude.State, claude.StatusText)
	}

	// Capability bounds: model/mode/thinking rejected; rename/role/group succeed and survive next reconcile.
	if err := coord.Configure("claude-web", ConfigurePatch{Model: "opus"}); err == nil {
		t.Fatal("expected capability error when changing model on terminal session")
	}
	if err := coord.Configure("claude-web", ConfigurePatch{NewName: "ui-claude", Role: "Checkout refactor", Group: "frontend"}); err != nil {
		t.Fatalf("Configure rename/role/group: %v", err)
	}
	merged = coord.Reconcile(native, backend.panes)
	if merged[1].Name != "ui-claude" || merged[1].Role != "Checkout refactor" || merged[1].Group != "frontend" {
		t.Fatalf("overrides did not survive reconcile: %+v", merged[1])
	}

	// Manual attach brings in arbitrary shell pane; detach hides it cleanly.
	if err := coord.Attach("block:shell"); err != nil {
		t.Fatalf("Attach: %v", err)
	}
	merged = coord.Reconcile(native, backend.panes)
	if len(merged) != 3 {
		t.Fatalf("expected 3 members after attaching shell pane, got %d", len(merged))
	}
	shellName := ""
	for _, m := range merged {
		if m.Terminal != nil && m.Terminal.PaneID == "block:shell" {
			shellName = m.Name
		}
	}
	if shellName == "" {
		t.Fatalf("attached shell pane not found in %+v", merged)
	}
	if err := coord.Detach(shellName); err != nil {
		t.Fatalf("Detach: %v", err)
	}
	merged = coord.Reconcile(native, backend.panes)
	if len(merged) != 2 {
		t.Fatalf("expected 2 members after detaching shell pane, got %d", len(merged))
	}

	// Event fallback updates state even when Message is empty, and program_status_removed clears it.
	coord.recordEvent(TerminalEvent{
		Backend: "rex",
		PaneID:  "block:claude",
		Kind:    "program_status_changed",
		State:   Approval,
		At:      time.Now(),
	})
	backend.panes[1].State = ""
	backend.panes[1].StatusText = ""
	merged = coord.Reconcile(native, backend.panes)
	if merged[1].State != Approval {
		t.Fatalf("expected recorded event state fallback with empty msg, got state=%q", merged[1].State)
	}
	coord.recordEvent(TerminalEvent{
		Backend: "rex",
		PaneID:  "block:claude",
		Kind:    "program_status_removed",
		At:      time.Now(),
	})
	merged = coord.Reconcile(native, backend.panes)
	if merged[1].State != Idle || merged[1].StatusText != "" {
		t.Fatalf("expected program_status_removed to clear stale state, got state=%q status=%q", merged[1].State, merged[1].StatusText)
	}

	// Entering Working clears prior OutcomeError so next Idle does not replay a false error.
	backend.panes[1].State = Idle
	backend.panes[1].Outcome = OutcomeError
	merged = coord.Reconcile(native, backend.panes)
	if merged[1].LastOutcome != OutcomeError {
		t.Fatalf("expected OutcomeError recorded, got %q", merged[1].LastOutcome)
	}
	backend.panes[1].State = Working
	backend.panes[1].Outcome = ""
	_ = coord.Reconcile(native, backend.panes)
	backend.panes[1].State = ""
	merged = coord.Reconcile(native, backend.panes)
	if merged[1].LastOutcome != "" {
		t.Fatalf("expected prior OutcomeError cleared after Working turn, got %q", merged[1].LastOutcome)
	}

	// Newly opened pane with earlier sort key must NOT steal surviving pane's name/override.
	backend.panes = append(backend.panes, TerminalPane{
		Backend:      "rex",
		SessionID:    "session:0",
		SessionLabel: "AAA-New",
		PaneID:       "block:000-new",
		PID:          99099,
		ProcessName:  "claude",
		CWD:          "/tmp/web",
		Alive:        true,
	})
	merged = coord.Reconcile(native, backend.panes)
	byPane := map[string]string{}
	for _, m := range merged {
		if m.Terminal != nil {
			byPane[m.Terminal.PaneID] = m.Name
		}
	}
	if byPane["block:claude"] != "ui-claude" {
		t.Fatalf("surviving pane lost its name/override: %v", byPane)
	}
	if byPane["block:000-new"] == "ui-claude" || byPane["block:000-new"] == "" {
		t.Fatalf("new pane got invalid name: %v", byPane)
	}

	// Nonexistent pane rejected by Attach.
	if err := coord.Attach("block:does-not-exist"); err == nil {
		t.Fatal("expected error attaching nonexistent pane")
	}

	// Transient Sync error retains last-known terminal members (<3 errors) before dropping.
	flaky := &errTermBackend{
		fakeTermBackend: fakeTermBackend{
			name:  "rex",
			panes: []TerminalPane{{Backend: "rex", SessionID: "s1", PaneID: "b1", ProcessName: "claude", CWD: "/tmp/a", Alive: true}},
		},
	}
	coord2 := NewTerminalCoordinator(flaky, TerminalCoordinatorConfig{})
	if initial, err := coord2.Sync(context.Background(), native); err != nil || len(initial) != 2 {
		t.Fatalf("initial Sync = (len=%d, err=%v), want (2, nil)", len(initial), err)
	}
	flaky.err = context.DeadlineExceeded
	kept, err := coord2.Sync(context.Background(), native)
	if err == nil || len(kept) != 2 {
		t.Fatalf("expected transient Sync error to preserve virtual member, got len=%d err=%v", len(kept), err)
	}
	_, _ = coord2.Sync(context.Background(), native)
	dropped, _ := coord2.Sync(context.Background(), native)
	if len(dropped) != 1 {
		t.Fatalf("expected virtual member dropped after 3 consecutive sync errors, got len=%d", len(dropped))
	}
}

type errTermBackend struct {
	fakeTermBackend
	err error
}

func (e *errTermBackend) ListPanes(ctx context.Context, scope TerminalScope) ([]TerminalPane, error) {
	if e.err != nil {
		return nil, e.err
	}
	return e.fakeTermBackend.ListPanes(ctx, scope)
}

func TestRexBackendCLIProtocol(t *testing.T) {
	var sentPayloads []string
	var sentKeys []string
	var focusedArgs []string

	b := &RexBackend{
		bin:         "rex-fake",
		selfBlockID: "block:self",
		selfPID:     7777,
		enterDelay:  0,
		run: func(_ context.Context, stdin string, args ...string) ([]byte, error) {
			key := strings.Join(args, " ")
			switch {
			case key == "ls --json":
				return []byte(`{"sessions":[{"session_id":"session:1","label":"San"}]}`), nil
			case key == "block ls -s session:1 --json":
				return []byte(`{"blocks":[
					{"block_id":"block:self","label":"shell","creator_name":"com.superlogical.terminal","window_id":"w1"},
					{"block_id":"block:agy","label":"shell","creator_name":"com.superlogical.terminal","window_id":"w2"},
					{"block_id":"block:note","label":"notes","creator_name":"com.superlogical.notes","window_id":"w3"}
				]}`), nil
			case key == "block call -b block:agy process":
				return []byte(`{"last_exit":null,"foreground":{"pid":1196,"name":"agy","invoked_path":"/usr/local/bin/Agy","argv0":"Agy","cwd":"/tmp/san"},"ancestors":[{"pid":736,"name":"zsh","cwd":"/tmp/san"}]}`), nil
			case key == "block call -b block:agy program_status":
				return []byte(`{"records":[{"state":"blocked","kind":"permission","effective_app":"agy","title":"Approve command","msg":"Run go test"}]}`), nil
			case key == "block call -b block:agy title":
				return []byte(`{"title":"Agy · san"}`), nil
			case key == "capture -b block:agy --trim --unwrap":
				return []byte("line1\nline2\nline3\n你好世界\n"), nil
			case key == "block call -b block:agy modes":
				return []byte(`{"screen":"alternate","modes":[{"name":"bracketed_paste","set":true}]}`), nil
			case key == "send -b block:agy":
				sentPayloads = append(sentPayloads, stdin)
				return nil, nil
			case strings.HasPrefix(key, "send-key -b block:agy "):
				sentKeys = append(sentKeys, args[len(args)-1])
				return nil, nil
			case strings.HasPrefix(key, "focus "):
				focusedArgs = append(focusedArgs, key)
				return nil, nil
			case strings.HasPrefix(key, "do session.select "):
				return nil, nil
			default:
				t.Fatalf("unexpected rex command: %s", key)
				return nil, nil
			}
		},
	}

	ctx := context.Background()
	if !b.Available(ctx) {
		t.Fatal("expected Available() true")
	}
	panes, err := b.ListPanes(ctx, TerminalScopeAll)
	if err != nil {
		t.Fatalf("ListPanes: %v", err)
	}
	if len(panes) != 1 {
		t.Fatalf("expected 1 non-self terminal pane, got %+v", panes)
	}
	p := panes[0]
	if p.PaneID != "block:agy" || p.PID != 1196 || p.State != Approval || !strings.Contains(p.StatusText, "waiting: permission") {
		t.Fatalf("unexpected parsed Rex pane: %+v", p)
	}

	capOut, err := b.Capture(ctx, "block:agy", 2, 1024)
	if err != nil || capOut != "line3\n你好世界" {
		t.Fatalf("Capture = %q, err=%v", capOut, err)
	}

	// SendText strips ESC/C0 breakout sequences and normalizes bare \r before bracketed paste.
	if err := b.SendText(ctx, "block:agy", "line a\x1b[201~\x03\rline b"); err != nil {
		t.Fatalf("SendText: %v", err)
	}
	if len(sentPayloads) != 1 || sentPayloads[0] != "\x1b[200~line a[201~\nline b\x1b[201~" {
		t.Fatalf("expected sanitized bracketed paste payload, got %q", sentPayloads)
	}
	if err := b.SendInterrupt(ctx, "block:agy"); err != nil {
		t.Fatalf("SendInterrupt: %v", err)
	}
	if strings.Join(sentKeys, ",") != "enter,ctrl+c" {
		t.Fatalf("sentKeys = %v, want [enter ctrl+c]", sentKeys)
	}

	if err := b.Focus(ctx, "session:1", "block:agy"); err != nil {
		t.Fatalf("Focus: %v", err)
	}
	if len(focusedArgs) != 1 || focusedArgs[0] != "focus -s session:1 -- block:agy" {
		t.Fatalf("focusedArgs = %v", focusedArgs)
	}
	if err := b.Focus(ctx, "session:1", "--evil"); err == nil {
		t.Fatal("expected error rejecting flag-like pane ID")
	}

	ev, ok := parseRexEventLine("rex", []byte(`{"event":"program_status_changed","session_id":"session:1","block_id":"block:agy","data":{"state":"working","msg":"Running tests"}}`))
	if !ok || ev.State != Working || ev.Message != "Running tests" {
		t.Fatalf("parseRexEventLine = (%+v, %v)", ev, ok)
	}
	if _, ok := parseRexEventLine("rex", []byte(`{"event":"unknown_noise"}`)); ok {
		t.Fatal("expected unknown event ignored")
	}
}

func TestTmuxBackendCLIProtocol(t *testing.T) {
	var calls []string
	var loadStdin string

	b := &TmuxBackend{
		bin:        "tmux-fake",
		selfPaneID: "%0",
		selfPID:    4444,
		enterDelay: 0,
		procSnap: func(context.Context) map[int][]tmuxProcInfo {
			return parseUnixPSOutput(strings.Join([]string{
				"1001 1000 /opt/homebrew/bin/node /opt/homebrew/bin/claude --resume",
				"1002 1001 /usr/local/bin/ontomcp serve",
				"2001 2000 /usr/local/bin/san",
				"4444 3000 /usr/local/bin/san desk",
			}, "\n"))
		},
		run: func(_ context.Context, stdin string, args ...string) ([]byte, error) {
			key := strings.Join(args, " ")
			calls = append(calls, key)
			switch {
			case key == "list-sessions -F #{session_id}":
				return []byte("$1\n"), nil
			case strings.HasPrefix(key, "list-panes -a -F "):
				row := func(parts ...string) string { return strings.Join(parts, tmuxFieldSep) }
				return []byte(strings.Join([]string{
					row("$1", "work", "@1", "desk", "%0", "3000", "san", "/tmp/san", "san desk", "0"),
					row("$1", "work", "@2", "ui", "%1", "1000", "node", "/tmp/web", "⠋ Claude Code", "0"),
					row("$1", "work", "@3", "api", "%2", "2000", "san", "/tmp/api", "san", "0"),
					row("$1", "work", "@4", "dead", "%3", "9999", "zsh", "/tmp/old", "old", "1"),
					row("$1", "work", "@5", "self-desc", "%4", "3000", "zsh", "/tmp/san", "self", "0"),
				}, "\n") + "\n"), nil
			case strings.HasPrefix(key, "capture-pane "):
				padBlank := strings.Repeat(" ", 160)
				return []byte("old\nPASS ok   \n" + padBlank + "\n" + padBlank + "\n"), nil
			case strings.HasPrefix(key, "load-buffer "):
				loadStdin = stdin
				return nil, nil
			case strings.HasPrefix(key, "paste-buffer "), strings.HasPrefix(key, "send-keys "),
				strings.HasPrefix(key, "select-window "), strings.HasPrefix(key, "select-pane "),
				strings.HasPrefix(key, "switch-client "):
				return nil, nil
			default:
				t.Fatalf("unexpected tmux command: %s", key)
				return nil, nil
			}
		},
	}

	ctx := context.Background()
	if !b.Available(ctx) {
		t.Fatal("expected tmux Available() true")
	}
	panes, err := b.ListPanes(ctx, TerminalScopeAll)
	if err != nil {
		t.Fatalf("ListPanes: %v", err)
	}
	if len(panes) != 2 {
		t.Fatalf("expected 2 live non-self panes (claude + api), got %+v", panes)
	}
	claude := panes[0]
	if claude.PaneID != "%1" || claude.PID != 1001 || claude.State != Working || !strings.Contains(claude.InvokedPath, "claude") {
		t.Fatalf("unexpected tmux claude pane: %+v", claude)
	}
	coord := NewTerminalCoordinator(b, TerminalCoordinatorConfig{})
	if agent, ok := coord.MatchAgent(claude); !ok || agent != "claude" {
		t.Fatalf("MatchAgent(tmux claude) = (%q, %v), want (claude, true)", agent, ok)
	}

	capOut, err := b.Capture(ctx, "%1", 1, 64)
	if err != nil || capOut != "PASS ok" {
		t.Fatalf("Capture = %q, err=%v", capOut, err)
	}

	// Single-line uses literal send-keys -l; multi-line uses sanitized load-buffer + paste-buffer -d -p.
	if err := b.SendText(ctx, "%1", "run tests"); err != nil {
		t.Fatalf("SendText single-line: %v", err)
	}
	if err := b.SendText(ctx, "%1", "line 1\x1b[201~\rline 2"); err != nil {
		t.Fatalf("SendText multi-line: %v", err)
	}
	if loadStdin != "line 1[201~\nline 2" {
		t.Fatalf("expected sanitized multiline buffer, got %q", loadStdin)
	}
	if err := b.SendInterrupt(ctx, "%1"); err != nil {
		t.Fatalf("SendInterrupt: %v", err)
	}
	if err := b.Focus(ctx, "$1", "%1"); err != nil {
		t.Fatalf("Focus: %v", err)
	}
	if err := b.Focus(ctx, "$1", "-evil"); err == nil {
		t.Fatal("expected error rejecting flag-like tmux pane ID")
	}
	joinedCalls := strings.Join(calls, "\n")
	for _, want := range []string{
		"send-keys -t %1 -l -- run tests",
		"paste-buffer -d -p -b ",
		"send-keys -t %1 C-c",
		"select-window -t %1",
		"select-pane -t %1",
		"switch-client -t $1",
	} {
		if !strings.Contains(joinedCalls, want) {
			t.Fatalf("missing expected tmux call %q in:\n%s", want, joinedCalls)
		}
	}
}

func TestMultiBackendCoordinatorRoutingAndIsolation(t *testing.T) {
	rexB := &fakeTermBackend{
		name: "rex",
		panes: []TerminalPane{{
			Backend: "rex", SessionID: "s1", SessionLabel: "San", PaneID: "block:1",
			PID: 7001, ProcessName: "agy", CWD: "/tmp/san", State: Working, Alive: true,
		}},
		captured: map[string]string{"block:1": "rex output"},
	}
	tmuxB := &fakeTermBackend{
		name: "tmux",
		panes: []TerminalPane{{
			Backend: "tmux", SessionID: "$1", SessionLabel: "work", PaneID: "%5",
			PID: 7002, ProcessName: "codex", CWD: "/tmp/api", State: Idle, Alive: true,
		}},
		captured: map[string]string{"%5": "tmux output"},
	}

	coord := NewMultiTerminalCoordinator([]TerminalBackend{rexB, tmuxB}, TerminalCoordinatorConfig{})
	if got := coord.BackendName(); got != "rex, tmux" {
		t.Fatalf("BackendName = %q, want rex, tmux", got)
	}
	members, err := coord.Sync(context.Background(), nil)
	if err != nil || len(members) != 2 {
		t.Fatalf("Sync = (%+v, %v), want 2 members", members, err)
	}

	byName := map[string]Member{}
	for _, m := range members {
		byName[m.Name] = m
	}
	agy := byName["agy-san"]
	codex := byName["codex-api"]
	if agy.Badge() != "rex/agy" || codex.Badge() != "tmux/codex" {
		t.Fatalf("unexpected badges: agy=%q codex=%q", agy.Badge(), codex.Badge())
	}

	if out, err := coord.Capture(context.Background(), agy, 10, 1024); err != nil || out != "rex output" {
		t.Fatalf("Capture(rex) = (%q, %v)", out, err)
	}
	if out, err := coord.Capture(context.Background(), codex, 10, 1024); err != nil || out != "tmux output" {
		t.Fatalf("Capture(tmux) = (%q, %v)", out, err)
	}
	if err := coord.SendText(context.Background(), codex, "check"); err != nil {
		t.Fatalf("SendText(tmux): %v", err)
	}
	if err := coord.SendInterrupt(context.Background(), agy); err != nil {
		t.Fatalf("SendInterrupt(rex): %v", err)
	}
	if err := coord.Focus(context.Background(), codex); err != nil {
		t.Fatalf("Focus(tmux): %v", err)
	}
	// Attaching a non-default backend key ("tmux:%9") before first Sync preserves the tmux prefix.
	preSyncCoord := NewMultiTerminalCoordinator([]TerminalBackend{rexB, tmuxB}, TerminalCoordinatorConfig{})
	if err := preSyncCoord.Attach("tmux:%5"); err != nil {
		t.Fatalf("Attach(tmux:%%5) pre-sync: %v", err)
	}
	if !preSyncCoord.attached["tmux:%5"] {
		t.Fatalf("expected attached key tmux:%%5, got %v", preSyncCoord.attached)
	}
}

func TestTerminalReviewRegressions(t *testing.T) {
	ctx := context.Background()

	// 1. Scope=current without a hosting session returns empty instead of falling back to all.
	rexNoHost := &RexBackend{
		run: func(_ context.Context, _ string, args ...string) ([]byte, error) {
			if strings.Join(args, " ") == "ls --json" {
				return []byte(`{"sessions":[{"session_id":"s1","label":"Work"}]}`), nil
			}
			t.Fatalf("unexpected rex call without host session: %v", args)
			return nil, nil
		},
	}
	if panes, err := rexNoHost.ListPanes(ctx, TerminalScopeCurrent); err != nil || len(panes) != 0 {
		t.Fatalf("Rex ListPanes(current, no host) = (%+v, %v), want nil, nil", panes, err)
	}
	tmuxNoHost := &TmuxBackend{
		run: func(_ context.Context, _ string, args ...string) ([]byte, error) {
			t.Fatalf("unexpected tmux call without host pane: %v", args)
			return nil, nil
		},
	}
	if panes, err := tmuxNoHost.ListPanes(ctx, TerminalScopeCurrent); err != nil || len(panes) != 0 {
		t.Fatalf("Tmux ListPanes(current, no host) = (%+v, %v), want nil, nil", panes, err)
	}

	// 2. RexBackend.ListPanes returns error when all block ls or inspectBlock calls fail.
	rexBlockErr := &RexBackend{
		run: func(_ context.Context, _ string, args ...string) ([]byte, error) {
			switch strings.Join(args, " ") {
			case "ls --json":
				return []byte(`{"sessions":[{"session_id":"s1","label":"Work"}]}`), nil
			default:
				return nil, context.DeadlineExceeded
			}
		},
	}
	if _, err := rexBlockErr.ListPanes(ctx, TerminalScopeAll); err == nil {
		t.Fatal("expected error when every rex block ls call fails")
	}

	// 3. Reconcile does not pre-reserve names for hidden (/drop) or exited-to-shell panes.
	coord := NewTerminalCoordinator(&fakeTermBackend{name: "rex"}, TerminalCoordinatorConfig{})
	p1 := TerminalPane{Backend: "rex", SessionID: "s1", PaneID: "block:1", PID: 1001, ProcessName: "claude", CWD: "/tmp/web", Alive: true}
	p2 := TerminalPane{Backend: "rex", SessionID: "s1", PaneID: "block:2", PID: 1002, ProcessName: "claude", CWD: "/tmp/web", Alive: true}
	coord.Reconcile(nil, []TerminalPane{p1})
	if err := coord.Detach("claude-web"); err != nil {
		t.Fatalf("Detach: %v", err)
	}
	members := coord.Reconcile(nil, []TerminalPane{p1, p2})
	if len(members) != 1 || members[0].Name != "claude-web" || members[0].Terminal.PaneID != "block:2" {
		t.Fatalf("detached pane should release claude-web name, got %+v", members)
	}
	// Exited-to-shell pane also releases its name.
	p2Shell := p2
	p2Shell.ProcessName = "zsh"
	p3 := TerminalPane{Backend: "rex", SessionID: "s1", PaneID: "block:3", PID: 1003, ProcessName: "claude", CWD: "/tmp/web", Alive: true}
	members = coord.Reconcile(nil, []TerminalPane{p2Shell, p3})
	if len(members) != 1 || members[0].Name != "claude-web" || members[0].Terminal.PaneID != "block:3" {
		t.Fatalf("exited-to-shell pane should release claude-web name, got %+v", members)
	}

	// 4. Control-only input is rejected without sending bare Enter; tmux deletes buffer on canceled ctx.
	rexSend := &RexBackend{
		run: func(_ context.Context, _ string, args ...string) ([]byte, error) {
			t.Fatalf("unexpected rex send on empty sanitized input: %v", args)
			return nil, nil
		},
	}
	if err := rexSend.SendText(ctx, "block:1", "\x1b\x03\x00"); err == nil {
		t.Fatal("expected Rex SendText error on control-only input")
	}
	if _, err := rexSend.Capture(ctx, "-evil", 10, 1024); err == nil {
		t.Fatal("expected Rex Capture error on flag-like pane ID")
	}

	deletedBuf := false
	cancelCtx, cancel := context.WithCancel(ctx)
	tmuxCleanup := &TmuxBackend{
		selfPID: 42,
		run: func(callCtx context.Context, _ string, args ...string) ([]byte, error) {
			switch args[0] {
			case "load-buffer":
				return nil, nil
			case "paste-buffer":
				cancel()
				return nil, context.Canceled
			case "delete-buffer":
				if callCtx.Err() != nil {
					t.Fatalf("delete-buffer reused canceled context: %v", callCtx.Err())
				}
				deletedBuf = true
				return nil, nil
			default:
				t.Fatalf("unexpected tmux call: %v", args)
				return nil, nil
			}
		},
	}
	if err := tmuxCleanup.SendText(ctx, "%1", "\x03\x00\x07"); err == nil {
		t.Fatal("expected Tmux SendText error on control-only input")
	}
	if err := tmuxCleanup.SendText(cancelCtx, "%1", "line1\nline2"); err == nil {
		t.Fatal("expected Tmux SendText paste-buffer error")
	}
	if !deletedBuf {
		t.Fatal("expected tmux delete-buffer cleanup with live context after paste-buffer cancellation")
	}
}

type fakeStreamingBackend struct {
	fakeTermBackend
	listCalls    int
	captureCalls int
	evCh         chan TerminalEvent
	watchStarted chan struct{}
	mu           sync.Mutex
}

func (f *fakeStreamingBackend) StreamsEvents() bool { return true }

func (f *fakeStreamingBackend) ListPanes(ctx context.Context, scope TerminalScope) ([]TerminalPane, error) {
	f.mu.Lock()
	f.listCalls++
	f.mu.Unlock()
	return f.fakeTermBackend.ListPanes(ctx, scope)
}

func (f *fakeStreamingBackend) Capture(ctx context.Context, paneID string, maxLines, maxBytes int) (string, error) {
	f.mu.Lock()
	f.captureCalls++
	f.mu.Unlock()
	return f.fakeTermBackend.Capture(ctx, paneID, maxLines, maxBytes)
}

func (f *fakeStreamingBackend) WatchEvents(ctx context.Context, _ TerminalScope, onEvent func(TerminalEvent)) error {
	if f.watchStarted != nil {
		select {
		case <-f.watchStarted:
		default:
			close(f.watchStarted)
		}
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case ev := <-f.evCh:
			if onEvent != nil {
				onEvent(ev)
			}
		}
	}
}

func TestEventStreamingIdlePollThrottling(t *testing.T) {
	now := time.Date(2026, 12, 28, 21, 0, 0, 0, time.UTC)
	var nowMu sync.Mutex
	getNow := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		nowMu.Lock()
		now = now.Add(d)
		nowMu.Unlock()
	}

	b := &fakeStreamingBackend{
		fakeTermBackend: fakeTermBackend{
			name: "rex",
			panes: []TerminalPane{{
				Backend: "rex", SessionID: "s1", PaneID: "block:1",
				PID: 5001, ProcessName: "claude", CWD: "/tmp/app", State: Idle, Alive: true,
			}},
			captured: map[string]string{
				"block:1": "Do you want to proceed?\n1. Yes\n2. No (esc to cancel)",
			},
		},
		evCh:         make(chan TerminalEvent, 4),
		watchStarted: make(chan struct{}),
	}

	coord := NewTerminalCoordinator(b, TerminalCoordinatorConfig{
		Now:               getNow,
		EventPollInterval: 5 * time.Second,
	})
	ctx := context.Background()

	// Without active WatchEvents, every Sync runs ListPanes.
	if _, err := coord.Sync(ctx, nil); err != nil {
		t.Fatalf("Sync 1: %v", err)
	}
	advance(time.Second)
	if _, err := coord.Sync(ctx, nil); err != nil {
		t.Fatalf("Sync 2: %v", err)
	}
	b.mu.Lock()
	calls, capCalls := b.listCalls, b.captureCalls
	b.mu.Unlock()
	if calls != 2 {
		t.Fatalf("expected 2 unthrottled ListPanes calls before WatchEvents, got %d", calls)
	}
	if capCalls != 0 {
		t.Fatalf("expected 0 screen-probe captures for EventStreamingBackend, got %d", capCalls)
	}

	// Start WatchEvents: Sync within 5s reuses cache with 0 extra ListPanes calls.
	watchCtx, watchCancel := context.WithCancel(ctx)
	watchDone := make(chan struct{})
	notified := make(chan struct{}, 2)
	go func() {
		defer close(watchDone)
		_ = coord.WatchEvents(watchCtx, func(TerminalEvent) {
			notified <- struct{}{}
		})
	}()
	<-b.watchStarted

	advance(time.Second)
	members, err := coord.Sync(ctx, nil)
	if err != nil || len(members) != 1 {
		t.Fatalf("throttled Sync = (%+v, %v)", members, err)
	}
	b.mu.Lock()
	calls = b.listCalls
	b.mu.Unlock()
	if calls != 2 {
		t.Fatalf("expected cached Sync to skip ListPanes (still 2), got %d", calls)
	}

	// Incoming session-level event (empty PaneID) still marks backend dirty -> next Sync refreshes immediately.
	b.evCh <- TerminalEvent{Kind: "session_created"}
	<-notified
	advance(500 * time.Millisecond)
	if _, err := coord.Sync(ctx, nil); err != nil {
		t.Fatalf("Sync after session event: %v", err)
	}
	b.mu.Lock()
	calls = b.listCalls
	b.mu.Unlock()
	if calls != 3 {
		t.Fatalf("expected dirty Sync after session_created event to call ListPanes (3), got %d", calls)
	}

	// SendText marks backend dirty -> next Sync refreshes immediately.
	if err := coord.SendText(ctx, members[0], "status"); err != nil {
		t.Fatalf("SendText: %v", err)
	}
	advance(500 * time.Millisecond)
	if _, err := coord.Sync(ctx, nil); err != nil {
		t.Fatalf("Sync after SendText: %v", err)
	}
	b.mu.Lock()
	calls = b.listCalls
	b.mu.Unlock()
	if calls != 4 {
		t.Fatalf("expected dirty Sync after SendText to call ListPanes (4), got %d", calls)
	}

	// Idle past EventPollInterval (5s) runs fallback refresh.
	advance(6 * time.Second)
	if _, err := coord.Sync(ctx, nil); err != nil {
		t.Fatalf("Sync after interval: %v", err)
	}
	b.mu.Lock()
	calls = b.listCalls
	b.mu.Unlock()
	if calls != 5 {
		t.Fatalf("expected fallback Sync after 5s to call ListPanes (5), got %d", calls)
	}

	// Stopping WatchEvents disables throttling immediately.
	watchCancel()
	<-watchDone
	advance(time.Second)
	if _, err := coord.Sync(ctx, nil); err != nil {
		t.Fatalf("Sync after watch stop: %v", err)
	}
	b.mu.Lock()
	calls = b.listCalls
	b.mu.Unlock()
	if calls != 6 {
		t.Fatalf("expected unthrottled Sync after WatchEvents exit (6), got %d", calls)
	}
}

func TestScreenTailClassifierAndTmuxProbe(t *testing.T) {
	cases := []struct {
		name      string
		tail      string
		wantState State
	}{
		{
			name:      "claude approval dialog",
			tail:      "Bash(rm -rf dist)\nDo you want to proceed?\n❯ 1. Yes\n  2. Yes, don't ask again\n  3. No (esc to cancel)",
			wantState: Approval,
		},
		{
			name:      "codex command approval",
			tail:      "Would you like to run the following command?\n  git push\nPress enter to confirm or esc to cancel",
			wantState: Approval,
		},
		{
			name:      "generic interactive y/n at bottom",
			tail:      "Apply patch to server.go?\nConfirm [y/n]:",
			wantState: Approval,
		},
		{
			name:      "prose mentioning approve is idle",
			tail:      "We should allow users to approve PRs in the dashboard.\nDo you want to proceed?\n❯",
			wantState: Idle,
		},
		{
			name:      "claude completed summary glyph above idle prompt is idle",
			tail:      "Done fixing tests.\n✻ Brewed for 42s\n❯\n-- INSERT --",
			wantState: Idle,
		},
		{
			name:      "post-approval working beats scrolled-up approval lines",
			tail:      "Do you want to proceed?\n1. Yes\n2. No (esc to cancel)\nRunning Bash(go test ./...)\n✻ Running… (esc to interrupt)",
			wantState: Working,
		},
		{
			name:      "braille blank rune is not working",
			tail:      "⠀\n❯",
			wantState: Idle,
		},
		{
			name:      "claude active turn with esc to interrupt",
			tail:      "Reading internal/desk/terminal.go\n✻ Thinking… (esc to interrupt · 12s)",
			wantState: Working,
		},
		{
			name:      "braille spinner working",
			tail:      "Running tests\n⠋ go test ./...",
			wantState: Working,
		},
		{
			name:      "idle prompt",
			tail:      "Done! All 14 tests pass.\n❯",
			wantState: Idle,
		},
	}
	for _, tc := range cases {
		gotState, _ := classifyTerminalTail("claude", tc.tail)
		if gotState != tc.wantState {
			t.Errorf("%s: classifyTerminalTail = %q, want %q", tc.name, gotState, tc.wantState)
		}
	}

	// End-to-end non-streaming probe: detects Approval on claude, skips zsh, rate-limits to 2s, invalidates on SendText.
	now := time.Date(2026, 12, 28, 21, 10, 0, 0, time.UTC)
	// Transient capture failure retains cached Approval state instead of flickering to Idle.
	var failCapture bool
	captureCalls := map[string]int{}
	var capMu sync.Mutex
	var tmuxCaptureArgs []string

	tmuxB := &TmuxBackend{
		bin:        "tmux-fake",
		selfPaneID: "%0",
		enterDelay: 0,
		procSnap: func(context.Context) map[int][]tmuxProcInfo {
			return parseUnixPSOutput(strings.Join([]string{
				"6001 6000 /opt/homebrew/bin/node /opt/homebrew/bin/claude",
				"6002 6100 /bin/zsh",
			}, "\n"))
		},
		run: func(_ context.Context, _ string, args ...string) ([]byte, error) {
			key := strings.Join(args, " ")
			switch {
			case strings.HasPrefix(key, "list-panes "):
				row := func(parts ...string) string { return strings.Join(parts, tmuxFieldSep) }
				return []byte(strings.Join([]string{
					row("$1", "work", "@1", "ui", "%1", "6000", "node", "/tmp/web", "⠋ Claude", "0"),
					row("$1", "work", "@2", "sh", "%2", "6100", "zsh", "/tmp/ops", "zsh", "0"),
				}, "\n") + "\n"), nil
			case strings.HasPrefix(key, "capture-pane "):
				capMu.Lock()
				tmuxCaptureArgs = append(tmuxCaptureArgs, key)
				for i := 0; i < len(args)-1; i++ {
					if args[i] == "-t" {
						captureCalls[args[i+1]]++
					}
				}
				shouldFail := failCapture
				capMu.Unlock()
				if shouldFail {
					return nil, context.DeadlineExceeded
				}
				return []byte("Bash(npm test)\nDo you want to proceed?\n1. Yes\n2. No (esc to cancel)\n"), nil
			case strings.HasPrefix(key, "send-keys "):
				return nil, nil
			default:
				t.Fatalf("unexpected tmux command: %s", key)
				return nil, nil
			}
		},
	}

	coord := NewTerminalCoordinator(tmuxB, TerminalCoordinatorConfig{
		Now:                 func() time.Time { return now },
		ScreenProbeInterval: 2 * time.Second,
	})
	members, err := coord.Sync(context.Background(), nil)
	if err != nil || len(members) != 1 {
		t.Fatalf("Sync 1 = (%+v, %v), want 1 claude member", members, err)
	}
	if members[0].State != Approval || !strings.Contains(members[0].StatusText, "Do you want to proceed?") {
		t.Fatalf("expected Approval from tmux screen probe overriding spinner title, got state=%q status=%q", members[0].State, members[0].StatusText)
	}
	if captureCalls["%1"] != 1 || captureCalls["%2"] != 0 {
		t.Fatalf("expected capture only on claude pane %%1 (1), not zsh %%2 (0); got %v", captureCalls)
	}
	if len(tmuxCaptureArgs) != 1 || strings.Contains(tmuxCaptureArgs[0], "-S ") {
		t.Fatalf("expected visible-viewport capture without -S for 14-line probe, got %v", tmuxCaptureArgs)
	}

	// Second Sync 500ms later reuses cached probe state without extra capture-pane call.
	now = now.Add(500 * time.Millisecond)
	members, err = coord.Sync(context.Background(), nil)
	if err != nil || members[0].State != Approval {
		t.Fatalf("cached probe Sync = (%+v, %v)", members, err)
	}
	if captureCalls["%1"] != 1 {
		t.Fatalf("expected rate-limited probe to stay at 1 capture, got %d", captureCalls["%1"])
	}

	// SendText invalidates probe cache so next Sync re-captures immediately.
	if err := coord.SendText(context.Background(), members[0], "y"); err != nil {
		t.Fatalf("SendText: %v", err)
	}
	now = now.Add(100 * time.Millisecond)
	if _, err := coord.Sync(context.Background(), nil); err != nil {
		t.Fatalf("Sync after SendText: %v", err)
	}
	if captureCalls["%1"] != 2 {
		t.Fatalf("expected re-probe after SendText (2), got %d", captureCalls["%1"])
	}

	// Transient capture failure retains prior cached Approval state instead of flickering.
	capMu.Lock()
	failCapture = true
	capMu.Unlock()
	now = now.Add(3 * time.Second)
	members, err = coord.Sync(context.Background(), nil)
	if err != nil || len(members) != 1 || members[0].State != Approval {
		t.Fatalf("expected cached Approval retained on transient capture error, got (%+v, %v)", members, err)
	}
}
