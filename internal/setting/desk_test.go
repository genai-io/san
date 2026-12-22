package setting

import (
	"testing"
	"time"
)

func TestDeskSettingsMergeAndEnv(t *testing.T) {
	yes, no := true, false
	merged := mergeSettings(
		&Data{Desk: DeskSettings{AutoJoin: &yes, StaleHours: 12}},
		&Data{Desk: DeskSettings{AutoJoin: &no}},
	)
	if merged.Desk.AutoJoin == nil || *merged.Desk.AutoJoin {
		t.Fatalf("overlay false must override base true: %+v", merged.Desk)
	}
	if merged.Desk.StaleHours != 12 {
		t.Fatalf("StaleHours = %d, want 12", merged.Desk.StaleHours)
	}

	t.Setenv("SAN_DESK", "")
	s := New(&Data{Desk: DeskSettings{AutoJoin: &yes, StaleHours: 48}})
	if s.DeskAutoJoin() {
		t.Fatal("empty SAN_DESK env override should disable autoJoin")
	}
	if s.DeskStaleAge() != 48*time.Hour {
		t.Fatalf("DeskStaleAge = %v, want 48h", s.DeskStaleAge())
	}

	t.Setenv("SAN_DESK", "1")
	sOff := New(&Data{Desk: DeskSettings{AutoJoin: &no}})
	if !sOff.DeskAutoJoin() {
		t.Fatal("SAN_DESK=1 should override autoJoin=false")
	}
	if sOff.DeskStaleAge() != 24*time.Hour {
		t.Fatalf("default DeskStaleAge = %v, want 24h", sOff.DeskStaleAge())
	}

	// Default when unset (no env, nil AutoJoin) is enabled for zero-config san desk.
	sDefault := New(&Data{})
	t.Setenv("SAN_DESK", "unset-ignored")
	if !sDefault.DeskAutoJoin() {
		t.Fatal("unset Desk.AutoJoin should default to true")
	}
	if sOff := New(&Data{Desk: DeskSettings{AutoJoin: &no}}); sOff.DeskAutoJoin() {
		t.Fatal("explicit AutoJoin=false must disable auto-join")
	}
}
