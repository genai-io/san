package desk

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	rexTerminalCreator = "com.superlogical.terminal"
	rexDefaultTimeout  = 4 * time.Second
)

type rexCommandRunner func(ctx context.Context, stdin string, args ...string) ([]byte, error)

type RexBackend struct {
	bin         string
	selfBlockID string
	selfPID     int
	enterDelay  time.Duration
	run         rexCommandRunner
}

func NewRexBackend() *RexBackend {
	return &RexBackend{
		bin:         "rex",
		selfBlockID: strings.TrimSpace(os.Getenv("REX_BLOCK")),
		selfPID:     os.Getpid(),
		enterDelay:  60 * time.Millisecond,
	}
}

func (r *RexBackend) Name() string        { return "rex" }
func (r *RexBackend) StreamsEvents() bool { return true }

func (r *RexBackend) runCmd(ctx context.Context, stdin string, args ...string) ([]byte, error) {
	if r.run != nil {
		return r.run(ctx, stdin, args...)
	}
	return r.execCLI(ctx, stdin, args...)
}

func (r *RexBackend) execCLI(ctx context.Context, stdin string, args ...string) ([]byte, error) {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, rexDefaultTimeout)
		defer cancel()
	}
	fullArgs := append([]string{"--autostart=false", "--color=never"}, args...)
	cmd := exec.CommandContext(ctx, r.bin, fullArgs...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return nil, fmt.Errorf("rex %s: %s", strings.Join(args, " "), msg)
		}
		return nil, fmt.Errorf("rex %s: %w", strings.Join(args, " "), err)
	}
	return stdout.Bytes(), nil
}

func (r *RexBackend) Available(ctx context.Context) bool {
	if r == nil {
		return false
	}
	if r.run == nil {
		if _, err := exec.LookPath(r.bin); err != nil {
			return false
		}
	}
	out, err := r.runCmd(ctx, "", "ls", "--json")
	if err != nil {
		return false
	}
	var resp rexSessionsResp
	return json.Unmarshal(out, &resp) == nil
}

type rexSessionsResp struct {
	Sessions []rexSession `json:"sessions"`
}

type rexSession struct {
	SessionID string `json:"session_id"`
	Label     string `json:"label"`
}

type rexWhoamiResp struct {
	SessionID string `json:"session_id"`
	BlockID   string `json:"block_id"`
}

type rexBlocksResp struct {
	Blocks []rexBlock `json:"blocks"`
}

type rexBlock struct {
	BlockID     string `json:"block_id"`
	Label       string `json:"label"`
	CreatorName string `json:"creator_name"`
	WindowID    string `json:"window_id"`
}

type rexProcessResp struct {
	LastExit   any            `json:"last_exit"`
	Foreground *rexProcEntry  `json:"foreground"`
	Ancestors  []rexProcEntry `json:"ancestors"`
}

type rexProcEntry struct {
	PID         int    `json:"pid"`
	Name        string `json:"name"`
	Path        string `json:"path"`
	InvokedPath string `json:"invoked_path"`
	Argv0       string `json:"argv0"`
	CWD         string `json:"cwd"`
}

type rexProgramStatusResp struct {
	Records []rexProgramStatusRecord `json:"records"`
}

type rexProgramStatusRecord struct {
	ID           string `json:"id"`
	State        string `json:"state"`
	Kind         string `json:"kind"`
	App          string `json:"app"`
	EffectiveApp string `json:"effective_app"`
	Title        string `json:"title"`
	Msg          string `json:"msg"`
}

type rexTitleResp struct {
	Title string `json:"title"`
}

type rexModesResp struct {
	Screen string `json:"screen"`
	Modes  []struct {
		Name string `json:"name"`
		Set  bool   `json:"set"`
	} `json:"modes"`
}

func (r *RexBackend) ListPanes(ctx context.Context, scope TerminalScope) ([]TerminalPane, error) {
	sessions, err := r.listSessions(ctx, scope)
	if err != nil {
		return nil, err
	}
	if len(sessions) == 0 {
		return nil, nil
	}

	type blockJob struct {
		sess  rexSession
		block rexBlock
	}
	var (
		jobs            []blockJob
		blockLsErrs     int
		firstBlockLsErr error
	)
	for _, sess := range sessions {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		out, err := r.runCmd(ctx, "", "block", "ls", "-s", sess.SessionID, "--json")
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			blockLsErrs++
			if firstBlockLsErr == nil {
				firstBlockLsErr = err
			}
			continue
		}
		var br rexBlocksResp
		if err := json.Unmarshal(out, &br); err != nil {
			blockLsErrs++
			if firstBlockLsErr == nil {
				firstBlockLsErr = err
			}
			continue
		}
		for _, blk := range br.Blocks {
			if blk.CreatorName != rexTerminalCreator {
				continue
			}
			if r.selfBlockID != "" && blk.BlockID == r.selfBlockID {
				continue
			}
			jobs = append(jobs, blockJob{sess: sess, block: blk})
		}
	}
	if len(jobs) == 0 {
		if blockLsErrs > 0 && blockLsErrs == len(sessions) {
			return nil, firstBlockLsErr
		}
		return nil, nil
	}

	const maxWorkers = 6
	sem := make(chan struct{}, maxWorkers)
	var (
		wg              sync.WaitGroup
		mu              sync.Mutex
		panes           []TerminalPane
		inspectErrs     int
		firstInspectErr error
	)
loop:
	for _, job := range jobs {
		select {
		case <-ctx.Done():
			break loop
		case sem <- struct{}{}:
		}
		wg.Add(1)
		go func(j blockJob) {
			defer wg.Done()
			defer func() { <-sem }()
			if ctx.Err() != nil {
				return
			}
			pane, ok, err := r.inspectBlock(ctx, j.sess, j.block)
			if err != nil {
				mu.Lock()
				inspectErrs++
				if firstInspectErr == nil {
					firstInspectErr = err
				}
				mu.Unlock()
				return
			}
			if !ok {
				return
			}
			mu.Lock()
			panes = append(panes, pane)
			mu.Unlock()
		}(job)
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(panes) == 0 && inspectErrs > 0 && inspectErrs == len(jobs) {
		return nil, firstInspectErr
	}
	return panes, nil
}

func (r *RexBackend) resolveCurrentSessionID(ctx context.Context) string {
	if r.selfBlockID == "" {
		return ""
	}
	wOut, err := r.runCmd(ctx, "", "whoami", "--json")
	if err != nil {
		return ""
	}
	var w rexWhoamiResp
	if json.Unmarshal(wOut, &w) != nil {
		return ""
	}
	return strings.TrimSpace(w.SessionID)
}

func (r *RexBackend) listSessions(ctx context.Context, scope TerminalScope) ([]rexSession, error) {
	if scope == TerminalScopeCurrent && r.selfBlockID == "" {
		return nil, nil
	}
	out, err := r.runCmd(ctx, "", "ls", "--json")
	if err != nil {
		return nil, err
	}
	var resp rexSessionsResp
	if err := json.Unmarshal(out, &resp); err != nil {
		return nil, err
	}
	if scope != TerminalScopeCurrent {
		return resp.Sessions, nil
	}
	targetSession := r.resolveCurrentSessionID(ctx)
	if targetSession == "" {
		return nil, nil
	}
	for _, s := range resp.Sessions {
		if s.SessionID == targetSession {
			return []rexSession{s}, nil
		}
	}
	return nil, nil
}

func (r *RexBackend) inspectBlock(ctx context.Context, sess rexSession, blk rexBlock) (TerminalPane, bool, error) {
	pOut, err := r.runCmd(ctx, "", "block", "call", "-b", blk.BlockID, "process")
	if err != nil {
		return TerminalPane{}, false, err
	}
	var proc rexProcessResp
	if err := json.Unmarshal(pOut, &proc); err != nil {
		return TerminalPane{}, false, err
	}
	if proc.LastExit != nil {
		return TerminalPane{}, false, nil
	}
	var pid int
	var procName, invoked, argv0, cwd string
	if proc.Foreground != nil {
		pid = proc.Foreground.PID
		procName = proc.Foreground.Name
		invoked = proc.Foreground.InvokedPath
		argv0 = proc.Foreground.Argv0
		cwd = proc.Foreground.CWD
	}
	ancestors := make([]int, 0, len(proc.Ancestors))
	for _, a := range proc.Ancestors {
		if a.PID > 0 {
			ancestors = append(ancestors, a.PID)
			if cwd == "" && a.CWD != "" {
				cwd = a.CWD
			}
		}
	}
	if r.selfPID > 0 && (pid == r.selfPID || containsInt(ancestors, r.selfPID)) {
		return TerminalPane{}, false, nil
	}

	pane := TerminalPane{
		Backend:      r.Name(),
		SessionID:    sess.SessionID,
		SessionLabel: sess.Label,
		WindowID:     blk.WindowID,
		PaneID:       blk.BlockID,
		Label:        blk.Label,
		PID:          pid,
		AncestorPIDs: ancestors,
		ProcessName:  procName,
		InvokedPath:  invoked,
		Argv0:        argv0,
		CWD:          cwd,
		Alive:        true,
	}

	if sOut, err := r.runCmd(ctx, "", "block", "call", "-b", blk.BlockID, "program_status"); err == nil {
		var sr rexProgramStatusResp
		if json.Unmarshal(sOut, &sr) == nil && len(sr.Records) > 0 {
			rec := pickRexStatusRecord(sr.Records)
			pane.ProgramApp = firstNonEmpty(rec.EffectiveApp, rec.App)
			pane.State, pane.Outcome = mapRexProgramState(rec.State)
			pane.StatusText = formatRexStatusText(rec)
		}
	}
	if tOut, err := r.runCmd(ctx, "", "block", "call", "-b", blk.BlockID, "title"); err == nil {
		var tr rexTitleResp
		if json.Unmarshal(tOut, &tr) == nil {
			pane.Title = strings.TrimSpace(tr.Title)
		}
	}
	return pane, true, nil
}

func containsInt(list []int, target int) bool {
	for _, v := range list {
		if v == target {
			return true
		}
	}
	return false
}

func pickRexStatusRecord(recs []rexProgramStatusRecord) rexProgramStatusRecord {
	best := recs[0]
	bestPrio := rexStatePriority(best.State)
	for _, rec := range recs[1:] {
		if p := rexStatePriority(rec.State); p > bestPrio {
			best = rec
			bestPrio = p
		}
	}
	return best
}

func rexStatePriority(state string) int {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "blocked":
		return 4
	case "error":
		return 3
	case "working":
		return 2
	case "done":
		return 1
	default:
		return 0
	}
}

func mapRexProgramState(state string) (State, Outcome) {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "working":
		return Working, ""
	case "blocked":
		return Approval, ""
	case "error":
		return Idle, OutcomeError
	case "done":
		return Idle, OutcomeOK
	default:
		return Idle, ""
	}
}

func formatRexStatusText(rec rexProgramStatusRecord) string {
	var parts []string
	if rec.Kind != "" && strings.EqualFold(rec.State, "blocked") {
		parts = append(parts, "waiting: "+rec.Kind)
	}
	if t := strings.TrimSpace(rec.Title); t != "" {
		parts = append(parts, t)
	}
	if m := strings.TrimSpace(rec.Msg); m != "" && m != rec.Title {
		parts = append(parts, m)
	}
	return strings.Join(parts, " · ")
}

func (r *RexBackend) Capture(ctx context.Context, paneID string, maxLines, maxBytes int) (string, error) {
	paneID = strings.TrimSpace(paneID)
	if paneID == "" || strings.HasPrefix(paneID, "-") {
		return "", fmt.Errorf("invalid pane ID %q", paneID)
	}
	out, err := r.runCmd(ctx, "", "capture", "-b", paneID, "--trim", "--unwrap")
	if err != nil {
		return "", err
	}
	return trimCaptureTail(string(out), maxLines, maxBytes), nil
}

// sanitizeTerminalInput strips ESC and C0/C1 control characters (keeping \n and \t)
// and normalizes \r\n / bare \r to \n so untrusted text cannot break out of
// bracketed paste or inject raw control sequences / premature Enter submits.
func sanitizeTerminalInput(text string) string {
	s := strings.ReplaceAll(text, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == '\n' || r == '\t' || !unicode.IsControl(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func (r *RexBackend) SendText(ctx context.Context, paneID, text string) error {
	paneID = strings.TrimSpace(paneID)
	if paneID == "" || strings.HasPrefix(paneID, "-") {
		return fmt.Errorf("invalid pane ID %q", paneID)
	}
	payload := sanitizeTerminalInput(text)
	if payload == "" {
		return fmt.Errorf("message is empty after removing control characters")
	}
	useBracketedPaste := false
	if mOut, err := r.runCmd(ctx, "", "block", "call", "-b", paneID, "modes"); err == nil {
		var mr rexModesResp
		if json.Unmarshal(mOut, &mr) == nil {
			for _, m := range mr.Modes {
				if m.Name == "bracketed_paste" && m.Set {
					useBracketedPaste = true
					break
				}
			}
		}
	}
	if useBracketedPaste && strings.Contains(payload, "\n") {
		payload = "\x1b[200~" + payload + "\x1b[201~"
	}
	if _, err := r.runCmd(ctx, payload, "send", "-b", paneID); err != nil {
		return err
	}
	if r.enterDelay > 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(r.enterDelay):
		}
	}
	_, err := r.runCmd(ctx, "", "send-key", "-b", paneID, "enter")
	return err
}

func (r *RexBackend) SendInterrupt(ctx context.Context, paneID string) error {
	paneID = strings.TrimSpace(paneID)
	if paneID == "" || strings.HasPrefix(paneID, "-") {
		return fmt.Errorf("invalid pane ID %q", paneID)
	}
	_, err := r.runCmd(ctx, "", "send-key", "-b", paneID, "ctrl+c")
	return err
}

func (r *RexBackend) Focus(ctx context.Context, sessionID, paneID string) error {
	paneID = strings.TrimSpace(paneID)
	sessionID = strings.TrimSpace(sessionID)
	if paneID == "" || strings.HasPrefix(paneID, "-") {
		return fmt.Errorf("invalid pane ID %q", paneID)
	}
	if strings.HasPrefix(sessionID, "-") {
		return fmt.Errorf("invalid session ID %q", sessionID)
	}
	args := []string{"focus"}
	if sessionID != "" {
		args = append(args, "-s", sessionID)
	}
	args = append(args, "--", paneID)
	if _, err := r.runCmd(ctx, "", args...); err != nil {
		return err
	}
	if sessionID != "" {
		// Best-effort client session switch; ignore when Remote Control is disabled or no client is open.
		_, _ = r.runCmd(ctx, "", "do", "session.select", "session_id="+sessionID)
	}
	return nil
}

func (r *RexBackend) WatchEvents(ctx context.Context, scope TerminalScope, onEvent func(TerminalEvent)) error {
	args := []string{"--autostart=false", "--color=never", "events", "--json"}
	if scope == TerminalScopeCurrent {
		sid := r.resolveCurrentSessionID(ctx)
		if sid == "" {
			<-ctx.Done()
			return ctx.Err()
		}
		args = append(args, "-s", sid)
	} else {
		args = append(args, "--all")
	}
	cmdCtx, cmdCancel := context.WithCancel(ctx)
	defer cmdCancel()
	cmd := exec.CommandContext(cmdCtx, r.bin, args...)
	cmd.WaitDelay = time.Second
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, 64*1024), 512*1024)
	for scanner.Scan() {
		if ev, ok := parseRexEventLine(r.Name(), scanner.Bytes()); ok && onEvent != nil {
			onEvent(ev)
		}
	}
	scanErr := scanner.Err()
	// Cancel child context before Wait so bufio.ErrTooLong cannot deadlock on an unread pipe.
	cmdCancel()
	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if scanErr != nil {
		return scanErr
	}
	if waitErr != nil && !errors.Is(waitErr, context.Canceled) {
		return waitErr
	}
	return nil
}

type rexRawEvent struct {
	Type      string          `json:"type"`
	Event     string          `json:"event"`
	SessionID string          `json:"session_id"`
	BlockID   string          `json:"block_id"`
	Data      json.RawMessage `json:"data"`
	Payload   json.RawMessage `json:"payload"`
}

func parseRexEventLine(backend string, line []byte) (TerminalEvent, bool) {
	var raw rexRawEvent
	if err := json.Unmarshal(line, &raw); err != nil {
		return TerminalEvent{}, false
	}
	kind := firstNonEmpty(raw.Event, raw.Type)
	switch kind {
	case "program_status_changed", "program_status_removed", "process_changed",
		"title_changed", "desktop_notification", "bell", "child_exited",
		"session_created", "session_removed", "block_created", "block_closed":
	default:
		return TerminalEvent{}, false
	}
	ev := TerminalEvent{
		Backend:   backend,
		SessionID: raw.SessionID,
		PaneID:    raw.BlockID,
		Kind:      kind,
		At:        time.Now(),
	}
	body := raw.Data
	if len(body) == 0 {
		body = raw.Payload
	}
	if len(body) > 0 {
		switch kind {
		case "program_status_changed":
			var rec rexProgramStatusRecord
			if json.Unmarshal(body, &rec) == nil {
				ev.State, ev.Outcome = mapRexProgramState(rec.State)
				ev.Message = formatRexStatusText(rec)
			}
		case "desktop_notification":
			var n struct {
				Title string `json:"title"`
				Body  string `json:"body"`
			}
			if json.Unmarshal(body, &n) == nil {
				ev.Message = firstNonEmpty(strings.TrimSpace(n.Body), strings.TrimSpace(n.Title))
			}
		}
	}
	return ev, true
}
