package setting

import (
	"os"
	"path/filepath"

	"github.com/genai-io/san/internal/core"
)

// Compaction returns a copy of the live policy with the default percentage
// filled in only when both limits are unset.
func (s *Settings) Compaction() core.CompactionPolicy {
	if s != nil {
		s.mu.RLock()
		defer s.mu.RUnlock()
		if s.data != nil && s.data.Compaction != nil {
			return s.data.Compaction.Clone().WithDefaults()
		}
	}
	return (core.CompactionPolicy{}).WithDefaults()
}

func cloneCompactionPolicy(policy *core.CompactionPolicy) *core.CompactionPolicy {
	if policy == nil {
		return nil
	}
	copy := policy.Clone()
	return &copy
}

// SaveCompaction replaces the entire user policy. A zero policy explicitly
// selects defaults. Existing live settings handles can Reload to see the save.
func SaveCompaction(policy core.CompactionPolicy) error {
	policy = policy.Clone()
	if err := policy.Validate(); err != nil {
		return err
	}
	dir := NewLoader().dir(ScopeUser)
	if dir == "" {
		return os.ErrNotExist
	}
	return mutateSettingsPath(filepath.Join(dir, "settings.json"), func(d *Data) {
		d.Compaction = &policy
	})
}
