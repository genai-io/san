package main

import "testing"

func TestUseLegacyTUI(t *testing.T) {
	tests := []struct {
		name       string
		legacyFlag bool
		envVal     string
		wantLegacy bool
	}{
		{name: "default uses tui-go", wantLegacy: false},
		{name: "legacy flag selects Bubble Tea", legacyFlag: true, wantLegacy: true},
		{name: "env legacy selects Bubble Tea", envVal: "legacy", wantLegacy: true},
		{name: "env v1 selects Bubble Tea", envVal: "V1", wantLegacy: true},
		{name: "env bubbletea selects Bubble Tea", envVal: " bubbletea ", wantLegacy: true},
		{name: "env v2 uses tui-go", envVal: "v2", wantLegacy: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := useLegacyTUI(tc.legacyFlag, tc.envVal); got != tc.wantLegacy {
				t.Fatalf("useLegacyTUI(%v, %q) = %v, want %v", tc.legacyFlag, tc.envVal, got, tc.wantLegacy)
			}
		})
	}
}
