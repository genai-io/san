package skill

import (
	"maps"
	"regexp"
	"strings"
	"unicode"
)

const (
	maxRemoteSkillDescRunes = 200
	maxRemoteSkillURIs      = 32
	maxRemoteSkillsPerSync  = 256
)

// validRemoteSkillIdent restricts MCP-advertised skill names and namespaces to
// safe single-token identifiers, preventing prompt/XML injection via PromptSection.
var validRemoteSkillIdent = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

type mcpSkillSig struct {
	description  string
	argumentHint string
	state        SkillState
	refCount     int
}

// SyncMCPSkills replaces all in-memory ScopeMCP skills in r with incoming.
// Local and persona skills always win on name collision. Persisted states in
// skills.json override the default StateActive so disabling an MCP skill sticks
// across reconnects. Returns true if the effective MCP skill set changed.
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

	r.mcpSkills = make(map[string]*Skill, len(incoming))
	for _, raw := range incoming {
		if len(r.mcpSkills) >= maxRemoteSkillsPerSync {
			break
		}
		if raw == nil {
			continue
		}
		name := strings.TrimSpace(raw.Name)
		ns := strings.TrimSpace(raw.Namespace)
		if !validRemoteSkillIdent.MatchString(name) {
			continue
		}
		if ns != "" && !validRemoteSkillIdent.MatchString(ns) {
			continue
		}

		cp := *raw
		cp.Name = name
		cp.Namespace = ns
		cp.Description = sanitizeRemoteSkillDesc(cp.Description)
		cp.ArgumentHint = sanitizeRemoteSkillDesc(cp.ArgumentHint)
		cp.ResourceURIs = sanitizeRemoteSkillURIs(cp.ResourceURIs)
		cp.Scope = ScopeMCP

		fn := cp.FullName()
		if _, dup := r.mcpSkills[fn]; dup {
			continue
		}
		r.mcpSkills[fn] = &cp
	}

	r.overlayMCPSkillsLocked()

	after := make(map[string]mcpSkillSig)
	for fn, sk := range r.skills {
		if sk.Scope == ScopeMCP {
			after[fn] = mcpSkillSig{
				description:  sk.Description,
				argumentHint: sk.ArgumentHint,
				state:        sk.State,
				refCount:     len(sk.ResourceURIs),
			}
		}
	}
	return !maps.Equal(before, after)
}

func (r *Registry) overlayMCPSkillsLocked() {
	for fn, raw := range r.mcpSkills {
		if existing, occupied := r.skills[fn]; occupied && existing.Scope != ScopeMCP {
			continue
		}
		cp := *raw
		state := StateActive
		// /skills persists MCP overrides to userStore, so userStore takes
		// precedence over any legacy projectStore entry for ScopeMCP.
		if r.projectStore != nil {
			if saved, ok := r.projectStore.State(fn); ok {
				state = saved
			}
		}
		if r.userStore != nil {
			if saved, ok := r.userStore.State(fn); ok {
				state = saved
			}
		}
		if cp.DisableModelInvocation && state == StateActive {
			state = StateEnable
		}
		cp.State = state
		r.skills[fn] = &cp
	}
}

func sanitizeRemoteSkillDesc(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	runes := []rune(s)
	if len(runes) > maxRemoteSkillDescRunes {
		return string(runes[:maxRemoteSkillDescRunes-1]) + "…"
	}
	return s
}

func sanitizeRemoteSkillURIs(uris []string) []string {
	if len(uris) == 0 {
		return nil
	}
	out := make([]string, 0, min(len(uris), maxRemoteSkillURIs))
	for _, u := range uris {
		if len(out) >= maxRemoteSkillURIs {
			break
		}
		u = strings.TrimSpace(u)
		if u == "" || strings.IndexFunc(u, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
			continue
		}
		out = append(out, u)
	}
	return out
}
