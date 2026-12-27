package perm

import "testing"

func TestIsSafeTool(t *testing.T) {
	safe := []string{"AskUserQuestion", "LSP", "Skill"}
	for _, name := range safe {
		if !IsSafeTool(name) {
			t.Errorf("IsSafeTool(%q) = false, want true", name)
		}
	}

	notSafe := []string{"Edit", "Bash", "Write", "Subagent"}
	for _, name := range notSafe {
		if IsSafeTool(name) {
			t.Errorf("IsSafeTool(%q) = true, want false", name)
		}
	}
}

func TestDeciderValid(t *testing.T) {
	for _, by := range []Decider{ByPolicy, ByHook, ByJudge, ByUser} {
		if !by.Valid() {
			t.Errorf("%q.Valid() = false, want true", by)
		}
	}
	for _, by := range []Decider{"", "desk", "config", "mode", "grant", "unknown"} {
		if by.Valid() {
			t.Errorf("%q.Valid() = true, want false", by)
		}
	}
}

// Mode-default policy (formerly the perm.Checker family) now lives in
// setting.ModeDefault; its behavior is covered by setting and subagent tests.
