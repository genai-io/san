//go:build unix

package fs

import (
	"bytes"
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"

	coretool "github.com/genai-io/san/internal/tool"
	"github.com/genai-io/san/internal/tool/toolresult"
)

type fakeResponder struct {
	answer      string
	answerOK    bool
	secret      string
	secretOK    bool
	answerCalls int
	secretCalls int
	lastPrompt  string
}

func (f *fakeResponder) RequestAnswer(_ context.Context, _, prompt string) (string, bool) {
	f.answerCalls++
	f.lastPrompt = prompt
	return f.answer, f.answerOK
}

func (f *fakeResponder) RequestSecret(_ context.Context, prompt string) (string, bool) {
	f.secretCalls++
	f.lastPrompt = prompt
	return f.secret, f.secretOK
}

type choiceResponder struct {
	choose func(context.Context, coretool.BashPrompt) coretool.BashPromptChoice
	secret string
}

func (r choiceResponder) Choose(ctx context.Context, _ string, prompt coretool.BashPrompt) coretool.BashPromptChoice {
	return r.choose(ctx, prompt)
}

func (r choiceResponder) RequestSecret(context.Context, string) (string, bool) {
	return r.secret, r.secret != ""
}

func TestRunInteractiveTypedChoice(t *testing.T) {
	for _, tt := range []struct {
		prompt string
		choice coretool.BashPromptChoice
		want   string
		calls  int
	}{
		{"Continue? [Y/n]", coretool.BashPromptYes, "got=y", 1},
		{"Continue? (Y/N):", coretool.BashPromptNo, "got=n", 1},
		{"Continue? [YES/no]", coretool.BashPromptYes, "got=yes", 1},
		{"Continue? (yes/NO)", coretool.BashPromptNo, "got=no", 1},
		{"Continue? y/n:", coretool.BashPromptYes, "eof", 0},
		{"Continue? [y/n/all]", coretool.BashPromptYes, "eof", 0},
		{"Your name:", coretool.BashPromptYes, "eof", 0},
		{"Continue? [y/N]", coretool.BashPromptChoice("y\nother"), "eof", 1},
		{"Continue? [y/N]", "", "eof", 1},
		{"Password [yes/no]:", coretool.BashPromptNo, "got=from-human", 0},
	} {
		t.Run(tt.prompt+"/"+tt.want, func(t *testing.T) {
			calls := 0
			r := choiceResponder{secret: "from-human", choose: func(_ context.Context, prompt coretool.BashPrompt) coretool.BashPromptChoice {
				calls++
				if prompt.Text != tt.prompt || prompt.Index != 1 || len(prompt.Signals) != 1 || prompt.Signals[0] != "install_dependencies" {
					t.Errorf("unexpected context for %q: %+v", tt.prompt, prompt)
				}
				return tt.choice
			}}
			out := runScript(t, `echo 'Installing dependencies'; if read -r -p "`+tt.prompt+` " a; then echo "got=$a"; else echo eof; fi`, r)
			if !strings.HasSuffix(out, tt.want+"\n") || calls != tt.calls {
				t.Fatalf("out=%q, calls=%d; want suffix %q, calls=%d", out, calls, tt.want, tt.calls)
			}
		})
	}
}

func TestRunInteractivePromptIsolation(t *testing.T) {
	var prompts []coretool.BashPrompt
	r := choiceResponder{secret: "human-only", choose: func(_ context.Context, p coretool.BashPrompt) coretool.BashPromptChoice {
		prompts = append(prompts, p)
		return coretool.BashPromptYes
	}}
	out := runScript(t, `
		read -s -p 'Password: ' pw
		printf 'log: %s\nInstalling dep' "$pw"
		sleep 0.05
		printf 'endencies\r\nprivate log\n'
		read -p 'Continue? [Y/n] ' a
		read -p 'Show details? [y/n] ' b
		if ! read -p 'Continue? [Y/n] ' c; then echo "eof $a $b"; fi`, r)
	if !strings.HasSuffix(out, "eof y y\n") || len(prompts) != 2 {
		t.Fatalf("expected two choices then EOF, got %d choices", len(prompts))
	}
	if p := prompts[0]; p.Index != 2 || p.Text != "Continue? [Y/n]" || len(p.Signals) != 1 || p.Signals[0] != "install_dependencies" {
		t.Error("expected only normalized install evidence after secret prompt")
	}
	if p := prompts[1]; p.Index != 3 || p.Text != "Show details? [y/n]" || len(p.Signals) != 0 {
		t.Error("unexpected context on subsequent prompt")
	}
}

func TestRunInteractiveDeclinesUnsafeChoices(t *testing.T) {
	for _, text := range []string{
		"Do you want to continue? [Y/n]",
		"Overwrite config? [y/n]",
		"Installing dependencies\nAPI_TOKEN=private Continue? [y/n]",
		"Installing dependencies\nWill delete " + strings.Repeat("x", maxPromptLineBytes*2) + "\nContinue? [y/n]",
		"Installing dependencies\nExisting files will be overwritten\nContinue? [y/n]",
		"Will delete files\nInstall dependencies\nProceed? [Y/n]",
		"log: install dependencies\nProceed? [y/n]",
		"Installing dependencies\n" + strings.Repeat("status\n", 8) + "Continue? [y/n]",
	} {
		r := choiceResponder{choose: func(context.Context, coretool.BashPrompt) coretool.BashPromptChoice {
			t.Errorf("dispatched unsafe prompt: %q", text)
			return coretool.BashPromptYes
		}}
		out := runScript(t, `if ! read -p '`+text+` ' a; then echo eof; fi`, r)
		if !strings.HasSuffix(out, "eof\n") {
			t.Errorf("expected EOF, got %q", out)
		}
	}
}

func TestDeferredPromptReplyRejectsAmbiguousOutput(t *testing.T) {
	for _, text := range []string{"\n", "partial", "Continue? [y/n]\nstatus\n", "Password required\n", "Will overwrite files\n", "progress\rstatus\n"} {
		r := deferredPromptReply{choice: "yes", output: []byte(text)}
		if r.canResume() {
			t.Errorf("would reuse a prior choice after %q", text)
		}
	}
}

func TestRunInteractiveStatusDuringChoice(t *testing.T) {
	for _, tc := range []struct {
		choice coretool.BashPromptChoice
		want   string
	}{
		{coretool.BashPromptYes, "got=y"},
		{"", "eof"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			r := choiceResponder{choose: func(context.Context, coretool.BashPrompt) coretool.BashPromptChoice {
				time.Sleep(time.Second)
				return tc.choice
			}}
			out := runScript(t, `echo 'Install dependencies'; (sleep 0.8; echo status >&2) & if read -p 'Continue? [y/n] ' a; then echo "got=$a"; else echo eof; fi`, r)
			if !strings.HasSuffix(out, "status\n"+tc.want+"\n") {
				t.Fatalf("status output stranded the reader: %q", out)
			}
		})
	}
}

func TestRunInteractiveDiscardsSupersededChoice(t *testing.T) {
	for _, stale := range []coretool.BashPromptChoice{coretool.BashPromptYes, ""} {
		t.Run(string(stale), func(t *testing.T) {
			calls := 0
			r := choiceResponder{choose: func(_ context.Context, prompt coretool.BashPrompt) coretool.BashPromptChoice {
				calls++
				if prompt.Index != calls || len(prompt.Signals) != 2-calls {
					t.Fatalf("stale prompt context: %+v", prompt)
				}
				if strings.HasPrefix(prompt.Text, "First?") {
					time.Sleep(time.Second)
					return stale
				}
				return coretool.BashPromptNo
			}}
			out := runScript(t, `echo 'Install dependencies'; read -t 1 -p 'First? [y/n] ' a; printf '\n'; if read -p 'Second? [yes/no] ' b; then echo "second=$b"; else echo eof; fi`, r)
			if !strings.HasSuffix(out, "second=no\n") || calls != 2 {
				t.Fatalf("expected two prompts and only the second reply, got calls=%d, out=%q", calls, out)
			}
		})
	}
}

func runScript(t *testing.T, script string, r BashPromptResponder) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.Command("bash", "-c", script)
	out, _ := runInteractive(ctx, script, cmd, r, &outputProgress{})
	return out
}

func Test_runInteractive_answersNonSecretPrompt(t *testing.T) {
	r := &fakeResponder{answer: "yes", answerOK: true}
	out := runScript(t, `read -p "Continue? [y/N] " a; echo "answer=$a"`, r)

	if !strings.Contains(out, "answer=yes") {
		t.Errorf("output %q missing answer=yes", out)
	}
	if r.answerCalls != 1 || r.secretCalls != 0 {
		t.Errorf("calls: answer=%d secret=%d, want 1/0", r.answerCalls, r.secretCalls)
	}
	if !strings.Contains(r.lastPrompt, "Continue?") {
		t.Errorf("prompt seen = %q, want the Continue? prompt", r.lastPrompt)
	}
}

func Test_runInteractive_secretPromptUsesRequestSecret(t *testing.T) {
	r := &fakeResponder{secret: "hunter2", secretOK: true}
	out := runScript(t, `read -s -p "Password: " p; echo; echo "len=${#p}"`, r)

	if !strings.Contains(out, "len=7") {
		t.Errorf("output %q missing len=7 (secret not delivered)", out)
	}
	if r.secretCalls != 1 || r.answerCalls != 0 {
		t.Errorf("calls: secret=%d answer=%d, want 1/0 (password must not go to RequestAnswer)", r.secretCalls, r.answerCalls)
	}
	if strings.Contains(out, "hunter2") {
		t.Errorf("secret value leaked into output: %q", out)
	}
}

func Test_runInteractive_skipSendsEOF(t *testing.T) {
	// When the reviewer declines, the command receives EOF (not the answer) and
	// is not killed: a real prompt's read returns EOF, a working command is
	// unaffected.
	r := &fakeResponder{answer: "y", answerOK: false}
	out := runScript(t, `if read -p "x? " a; then echo "got=$a"; else echo eof; fi`, r)

	if r.answerCalls != 1 {
		t.Errorf("answerCalls = %d, want 1", r.answerCalls)
	}
	if strings.Contains(out, "got=y") {
		t.Errorf("declined prompt must not receive the answer: %q", out)
	}
	if !strings.Contains(out, "eof") {
		t.Errorf("read should hit EOF on a declined prompt: %q", out)
	}
}

func Test_runInteractive_completedColonLineNotConsulted(t *testing.T) {
	// A completed line ending in ':' (it has a trailing newline) is not a prompt —
	// trimToLine drops it, so the reviewer is never even consulted.
	r := &fakeResponder{answerOK: false}
	out := runScript(t, `echo "Building:"; sleep 0.6; echo done`, r)

	if !strings.Contains(out, "done") {
		t.Errorf("output %q: command should finish", out)
	}
	if r.answerCalls != 0 {
		t.Errorf("answerCalls = %d, want 0 (a completed line is not a prompt)", r.answerCalls)
	}
}

func Test_runInteractive_promptLikeFalsePositiveNotKilled(t *testing.T) {
	// A ':'-terminated tail with no trailing newline trips the heuristic and
	// consults the reviewer; when it declines, EOF is sent (not a kill), so a
	// command that is merely working finishes.
	r := &fakeResponder{answerOK: false}
	out := runScript(t, `printf "Building: "; sleep 0.6; echo done`, r)

	if !strings.Contains(out, "done") {
		t.Errorf("output %q: a declined false-positive must not kill the command", out)
	}
	if r.answerCalls != 1 {
		t.Errorf("answerCalls = %d, want 1 (prompt-like tail consulted the reviewer)", r.answerCalls)
	}
}

func Test_runInteractive_timeoutReapsChildHoldingPTY(t *testing.T) {
	// A backgrounded child keeps the pty slave open. On timeout the whole process
	// group is killed and the drain is bounded, so runInteractive returns promptly
	// instead of blocking until the child (sleep 30) exits.
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	cmd := exec.Command("bash", "-c", `sleep 30 & echo started; wait`)

	done := make(chan struct{})
	go func() {
		_, _ = runInteractive(ctx, "sleep", cmd, &fakeResponder{}, &outputProgress{})
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(6 * time.Second):
		t.Fatal("runInteractive hung past the timeout with a child holding the pty")
	}
}

func Test_runInteractive_stdinIsTTYButStdoutIsPipe(t *testing.T) {
	// The core of the split-fd fix: stdin is a terminal (so prompts still fire and
	// can be answered) while stdout is a pipe (so pagers/curses never engage). The
	// second line simulates a pager: `cat` blocks reading stdin forever *only* when
	// stdout is a tty. Under the old full-pty path this hung to the timeout; with a
	// pipe stdout it takes the else branch and returns at once.
	r := &fakeResponder{}
	script := "[ -t 0 ] && echo stdin-tty || echo stdin-pipe\n" +
		"if [ -t 1 ]; then cat; else echo stdout-pipe; fi"
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.Command("bash", "-c", script)
	out, err := runInteractive(ctx, script, cmd, r, &outputProgress{})
	if err != nil {
		t.Fatalf("runInteractive errored (a hang would surface as a timeout here): %v (out=%q)", err, out)
	}
	if !strings.Contains(out, "stdin-tty") {
		t.Errorf("stdin must stay a tty so prompts still work; out=%q", out)
	}
	if !strings.Contains(out, "stdout-pipe") {
		t.Errorf("stdout must be a pipe so pagers never engage; out=%q", out)
	}
}

func Test_trimToLine(t *testing.T) {
	cases := map[string]string{
		"foo\nbar":        "bar",
		"foo\r\nPrompt: ": "Prompt: ",
		"no newline":      "no newline",
		"a\nb\rc":         "c",
		"":                "",
		"done\n":          "",
	}
	for in, want := range cases {
		var b bytes.Buffer
		b.WriteString(in)
		trimToLine(&b)
		if got := b.String(); got != want {
			t.Errorf("trimToLine(%q) = %q, want %q", in, got, want)
		}
	}
	var long bytes.Buffer
	long.WriteString(strings.Repeat("x", 10000) + "Password:")
	trimToLine(&long)
	if long.Len() > 4096 || !strings.HasSuffix(long.String(), "Password:") {
		t.Fatal("unfinished prompt line is not bounded")
	}
}

func TestRunInteractiveCapsOutputAndStillAnswersLaterPrompt(t *testing.T) {
	r := &fakeResponder{answer: "yes", answerOK: true}
	out := runScript(t, `yes audit | head -c 2097152; read -p "Continue? " a; [ "$a" = yes ]`, r)
	if len(out) > maxShellOutputBytes+1 || r.answerCalls != 1 {
		t.Fatalf("retained = %d, prompts = %d", len(out), r.answerCalls)
	}
}

func TestLargeOutputCountAndTailWithResponder(t *testing.T) {
	r := &fakeResponder{}
	interactive := coretool.ContextWithBashPromptResponderProvider(t.Context(), func(context.Context) coretool.BashPromptResponder { return r })
	for _, ctx := range []context.Context{t.Context(), interactive} {
		result := bashTool(t).ExecuteApproved(ctx, map[string]any{"command": "seq 1 8000"}, t.TempDir())
		if result.Metadata.Subtitle != "8000 lines (truncated)" {
			t.Errorf("multiline subtitle %q", result.Metadata.Subtitle)
		}
		longLine := bashTool(t).ExecuteApproved(ctx, map[string]any{"command": "printf '%040000d' 1"}, t.TempDir())
		if !longLine.Success || longLine.Metadata.Subtitle != "1 line (truncated)" {
			t.Errorf("single-line subtitle %q", longLine.Metadata.Subtitle)
		}
		d, ok := result.Details.(toolresult.BashDetails)
		if !result.Success || !ok || d.LineCount != 8000 || !strings.HasSuffix(d.Tail, "7999\n8000\n") || !d.TailTruncated || !strings.HasSuffix(result.Output, "(output truncated)") || r.answerCalls+r.secretCalls != 0 {
			t.Errorf("success=%v lines=%d tail=%q", result.Success, d.LineCount, d.Tail)
		}
	}
}

func TestBashExecuteApproved_usesBashPromptResponderFromContext(t *testing.T) {
	r := &fakeResponder{answer: "yes", answerOK: true}
	ctx := coretool.ContextWithBashPromptResponderProvider(context.Background(), func(context.Context) coretool.BashPromptResponder {
		return r
	})
	result := (&ShellTool{}).ExecuteApproved(ctx, map[string]any{
		"command":    `printf 'Continue? [y/N] '; read -r a; echo "answer=$a"`,
		"timeout_ms": 2000,
	}, t.TempDir())

	if !result.Success {
		t.Fatalf("ExecuteApproved failed: error=%q output=%q", result.Error, result.Output)
	}
	if !strings.Contains(result.Output, "answer=yes") {
		t.Errorf("output %q missing answer=yes", result.Output)
	}
	if r.answerCalls != 1 {
		t.Errorf("answerCalls = %d, want 1", r.answerCalls)
	}
}

func Test_runInteractive_nonPromptStallNotKilled(t *testing.T) {
	// A command that prints a non-prompt line, goes quiet past the stall delay,
	// then finishes must not be mistaken for a prompt and killed.
	r := &fakeResponder{answer: "y", answerOK: true}
	out := runScript(t, `echo working; sleep 0.6; echo done`, r)

	if !strings.Contains(out, "done") {
		t.Errorf("output %q: command should run to completion, not be killed", out)
	}
	if r.answerCalls != 0 || r.secretCalls != 0 {
		t.Errorf("calls: answer=%d secret=%d, want 0/0 (non-prompt output must not trigger the responder)", r.answerCalls, r.secretCalls)
	}
}

func Test_looksLikePrompt(t *testing.T) {
	for _, s := range []string{"Continue? [y/N]", "Password:", "Proceed (yes/no)", "prompt>", "Overwrite? [Y/n]"} {
		if !looksLikePrompt(s) {
			t.Errorf("looksLikePrompt(%q) = false, want true", s)
		}
	}
	for _, s := range []string{"", "=== RUN   TestFoo", "added 42 packages", "Compiling main.go", "working"} {
		if looksLikePrompt(s) {
			t.Errorf("looksLikePrompt(%q) = true, want false", s)
		}
	}
}

func Test_lastLine(t *testing.T) {
	cases := map[string]string{
		"Password: ":                 "Password:",
		"foo\nbar\nContinue? [y/N] ": "Continue? [y/N]",
		"line\r\nprompt> ":           "prompt>",
		"trailing\n\n\n":             "trailing",
		"":                           "",
	}
	for in, want := range cases {
		if got := lastLine(in); got != want {
			t.Errorf("lastLine(%q) = %q, want %q", in, got, want)
		}
	}
}

func Test_isSecretPrompt(t *testing.T) {
	secret := []string{"Password:", "[sudo] password for me:", "Enter passphrase for key:", "Enter PIN:"}
	notSecret := []string{"Continue? [y/N]", "Overwrite existing file?", "Proceed (yes/no)?"}
	for _, p := range secret {
		if !isSecretPrompt(p) {
			t.Errorf("isSecretPrompt(%q) = false, want true", p)
		}
	}
	for _, p := range notSecret {
		if isSecretPrompt(p) {
			t.Errorf("isSecretPrompt(%q) = true, want false", p)
		}
	}
}
