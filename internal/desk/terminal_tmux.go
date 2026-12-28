package desk

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const (
	tmuxDefaultTimeout = 4 * time.Second
	tmuxFieldSep       = "\x1f"
)

var tmuxPasteSeq atomic.Uint64

type tmuxCommandRunner func(ctx context.Context, stdin string, args ...string) ([]byte, error)
type tmuxProcessSnapshotFn func(ctx context.Context) map[int][]tmuxProcInfo

type tmuxProcInfo struct {
	PID   int
	PPID  int
	Comm  string
	Argv0 string
	Args  string
}

type TmuxBackend struct {
	bin        string
	selfPaneID string
	selfPID    int
	enterDelay time.Duration
	run        tmuxCommandRunner
	procSnap   tmuxProcessSnapshotFn
}

func NewTmuxBackend() *TmuxBackend {
	return &TmuxBackend{
		bin:        "tmux",
		selfPaneID: strings.TrimSpace(os.Getenv("TMUX_PANE")),
		selfPID:    os.Getpid(),
		enterDelay: 60 * time.Millisecond,
	}
}

func (t *TmuxBackend) Name() string { return "tmux" }

func (t *TmuxBackend) runCmd(ctx context.Context, stdin string, args ...string) ([]byte, error) {
	if t.run != nil {
		return t.run(ctx, stdin, args...)
	}
	return t.execCLI(ctx, stdin, args...)
}

func (t *TmuxBackend) execCLI(ctx context.Context, stdin string, args ...string) ([]byte, error) {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, tmuxDefaultTimeout)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, t.bin, args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return nil, fmt.Errorf("tmux %s: %s", strings.Join(args, " "), msg)
		}
		return nil, fmt.Errorf("tmux %s: %w", strings.Join(args, " "), err)
	}
	return stdout.Bytes(), nil
}

func (t *TmuxBackend) Available(ctx context.Context) bool {
	if t == nil {
		return false
	}
	if t.run == nil {
		if _, err := exec.LookPath(t.bin); err != nil {
			return false
		}
	}
	out, err := t.runCmd(ctx, "", "list-sessions", "-F", "#{session_id}")
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(out)) != ""
}

func (t *TmuxBackend) resolveCurrentSessionID(ctx context.Context) string {
	if t.selfPaneID == "" {
		return ""
	}
	out, err := t.runCmd(ctx, "", "display-message", "-p", "-t", t.selfPaneID, "#{session_id}")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func (t *TmuxBackend) ListPanes(ctx context.Context, scope TerminalScope) ([]TerminalPane, error) {
	format := strings.Join([]string{
		"#{session_id}",
		"#{session_name}",
		"#{window_id}",
		"#{window_name}",
		"#{pane_id}",
		"#{pane_pid}",
		"#{pane_current_command}",
		"#{pane_current_path}",
		"#{pane_title}",
		"#{pane_dead}",
	}, tmuxFieldSep)

	args := []string{"list-panes"}
	if scope == TerminalScopeCurrent {
		sid := t.resolveCurrentSessionID(ctx)
		if sid == "" {
			return nil, nil
		}
		args = append(args, "-s", "-t", sid)
	} else {
		args = append(args, "-a")
	}
	args = append(args, "-F", format)

	out, err := t.runCmd(ctx, "", args...)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	var childrenByPPID map[int][]tmuxProcInfo
	if t.procSnap != nil {
		childrenByPPID = t.procSnap(ctx)
	} else if t.run == nil {
		childrenByPPID = snapshotUnixProcessTree(ctx)
	}

	var panes []TerminalPane
	for _, rawLine := range strings.Split(strings.TrimRight(string(out), "\r\n"), "\n") {
		if rawLine == "" {
			continue
		}
		fields := strings.Split(rawLine, tmuxFieldSep)
		if len(fields) < 10 {
			continue
		}
		sessID := strings.TrimSpace(fields[0])
		sessName := strings.TrimSpace(fields[1])
		winID := strings.TrimSpace(fields[2])
		winName := strings.TrimSpace(fields[3])
		paneID := strings.TrimSpace(fields[4])
		panePID, _ := strconv.Atoi(strings.TrimSpace(fields[5]))
		curCmd := strings.TrimSpace(fields[6])
		cwd := strings.TrimSpace(fields[7])
		title := strings.TrimSpace(fields[8])
		paneDead := strings.TrimSpace(fields[9]) == "1"

		if paneDead || paneID == "" {
			continue
		}
		if t.selfPaneID != "" && paneID == t.selfPaneID {
			continue
		}
		if t.selfPID > 0 && panePID == t.selfPID {
			continue
		}

		fgPID := panePID
		ancestors := []int{}
		procName := curCmd
		invokedPath := ""
		argv0 := ""
		var candCmds []string
		if curCmd != "" {
			candCmds = append(candCmds, curCmd)
		}

		if panePID > 0 && len(childrenByPPID) > 0 {
			primary, chain, extraCmds, containsSelf := walkTmuxForegroundChild(panePID, t.selfPID, childrenByPPID)
			if containsSelf {
				continue
			}
			if primary.PID > 0 {
				fgPID = primary.PID
				ancestors = chain
				if primary.Comm != "" {
					procName = filepath.Base(primary.Comm)
				}
				invokedPath = extractScriptToken(primary.Args)
				argv0 = primary.Argv0
				candCmds = append(candCmds, extraCmds...)
			}
		}

		state := Idle
		if hasSpinnerRune(title) {
			state = Working
		}

		panes = append(panes, TerminalPane{
			Backend:       t.Name(),
			SessionID:     sessID,
			SessionLabel:  sessName,
			WindowID:      winID,
			PaneID:        paneID,
			Label:         winName,
			Title:         title,
			PID:           fgPID,
			AncestorPIDs:  ancestors,
			ProcessName:   procName,
			InvokedPath:   invokedPath,
			Argv0:         argv0,
			CandidateCmds: candCmds,
			CWD:           cwd,
			State:         state,
			Alive:         true,
		})
	}
	return panes, nil
}

func walkTmuxForegroundChild(rootPID, selfPID int, children map[int][]tmuxProcInfo) (primary tmuxProcInfo, chain []int, extraCmds []string, containsSelf bool) {
	visited := map[int]bool{rootPID: true}
	var allDesc []tmuxProcInfo
	var dfs func(pid int)
	dfs = func(pid int) {
		for _, ch := range children[pid] {
			if visited[ch.PID] {
				continue
			}
			visited[ch.PID] = true
			if selfPID > 0 && ch.PID == selfPID {
				containsSelf = true
			}
			allDesc = append(allDesc, ch)
			dfs(ch.PID)
		}
	}
	dfs(rootPID)
	if containsSelf || len(allDesc) == 0 {
		return tmuxProcInfo{}, nil, nil, containsSelf
	}
	// Prefer a direct child of the pane's shell (the actual launched agent such
	// as claude/codex/san) over deeper grandchildren (e.g. MCP servers or bash
	// tool subprocesses), while keeping every descendant PID in chain and every
	// process/script token in extraCmds for matching.
	direct := children[rootPID]
	if len(direct) > 0 {
		primary = direct[0]
		for _, d := range direct[1:] {
			if d.PID > primary.PID {
				primary = d
			}
		}
	} else {
		primary = allDesc[0]
	}
	chain = append(chain, rootPID)
	for _, d := range allDesc {
		chain = append(chain, d.PID)
		if d.Comm != "" {
			extraCmds = append(extraCmds, d.Comm)
		}
		if tok := extractScriptToken(d.Args); tok != "" {
			extraCmds = append(extraCmds, tok)
		}
	}
	return primary, chain, extraCmds, false
}

// extractScriptToken pulls the script/binary token for interpreter-hosted CLIs
// (e.g. "node /opt/homebrew/bin/claude --resume" -> "/opt/homebrew/bin/claude").
func extractScriptToken(args string) string {
	fields := strings.Fields(args)
	if len(fields) == 0 {
		return ""
	}
	first := baseProcessToken(fields[0])
	if !isScriptRuntime(first) {
		return fields[0]
	}
	for _, tok := range fields[1:] {
		if strings.HasPrefix(tok, "-") {
			continue
		}
		return tok
	}
	return fields[0]
}

func hasSpinnerRune(s string) bool {
	for _, r := range s {
		// Non-blank Unicode Braille Patterns U+2801..U+28FF used by CLI spinners.
		if r >= 0x2801 && r <= 0x28FF {
			return true
		}
	}
	return false
}

func snapshotUnixProcessTree(ctx context.Context) map[int][]tmuxProcInfo {
	if runtime.GOOS == "windows" {
		return nil
	}
	psCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(psCtx, "ps", "-eo", "pid=,ppid=,args=").Output()
	if err != nil {
		return nil
	}
	return parseUnixPSOutput(string(out))
}

func parseUnixPSOutput(raw string) map[int][]tmuxProcInfo {
	byPPID := map[int][]tmuxProcInfo{}
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		pid, err1 := strconv.Atoi(fields[0])
		ppid, err2 := strconv.Atoi(fields[1])
		if err1 != nil || err2 != nil || pid <= 0 {
			continue
		}
		argv0 := fields[2]
		args := strings.Join(fields[2:], " ")
		byPPID[ppid] = append(byPPID[ppid], tmuxProcInfo{
			PID:   pid,
			PPID:  ppid,
			Comm:  filepath.Base(argv0),
			Argv0: argv0,
			Args:  args,
		})
	}
	return byPPID
}

func (t *TmuxBackend) Capture(ctx context.Context, paneID string, maxLines, maxBytes int) (string, error) {
	paneID = strings.TrimSpace(paneID)
	if paneID == "" || strings.HasPrefix(paneID, "-") {
		return "", fmt.Errorf("invalid pane ID %q", paneID)
	}
	// Small tail captures (e.g. status probes) inspect only the visible pane
	// viewport so scrolled-off approval prompts never trigger false positives.
	args := []string{"capture-pane", "-p", "-J", "-t", paneID}
	if maxLines <= 0 || maxLines > 20 {
		historyLines := maxLines
		if historyLines < 200 {
			historyLines = 200
		}
		args = append(args, "-S", fmt.Sprintf("-%d", historyLines))
	}
	out, err := t.runCmd(ctx, "", args...)
	if err != nil {
		return "", err
	}
	return trimCaptureTail(string(out), maxLines, maxBytes), nil
}

func (t *TmuxBackend) SendText(ctx context.Context, paneID, text string) error {
	paneID = strings.TrimSpace(paneID)
	if paneID == "" || strings.HasPrefix(paneID, "-") {
		return fmt.Errorf("invalid pane ID %q", paneID)
	}
	payload := sanitizeTerminalInput(text)
	if payload == "" {
		return fmt.Errorf("message is empty after removing control characters")
	}
	hasNewline := strings.Contains(payload, "\n")
	if hasNewline {
		bufName := fmt.Sprintf("san-desk-%d-%d", t.selfPID, tmuxPasteSeq.Add(1))
		if _, err := t.runCmd(ctx, payload, "load-buffer", "-b", bufName, "-"); err != nil {
			return err
		}
		// -p lets tmux apply bracketed paste only when the target pane enabled it; -d deletes the temp buffer.
		if _, err := t.runCmd(ctx, "", "paste-buffer", "-d", "-p", "-b", bufName, "-t", paneID); err != nil {
			delCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			_, _ = t.runCmd(delCtx, "", "delete-buffer", "-b", bufName)
			cancel()
			return err
		}
	} else {
		if _, err := t.runCmd(ctx, "", "send-keys", "-t", paneID, "-l", "--", payload); err != nil {
			return err
		}
	}
	if t.enterDelay > 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(t.enterDelay):
		}
	}
	_, err := t.runCmd(ctx, "", "send-keys", "-t", paneID, "Enter")
	return err
}

func (t *TmuxBackend) SendInterrupt(ctx context.Context, paneID string) error {
	paneID = strings.TrimSpace(paneID)
	if paneID == "" || strings.HasPrefix(paneID, "-") {
		return fmt.Errorf("invalid pane ID %q", paneID)
	}
	_, err := t.runCmd(ctx, "", "send-keys", "-t", paneID, "C-c")
	return err
}

func (t *TmuxBackend) Focus(ctx context.Context, sessionID, paneID string) error {
	paneID = strings.TrimSpace(paneID)
	sessionID = strings.TrimSpace(sessionID)
	if paneID == "" || strings.HasPrefix(paneID, "-") {
		return fmt.Errorf("invalid pane ID %q", paneID)
	}
	if strings.HasPrefix(sessionID, "-") {
		return fmt.Errorf("invalid session ID %q", sessionID)
	}
	if _, err := t.runCmd(ctx, "", "select-window", "-t", paneID); err != nil {
		return err
	}
	if _, err := t.runCmd(ctx, "", "select-pane", "-t", paneID); err != nil {
		return err
	}
	if sessionID != "" {
		// Best-effort client switch; ignore when no tmux client is attached.
		_, _ = t.runCmd(ctx, "", "switch-client", "-t", sessionID)
	}
	return nil
}

func (t *TmuxBackend) WatchEvents(ctx context.Context, _ TerminalScope, _ func(TerminalEvent)) error {
	<-ctx.Done()
	return ctx.Err()
}
