package perm

import "testing"

func TestIsSafeTool(t *testing.T) {
	safe := []string{"AskUserQuestion", "LSP", "Skill"}
	for _, name := range safe {
		if !IsSafeTool(name) {
			t.Errorf("IsSafeTool(%q) = false, want true", name)
		}
	}

	notSafe := []string{"Edit", "Bash", "Write", "Agent"}
	for _, name := range notSafe {
		if IsSafeTool(name) {
			t.Errorf("IsSafeTool(%q) = true, want false", name)
		}
	}
}

func TestValidDecider(t *testing.T) {
	for _, by := range []string{ByConfig, ByMode, ByGrant, ByUser, ByHook, ByJudge} {
		if !ValidDecider(by) {
			t.Errorf("ValidDecider(%q) = false, want true", by)
		}
	}
	for _, by := range []string{"", "desk", "unknown"} {
		if ValidDecider(by) {
			t.Errorf("ValidDecider(%q) = true, want false", by)
		}
	}
}

// Mode-default policy (formerly the perm.Checker family) now lives in
// setting.ModeDefault; its behavior is covered by setting and subagent tests.
