package skill

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/genai-io/san/internal/infra/atomicfile"
	"github.com/genai-io/san/internal/infra/confdir"
	"github.com/genai-io/san/internal/setting"
)

// NewRegistry creates an empty skill registry.
func NewRegistry() *Registry {
	return &Registry{
		skills: make(map[string]*Skill),
	}
}

// Registry manages loaded skills and their states.
type Registry struct {
	mu           sync.RWMutex
	skills       map[string]*Skill
	userStore    *Store // User-level store (~/.san/skills.json)
	projectStore *Store // Project-level store (.san/skills.json)
	cwd          string // Current working directory for project store

	// onStateChange fires every time a skill transitions between states.
	// Used by the session writer to emit skill.state.changed records.
	// Called with the read lock NOT held — writer may do I/O.
	onStateChange func(name, previous, current, caller string)

	// personaSkills records the skills the active persona loaded into the
	// registry (each with the global skill its name displaced, if any), so
	// ClearPersona removes exactly them and restores the shadowed ones without
	// touching skills.json. nil when no persona skills are loaded.
	personaSkills []personaSkill

	// mcpSkills stores the live ScopeMCP skills synchronized from connected MCP
	// servers so persona load/clear cycles never resurrect disconnected MCP
	// skills or lose live ones.
	mcpSkills map[string]*Skill
}

// StateChangeObserver is the callback shape SetStateChangeObserver registers.
// Fires once per accepted SetState call.
type StateChangeObserver func(name, previous, current, caller string)

// SetStateChangeObserver registers a callback for state transitions. nil
// clears it. Replaces any prior observer; the registry supports a single
// writer consumer at a time, which is enough today (one main session).
func (r *Registry) SetStateChangeObserver(cb StateChangeObserver) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.onStateChange = cb
}

// Store handles persistence of skill states to a skills.json file.
type Store struct {
	mu     sync.RWMutex
	path   string
	states map[string]SkillState
}

// storeData is the JSON structure for skills.json.
type storeData struct {
	Skills map[string]SkillState `json:"skills"`
}

// NewStore creates a new store for skill state persistence at the given path.
func NewStore(path string) (*Store, error) {
	store := &Store{
		path:   path,
		states: make(map[string]SkillState),
	}

	// Load existing states
	store.load()

	return store, nil
}

// NewUserStore creates a store for user-level settings (~/.san/skills.json).
func NewUserStore() (*Store, error) {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	return NewStore(filepath.Join(confdir.Dir(homeDir), "skills.json"))
}

// NewProjectStore creates a store for project-level settings (.san/skills.json).
func NewProjectStore(cwd string) (*Store, error) {
	return NewStore(filepath.Join(confdir.Dir(cwd), "skills.json"))
}

// load reads persisted states from disk.
func (s *Store) load() {
	data, err := os.ReadFile(s.path)
	if err != nil {
		return // File doesn't exist or can't be read
	}

	var storeData storeData
	if err := json.Unmarshal(data, &storeData); err != nil {
		return
	}

	if storeData.Skills != nil {
		s.states = storeData.Skills
	}
}

// save writes states to disk.
func (s *Store) save() error {
	// Ensure directory exists
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}

	storeData := storeData{
		Skills: s.states,
	}

	return atomicfile.WriteJSON(s.path, storeData, 0o644)
}

// State returns the persisted state for a skill.
func (s *Store) State(name string) (SkillState, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	state, ok := s.states[name]
	return state, ok
}

// SetState sets and persists the state for a skill.
func (s *Store) SetState(name string, state SkillState) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.states[name] = state
	return s.save()
}

func (s *Store) cloneStates() map[string]SkillState {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return maps.Clone(s.states)
}

// Initialize loads all skills and applies persisted states.
// This should be called at application startup.
// Get returns a skill by name.
func (r *Registry) Get(name string) (*Skill, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	skill, ok := r.skills[name]
	return skill, ok
}

// FindByPartialName finds a skill by partial name match.
// It tries exact match first, then deterministically picks the highest-priority
// scope matching as a suffix or case-insensitive full name.
func (r *Registry) FindByPartialName(name string) *Skill {
	r.mu.RLock()
	defer r.mu.RUnlock()

	if skill, ok := r.skills[name]; ok {
		return skill
	}

	needle := strings.ToLower(name)
	var best *Skill
	var bestKey string
	for fullName, sk := range r.skills {
		matched := strings.ToLower(fullName) == needle
		if !matched {
			if idx := strings.LastIndex(fullName, ":"); idx >= 0 {
				matched = strings.ToLower(fullName[idx+1:]) == needle
			}
		}
		if !matched {
			continue
		}
		if best == nil || sk.Scope > best.Scope || (sk.Scope == best.Scope && fullName < bestKey) {
			best = sk
			bestKey = fullName
		}
	}

	return best
}

// List returns all skills sorted by full name (namespace:name).
func (r *Registry) List() []*Skill {
	r.mu.RLock()
	defer r.mu.RUnlock()

	skills := make([]*Skill, 0, len(r.skills))
	for _, skill := range r.skills {
		skills = append(skills, skill)
	}

	sort.Slice(skills, func(i, j int) bool {
		return skills[i].FullName() < skills[j].FullName()
	})

	return skills
}

// ListEnabled returns all enabled or active skills.
func (r *Registry) ListEnabled() []*Skill {
	r.mu.RLock()
	defer r.mu.RUnlock()

	skills := make([]*Skill, 0)
	for _, skill := range r.skills {
		if skill.IsEnabled() {
			skills = append(skills, skill)
		}
	}

	sort.Slice(skills, func(i, j int) bool {
		return skills[i].FullName() < skills[j].FullName()
	})

	return skills
}

// ListActive returns all active skills (model-aware).
func (r *Registry) ListActive() []*Skill {
	r.mu.RLock()
	defer r.mu.RUnlock()

	skills := make([]*Skill, 0)
	for _, skill := range r.skills {
		if skill.IsActive() {
			skills = append(skills, skill)
		}
	}

	sort.Slice(skills, func(i, j int) bool {
		return skills[i].FullName() < skills[j].FullName()
	})

	return skills
}

// HasModelInvocable returns true if at least one enabled skill can be invoked by the model.
func (r *Registry) HasModelInvocable() bool {
	r.mu.RLock()
	defer r.mu.RUnlock()

	for _, skill := range r.skills {
		if skill.IsEnabled() && !skill.DisableModelInvocation {
			return true
		}
	}
	return false
}

// SetState sets the state for a skill and persists it to scope's skills.json.
// The name should be the full name (namespace:name or just name).
func (r *Registry) SetState(name string, state SkillState, scope setting.Scope) error {
	r.mu.Lock()
	skill, ok := r.skills[name]
	if !ok {
		r.mu.Unlock()
		return fmt.Errorf("skill not found: %s", name)
	}
	if skill.DisableModelInvocation && state == StateActive {
		r.mu.Unlock()
		return fmt.Errorf("skill %s has disable-model-invocation and cannot be set to active", skill.FullName())
	}
	previous := skill.State
	skill.State = state
	observer := r.onStateChange
	fullName := skill.FullName()
	var store *Store
	if skill.Scope != ScopePersona {
		store = r.store(scope)
	}
	r.mu.Unlock()

	var err error
	if store != nil {
		err = store.SetState(fullName, state)
	}

	// Fire observer after the write so the writer sees the durable state
	// transition, not a no-op or rollback-on-error.
	if err == nil && observer != nil && previous != state {
		observer(fullName, string(previous), string(state), "user:/skills:"+string(scope))
	}
	return err
}

// StatesAt returns a copy of the skill states saved in scope.
func (r *Registry) StatesAt(scope setting.Scope) map[string]SkillState {
	r.mu.RLock()
	s := r.store(scope)
	r.mu.RUnlock()
	if s != nil {
		return s.cloneStates()
	}
	return nil
}

// store is the skills.json store for scope.
func (r *Registry) store(scope setting.Scope) *Store {
	if scope == setting.ScopeUser {
		return r.userStore
	}
	return r.projectStore
}

// PromptSection renders active skill descriptions; instructions are loaded on invocation.
func (r *Registry) PromptSection() string {
	active := r.ListActive()
	if len(active) == 0 {
		return ""
	}

	var sb strings.Builder
	sb.WriteString("Use the Skill tool to invoke these capabilities:\n\n")

	for _, skill := range active {
		// Only include name and description (progressive loading)
		sb.WriteString(fmt.Sprintf("- %s: %s", skill.FullName(), skill.Description))
		if skill.ArgumentHint != "" {
			sb.WriteString(fmt.Sprintf(" %s", skill.ArgumentHint))
		}
		if skill.HasResources() {
			resources := []string{}
			if len(skill.Scripts) > 0 {
				resources = append(resources, fmt.Sprintf("%d scripts", len(skill.Scripts)))
			}
			refCount := len(skill.References)
			if refCount == 0 {
				refCount = len(skill.ResourceURIs)
			}
			if refCount > 0 {
				resources = append(resources, fmt.Sprintf("%d refs", refCount))
			}
			if len(resources) > 0 {
				sb.WriteString(fmt.Sprintf(" [%s]", strings.Join(resources, ", ")))
			}
		}
		sb.WriteString("\n")
	}

	sb.WriteString("\nInvoke with: Skill(skill=\"name\", args=\"optional args\")")
	return sb.String()
}

// SkillInvocationPrompt returns the full skill content wrapped in XML for injection.
// The name should be the full name (namespace:name or just name).
func (r *Registry) SkillInvocationPrompt(name string) string {
	r.mu.RLock()
	defer r.mu.RUnlock()

	skill, ok := r.skills[name]
	if !ok {
		return ""
	}

	return skill.InvocationPrompt()
}

// InvocationPrompt renders the skill's instructions and resource paths without arguments.
func (s *Skill) InvocationPrompt() string {
	prompt, _ := s.InvocationPromptE()
	return prompt
}

// InvocationPromptE renders the skill's instructions and resource paths,
// surfacing any remote load or SHA-256 verification error.
func (s *Skill) InvocationPromptE() (string, error) {
	return s.InvocationPromptWithContext(context.Background())
}

// InvocationPromptWithContext renders the skill's instructions and resource
// paths, propagating ctx to remote loaders.
func (s *Skill) InvocationPromptWithContext(ctx context.Context) (string, error) {
	instructions, err := s.InstructionsWithContext(ctx)
	if err != nil {
		return "", err
	}
	if instructions == "" {
		return "", nil
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "<skill-invocation name=\"%s\">\n", s.FullName())

	if s.SkillDir != "" {
		if len(s.Scripts) > 0 {
			sb.WriteString("Available scripts (use Bash to execute):\n")
			for _, script := range s.Scripts {
				fmt.Fprintf(&sb, "  - %s/scripts/%s\n", s.SkillDir, script)
			}
			sb.WriteString("\n")
		}
		if len(s.References) > 0 {
			sb.WriteString("Reference files (use Read when needed):\n")
			for _, ref := range s.References {
				fmt.Fprintf(&sb, "  - %s/references/%s\n", s.SkillDir, ref)
			}
			sb.WriteString("\n")
		}
	} else if len(s.ResourceURIs) > 0 {
		if s.Namespace != "" {
			fmt.Fprintf(&sb, "Reference resources (use ReadMcpResource with server=%q when needed):\n", s.Namespace)
		} else {
			sb.WriteString("Reference resources (use ReadMcpResource when needed):\n")
		}
		for _, uri := range s.ResourceURIs {
			fmt.Fprintf(&sb, "  - %s\n", uri)
		}
		sb.WriteString("\n")
	}

	sb.WriteString(instructions)
	sb.WriteString("\n</skill-invocation>")

	return sb.String(), nil
}

// Count returns the total number of loaded skills.
func (r *Registry) Count() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.skills)
}

// IsEnabled returns true if the named skill exists and is enabled or active.
func (r *Registry) IsEnabled(name string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	skill, ok := r.skills[name]
	if !ok {
		return false
	}
	return skill.IsEnabled()
}

// SetEnabled sets the enabled state for a skill and persists it.
// When enabled is true the skill moves to StateEnable; when false it moves to StateDisable.
func (r *Registry) SetEnabled(name string, enabled bool, scope setting.Scope) error {
	state := StateEnable
	if !enabled {
		state = StateDisable
	}
	return r.SetState(name, state, scope)
}

// DisabledAt returns the skill names disabled in scope.
func (r *Registry) DisabledAt(scope setting.Scope) map[string]bool {
	states := r.StatesAt(scope)
	result := make(map[string]bool)
	for name, state := range states {
		if state == StateDisable {
			result[name] = true
		}
	}
	return result
}

// NewRegistryForTest creates a Registry with pre-populated skills and stores.
// Intended for testing only.
func NewRegistryForTest(skills map[string]*Skill, userStore, projectStore *Store) *Registry {
	return &Registry{
		skills:       skills,
		userStore:    userStore,
		projectStore: projectStore,
	}
}
