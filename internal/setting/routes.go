package setting

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

// RouteStickyMode controls how long a routed physical model stays pinned across
// consecutive turns of the same conversation.
type RouteStickyMode string

const (
	// RouteStickyCache (default) keeps the current physical model while its
	// prompt cache is warm and prefix is non-trivial to avoid cache-busting
	// downgrades, while still allowing upward escalation for complex tasks or
	// capability/context mismatches.
	RouteStickyCache RouteStickyMode = "cache"
	// RouteStickyTurn re-evaluates rules at the start of every user turn while
	// staying strictly pinned across tool continuations within that turn.
	RouteStickyTurn RouteStickyMode = "turn"
	// RouteStickySession routes once per session (and re-evaluates after
	// compaction or capability/context mismatch).
	RouteStickySession RouteStickyMode = "session"
)

const (
	DefaultRouteCacheTTL       = 270 * time.Second // 4m30s — safely inside 5m ephemeral KV cache windows
	DefaultRouteCacheMinTokens = 4096
)

// RouteCondition matches one routing rule against request hints. Non-empty
// fields are AND-combined.
type RouteCondition struct {
	Complexity []string    `json:"complexity,omitempty"` // "simple", "standard", "complex"
	Slots      []ModelSlot `json:"slots,omitempty"`
	HasImages  *bool       `json:"hasImages,omitempty"`
	MinTokens  int         `json:"minTokens,omitempty"`
	MaxTokens  int         `json:"maxTokens,omitempty"`
	Keywords   []string    `json:"keywords,omitempty"`
}

// RouteRule maps a matching condition to a target model/effort and optional tier.
type RouteRule struct {
	Name   string         `json:"name,omitempty"`
	When   RouteCondition `json:"when,omitzero"`
	Target ModelConfig    `json:"target,omitzero"`
	// Tier orders targets for cache-aware no-downgrade / upward-escalation
	// decisions (higher = more capable). Zero infers from complexity:
	// simple=1, default/standard=2, complex=3.
	Tier int `json:"tier,omitempty"`
}

// RouteConfig defines one virtual model / automatic route under settings.routes.
// In JSON, a route may be written as a string shorthand ("google:vertex/gemini-2.5-flash")
// or a full rule-based routing object.
type RouteConfig struct {
	Description     string          `json:"description,omitempty"`
	Sticky          RouteStickyMode `json:"sticky,omitempty"`
	CacheTTLSeconds int             `json:"cacheTTLSeconds,omitempty"`
	CacheMinTokens  int             `json:"cacheMinTokens,omitempty"`
	// LocalOnly rejects any non-local provider and forbids remote fallback.
	LocalOnly bool          `json:"localOnly,omitempty"`
	Rules     []RouteRule   `json:"rules,omitempty"`
	Default   ModelConfig   `json:"default,omitzero"`
	Fallback  []ModelConfig `json:"fallback,omitempty"`
}

type routeConfigObject struct {
	Description     string          `json:"description,omitempty"`
	Sticky          RouteStickyMode `json:"sticky,omitempty"`
	CacheTTLSeconds int             `json:"cacheTTLSeconds,omitempty"`
	CacheMinTokens  int             `json:"cacheMinTokens,omitempty"`
	LocalOnly       bool            `json:"localOnly,omitempty"`
	Rules           []RouteRule     `json:"rules,omitempty"`
	Default         ModelConfig     `json:"default,omitzero"`
	Fallback        []ModelConfig   `json:"fallback,omitempty"`
}

func (r RouteConfig) isStringShorthand() bool {
	return strings.TrimSpace(r.Default.Model) != "" &&
		r.Default.Effort == "" &&
		!r.Default.Strict &&
		r.Description == "" &&
		r.Sticky == "" &&
		r.CacheTTLSeconds == 0 &&
		r.CacheMinTokens == 0 &&
		!r.LocalOnly &&
		len(r.Rules) == 0 &&
		len(r.Fallback) == 0
}

func (r RouteConfig) MarshalJSON() ([]byte, error) {
	if r.isStringShorthand() {
		return json.Marshal(strings.TrimSpace(r.Default.Model))
	}
	return json.Marshal(routeConfigObject(r))
}

func (r *RouteConfig) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*r = RouteConfig{}
		return nil
	}
	if trimmed[0] == '"' {
		var target string
		if err := json.Unmarshal(trimmed, &target); err != nil {
			return err
		}
		*r = RouteConfig{Default: ModelConfig{Model: strings.TrimSpace(target)}}
		return nil
	}
	if trimmed[0] != '{' {
		return fmt.Errorf("route config must be a string or object")
	}
	var obj routeConfigObject
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return err
	}
	*r = RouteConfig(obj)
	return nil
}

func (r RouteConfig) EffectiveSticky() RouteStickyMode {
	switch RouteStickyMode(strings.ToLower(strings.TrimSpace(string(r.Sticky)))) {
	case RouteStickyTurn:
		return RouteStickyTurn
	case RouteStickySession:
		return RouteStickySession
	default:
		return RouteStickyCache
	}
}

func (r RouteConfig) EffectiveCacheTTL() time.Duration {
	if r.CacheTTLSeconds > 0 {
		return time.Duration(r.CacheTTLSeconds) * time.Second
	}
	return DefaultRouteCacheTTL
}

func (r RouteConfig) EffectiveCacheMinTokens() int {
	if r.CacheMinTokens > 0 {
		return r.CacheMinTokens
	}
	return DefaultRouteCacheMinTokens
}

func (r RouteConfig) Clone() RouteConfig {
	out := r
	if len(r.Rules) > 0 {
		out.Rules = make([]RouteRule, len(r.Rules))
		for i, rule := range r.Rules {
			rc := rule
			rc.When.Complexity = slices.Clone(rule.When.Complexity)
			rc.When.Slots = slices.Clone(rule.When.Slots)
			rc.When.HasImages = clonePtr(rule.When.HasImages)
			rc.When.Keywords = slices.Clone(rule.When.Keywords)
			out.Rules[i] = rc
		}
	}
	out.Fallback = slices.Clone(r.Fallback)
	return out
}

func cloneRoutes(src map[string]RouteConfig) map[string]RouteConfig {
	if len(src) == 0 {
		return nil
	}
	out := make(map[string]RouteConfig, len(src))
	for k, v := range src {
		out[k] = v.Clone()
	}
	return out
}

func mergeRoutes(base, overlay map[string]RouteConfig) map[string]RouteConfig {
	if len(base) == 0 && len(overlay) == 0 {
		return nil
	}
	out := make(map[string]RouteConfig, len(base)+len(overlay))
	for k, v := range base {
		out[k] = v.Clone()
	}
	for k, v := range overlay {
		out[k] = v.Clone()
	}
	return out
}
