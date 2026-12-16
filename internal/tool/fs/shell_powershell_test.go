package fs

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/infra/process"
	"github.com/genai-io/san/internal/tool"
)

// The command reaches PowerShell byte for byte: it travels in an environment
// variable, and the command line holds only a fixed Invoke-Expression.
func TestPowerShellArgsCarryTheScriptVerbatim(t *testing.T) {
	script := `Write-Output 'a"b\c' ; "中文"`
	args, env := powerShellArgs(script)
	if got := args[len(args)-1]; got != "Invoke-Expression $env:"+scriptEnvVar {
		t.Errorf("command line runs %q", got)
	}
	if len(env) != 1 || env[0] != scriptEnvVar+"="+script {
		t.Errorf("env = %q, want the script verbatim", env)
	}
}

// A script too long for an environment variable runs from a temp file
// instead, which removes itself when PowerShell runs it.
func TestPowerShellArgsMoveALongScriptToAFile(t *testing.T) {
	script := strings.Repeat("#", maxScriptEnvLen+1)
	args, env := powerShellArgs(script)
	if args[len(args)-2] != "-File" || env != nil {
		t.Fatalf("args = %q, env = %d entries; want -File and no env", args[:len(args)-1], len(env))
	}
	path := args[len(args)-1]
	defer os.Remove(path)
	body, err := os.ReadFile(path)
	if err != nil || !strings.HasSuffix(string(body), "\n"+script) {
		t.Fatalf("temp script does not end with the command (err %v)", err)
	}
}

func TestShellToolIsNamedForItsShell(t *testing.T) {
	bash := (&ShellTool{shell: process.Shell{Kind: process.ShellBash, Path: "/bin/bash"}}).Schema()
	if bash.Name != tool.ToolBash {
		t.Errorf("bash tool named %q", bash.Name)
	}
	ps := (&ShellTool{shell: process.Shell{Kind: process.ShellPowerShell, Path: `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`}}).Schema()
	if ps.Name != tool.ToolPowerShell {
		t.Errorf("PowerShell tool named %q", ps.Name)
	}
	if !strings.Contains(ps.Description, "Windows PowerShell 5.1") || !strings.Contains(ps.Description, "no && or ||") {
		t.Errorf("the PowerShell description does not say which shell it is or what it lacks:\n%s", ps.Description)
	}
}

// eachPowerShell runs fn under every PowerShell this machine has: pwsh and
// Windows PowerShell 5.1, which a stock Windows ships and which differs in
// encoding and operators. Windows CI has both; elsewhere it usually skips.
func eachPowerShell(t *testing.T, fn func(t *testing.T, sh *ShellTool)) {
	t.Helper()
	ran := false
	for _, name := range []string{"pwsh", "powershell"} {
		path, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		ran = true
		t.Run(name, func(t *testing.T) {
			fn(t, &ShellTool{shell: process.Shell{Kind: process.ShellPowerShell, Path: path}})
		})
	}
	if !ran {
		t.Skip("no PowerShell on this machine")
	}
}

func TestPowerShellRunsACommand(t *testing.T) {
	eachPowerShell(t, func(t *testing.T, sh *ShellTool) {
		result := sh.ExecuteApproved(context.Background(), map[string]any{
			"command": `Write-Output 'a"b\c'; Write-Output "中文 héllo"`,
		}, t.TempDir())
		if !result.Success {
			t.Fatalf("failed: %s %s", result.Error, result.Output)
		}
		for _, want := range []string{`a"b\c`, "中文 héllo"} {
			if !strings.Contains(result.Output, want) {
				t.Errorf("output %q lacks %q", result.Output, want)
			}
		}
	})
}

func TestPowerShellRunsAScriptPastTheEnvironmentCap(t *testing.T) {
	eachPowerShell(t, func(t *testing.T, sh *ShellTool) {
		result := sh.ExecuteApproved(context.Background(), map[string]any{
			"command": "# " + strings.Repeat("x", maxScriptEnvLen) + "\nWrite-Output 'long 中文'",
		}, t.TempDir())
		if !result.Success || !strings.Contains(result.Output, "long 中文") {
			t.Fatalf("Success=%v Error=%q Output=%q", result.Success, result.Error, result.Output)
		}
	})
}

func TestPowerShellReportsTheExitCodeOfANativeProgram(t *testing.T) {
	eachPowerShell(t, func(t *testing.T, sh *ShellTool) {
		// PowerShell itself, run as a native program that exits 3.
		result := sh.ExecuteApproved(context.Background(), map[string]any{
			"command": `& (Get-Process -Id $PID).Path -NoProfile -Command 'exit 3'`,
		}, t.TempDir())
		if result.Success || result.Error != "exit code 3" {
			t.Errorf("Success=%v Error=%q, want exit code 3", result.Success, result.Error)
		}
	})
}

func TestPowerShellTracksAChangedDirectory(t *testing.T) {
	eachPowerShell(t, func(t *testing.T, sh *ShellTool) {
		cwd := t.TempDir()
		sub := filepath.Join(cwd, "sub")
		if err := os.Mkdir(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		result := sh.ExecuteApproved(context.Background(), map[string]any{
			"command": "Set-Location sub",
		}, cwd)
		if !result.Success {
			t.Fatalf("failed: %s %s", result.Error, result.Output)
		}
		resp, _ := result.HookResponse.(map[string]any)
		got, _ := resp["cwd"].(string)
		want, _ := filepath.EvalSymlinks(sub)
		if resolved, _ := filepath.EvalSymlinks(got); resolved != want {
			t.Errorf("tracked cwd = %q, want %q", got, sub)
		}
	})
}

// Where policy locks PowerShell into Constrained Language Mode, .NET method
// calls and property setters fail, so the wrapper must get by on cmdlets: the
// command still succeeds, stderr stays plain text, and the cwd is written back.
func TestPowerShellScriptRunsInConstrainedLanguage(t *testing.T) {
	eachPowerShell(t, func(t *testing.T, sh *ShellTool) {
		dir := t.TempDir()
		cwdFile := filepath.Join(dir, "cwd")
		cmd := exec.Command(sh.shell.Path, "-NoProfile", "-NonInteractive", "-OutputFormat", "Text", "-Command",
			"$ExecutionContext.SessionState.LanguageMode = 'ConstrainedLanguage'; Invoke-Expression $env:SAN_TEST_SCRIPT")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"SAN_TEST_SCRIPT="+powerShellScript("Write-Output \"mode=$($ExecutionContext.SessionState.LanguageMode)\""),
			cwdFileEnvVar+"="+cwdFile)
		var stderr strings.Builder
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil || !strings.Contains(string(out), "mode=ConstrainedLanguage") {
			t.Fatalf("err=%v stdout=%q stderr=%q", err, out, stderr.String())
		}
		if strings.Contains(stderr.String(), "CLIXML") || strings.Contains(stderr.String(), "NotSupportedInConstrainedLanguage") {
			t.Errorf("stderr = %q", stderr.String())
		}
		want, _ := filepath.EvalSymlinks(dir)
		if got, _ := filepath.EvalSymlinks(readTrackedCwd(cwdFile, "")); got != want {
			t.Errorf("tracked cwd = %q, want %q", got, want)
		}
	})
}

// An error the command writes reaches the model as plain text: not the CLIXML
// PowerShell uses for a redirected stderr under -EncodedCommand, and without
// the color codes pwsh adds to it.
func TestPowerShellErrorsArePlainText(t *testing.T) {
	eachPowerShell(t, func(t *testing.T, sh *ShellTool) {
		result := sh.ExecuteApproved(context.Background(), map[string]any{
			"command": `Write-Error "boom-marker"; exit 2`,
		}, t.TempDir())
		out := result.Output + result.Error
		if !strings.Contains(out, "boom-marker") || strings.Contains(out, "CLIXML") || strings.Contains(out, "\x1b[") {
			t.Errorf("Success=%v Error=%q Output=%q", result.Success, result.Error, result.Output)
		}
	})
}

// In Constrained Language Mode the console encoding stays the system code
// page, so non-ASCII output arrives in it and must be decoded, not read as
// UTF-8.
func TestPowerShellOutputDecodesInConstrainedLanguage(t *testing.T) {
	eachPowerShell(t, func(t *testing.T, sh *ShellTool) {
		cmd := exec.Command(sh.shell.Path, "-NoProfile", "-NonInteractive", "-Command",
			"$ExecutionContext.SessionState.LanguageMode = 'ConstrainedLanguage'; Invoke-Expression $env:"+scriptEnvVar)
		cmd.Env = append(shellEnv(context.Background()), scriptEnvVar+"="+powerShellScript(`"caf$([char]0xE9)"`))
		out, err := cmd.Output()
		if got := decodeOutput(out); err != nil || !strings.Contains(got, "café") {
			t.Errorf("err=%v raw=% x decoded=%q", err, out, got)
		}
	})
}
