package core

import (
	"math"
	"testing"
)

func TestCompactionPolicyThreshold(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		policy               CompactionPolicy
		window, budget, want int
	}{
		{"default raw window", CompactionPolicy{}, 100_000, 95_000, 90_000},
		{"auto disabled", CompactionPolicy{Percent: 60, TokensK: 70, DisableAuto: true}, 100_000, 95_000, 0},
		{"default capped", CompactionPolicy{}, 100_000, 80_000, 80_000},
		{"percent wins", CompactionPolicy{Percent: 60, TokensK: 70}, 100_000, 95_000, 60_000},
		{"tokens win", CompactionPolicy{Percent: 60, TokensK: 50}, 100_000, 95_000, 50_000},
		{"combined capped", CompactionPolicy{Percent: 60, TokensK: 50}, 100_000, 40_000, 40_000},
		{"tokens only", CompactionPolicy{TokensK: 95}, 100_000, -1, 95_000},
		{"no safe prompt room", CompactionPolicy{Percent: 60, TokensK: 50}, 100_000, 0, 0},
		{"unknown window", CompactionPolicy{Percent: 60, TokensK: 50}, 0, 0, 50_000},
		{"unknown window capped", CompactionPolicy{Percent: 60, TokensK: 50}, -1, 40_000, 40_000},
		{"budget fallback", CompactionPolicy{Percent: 60}, 0, 80_000, 80_000},
		{"no trigger", CompactionPolicy{}, 0, 0, 0},
		{"overflowing K ignored", CompactionPolicy{Percent: 25, TokensK: math.MaxInt/1000 + 1}, 100_000, 90_000, 25_000},
		{"invalid percent ignored", CompactionPolicy{Percent: 101, TokensK: 95}, 100_000, -1, 95_000},
		{"invalid limits fall back", CompactionPolicy{Percent: -1, TokensK: -1}, 100_000, 80_000, 80_000},
		{"small window", CompactionPolicy{}, 1, -1, 1},
		{"large window", CompactionPolicy{Percent: 100}, math.MaxInt, -1, math.MaxInt},
		{"largest valid K", CompactionPolicy{TokensK: math.MaxInt / 1000}, 0, 0, math.MaxInt / 1000 * 1000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.policy.Threshold(tc.window, tc.budget); got != tc.want {
				t.Fatalf("Threshold = %d, want %d", got, tc.want)
			}
			if tc.want > 0 && (NeedsCompaction(tc.want-1, tc.want) || !NeedsCompaction(tc.want, tc.want)) {
				t.Fatalf("expected compaction to start at exactly %d tokens", tc.want)
			}
		})
	}
}
