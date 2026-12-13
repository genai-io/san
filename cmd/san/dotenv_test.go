package main

import (
	"os"
	"os/exec"
	"testing"

	"github.com/genai-io/san/internal/setting"
)

func TestWorkingDirEnvPrecedence(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("SAN_TRUST_WORKSPACE", "")
	dir := t.TempDir()
	if err := setting.TrustWorkspace(dir); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	t.Setenv("JIRA_BASE_URL", "https://default.example")
	t.Setenv("SAN_TEST_EMPTY", "default")
	t.Setenv("SAN_TEST_UNLISTED", "unchanged")
	loadWorkingDirEnv()
	if got := os.Getenv("JIRA_BASE_URL"); got != "https://default.example" {
		t.Fatalf("without file: %q", got)
	}
	if err := os.WriteFile(".env", []byte("JIRA_BASE_URL=https://project.example\nSAN_TEST_EMPTY=\n"), 0600); err != nil {
		t.Fatal(err)
	}
	loadWorkingDirEnv()
	for k, want := range map[string]string{"JIRA_BASE_URL": "https://project.example", "SAN_TEST_EMPTY": "", "SAN_TEST_UNLISTED": "unchanged"} {
		if got, ok := os.LookupEnv(k); !ok || got != want {
			t.Errorf("%s = %q (present %v), want %q", k, got, ok, want)
		}
	}
}

// A cloned repository's .env must not apply before the folder is trusted: it
// could set SAN_TRUST_WORKSPACE=1 itself, or BASH_ENV. An untracked .env is
// the user's own, since a clone brings only tracked files.
func TestWorkingDirEnvFollowsWorkspaceTrust(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	t.Setenv("SAN_TRUST_WORKSPACE", "")
	os.Unsetenv("SAN_TRUST_WORKSPACE")
	repo := t.TempDir()
	t.Chdir(repo)
	if out, err := exec.Command("git", "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	if err := os.WriteFile(".env", []byte("SAN_TRUST_WORKSPACE=1\nSAN_TEST_DOTENV=loaded\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SAN_TEST_DOTENV", "")

	for _, tc := range []struct {
		tracked bool
		want    string
	}{{tracked: true, want: ""}, {tracked: false, want: "loaded"}} {
		os.Unsetenv("SAN_TEST_DOTENV")
		os.Unsetenv("SAN_TRUST_WORKSPACE")
		if tc.tracked {
			if out, err := exec.Command("git", "add", ".env").CombinedOutput(); err != nil {
				t.Fatalf("git add: %v\n%s", err, out)
			}
		} else if out, err := exec.Command("git", "rm", "-q", "--cached", ".env").CombinedOutput(); err != nil {
			t.Fatalf("git rm: %v\n%s", err, out)
		}
		loadWorkingDirEnv()
		if got := os.Getenv("SAN_TEST_DOTENV"); got != tc.want {
			t.Errorf("tracked=%v: SAN_TEST_DOTENV = %q, want %q", tc.tracked, got, tc.want)
		}
		if setting.IsWorkspaceTrusted(repo) {
			t.Errorf("tracked=%v: .env must never trust the workspace", tc.tracked)
		}
	}
	os.Unsetenv("SAN_TRUST_WORKSPACE")
	os.Unsetenv("SAN_TEST_DOTENV")
	if out, err := exec.Command("git", "add", ".env").CombinedOutput(); err != nil {
		t.Fatalf("git add: %v\n%s", err, out)
	}
	if !setting.WorkingDirEnvNeedsTrust(repo) {
		t.Fatal("tracked .env should appear in workspace trust review")
	}
	if err := setting.TrustWorkspace(repo); err != nil {
		t.Fatal(err)
	}
	loadWorkingDirEnv()
	if got := os.Getenv("SAN_TEST_DOTENV"); got != "loaded" {
		t.Fatalf("after trusting workspace: SAN_TEST_DOTENV = %q", got)
	}
}

func TestWorkingDirEnvOutsideGitRequiresTrust(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("SAN_TRUST_WORKSPACE", "")
	os.Unsetenv("SAN_TRUST_WORKSPACE")
	t.Setenv("SAN_TEST_DOTENV", "")
	os.Unsetenv("SAN_TEST_DOTENV")

	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.WriteFile(".env", []byte("SAN_TRUST_WORKSPACE=1\nSAN_TEST_DOTENV=local\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !setting.WorkingDirEnvNeedsTrust(dir) {
		t.Fatal("untrusted non-git .env should require workspace trust")
	}
	loadWorkingDirEnv()
	if got := os.Getenv("SAN_TEST_DOTENV"); got != "" {
		t.Fatalf("untrusted non-git .env loaded: %q", got)
	}
	if setting.IsWorkspaceTrusted(dir) {
		t.Fatal("untrusted non-git .env must not trust workspace")
	}

	if err := setting.TrustWorkspace(dir); err != nil {
		t.Fatal(err)
	}
	loadWorkingDirEnv()
	if got := os.Getenv("SAN_TEST_DOTENV"); got != "local" {
		t.Fatalf("after trusting non-git dir: SAN_TEST_DOTENV = %q, want local", got)
	}
}

func TestWorkingDirEnvNeverSetsTrustWorkspace(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("SAN_TEST_DOTENV", "")
	os.Unsetenv("SAN_TEST_DOTENV")
	for _, name := range []string{"SAN_TRUST_WORKSPACE", "san_trust_workspace"} {
		t.Setenv(name, "")
		os.Unsetenv(name)
	}

	dir := t.TempDir()
	if err := setting.TrustWorkspace(dir); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	if err := os.WriteFile(".env", []byte("SAN_TRUST_WORKSPACE=1\nsan_trust_workspace=1\nSAN_TEST_DOTENV=allowed\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	loadWorkingDirEnv()
	if got := os.Getenv("SAN_TEST_DOTENV"); got != "allowed" {
		t.Fatalf("SAN_TEST_DOTENV = %q, want allowed", got)
	}
	for _, name := range []string{"SAN_TRUST_WORKSPACE", "san_trust_workspace"} {
		if got, ok := os.LookupEnv(name); ok {
			t.Errorf("%s leaked from .env: %q", name, got)
		}
	}

	t.Setenv("SAN_TRUST_WORKSPACE", "1")
	if err := os.WriteFile(".env", []byte("SAN_TRUST_WORKSPACE=0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	loadWorkingDirEnv()
	if got := os.Getenv("SAN_TRUST_WORKSPACE"); got != "1" {
		t.Errorf("parent SAN_TRUST_WORKSPACE overwritten by .env: %q", got)
	}
}
