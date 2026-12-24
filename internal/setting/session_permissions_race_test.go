package setting

import (
	"sync"
	"testing"

	"github.com/genai-io/san/internal/tool/perm"
)

// SessionPermissions is shared by two goroutines: the UI one switches the
// operation mode (Shift+Tab), and the agent one reads it on every tool call.
// Before the mutex and Snapshot, writes raced reads in HasPermissionToUseTool —
// the race detector flagged both WorkingDirectories and Mode writes.
// Run with -race; without the fix this test reports DATA RACE.
func TestSessionPermissionsConcurrentModeSwitch(t *testing.T) {
	data := &Data{}
	perms := NewSessionPermissions()

	var wg sync.WaitGroup
	wg.Add(2)

	// UI goroutine: cycle through every user-facing mode repeatedly.
	go func() {
		defer wg.Done()
		for range 2000 {
			perms.SetMode(ModeNormal)
			perms.AddWorkingDirectory("/repo")
			perms.SetMode(ModeAutoAccept)
			perms.SetMode(ModeAutoPilot)
			perms.SetMode(ModeBypassPermissions)
		}
	}()

	// Agent goroutine: one permission check per tool call.
	go func() {
		defer wg.Done()
		for range 2000 {
			data.HasPermissionToUseTool("Edit", map[string]any{"file_path": "/repo/a.go"}, perms)
		}
	}()

	wg.Wait()
}

func TestSetModeTransitions(t *testing.T) {
	data := NewData()
	perms := NewSessionPermissions()
	perms.AddWorkingDirectory("/repo")
	editArgs := map[string]any{"file_path": "/repo/a.go"}
	bashArgs := map[string]any{"command": "python script.py"}

	perms.SetMode(ModeAutoAccept)
	if snap := perms.Snapshot(); snap.Mode != ModeAutoAccept || snap.AllowAllEdits || snap.AllowAllWrites {
		t.Fatalf("SetMode(AutoAccept) = %+v, want AutoAccept with mode-owned edit policy", snap)
	}
	if d := data.HasPermissionToUseTool("Edit", editArgs, perms); d.Behavior != perm.Permit || d.By != perm.ByPolicy || d.Scope != "" {
		t.Fatalf("Edit in AutoAccept = %+v, want Permit by mode", d)
	}

	perms.SetMode(ModeAutoPilot)
	if snap := perms.Snapshot(); snap.Mode != ModeAutoPilot || snap.AllowAllEdits || snap.AllowAllWrites {
		t.Fatalf("SetMode(AutoPilot) = %+v, want AutoPilot with mode-owned edit policy", snap)
	}
	if d := data.HasPermissionToUseTool("Write", editArgs, perms); d.Behavior != perm.Permit || d.By != perm.ByPolicy || d.Scope != "" {
		t.Fatalf("Write in AutoPilot = %+v, want Permit by mode", d)
	}

	perms.SetMode(ModeBypassPermissions)
	if snap := perms.Snapshot(); snap.Mode != ModeBypassPermissions || snap.AllowAllEdits || snap.AllowAllWrites {
		t.Fatalf("SetMode(Bypass) = %+v, want Bypass with cleared allowances", snap)
	}
	if d := data.HasPermissionToUseTool("Bash", bashArgs, perms); d.Behavior != perm.Permit || d.By != perm.ByPolicy || d.Scope != "" {
		t.Fatalf("Bash in YOLO mode = %+v, want Permit by mode", d)
	}

	perms.SetMode(ModeNormal)
	if snap := perms.Snapshot(); snap.Mode != ModeNormal || snap.AllowAllEdits || snap.AllowAllWrites {
		t.Fatalf("SetMode(Normal) = %+v, want Normal with cleared allowances", snap)
	}
	if d := data.HasPermissionToUseTool("Edit", editArgs, perms); d.Behavior != perm.Prompt {
		t.Fatalf("Edit in Normal mode = %+v, want Prompt", d)
	}
	if d := data.HasPermissionToUseTool("Bash", bashArgs, perms); d.Behavior != perm.Prompt {
		t.Fatalf("Bash in Normal mode = %+v, want Prompt", d)
	}
}

// A decision must not straddle a mode switch: Snapshot is taken once, so every
// step of the evaluation sees the same mode and allowances.
func TestSnapshotDetachesFromLaterMutation(t *testing.T) {
	perms := NewSessionPermissions()
	perms.AddWorkingDirectory("/repo")
	perms.SetMode(ModeAutoAccept)
	perms.AllowTool("Edit")
	perms.AllowPattern("Bash(ls)")

	snap := perms.Snapshot()

	perms.SetMode(ModeNormal)
	perms.AddWorkingDirectory("/elsewhere")
	perms.AllowTool("Bash")
	perms.AllowPattern("Bash(rm)")

	if snap.Mode != ModeAutoAccept {
		t.Errorf("Mode = %q, want the mode at snapshot time %q", snap.Mode, ModeAutoAccept)
	}
	if !snap.AllowedTools["Edit"] || snap.AllowedTools["Bash"] {
		t.Errorf("AllowedTools = %v, want only Edit at snapshot time", snap.AllowedTools)
	}
	if len(snap.WorkingDirectories) != 1 || snap.WorkingDirectories[0] != "/repo" {
		t.Errorf("WorkingDirectories = %v, want only /repo", snap.WorkingDirectories)
	}
	if snap.AllowedPatterns["Bash(rm)"] {
		t.Error("snapshot picked up a pattern granted after it was taken")
	}
	if !snap.AllowedPatterns["Bash(ls)"] {
		t.Error("snapshot lost a pattern granted before it was taken")
	}
}

func TestSnapshotOfNilSessionIsNil(t *testing.T) {
	var perms *SessionPermissions
	if perms.Snapshot() != nil {
		t.Error("Snapshot of a nil session should stay nil; callers pass an optional session")
	}
}
