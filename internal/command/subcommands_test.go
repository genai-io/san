package command

import (
	"slices"
	"testing"
)

func TestMatchingCompletesSubcommandsByLevel(t *testing.T) {
	r := &Registry{}
	for query, want := range map[string][]string{
		"/tree ":               {"tree switch", "tree summarize", "tree label", "tree fork"},
		"/tree f":              {"tree fork"},
		"/loop ":               {"loop once", "loop list", "loop delete"},
		"/loop o":              {"loop once"},
		"/plugin marketplace ": {"plugin marketplace list", "plugin marketplace add", "plugin marketplace remove", "plugin marketplace sync"},
		"/memory edit g":       {"memory edit global"},
		"/voice ":              {"voice on", "voice off", "voice device", "voice speak"},
		"/voice speak ":        {"voice speak on", "voice speak off"},
		"/loop list ":          nil,
	} {
		var got []string
		for _, info := range r.Matching(query) {
			got = append(got, info.Name)
		}
		if !slices.Equal(got, want) {
			t.Errorf("Matching(%q) = %v, want %v", query, got, want)
		}
	}
}
