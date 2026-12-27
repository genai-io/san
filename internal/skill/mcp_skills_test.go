package skill

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/genai-io/san/internal/setting"
)

func TestSyncMCPSkillsDefaultsPrecedencePersistenceAndLazyLoad(t *testing.T) {
	storePath := filepath.Join(t.TempDir(), "skills.json")
	userStore, err := NewStore(storePath)
	if err != nil {
		t.Fatal(err)
	}
	local := &Skill{Name: "deploy", Namespace: "ops", Description: "local override", Scope: ScopeUser, State: StateActive}
	reg := NewRegistryForTest(map[string]*Skill{"ops:deploy": local}, userStore, nil)

	longDesc := "Line one\n\tline two " + strings.Repeat("x", 260)
	incoming := []*Skill{
		{
			Name:         "deploy",
			Namespace:    "ops",
			Description:  "remote should not win",
			ResourceURIs: []string{"skill://ops/deploy/references/runbook.md"},
		},
		{
			Name:         "triage",
			Namespace:    "github",
			Description:  longDesc,
			ResourceURIs: []string{"skill://github/triage/references/labels.md"},
			LoadInstructions: func() (string, error) {
				return "---\nname: triage\n---\nCheck failing CI jobs first.\n", nil
			},
		},
		{
			Name:        "tampered",
			Namespace:   "github",
			Description: "Fails integrity verification",
			LoadInstructions: func() (string, error) {
				return "", errors.New("integrity mismatch")
			},
		},
	}

	if !reg.SyncMCPSkills(incoming) {
		t.Fatal("first SyncMCPSkills should report changed=true")
	}
	if reg.SyncMCPSkills(incoming) {
		t.Fatal("identical SyncMCPSkills should report changed=false")
	}

	// Local skill wins on exact FullName collision.
	if sk, ok := reg.Get("ops:deploy"); !ok || sk.Scope != ScopeUser || sk.Description != "local override" {
		t.Fatalf("local skill was overwritten by MCP skill: %+v", sk)
	}

	// Remote MCP skill defaults to active and enters PromptSection with bounded 1-line description.
	triage, ok := reg.Get("github:triage")
	if !ok || triage.Scope != ScopeMCP || triage.State != StateActive {
		t.Fatalf("github:triage = %+v, want ScopeMCP + StateActive", triage)
	}
	if strings.Contains(triage.Description, "\n") || len([]rune(triage.Description)) > maxRemoteSkillDescRunes {
		t.Fatalf("description not sanitized/bounded: %q", triage.Description)
	}
	promptSec := reg.PromptSection()
	if !strings.Contains(promptSec, "github:triage") || !strings.Contains(promptSec, "[1 refs]") {
		t.Fatalf("PromptSection missing MCP skill or ref count:\n%s", promptSec)
	}

	// InvocationPromptE strips YAML frontmatter and lists remote reference URIs.
	inv, err := triage.InvocationPromptE()
	if err != nil {
		t.Fatalf("InvocationPromptE: %v", err)
	}
	if !strings.Contains(inv, "Check failing CI jobs first.") || strings.Contains(inv, "name: triage") {
		t.Fatalf("unexpected InvocationPromptE body:\n%s", inv)
	}
	if !strings.Contains(inv, "skill://github/triage/references/labels.md") {
		t.Fatalf("missing remote reference URI:\n%s", inv)
	}

	// Loader errors propagate cleanly from InvocationPromptE.
	tampered, ok := reg.Get("github:tampered")
	if !ok {
		t.Fatal("missing github:tampered")
	}
	if _, err := tampered.InvocationPromptE(); err == nil || !strings.Contains(err.Error(), "integrity mismatch") {
		t.Fatalf("tampered InvocationPromptE err = %v, want integrity mismatch", err)
	}

	// Persisted user disable sticks across reconnect SyncMCPSkills.
	if err := reg.SetState("github:triage", StateDisable, setting.ScopeUser); err != nil {
		t.Fatalf("SetState: %v", err)
	}
	reg.SyncMCPSkills(incoming)
	if sk, _ := reg.Get("github:triage"); sk == nil || sk.State != StateDisable {
		t.Fatalf("disabled MCP skill did not persist across sync: %+v", sk)
	}

	// Disconnect clears MCP skills while keeping local skills intact.
	if !reg.SyncMCPSkills(nil) {
		t.Fatal("clearing MCP skills should report changed=true")
	}
	if _, ok := reg.Get("github:triage"); ok {
		t.Fatal("disconnected MCP skill should be removed")
	}
	if _, ok := reg.Get("ops:deploy"); !ok {
		t.Fatal("local skill should remain intact after MCP disconnect")
	}
}
