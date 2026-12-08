package core

import (
	"fmt"
	"maps"
	"math"
	"strings"
	"unicode"
	"unicode/utf8"
)

const DefaultCompactionPercent = 90
const maxCompactionTokensK = math.MaxInt / 1000

// CompactionPolicy triggers at the earlier of its enabled limits. The zero
// policy uses DefaultCompactionPercent; zero Percent with TokensK is token-only.
type CompactionPolicy struct {
	Percent     int               `json:"percent,omitempty"`
	TokensK     int               `json:"tokensK,omitempty"`
	DisableAuto bool              `json:"disableAuto,omitempty"` // skips preflight, not overflow recovery
	Prompts     map[string]string `json:"prompts,omitempty"`
	Prompt      string            `json:"prompt,omitempty"` // empty selects the built-in prompt
}

const (
	maxCompactionPrompts         = 32
	maxCompactionPromptNameBytes = 64
	maxCompactionPromptBodyBytes = 32 * 1024
)

// Clone returns a policy with an independent prompt map.
func (p CompactionPolicy) Clone() CompactionPolicy {
	p.Prompts = maps.Clone(p.Prompts)
	return p
}

// Equal compares configured values; nil and empty prompt maps are equivalent.
func (p CompactionPolicy) Equal(other CompactionPolicy) bool {
	return p.Percent == other.Percent && p.TokensK == other.TokensK &&
		p.DisableAuto == other.DisableAuto && p.Prompt == other.Prompt && maps.Equal(p.Prompts, other.Prompts)
}

// PromptText returns the selected custom text verbatim, or blank for the built-in
// or an invalid selection (including settings edited directly on disk).
func (p CompactionPolicy) PromptText() string {
	if len(p.Prompts) > maxCompactionPrompts || !validCompactionPromptName(p.Prompt) {
		return ""
	}
	text := p.Prompts[p.Prompt]
	if !validCompactionPromptBody(text) {
		return ""
	}
	return text
}

func validCompactionPromptName(name string) bool {
	return name != "" && len(name) <= maxCompactionPromptNameBytes && utf8.ValidString(name) &&
		strings.TrimSpace(name) == name && !strings.EqualFold(name, "Default") &&
		strings.IndexFunc(name, unicode.IsControl) == -1
}

func validCompactionPromptBody(text string) bool {
	return len(text) <= maxCompactionPromptBodyBytes && utf8.ValidString(text) && strings.TrimSpace(text) != ""
}

// WithDefaults fills in the window percentage when neither trigger is configured.
func (p CompactionPolicy) WithDefaults() CompactionPolicy {
	if p.Percent == 0 && p.TokensK == 0 {
		p.Percent = DefaultCompactionPercent
	}
	return p
}

// Validate checks the configured limits before persistence.
func (p CompactionPolicy) Validate() error {
	if p.Percent < 0 || p.Percent > 100 {
		return fmt.Errorf("compaction percent must be between 0 and 100")
	}
	if p.TokensK < 0 || p.TokensK > maxCompactionTokensK {
		return fmt.Errorf("compaction tokensK must be between 0 and %d", maxCompactionTokensK)
	}
	if len(p.Prompts) > maxCompactionPrompts {
		return fmt.Errorf("compaction supports at most %d custom prompts", maxCompactionPrompts)
	}
	for name, text := range p.Prompts {
		if !validCompactionPromptName(name) {
			return fmt.Errorf("invalid compaction prompt name %q: use 1–%d bytes without surrounding whitespace or control characters; Default is reserved", name, maxCompactionPromptNameBytes)
		}
		if !validCompactionPromptBody(text) {
			return fmt.Errorf("compaction prompt %q must have nonblank UTF-8 text of at most %d bytes", name, maxCompactionPromptBodyBytes)
		}
	}
	if p.Prompt != "" && p.PromptText() == "" {
		return fmt.Errorf("unknown compaction prompt %q (use an empty selection for the built-in Default)", p.Prompt)
	}
	return nil
}

// Threshold returns the trigger in tokens, or zero when disabled or unknown.
// A known window with zero prompt room cannot be made usable by compaction.
// Negative budgets are unknown. Invalid configured limits are ignored independently.
func (p CompactionPolicy) Threshold(window, budget int) int {
	if p.DisableAuto || (window > 0 && budget == 0) {
		return 0
	}
	p = p.WithDefaults()
	threshold := max(0, budget)
	addLimit := func(limit int) {
		if threshold == 0 || limit < threshold {
			threshold = limit
		}
	}
	if window > 0 && p.Percent > 0 && p.Percent <= 100 {
		// Split before multiplying to avoid overflowing even for MaxInt windows.
		addLimit(max(1, window/100*p.Percent+window%100*p.Percent/100))
	}
	if p.TokensK > 0 && p.TokensK <= maxCompactionTokensK {
		addLimit(p.TokensK * 1000)
	}
	return threshold
}
