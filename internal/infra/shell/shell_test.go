package shell

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"testing"
)

// The layouts Git for Windows is found in, and the WSL stubs that must never
// be taken for it. Paths are built with the host's separator so the search
// logic runs the same off Windows.
func TestFindGitBash(t *testing.T) {
	programFiles := filepath.Join("C:", "Program Files")
	installed := filepath.Join(programFiles, "Git", "bin", "bash.exe")
	system32Bash := filepath.Join("C:", "Windows", "System32", "bash.exe")

	cases := []struct {
		name   string
		onPath map[string]string
		env    map[string]string
		files  []string
		want   string
	}{
		{
			name:   "beside the git on PATH",
			onPath: map[string]string{"git": filepath.Join("D:", "tools", "Git", "cmd", "git.exe")},
			files:  []string{filepath.Join("D:", "tools", "Git", "bin", "bash.exe")},
			want:   filepath.Join("D:", "tools", "Git", "bin", "bash.exe"),
		},
		{
			name:  "the default install when git is not on PATH",
			env:   map[string]string{"ProgramFiles": programFiles},
			files: []string{installed},
			want:  installed,
		},
		{
			name:   "never the WSL launcher in System32",
			onPath: map[string]string{"bash": system32Bash},
			env:    map[string]string{"SystemRoot": filepath.Join("C:", "Windows")},
			want:   "",
		},
		{
			name:   "never the WindowsApps alias",
			onPath: map[string]string{"bash": filepath.Join("C:", "Users", "me", "AppData", "Local", "Microsoft", "WindowsApps", "bash.exe")},
			want:   "",
		},
		{
			name:   "a bash on PATH that is neither",
			onPath: map[string]string{"bash": filepath.Join("C:", "msys64", "usr", "bin", "bash.exe")},
			env:    map[string]string{"SystemRoot": filepath.Join("C:", "Windows")},
			want:   filepath.Join("C:", "msys64", "usr", "bin", "bash.exe"),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lookPath := func(name string) (string, error) {
				if path, ok := tc.onPath[name]; ok {
					return path, nil
				}
				return "", errors.New("not found")
			}
			getenv := func(key string) string { return tc.env[key] }
			exists := func(path string) bool { return slices.Contains(tc.files, path) }
			if got := findGitBash(lookPath, getenv, exists); got != tc.want {
				t.Errorf("findGitBash() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestShellNamesWhichPowerShell(t *testing.T) {
	for path, want := range map[string]string{
		filepath.Join("C:", "Program Files", "PowerShell", "7", "pwsh.exe"):                       "PowerShell 7 (pwsh)",
		filepath.Join("C:", "Windows", "System32", "WindowsPowerShell", "v1.0", "powershell.exe"): "Windows PowerShell 5.1",
	} {
		if got := (Shell{Kind: ShellPowerShell, Path: path}).String(); got != want {
			t.Errorf("%s = %q, want %q", path, got, want)
		}
	}
	if got := (Shell{Kind: ShellBash, Path: "/bin/bash"}).String(); got != "bash" {
		t.Errorf("bash = %q", got)
	}
}

func TestShellIsPowerShell51(t *testing.T) {
	for _, tc := range []struct {
		shell Shell
		want  bool
	}{
		{Shell{Kind: ShellPowerShell, Path: filepath.Join("C:", "Windows", "System32", "WindowsPowerShell", "v1.0", "powershell.exe")}, true},
		{Shell{Kind: ShellPowerShell, Path: filepath.Join("C:", "Program Files", "PowerShell", "7", "pwsh.exe")}, false},
		{Shell{Kind: ShellBash, Path: "/bin/bash"}, false},
		{Shell{Kind: ShellZsh, Path: "/bin/zsh"}, false},
	} {
		if got := tc.shell.IsPowerShell51(); got != tc.want {
			t.Errorf("%+v.IsPowerShell51() = %v, want %v", tc.shell, got, tc.want)
		}
	}
}

func TestShellHasCommandForPlatform(t *testing.T) {
	notFound := func(string) (string, error) { return "", os.ErrNotExist }
	gitRoot := filepath.Join(t.TempDir(), "Git")
	binBash := Shell{Kind: ShellBash, Path: filepath.Join(gitRoot, "bin", "bash.exe")}
	usrBinBash := Shell{Kind: ShellBash, Path: filepath.Join(gitRoot, "usr", "bin", "bash.exe")}
	bundledGrep := filepath.Join(gitRoot, "usr", "bin", "grep.exe")
	bundledWhich := filepath.Join(gitRoot, "usr", "bin", "which")
	exists := func(p string) bool { return p == bundledGrep || p == bundledWhich }

	if !(Shell{Kind: ShellZsh, Path: "/bin/zsh"}).hasCommandForPlatform("rg", "darwin", func(name string) (string, error) {
		if name == "rg" {
			return "/opt/homebrew/bin/rg", nil
		}
		return "", os.ErrNotExist
	}, func(string) bool { return false }) {
		t.Fatal("expected PATH lookup hit to return true")
	}
	if (Shell{Kind: ShellZsh, Path: "/bin/zsh"}).hasCommandForPlatform("rg", "darwin", notFound, func(string) bool { return true }) {
		t.Fatal("Unix shell should not fall back to Git Bash tool directories")
	}
	if binBash.hasCommandForPlatform("", "windows", notFound, func(string) bool { return true }) {
		t.Fatal("empty command name should return false")
	}
	if !binBash.hasCommandForPlatform("grep", "windows", notFound, exists) {
		t.Fatal("Git Bash wrapper under bin/ should detect bundled .exe tools in usr/bin/")
	}
	if !binBash.hasCommandForPlatform("which", "windows", notFound, exists) {
		t.Fatal("Git Bash wrapper under bin/ should detect extensionless scripts in usr/bin/")
	}
	if usrBinBash.hasCommandForPlatform("grep", "windows", notFound, exists) {
		t.Fatal("direct usr/bin/bash.exe -c does not prepend usr/bin to PATH and should not assume bundled tools")
	}
	if binBash.hasCommandForPlatform("rg", "windows", notFound, exists) {
		t.Fatal("Git Bash should report missing rg when absent from PATH and Git dirs")
	}
	if binBash.hasCommandForPlatform("usr/bin/grep", "windows", notFound, func(string) bool { return true }) {
		t.Fatal("command containing path separator should not probe Git Bash tool dirs")
	}
	if (Shell{Kind: ShellBash, Path: "bash"}).hasCommandForPlatform("grep", "windows", notFound, func(string) bool { return true }) {
		t.Fatal("relative shell path should not probe working directory")
	}
}

func TestRegularFileExistsMatchesExtensionlessScript(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "which")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !regularFileExists(script) {
		t.Fatal("expected extensionless script file to be detected")
	}
	if regularFileExists(dir) {
		t.Fatal("directory should not match regularFileExists")
	}
	if regularFileExists(filepath.Join(dir, "missing")) {
		t.Fatal("missing file should not match regularFileExists")
	}
}

func TestShellDiscoveryTools(t *testing.T) {
	has := func(cmds ...string) func(string) bool {
		return func(name string) bool { return slices.Contains(cmds, name) }
	}
	cases := []struct {
		name  string
		shell Shell
		has   func(string) bool
		want  DiscoveryTools
	}{
		{
			name:  "zsh with rg and fd",
			shell: Shell{Kind: ShellZsh, Path: "/bin/zsh"},
			has:   has("rg", "grep", "fd", "find", "ls", "head", "wc"),
			want:  DiscoveryTools{Search: []string{"rg"}, Files: []string{"fd", "find", "ls"}, Bounds: []string{"head", "wc"}, HasRipgrep: true},
		},
		{
			name:  "zsh without rg falls back to grep",
			shell: Shell{Kind: ShellZsh, Path: "/bin/zsh"},
			has:   has("grep", "find", "ls", "head", "wc"),
			want:  DiscoveryTools{Search: []string{"grep"}, Files: []string{"find", "ls"}, Bounds: []string{"head", "wc"}},
		},
		{
			name:  "minimal unix without search or bounds",
			shell: Shell{Kind: ShellBash, Path: "/bin/bash"},
			has:   has("ls"),
			want:  DiscoveryTools{Files: []string{"ls"}},
		},
		{
			name:  "powershell with rg",
			shell: Shell{Kind: ShellPowerShell, Path: "pwsh.exe"},
			has:   has("rg"),
			want:  DiscoveryTools{Search: []string{"Select-String", "rg"}, Files: []string{"Get-ChildItem"}, Bounds: []string{"Select-Object -First"}, HasRipgrep: true},
		},
		{
			name:  "powershell without rg",
			shell: Shell{Kind: ShellPowerShell, Path: "powershell.exe"},
			has:   has(),
			want:  DiscoveryTools{Search: []string{"Select-String"}, Files: []string{"Get-ChildItem"}, Bounds: []string{"Select-Object -First"}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.shell.discoveryTools(tc.has); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("discoveryTools() = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestShellLabels(t *testing.T) {
	for _, tc := range []struct {
		shell Shell
		want  string
	}{
		{Shell{Kind: ShellBash, Path: "bash"}, "bash"},
		{Shell{Kind: ShellZsh, Path: "zsh"}, "zsh"},
		{Shell{Kind: ShellPowerShell, Path: "pwsh.exe"}, "pwsh"},
		{Shell{Kind: ShellPowerShell, Path: "powershell.exe"}, "PS"},
		{Shell{Kind: ShellBash}, ""},
		{Shell{Path: "unknown"}, ""},
	} {
		if got := tc.shell.Label(); got != tc.want {
			t.Errorf("%+v label = %q, want %q", tc.shell, got, tc.want)
		}
	}
}

// SAN_SHELL names a shell by kind or by path; the kind of a path is read from
// its file name.
func TestResolveShellOverride(t *testing.T) {
	dir := t.TempDir()
	pwsh := filepath.Join(dir, "pwsh.exe")
	zsh := filepath.Join(dir, "zsh")
	for _, f := range []string{pwsh, zsh} {
		if err := os.WriteFile(f, nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := resolveShell(pwsh); err != nil || got.Kind != ShellPowerShell || got.Path != pwsh {
		t.Errorf("resolveShell(%q) = %+v, %v", pwsh, got, err)
	}
	got, err := resolveShell(zsh)
	if runtime.GOOS == "windows" {
		if err == nil {
			t.Error("native zsh was accepted on Windows")
		}
	} else if err != nil || got.Kind != ShellZsh {
		t.Errorf("resolveShell(%q) = %+v, %v", zsh, got, err)
	}
	if _, err := resolveShell(filepath.Join(dir, "missing")); err == nil {
		t.Error("a SAN_SHELL naming no file was accepted")
	}
}

// The second shell is the kind the default is not, and only when its
// interpreter was found.
func TestSecondShell(t *testing.T) {
	bash := Shell{Kind: ShellBash, Path: "bash.exe"}
	powerShell := Shell{Kind: ShellPowerShell, Path: "pwsh.exe"}
	cases := []struct {
		name, bashPath, psPath string
		def                    Shell
		want                   Shell
		ok                     bool
	}{
		{"default bash, PowerShell found", "bash.exe", "pwsh.exe", bash, powerShell, true},
		{"default PowerShell, bash found", "bash.exe", "pwsh.exe", powerShell, bash, true},
		{"default bash, no PowerShell", "bash.exe", "", bash, Shell{}, false},
	}
	for _, tc := range cases {
		got, ok := secondShell(tc.def, tc.bashPath, tc.psPath)
		if ok != tc.ok || got != tc.want {
			t.Errorf("%s: secondShell = %+v, %v; want %+v, %v", tc.name, got, ok, tc.want, tc.ok)
		}
	}
}

// Windows runs commands under PowerShell unless SAN_SHELL says otherwise, and
// offers Git Bash, when installed, as the second shell.
func TestWindowsDefaultsToPowerShell(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows default")
	}
	def, err := resolveShell("")
	if err != nil || def.Kind != ShellPowerShell {
		t.Fatalf("default shell = %+v, %v; want PowerShell", def, err)
	}
	if _, ok := BashPath(); ok {
		if second, ok := SecondShell(); !ok || second.Kind != ShellBash {
			t.Errorf("second shell = %+v, %v; want Git Bash", second, ok)
		}
	}
}
