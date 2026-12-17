//go:build unix

package fs

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/creack/pty"

	"github.com/genai-io/san/internal/infra/process"
	"github.com/genai-io/san/internal/tool"
)

const (
	// promptStallDelay is how long output must be quiet before a still-running
	// command is treated as waiting for input.
	promptStallDelay = 400 * time.Millisecond
	// maxAutoAnswers bounds how many prompts one command may raise, so a
	// misbehaving process can't loop us forever.
	maxAutoAnswers     = 12
	maxPromptLineBytes = 4096
	// eofByte is Ctrl-D: written to the pty it signals end-of-input to a command
	// blocked on read, without closing the master (which would not reliably wake
	// our reader on darwin) or killing a command that is not reading stdin.
	eofByte = 0x04
	// drainTimeout bounds the post-loop wait for the reader to close after the
	// process group is killed, so a child that escaped the group and still holds
	// the pty open can't hang us past the command timeout.
	drainTimeout = 2 * time.Second
)

// runInteractive runs cmd with a terminal for stdin only — stdout and stderr are
// plain pipes — then answers interactive prompts through responder and returns
// the combined output. Splitting the fds is deliberate: prompts gate on
// isatty(stdin) (still a tty, so they appear and can be answered), while pagers
// and full-screen/curses apps gate on isatty(stdout) (now a pipe, so `git diff`,
// `less`, `man`, `vim`, … never engage and can never wedge the call). A skipped
// or unanswerable prompt is sent EOF (not a kill) so a real prompt aborts while a
// command working silently keeps running; a cancelled ctx kills the whole process
// group so descendants holding a fd are reaped too.
func runInteractive(ctx context.Context, command string, cmd *exec.Cmd, responder BashPromptResponder, progress *outputProgress) (string, error) {
	cmd.WaitDelay = 5 * time.Second // backstop for Wait if a child keeps a fd open

	// stdin: a pty slave, so isatty(stdin) is true and prompts fire; we write
	// answers to the master (ptmx).
	ptmx, pts, err := pty.Open()
	if err != nil {
		return "", err
	}
	defer func() { _ = ptmx.Close() }()

	// stdout+stderr: one pipe. isatty(stdout) is false, so nothing pages or draws
	// full-screen; the reader below watches this stream for prompt text.
	outR, outW, err := os.Pipe()
	if err != nil {
		_ = pts.Close()
		return "", err
	}
	defer func() { _ = outR.Close() }()

	cmd.Stdin = pts
	cmd.Stdout = outW
	cmd.Stderr = outW
	// New session (no controlling terminal): /dev/tty grabs fail fast instead of
	// stealing the parent TUI's terminal, and the session leader is a process-group
	// leader TerminateGroup can reap.
	process.DetachSession(cmd)

	if err := cmd.Start(); err != nil {
		_ = pts.Close()
		_ = outW.Close()
		return "", err
	}
	// Drop the parent's copies of the child's fds: the child owns the pts, and
	// closing outW lets the reader see EOF once the child (and any fd-inheriting
	// descendant) exits.
	_ = pts.Close()
	_ = outW.Close()

	chunks := make(chan []byte, 16)
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := outR.Read(buf)
			if n > 0 {
				chunks <- append([]byte(nil), buf[:n]...)
			}
			if err != nil {
				close(chunks)
				return
			}
		}
	}()

	var out outputCapture
	capture := progress.tee(&out)
	var pending bytes.Buffer
	var signals promptSignals
	chooser, hasChooser := responder.(tool.BashPromptChooser)
	answers := 0
	stoppedAnswering := false
	var deferred *deferredPromptReply

	timer := time.NewTimer(promptStallDelay)
	defer timer.Stop()
	rearm := func() {
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(promptStallDelay)
	}
	recordOutput := func(b []byte) {
		_, _ = capture.Write(b)
		pending.Write(b)
		if hasChooser && !stoppedAnswering && !signals.unsafe {
			if i := bytes.LastIndexAny(pending.Bytes(), "\r\n"); i >= 0 {
				signals.observe(string(pending.Bytes()[:i]))
			}
		}
		trimToLine(&pending)
		if pending.Len() == maxPromptLineBytes {
			// A truncated line could have hidden a destructive warning.
			signals.unsafe = true
		}
		if deferred != nil && deferred.choice != "" {
			if len(deferred.output)+len(b) > maxPromptLineBytes {
				deferred.choice = "" // cannot classify truncated output
			} else {
				deferred.output = append(deferred.output, b...)
			}
		}
		rearm()
	}
	writeReply := func(input string, ok bool) {
		if ctx.Err() != nil || !processAlive(cmd) {
			return
		}
		if ok {
			_, _ = ptmx.Write([]byte(input + "\n"))
		} else {
			// EOF unblocks a waiting reader without killing a working command.
			_, _ = ptmx.Write([]byte{eofByte})
			stoppedAnswering = true
		}
		pending.Reset()
		signals = promptSignals{}
		rearm()
	}

loop:
	for {
		select {
		case <-ctx.Done():
			// Kill the whole process group, not just bash: a child holding the
			// pty slave open (sleep, a dev server) must die too, or the reader
			// never sees EOF and the drain below blocks past the timeout.
			_ = process.TerminateGroup(cmd, syscall.SIGKILL)
			break loop

		case b, ok := <-chunks:
			if !ok {
				break loop // process finished and closed the pty
			}
			recordOutput(b)

		case <-timer.C:
			// Output went quiet. Only a tail that heuristically looks like a prompt
			// is treated as waiting for input; a command working silently (a slow
			// build, a test run) is left to keep running.
			if stoppedAnswering || !processAlive(cmd) {
				rearm()
				continue
			}
			prompt := lastLine(pending.String())
			reply := deferred
			deferred = nil
			if !looksLikePrompt(prompt) {
				if reply != nil {
					// Fail closed on ambiguous output without stranding the reader.
					writeReply(reply.choice, reply.canResume())
				} else {
					rearm()
				}
				continue
			}

			if ctx.Err() != nil {
				continue
			}
			var input string
			var ok, typedChoice bool
			if answers < maxAutoAnswers {
				answers++
				switch {
				case isSecretPrompt(prompt):
					input, ok = responder.RequestSecret(ctx, prompt)
				default:
					if human, hasHuman := responder.(tool.BashHumanPromptResponder); hasHuman {
						input, ok = human.RequestAnswer(ctx, command, prompt)
					} else if hasChooser && pending.Len() < maxPromptLineBytes {
						// A truncated line might have lost a credential marker.
						input = signals.choose(ctx, chooser, command, prompt, answers)
						ok = input != ""
						typedChoice = ok
					}
				}
			}
			// A replacement prompt can arrive in several chunks. Never carry
			// credentials or free text over to a potentially different reader.
			select {
			case b, open := <-chunks:
				if !open {
					break loop
				}
				// A replacement must not inherit the previous prompt or its signals.
				pending.Reset()
				signals = promptSignals{}
				deferred = &deferredPromptReply{}
				if typedChoice {
					deferred.choice = input
				}
				recordOutput(b)
			default:
				writeReply(input, ok)
			}
		}
	}

	// Drain remaining output, but bound the wait: if a child escaped the process
	// group and still holds the pty open, the reader never sees EOF — give up
	// rather than block ExecuteApproved past its timeout.
	drainDeadline := time.NewTimer(drainTimeout)
	defer drainDeadline.Stop()
drainLoop:
	for {
		select {
		case b, ok := <-chunks:
			if !ok {
				break drainLoop
			}
			_, _ = capture.Write(b)
		case <-drainDeadline.C:
			break drainLoop
		}
	}

	werr := cmd.Wait()
	if ctx.Err() != nil {
		return out.String(), ctx.Err()
	}
	return out.String(), werr
}

// runWithResponder is the unix interactive path: it runs cmd on a pty and answers
// its prompts through responder, always handling the command. The platform-split
// partner (bash_interactive_other.go) returns handled=false off unix so bash
// falls back to its normal execution path.
func runWithResponder(ctx context.Context, command string, cmd *exec.Cmd, responder BashPromptResponder, progress *outputProgress) (string, bool, error) {
	out, err := runInteractive(ctx, command, cmd, responder, progress)
	return out, true, err
}

// processAlive reports whether the command's process is still running, without
// reaping it (signal 0 performs error checking only).
func processAlive(cmd *exec.Cmd) bool {
	if cmd.Process == nil {
		return false
	}
	return cmd.Process.Signal(syscall.Signal(0)) == nil
}

// secretPromptMarkers identify a prompt asking for a credential. Matching one
// routes the prompt to RequestSecret so the value never reaches a model.
var secretPromptMarkers = []string{"password", "passphrase", "[sudo]", "secret key", "pin:"}

// isSecretPrompt reports whether a prompt is asking for a credential.
func isSecretPrompt(prompt string) bool {
	lower := strings.ToLower(prompt)
	for _, m := range secretPromptMarkers {
		if strings.Contains(lower, m) {
			return true
		}
	}
	return false
}

// trimToLine drops everything up to and including the last newline (\n or \r),
// keeping only the current unfinished line. A prompt has no trailing newline, so
// this bounds the pending buffer and keeps a completed line from being read as a
// prompt.
func trimToLine(pending *bytes.Buffer) {
	b := pending.Bytes()
	if i := bytes.LastIndexAny(b, "\r\n"); i >= 0 {
		tail := append([]byte(nil), b[i+1:]...)
		pending.Reset()
		pending.Write(tail)
	}
	if pending.Len() > maxPromptLineBytes {
		b := pending.Bytes()
		pending.Truncate(copy(b, b[len(b)-maxPromptLineBytes:]))
	}
}

// lastLine returns the last non-blank line of s, trimmed. pending is bounded to a
// single line by trimToLine, so this operates on a small buffer.
func lastLine(s string) string {
	end := len(s)
	for end > 0 {
		if c := s[end-1]; c == '\n' || c == '\r' || c == ' ' || c == '\t' {
			end--
			continue
		}
		break
	}
	start := end
	for start > 0 && s[start-1] != '\n' && s[start-1] != '\r' {
		start--
	}
	return strings.TrimSpace(s[start:end])
}

// Output can span several pipe reads. Wait for the quiet tail before deciding
// whether a replacement prompt superseded the original typed choice.
type deferredPromptReply struct {
	choice string
	output []byte
}

func (r *deferredPromptReply) canResume() bool {
	if r.choice == "" || !bytes.HasSuffix(r.output, []byte("\n")) {
		return false
	}
	text := strings.TrimSpace(string(r.output))
	if text == "" || isSecretPrompt(text) || destructiveOutput(text) || strings.Contains(text, "\r") {
		return false
	}
	for line := range strings.SplitSeq(text, "\n") {
		if looksLikePrompt(strings.TrimSpace(line)) {
			return false
		}
	}
	return true
}

// looksLikePrompt is a heuristic — it reports whether a stalled line's tail
// looks like an interactive prompt (ends with ? : ] ) >), not reliable prompt
// detection. It only gates the answer loop; a false positive is harmless because
// a declined prompt is sent EOF rather than killing the command.
func looksLikePrompt(line string) bool {
	if line == "" {
		return false
	}
	switch line[len(line)-1] {
	case '?', ':', ']', ')', '>':
		return true
	}
	return false
}
