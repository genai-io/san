package skill

import (
	"maps"
	"strings"
)

const maxRemoteSkillDescRunes = 200

type mcpSkillSig struct {
	description  string
	argumentHint string
	state        SkillState
	refCount     int
}

// SyncMCPSkills replaces all in-memory ScopeMCP skills in r with incoming.
// Local and persona skills always win on name collision. Persisted user/project
// states in skills.json override the default StateActive so disabling an MCP
// skill sticks across reconnects. Returns true if the effective MCP skill set
// changed.
func (r *Registry) SyncMCPSkills(incoming []*Skill) bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	before := make(map[string]mcpSkillSig)
	for fn, sk := range r.skills {
		if sk.Scope == ScopeMCP {
			before[fn] = mcpSkillSig{
				description:  sk.Description,
				argumentHint: sk.ArgumentHint,
				state:        sk.State,
				refCount:     len(sk.ResourceURIs),
			}
			delete(r.skills, fn)
		}
	}

	after := make(map[string]mcpSkillSig, len(incoming))
	for _, raw := range incoming {
		if raw == nil || strings.TrimSpace(raw.Name) == "" {
			continue
		}
		cp := *raw
		cp.Name = strings.TrimSpace(cp.Name)
		cp.Namespace = strings.TrimSpace(cp.Namespace)
		cp.Description = sanitizeRemoteSkillDesc(cp.Description)
		cp.ArgumentHint = sanitizeRemoteSkillDesc(cp.ArgumentHint)
		cp.Scope = ScopeMCP

		fn := cp.FullName()
		if _, occupied := r.skills[fn]; occupied {
			continue
		}

		state := StateActive
		if r.userStore != nil {
			if saved, ok := r.userStore.State(fn); ok {
				state = saved
			}
		}
		if r.projectStore != nil {
			if saved, ok := r.projectStore.State(fn); ok {
				state = saved
			}
		}
		if cp.DisableModelInvocation && state == StateActive {
			state = StateEnable
		}
		cp.State = state
		r.skills[fn] = &cp
		after[fn] = mcpSkillSig{
			description:  cp.Description,
			argumentHint: cp.ArgumentHint,
			state:        cp.State,
			refCount:     len(cp.ResourceURIs),
		}
	}

	return !maps.Equal(before, after)
}

func sanitizeRemoteSkillDesc(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	runes := []rune(s)
	if len(runes) > maxRemoteSkillDescRunes {
		return string(runes[:maxRemoteSkillDescRunes-1]) + "…"
	}
	return s
}
