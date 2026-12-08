package setting

import (
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/genai-io/san/internal/core"
)

func TestCompactionSettingsMerge(t *testing.T) {
	defaults := core.CompactionPolicy{Percent: core.DefaultCompactionPercent}
	user := core.CompactionPolicy{Percent: 65, TokensK: 120, Prompt: "Brief", Prompts: map[string]string{"Brief": "Be brief."}}
	project := core.CompactionPolicy{TokensK: 75}
	reset := core.CompactionPolicy{}
	base := &Data{Compaction: &user}
	for _, tc := range []struct {
		name     string
		override *core.CompactionPolicy
		want     core.CompactionPolicy
	}{{"inherit", nil, user}, {"replace", &project, project}, {"reset", &reset, defaults}} {
		t.Run(tc.name, func(t *testing.T) {
			live := New(mergeSettings(base, &Data{Compaction: tc.override}))
			if got := live.Compaction(); !got.Equal(tc.want) {
				t.Fatalf("Compaction = %+v, want %+v", got, tc.want)
			}
			snapshot := live.Snapshot().Compaction
			snapshot.Percent = 5
			if snapshot.Prompts != nil {
				snapshot.Prompts["Brief"] = "changed snapshot"
				live.Compaction().Prompts["Brief"] = "changed accessor"
			}
			if got := live.Compaction(); !got.Equal(tc.want) {
				t.Fatalf("snapshot mutation changed live policy to %+v", got)
			}
		})
	}
	if got := New(nil).Compaction(); !got.Equal(defaults) {
		t.Fatalf("uninitialized Compaction = %+v, want %+v", got, defaults)
	}
}

func TestSaveCompaction(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if err := SaveTheme("dark"); err != nil {
		t.Fatal(err)
	}
	loader := NewLoaderForCwd(t.TempDir())
	path := filepath.Join(loader.dir(ScopeUser), "settings.json")
	policy := core.CompactionPolicy{TokensK: 96, Prompt: "Detailed", Prompts: map[string]string{"Detailed": "Keep decisions.\nKeep open questions."}}
	if err := SaveCompaction(policy); err != nil {
		t.Fatal(err)
	}
	d, err := loader.Load()
	if err != nil {
		t.Fatal(err)
	}
	if d.Theme != "dark" || d.Compaction == nil || !d.Compaction.Equal(policy) {
		t.Fatalf("loaded theme %q, compaction %+v", d.Theme, d.Compaction)
	}
	read := func() string {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	before := read()
	for _, invalid := range []core.CompactionPolicy{
		{Percent: -1}, {Percent: 101}, {TokensK: -1}, {TokensK: math.MaxInt/1000 + 1},
	} {
		if err := SaveCompaction(invalid); err == nil {
			t.Errorf("SaveCompaction(%+v) accepted an invalid policy", invalid)
		}
	}
	if read() != before {
		t.Fatal("invalid save modified the settings file")
	}
	if err := SaveCompaction(core.CompactionPolicy{}); err != nil {
		t.Fatal(err)
	}
	d, err = loader.Load()
	if err != nil {
		t.Fatal(err)
	}
	if d.Compaction == nil || !d.Compaction.Equal(core.CompactionPolicy{}) {
		t.Fatalf("expected explicit default block, got %+v", d.Compaction)
	}
}
