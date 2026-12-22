package setting

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestAutoModelEntryJSONRoundTrip(t *testing.T) {
	raw := `{
		"models": { "main": "auto", "subagent": "auto" },
		"auto": [
			"google:vertex/gemini-2.5-flash",
			{ "model": "google:vertex/gemini-4-neon", "efforts": ["Low", "high", "low", ""], "note": "  balanced coding model  " },
			{ "model": "openai:subscription/gpt-5.4", "efforts": ["medium", "high"] },
			{ "model": "google:vertex/gemini-4-helium", "note": "fast lightweight" }
		]
	}`
	var d Data
	if err := json.Unmarshal([]byte(raw), &d); err != nil {
		t.Fatalf("Unmarshal error = %v", err)
	}
	want := []AutoModelEntry{
		{Model: "google:vertex/gemini-2.5-flash"},
		{Model: "google:vertex/gemini-4-neon", Efforts: []string{"low", "high"}, Note: "balanced coding model"},
		{Model: "openai:subscription/gpt-5.4", Efforts: []string{"medium", "high"}},
		{Model: "google:vertex/gemini-4-helium", Note: "fast lightweight"},
	}
	if !reflect.DeepEqual(d.Auto, want) {
		t.Fatalf("Auto = %+v, want %+v", d.Auto, want)
	}

	out, err := json.Marshal(d.Auto)
	if err != nil {
		t.Fatalf("Marshal error = %v", err)
	}
	if !strings.Contains(string(out), `"google:vertex/gemini-2.5-flash"`) {
		t.Fatalf("expected compact string marshal for effort-less entry, got %s", out)
	}
	if !strings.Contains(string(out), `"efforts":["low","high"]`) {
		t.Fatalf("expected object marshal with efforts, got %s", out)
	}

	var roundTrip []AutoModelEntry
	if err := json.Unmarshal(out, &roundTrip); err != nil {
		t.Fatalf("round-trip Unmarshal error = %v", err)
	}
	if !reflect.DeepEqual(roundTrip, want) {
		t.Fatalf("round-trip = %+v, want %+v", roundTrip, want)
	}
}

func TestAutoPoolMergeAndPersistence(t *testing.T) {
	base := &Data{
		Auto: []AutoModelEntry{{Model: "google:vertex/gemini-2.5-flash"}},
	}
	overlay := &Data{
		Auto: []AutoModelEntry{{Model: "openai:subscription/gpt-5.4", Efforts: []string{"medium", "high"}}},
	}
	merged := mergeSettings(base, overlay)
	if len(merged.Auto) != 1 || merged.Auto[0].Model != "openai:subscription/gpt-5.4" {
		t.Fatalf("merged overlay Auto = %+v", merged.Auto)
	}
	kept := mergeSettings(base, &Data{})
	if len(kept.Auto) != 1 || kept.Auto[0].Model != "google:vertex/gemini-2.5-flash" {
		t.Fatalf("merged empty overlay Auto = %+v", kept.Auto)
	}
	blankOverlay := mergeSettings(base, &Data{Auto: []AutoModelEntry{{Model: "   "}}})
	if len(blankOverlay.Auto) != 1 || blankOverlay.Auto[0].Model != "google:vertex/gemini-2.5-flash" {
		t.Fatalf("blank overlay should not wipe base Auto, got %+v", blankOverlay.Auto)
	}

	home := t.TempDir()
	t.Setenv("HOME", home)
	invalidateLoaded()
	t.Cleanup(invalidateLoaded)

	pool := []AutoModelEntry{
		{Model: "google:vertex/gemini-2.5-flash"},
		{Model: "google:vertex/gemini-4-neon", Efforts: []string{"low", "high"}},
	}
	if err := UpdateAutoPoolAt(pool, ScopeUser); err != nil {
		t.Fatalf("UpdateAutoPoolAt(set) error = %v", err)
	}
	loaded, err := NewLoader().LoadFile(filepath.Join(home, ".san", "settings.json"))
	if err != nil {
		t.Fatalf("LoadFile error = %v", err)
	}
	if !reflect.DeepEqual(loaded.Auto, pool) {
		t.Fatalf("loaded Auto = %+v, want %+v", loaded.Auto, pool)
	}

	if err := UpdateAutoPoolAt(nil, ScopeUser); err != nil {
		t.Fatalf("UpdateAutoPoolAt(clear) error = %v", err)
	}
	loaded, err = NewLoader().LoadFile(filepath.Join(home, ".san", "settings.json"))
	if err != nil {
		t.Fatalf("LoadFile after clear error = %v", err)
	}
	if len(loaded.Auto) != 0 {
		t.Fatalf("expected cleared Auto pool, got %+v", loaded.Auto)
	}
}
