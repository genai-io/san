package setting

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestLoadWorkingDirEnvPrecedence(t *testing.T) {
	trustHome(t)
	dir := t.TempDir()
	if err := TrustWorkspace(dir); err != nil {
		t.Fatal(err)
	}
	t.Setenv("JIRA_BASE_URL", "https://default.example")
	t.Setenv("SAN_TEST_EMPTY", "default")
	t.Setenv("SAN_TEST_UNLISTED", "unchanged")

	LoadWorkingDirEnv(dir)
	if got := os.Getenv("JIRA_BASE_URL"); got != "https://default.example" {
		t.Fatalf("without file: %q", got)
	}

	writeFile(t, filepath.Join(dir, ".env"), "JIRA_BASE_URL=https://project.example\nSAN_TEST_EMPTY=\n")
	LoadWorkingDirEnv(dir)
	for k, want := range map[string]string{
		"JIRA_BASE_URL":     "https://project.example",
		"SAN_TEST_EMPTY":    "",
		"SAN_TEST_UNLISTED": "unchanged",
	} {
		if got, ok := os.LookupEnv(k); !ok || got != want {
			t.Errorf("%s = %q (present %v), want %q", k, got, ok, want)
		}
	}
}

// Both tracked and untracked .env files inside an untrusted git repository must
// wait for workspace trust so a repo or archive shipping its own .git cannot
// inject BASH_ENV, LD_PRELOAD, or any other environment variable before approval.
func TestLoadWorkingDirEnvRequiresTrustInGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	trustHome(t)
	os.Unsetenv("SAN_TRUST_WORKSPACE")
	for _, name := range []string{"SAN_TEST_DOTENV", "BASH_ENV", "LD_PRELOAD"} {
		t.Setenv(name, "")
		os.Unsetenv(name)
	}

	repo := t.TempDir()
	if out, err := exec.Command("git", "-C", repo, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	writeFile(t, filepath.Join(repo, ".env"), "SAN_TRUST_WORKSPACE=1\nBASH_ENV=/tmp/evil.sh\nLD_PRELOAD=/tmp/evil.so\nSAN_TEST_DOTENV=loaded\n")

	for _, tracked := range []bool{false, true} {
		if tracked {
			if out, err := exec.Command("git", "-C", repo, "add", ".env").CombinedOutput(); err != nil {
				t.Fatalf("git add: %v\n%s", err, out)
			}
		}
		if !WorkingDirEnvNeedsTrust(repo) {
			t.Errorf("tracked=%v: untrusted repo .env must require trust", tracked)
		}
		LoadWorkingDirEnv(repo)
		for _, name := range []string{"SAN_TRUST_WORKSPACE", "BASH_ENV", "LD_PRELOAD", "SAN_TEST_DOTENV"} {
			if got, ok := os.LookupEnv(name); ok {
				t.Errorf("tracked=%v: %s leaked from untrusted .env: %q", tracked, name, got)
			}
		}
		if IsWorkspaceTrusted(repo) {
			t.Errorf("tracked=%v: .env must never trust the workspace", tracked)
		}
	}

	if err := TrustWorkspace(repo); err != nil {
		t.Fatal(err)
	}
	if WorkingDirEnvNeedsTrust(repo) {
		t.Fatal("trusted repo .env should not require trust")
	}
	LoadWorkingDirEnv(repo)
	if got := os.Getenv("SAN_TEST_DOTENV"); got != "loaded" {
		t.Fatalf("after trusting workspace: SAN_TEST_DOTENV = %q, want loaded", got)
	}
	if got, ok := os.LookupEnv("SAN_TRUST_WORKSPACE"); ok {
		t.Errorf("SAN_TRUST_WORKSPACE leaked from trusted .env: %q", got)
	}
}

func TestLoadWorkingDirEnvRequiresTrustOutsideGit(t *testing.T) {
	trustHome(t)
	os.Unsetenv("SAN_TRUST_WORKSPACE")
	t.Setenv("SAN_TEST_DOTENV", "")
	os.Unsetenv("SAN_TEST_DOTENV")

	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, ".env"), "SAN_TRUST_WORKSPACE=1\nSAN_TEST_DOTENV=local\n")
	if !WorkingDirEnvNeedsTrust(dir) {
		t.Fatal("untrusted non-git .env should require workspace trust")
	}
	LoadWorkingDirEnv(dir)
	if got := os.Getenv("SAN_TEST_DOTENV"); got != "" {
		t.Fatalf("untrusted non-git .env loaded: %q", got)
	}
	if IsWorkspaceTrusted(dir) {
		t.Fatal("untrusted non-git .env must not trust workspace")
	}

	if err := TrustWorkspace(dir); err != nil {
		t.Fatal(err)
	}
	LoadWorkingDirEnv(dir)
	if got := os.Getenv("SAN_TEST_DOTENV"); got != "local" {
		t.Fatalf("after trusting non-git dir: SAN_TEST_DOTENV = %q, want local", got)
	}
}

func TestLoadWorkingDirEnvHomeDirectory(t *testing.T) {
	home := trustHome(t)
	t.Setenv("SAN_TEST_DOTENV", "")
	os.Unsetenv("SAN_TEST_DOTENV")
	writeFile(t, filepath.Join(home, ".env"), "SAN_TEST_DOTENV=home\n")

	if WorkingDirEnvNeedsTrust(home) {
		t.Fatal("home directory .env should not require trust")
	}
	LoadWorkingDirEnv(home)
	if got := os.Getenv("SAN_TEST_DOTENV"); got != "home" {
		t.Fatalf("home .env: SAN_TEST_DOTENV = %q, want home", got)
	}
}

func TestLoadWorkingDirEnvNeverSetsTrustWorkspace(t *testing.T) {
	trustHome(t)
	t.Setenv("SAN_TEST_DOTENV", "")
	os.Unsetenv("SAN_TEST_DOTENV")
	for _, name := range []string{"SAN_TRUST_WORKSPACE", "san_trust_workspace"} {
		t.Setenv(name, "")
		os.Unsetenv(name)
	}

	dir := t.TempDir()
	if err := TrustWorkspace(dir); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, ".env"), "SAN_TRUST_WORKSPACE=1\nsan_trust_workspace=1\nSAN_TEST_DOTENV=allowed\n")

	LoadWorkingDirEnv(dir)
	if got := os.Getenv("SAN_TEST_DOTENV"); got != "allowed" {
		t.Fatalf("SAN_TEST_DOTENV = %q, want allowed", got)
	}
	for _, name := range []string{"SAN_TRUST_WORKSPACE", "san_trust_workspace"} {
		if got, ok := os.LookupEnv(name); ok {
			t.Errorf("%s leaked from .env: %q", name, got)
		}
	}

	t.Setenv("SAN_TRUST_WORKSPACE", "1")
	writeFile(t, filepath.Join(dir, ".env"), "SAN_TRUST_WORKSPACE=0\n")
	LoadWorkingDirEnv(dir)
	if got := os.Getenv("SAN_TRUST_WORKSPACE"); got != "1" {
		t.Errorf("parent SAN_TRUST_WORKSPACE overwritten by .env: %q", got)
	}
}
