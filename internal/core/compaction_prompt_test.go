package core

import (
	"strconv"
	"strings"
	"testing"
)

func TestCompactionPromptPolicy(t *testing.T) {
	const text = " Keep the decisions.\nKeep open issues.\n"
	p := CompactionPolicy{Prompt: "Detailed notes", Prompts: map[string]string{"Detailed notes": text}}
	if err := p.Validate(); err != nil || p.PromptText() != text {
		t.Fatalf("valid prompt: text=%q, err=%v", p.PromptText(), err)
	}
	copy := p.Clone()
	if !copy.Equal(p) {
		t.Fatal("clone does not equal original")
	}
	copy.Prompts[p.Prompt] = "changed"
	if copy.Equal(p) || p.PromptText() != text {
		t.Fatal("clone shares the original prompt map")
	}
	copy.Prompt = ""
	if err := copy.Validate(); err != nil || copy.PromptText() != "" {
		t.Fatalf("default selection: text=%q, err=%v", copy.PromptText(), err)
	}
	for _, tc := range []struct{ name, text string }{
		{"dEfAuLt", text}, {" key", text}, {"key\nline", text},
		{strings.Repeat("x", maxCompactionPromptNameBytes+1), text},
		{"Key", " \t\n"}, {"Key", strings.Repeat("x", maxCompactionPromptBodyBytes+1)},
	} {
		bad := CompactionPolicy{Prompt: tc.name, Prompts: map[string]string{tc.name: tc.text}}
		if bad.Validate() == nil || bad.PromptText() != "" {
			t.Errorf("accepted invalid selection %q (body length %d)", tc.name, len(tc.text))
		}
	}
	copy.Prompt = "missing"
	if copy.Validate() == nil || copy.PromptText() != "" {
		t.Fatal("accepted missing selection")
	}
	for i := 0; i < maxCompactionPrompts; i++ {
		copy.Prompts[strconv.Itoa(i)] = text
	}
	copy.Prompt = p.Prompt
	if copy.Validate() == nil || copy.PromptText() != "" {
		t.Fatal("accepted excessive prompt count")
	}
}
