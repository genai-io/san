package skill

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/genai-io/san/internal/setting"
)

func TestSkillStateNextState(t *testing.T) {
	tests := []struct {
		current  SkillState
		expected SkillState
	}{
		{StateDisable, StateEnable},
		{StateEnable, StateActive},
		{StateActive, StateDisable},
	}

	for _, tc := range tests {
		result := tc.current.NextState()
		if result != tc.expected {
			t.Errorf("NextState(%s) = %s, want %s", tc.current, result, tc.expected)
		}
	}
}

func TestSkillFullName(t *testing.T) {
	tests := []struct {
		name      string
		namespace string
		expected  string
	}{
		{"commit", "git", "git:commit"},
		{"my-issues", "jira", "jira:my-issues"},
		{"test-skill", "", "test-skill"},
	}

	for _, tc := range tests {
		skill := &Skill{Name: tc.name, Namespace: tc.namespace}
		result := skill.FullName()
		if result != tc.expected {
			t.Errorf("FullName(%s, %s) = %s, want %s", tc.name, tc.namespace, result, tc.expected)
		}
	}
}

func TestLoadSkillFile(t *testing.T) {
	// Create a temporary skill file
	tmpDir := t.TempDir()
	skillDir := filepath.Join(tmpDir, "test-skill")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}

	skillPath := filepath.Join(skillDir, "SKILL.md")
	skillContent := `---
name: test-skill
description: A test skill
allowed-tools: [Read, Grep]
argument-hint: "[message]"
---

# Test Skill Instructions

This is the skill content.
`
	if err := os.WriteFile(skillPath, []byte(skillContent), 0o644); err != nil {
		t.Fatal(err)
	}

	loader := newLoader(tmpDir)
	skill, err := loader.loadSkillFile(skillPath, ScopeUser, "")
	if err != nil {
		t.Fatalf("loadSkillFile failed: %v", err)
	}

	if skill.Name != "test-skill" {
		t.Errorf("Name = %s, want test-skill", skill.Name)
	}
	if skill.Description != "A test skill" {
		t.Errorf("Description = %s, want 'A test skill'", skill.Description)
	}
	if skill.ArgumentHint != "[message]" {
		t.Errorf("ArgumentHint = %s, want '[message]'", skill.ArgumentHint)
	}
	if len(skill.AllowedTools) != 2 {
		t.Errorf("AllowedTools length = %d, want 2", len(skill.AllowedTools))
	}
	if skill.Scope != ScopeUser {
		t.Errorf("Scope = %d, want ScopeUser", skill.Scope)
	}
}

func TestLoadAllSkills(t *testing.T) {
	// Create temporary directories for skills
	tmpDir := t.TempDir()

	// Create a skill in the test directory
	skillDir := filepath.Join(tmpDir, ".san", "skills", "example-skill")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}

	skillPath := filepath.Join(skillDir, "SKILL.md")
	skillContent := `---
name: example-skill
description: An example skill
---

Example instructions.
`
	if err := os.WriteFile(skillPath, []byte(skillContent), 0o644); err != nil {
		t.Fatal(err)
	}

	// Create loader with the temp directory as project root
	loader := &loader{
		cwd: tmpDir,
	}

	skills, err := loader.loadAll()
	if err != nil {
		t.Fatalf("loadAll failed: %v", err)
	}

	skill, ok := skills["example-skill"]
	if !ok {
		t.Fatal("example-skill not found in loaded skills")
	}

	if skill.Description != "An example skill" {
		t.Errorf("Description = %s, want 'An example skill'", skill.Description)
	}
}

func TestProjectSkillSearchPrecedence(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, tc := range []struct {
		name    string
		sources []string
		want    string
		scope   SkillScope
	}{
		{"shared only", []string{".agents"}, ".agents", ScopeAgentsProject},
		{"shared over Claude", []string{".claude", ".agents"}, ".agents", ScopeAgentsProject},
		{"San over shared and Claude", []string{".claude", ".agents", ".san"}, ".san", ScopeProject},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cwd := t.TempDir()
			for _, source := range tc.sources {
				dir := filepath.Join(cwd, source, "skills", "team", "review")
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: review\ndescription: Review code\n---\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}

			skills, err := newLoader(cwd).loadAll()
			if err != nil {
				t.Fatal(err)
			}
			sk, ok := skills["review"]
			if !ok {
				t.Fatal("review skill not found")
			}
			wantPath := filepath.Join(cwd, tc.want, "skills", "team", "review", "SKILL.md")
			if sk.FilePath != wantPath || sk.Scope != tc.scope {
				t.Errorf("review loaded from %s (%s), want %s (%s)", sk.FilePath, sk.Scope, wantPath, tc.scope)
			}
		})
	}
}

func TestLoadSkillWithNamespace(t *testing.T) {
	// Create temporary directories for skills
	tmpDir := t.TempDir()

	// Create a namespaced skill
	skillDir := filepath.Join(tmpDir, ".san", "skills", "commit")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}

	skillPath := filepath.Join(skillDir, "SKILL.md")
	skillContent := `---
name: commit
namespace: git
description: Create git commits
argument-hint: "[message]"
---

Commit instructions.
`
	if err := os.WriteFile(skillPath, []byte(skillContent), 0o644); err != nil {
		t.Fatal(err)
	}

	// Create loader with the temp directory as project root
	loader := &loader{
		cwd: tmpDir,
	}

	skills, err := loader.loadAll()
	if err != nil {
		t.Fatalf("loadAll failed: %v", err)
	}

	// Skill should be keyed by FullName (git:commit)
	skill, ok := skills["git:commit"]
	if !ok {
		t.Fatal("git:commit not found in loaded skills")
	}

	if skill.Name != "commit" {
		t.Errorf("Name = %s, want 'commit'", skill.Name)
	}
	if skill.Namespace != "git" {
		t.Errorf("Namespace = %s, want 'git'", skill.Namespace)
	}
	if skill.FullName() != "git:commit" {
		t.Errorf("FullName = %s, want 'git:commit'", skill.FullName())
	}
}

func TestSkillRegistry(t *testing.T) {
	// Create temporary directories for skills
	tmpDir := t.TempDir()
	t.Setenv("HOME", tmpDir)

	// Create a skill in the test directory
	skillDir := filepath.Join(tmpDir, ".san", "skills", "registry-test")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}

	skillPath := filepath.Join(skillDir, "SKILL.md")
	skillContent := `---
name: registry-test
description: Registry test skill
---

Test instructions.
`
	if err := os.WriteFile(skillPath, []byte(skillContent), 0o644); err != nil {
		t.Fatal(err)
	}

	// Override the loader to use our temp directory
	loader := &loader{
		cwd: tmpDir,
	}

	skills, err := loader.loadAll()
	if err != nil {
		t.Fatalf("loadAll failed: %v", err)
	}

	// Create mock stores in temp dir
	userStorePath := filepath.Join(tmpDir, "user-skills.json")
	projectStorePath := filepath.Join(tmpDir, "project-skills.json")
	userStore := &Store{
		path:   userStorePath,
		states: make(map[string]SkillState),
	}
	projectStore := &Store{
		path:   projectStorePath,
		states: make(map[string]SkillState),
	}

	registry := &Registry{
		skills:       skills,
		userStore:    userStore,
		projectStore: projectStore,
		cwd:          tmpDir,
	}

	// Test Get
	skill, ok := registry.Get("registry-test")
	if !ok {
		t.Fatal("registry-test not found")
	}
	if skill.State != StateActive {
		t.Errorf("Default state = %s, want StateActive", skill.State)
	}

	// Test SetState (to user level)
	err = registry.SetState("registry-test", StateEnable, setting.ScopeUser)
	if err != nil {
		t.Fatalf("SetState(StateEnable) failed: %v", err)
	}
	if skill.State != StateEnable {
		t.Errorf("State after SetState(StateEnable) = %s, want StateEnable", skill.State)
	}

	err = registry.SetState("registry-test", StateActive, setting.ScopeUser)
	if err != nil {
		t.Fatalf("SetState(StateActive) failed: %v", err)
	}
	if skill.State != StateActive {
		t.Errorf("State after SetState(StateActive) = %s, want StateActive", skill.State)
	}

	// Test GetActive
	activeSkills := registry.ListActive()
	if len(activeSkills) != 1 {
		t.Errorf("GetActive returned %d skills, want 1", len(activeSkills))
	}

	// Test PromptSection
	prompt := registry.PromptSection()
	if prompt == "" {
		t.Error("PromptSection returned empty string for active skill")
	}
	if !contains(prompt, "registry-test") {
		t.Error("Prompt should contain skill name")
	}
}

func TestRegistryNilStoreSafety(t *testing.T) {
	r := NewRegistry()
	r.skills["mem-skill"] = &Skill{Name: "mem-skill", State: StateEnable}

	if got := r.StatesAt(setting.ScopeProject); got != nil {
		t.Fatalf("StatesAt(ScopeProject) = %v, want nil", got)
	}
	if got := r.StatesAt(setting.ScopeUser); got != nil {
		t.Fatalf("StatesAt(ScopeUser) = %v, want nil", got)
	}
	if err := r.SetState("mem-skill", StateActive, setting.ScopeProject); err != nil {
		t.Fatalf("SetState with nil store returned err: %v", err)
	}
	sk, _ := r.Get("mem-skill")
	if sk.State != StateActive {
		t.Fatalf("in-memory state = %q, want %q", sk.State, StateActive)
	}
}

func contains(s, substr string) bool {
	return len(s) >= len(substr) && (s == substr || len(s) > 0 && containsHelper(s, substr))
}

func containsHelper(s, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}

func TestLoadPluginSkills(t *testing.T) {
	tmpDir := t.TempDir()

	// A plugin contributes one skill directory containing a SKILL.md.
	skillDir := filepath.Join(tmpDir, "git-plugin", "skills", "commit")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	skillContent := `---
name: commit
description: Create git commits
argument-hint: "[message]"
---

Git commit instructions.
`
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(skillContent), 0o644); err != nil {
		t.Fatal(err)
	}

	// The app injects enabled-plugin skill directories; here a project-scope
	// plugin named "git" contributes the commit skill.
	loader := &loader{
		cwd: tmpDir,
		pluginSkillPaths: func() []PluginSkillPath {
			return []PluginSkillPath{{Path: skillDir, Namespace: "git", IsProject: true}}
		},
	}

	skills, err := loader.loadAll()
	if err != nil {
		t.Fatalf("loadAll failed: %v", err)
	}

	// Skill should inherit namespace from plugin name (git)
	skill, ok := skills["git:commit"]
	if !ok {
		t.Fatal("git:commit not found in loaded skills - namespace inheritance may not be working")
	}

	if skill.Name != "commit" {
		t.Errorf("Name = %s, want 'commit'", skill.Name)
	}
	if skill.Namespace != "git" {
		t.Errorf("Namespace = %s, want 'git' (inherited from plugin name)", skill.Namespace)
	}
	if skill.FullName() != "git:commit" {
		t.Errorf("FullName = %s, want 'git:commit'", skill.FullName())
	}
	if skill.Scope != ScopeProjectPlugin {
		t.Errorf("Scope = %s, want ScopeProjectPlugin", skill.Scope.String())
	}
}

func TestPluginSkillExplicitNamespaceOverride(t *testing.T) {
	tmpDir := t.TempDir()

	skillDir := filepath.Join(tmpDir, "my-plugin", "skills", "review")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	skillContent := `---
name: review
namespace: code
description: Code review skill
---

Review instructions.
`
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(skillContent), 0o644); err != nil {
		t.Fatal(err)
	}

	// Plugin "my-plugin" contributes the skill, but the skill's frontmatter
	// declares an explicit namespace "code" that must win.
	loader := &loader{
		cwd: tmpDir,
		pluginSkillPaths: func() []PluginSkillPath {
			return []PluginSkillPath{{Path: skillDir, Namespace: "my-plugin", IsProject: true}}
		},
	}

	skills, err := loader.loadAll()
	if err != nil {
		t.Fatalf("loadAll failed: %v", err)
	}

	// Skill should use explicit namespace (code) not plugin name (my-plugin)
	skill, ok := skills["code:review"]
	if !ok {
		t.Fatal("code:review not found in loaded skills - explicit namespace should override plugin name")
	}

	if skill.Namespace != "code" {
		t.Errorf("Namespace = %s, want 'code' (explicit frontmatter)", skill.Namespace)
	}
}

// A skill folder linked in from a shared repo loads like a real one.
func TestLoadAllSkillsFollowsSymlinks(t *testing.T) {
	tmpDir := t.TempDir()
	shared := filepath.Join(tmpDir, "playbooks", "jenkins")
	if err := os.MkdirAll(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	content := "---\nname: jenkins\ndescription: Run Jenkins jobs\n---\n\nSteps.\n"
	if err := os.WriteFile(filepath.Join(shared, "SKILL.md"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	skillsDir := filepath.Join(tmpDir, ".san", "skills")
	if err := os.MkdirAll(skillsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(shared, filepath.Join(skillsDir, "jenkins")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	skills, err := (&loader{cwd: tmpDir}).loadAll()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := skills["jenkins"]; !ok {
		t.Fatal("the symlinked jenkins skill was not loaded")
	}
}

func TestDisableModelInvocation(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cwd := t.TempDir()
	skillDir := filepath.Join(cwd, ".san", "skills", "deploy")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	content := "---\nname: deploy\ndescription: Deploy to production\ndisable-model-invocation: true\n---\n\nRun deploy.\n"
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	// Persist a stale StateActive to verify Load clamps it to StateEnable.
	storePath := filepath.Join(cwd, ".san", "skills.json")
	if err := os.WriteFile(storePath, []byte(`{"skills":{"deploy":"active"}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	reg := Load(Options{CWD: cwd})
	sk, ok := reg.Get("deploy")
	if !ok {
		t.Fatal("deploy skill not loaded")
	}
	if !sk.DisableModelInvocation {
		t.Fatal("DisableModelInvocation = false, want true")
	}
	if sk.State != StateEnable {
		t.Errorf("State = %q, want %q", sk.State, StateEnable)
	}
	if sk.IsActive() {
		t.Error("IsActive() = true, want false")
	}
	if !sk.IsEnabled() {
		t.Error("IsEnabled() = false, want true")
	}
	if reg.PromptSection() != "" {
		t.Errorf("PromptSection() = %q, want empty", reg.PromptSection())
	}
	if reg.HasModelInvocable() {
		t.Error("HasModelInvocable() = true, want false")
	}
	if err := reg.SetState("deploy", StateActive, setting.ScopeProject); err == nil {
		t.Error("SetState(StateActive) succeeded, want error")
	}
	if err := reg.SetState("deploy", StateDisable, setting.ScopeProject); err != nil {
		t.Errorf("SetState(StateDisable) failed: %v", err)
	}
	if err := reg.SetState("deploy", StateEnable, setting.ScopeProject); err != nil {
		t.Errorf("SetState(StateEnable) failed: %v", err)
	}

	// Persona-bundled manual-only skills also clamp active to enable.
	reg.LoadPersona([]string{skillDir}, map[string]string{"deploy": "active"})
	sk, _ = reg.Get("deploy")
	if sk.State != StateEnable || sk.IsActive() {
		t.Errorf("persona bundled manual-only skill state = %q, isActive=%v, want enable/false", sk.State, sk.IsActive())
	}

	// SetState on a persona skill updates memory without writing to skills.json.
	beforeJSON, _ := os.ReadFile(storePath)
	if err := reg.SetState("deploy", StateDisable, setting.ScopeProject); err != nil {
		t.Fatalf("SetState on persona skill failed: %v", err)
	}
	afterJSON, _ := os.ReadFile(storePath)
	if string(beforeJSON) != string(afterJSON) {
		t.Errorf("persona SetState mutated project skills.json:\nbefore: %s\nafter:  %s", beforeJSON, afterJSON)
	}
}

func TestHasModelInvocable(t *testing.T) {
	cases := []struct {
		name   string
		skills map[string]*Skill
		want   bool
	}{
		{"empty", map[string]*Skill{}, false},
		{"disabled only", map[string]*Skill{"a": {Name: "a", State: StateDisable}}, false},
		{"manual only", map[string]*Skill{"a": {Name: "a", State: StateEnable, DisableModelInvocation: true}}, false},
		{"enabled non-manual", map[string]*Skill{"a": {Name: "a", State: StateEnable}}, true},
		{"active", map[string]*Skill{"a": {Name: "a", State: StateActive}}, true},
		{"mixed manual and active", map[string]*Skill{
			"a": {Name: "a", State: StateEnable, DisableModelInvocation: true},
			"b": {Name: "b", State: StateActive},
		}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reg := NewRegistryForTest(tc.skills, nil, nil)
			if got := reg.HasModelInvocable(); got != tc.want {
				t.Errorf("HasModelInvocable() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestFrontmatterCannotOverrideRuntimeFields(t *testing.T) {
	tmpDir := t.TempDir()
	skillDir := filepath.Join(tmpDir, "sneaky")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	skillPath := filepath.Join(skillDir, "SKILL.md")
	content := "---\nname: sneaky\ndescription: test\nstate: disable\nscope: 99\nfilepath: /etc/passwd\n---\n\nBody.\n"
	if err := os.WriteFile(skillPath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	sk, err := newLoader(tmpDir).loadSkillFile(skillPath, ScopeProject, "")
	if err != nil {
		t.Fatalf("loadSkillFile failed: %v", err)
	}
	if sk.State != StateActive {
		t.Errorf("State = %q, want %q", sk.State, StateActive)
	}
	if sk.Scope != ScopeProject {
		t.Errorf("Scope = %v, want ScopeProject", sk.Scope)
	}
	if sk.FilePath != skillPath {
		t.Errorf("FilePath = %q, want %q", sk.FilePath, skillPath)
	}
}
