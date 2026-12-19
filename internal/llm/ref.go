package llm

import (
	"fmt"
	"strings"
)

// ModelRef is a parsed model reference from config, CLI flags, or agent specs.
//
// Accepted forms:
//   - "" or "inherit"          -> Inherit: true
//   - "model"                  -> bare ModelID on the inherited provider/auth
//   - "provider/model"         -> Provider + ModelID (provider's connected auth)
//   - "provider:auth/model"    -> exact Provider + AuthMethod + ModelID
//
// Model IDs containing ":" without a provider slash (e.g. Ollama "qwen3:32b")
// or "/" whose prefix is not a registered provider (e.g. "xiaomi/mimo-v2-flash")
// are preserved verbatim as bare ModelIDs.
type ModelRef struct {
	Inherit    bool
	Provider   ProviderID
	AuthMethod AuthMethod
	ModelID    string
	Deprecated bool
}

// ParseModelRef parses a canonical model reference.
func ParseModelRef(ref string) (ModelRef, error) {
	trimmed := strings.TrimSpace(ref)
	if trimmed == "" || strings.EqualFold(trimmed, "inherit") {
		return ModelRef{Inherit: true}, nil
	}

	head, tail, hasSlash := strings.Cut(trimmed, "/")
	if !hasSlash {
		return ModelRef{ModelID: trimmed}, nil
	}

	vendorStr, authStr, hasColon := strings.Cut(head, ":")
	rawProvider := ProviderID(vendorStr)
	if !IsProvider(rawProvider) {
		return ModelRef{ModelID: trimmed}, nil
	}
	if strings.TrimSpace(tail) == "" {
		return ModelRef{}, fmt.Errorf("missing model id in %q", ref)
	}

	rawAuth := AuthMethod(authStr)
	if hasColon && rawAuth == "" {
		return ModelRef{}, fmt.Errorf("missing auth method in %q", ref)
	}

	provider, auth := NormalizeProviderAuth(rawProvider, rawAuth)
	deprecated := provider != rawProvider || auth != rawAuth
	if hasColon && !IsRegisteredAuth(provider, auth) {
		return ModelRef{}, fmt.Errorf("unknown auth method %q for provider %q", rawAuth, rawProvider)
	}

	return ModelRef{
		Provider:   provider,
		AuthMethod: auth,
		ModelID:    tail,
		Deprecated: deprecated,
	}, nil
}

// FormatModelRef formats a concrete model reference in canonical form.
func FormatModelRef(provider ProviderID, auth AuthMethod, modelID string) string {
	provider, auth = NormalizeProviderAuth(provider, auth)
	if provider == "" {
		return modelID
	}
	if auth == "" {
		return string(provider) + "/" + modelID
	}
	return providerKey(provider, auth) + "/" + modelID
}
