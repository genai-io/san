package llm

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/genai-io/sdk-go/pkg/ai"
	"github.com/genai-io/sdk-go/pkg/ai/catalog"
	"github.com/genai-io/sdk-go/pkg/ai/endpoint"

	"github.com/genai-io/san/internal/infra/secret"

	// The wire protocols San's vendors speak, and the two Vertex deployments of them.
	_ "github.com/genai-io/sdk-go/pkg/ai/driver/anthropic"
	_ "github.com/genai-io/sdk-go/pkg/ai/driver/anthropic/vertex"
	_ "github.com/genai-io/sdk-go/pkg/ai/driver/google"
	_ "github.com/genai-io/sdk-go/pkg/ai/driver/google/vertex"
	_ "github.com/genai-io/sdk-go/pkg/ai/driver/openai/chat"
	_ "github.com/genai-io/sdk-go/pkg/ai/driver/openai/images"
	_ "github.com/genai-io/sdk-go/pkg/ai/driver/openai/responses"
	_ "github.com/genai-io/sdk-go/pkg/ai/driver/openrouter/images"
)

// Which San provider is which catalog vendor.
//
// San names a connection by provider *and* auth method — "google:vertex" serves
// both Gemini and Claude partner models over one GCP ADC setup — while the
// SDK's catalog gives each wire protocol its own vendor row. The table below is
// that mapping, and it is all there is to adding a vendor: no package, no
// client, no conversion code.

// entry is one San provider/auth-method pair served by one catalog vendor.
type vendorEntry struct {
	meta     Meta
	vendorID string

	// customFactory overrides the default single-vendor factory (used by
	// google:vertex to serve both Gemini and Claude partner models).
	customFactory Factory

	// configure fills in what the catalog cannot: a credential from San's
	// secret store, an endpoint the user set, a deployment. Nil means the
	// common case — the vendor's first key variable and its default host.
	configure func(catalog.Vendor, *endpoint.Config) error
}

// displays are the provider-level UI rows, one per San provider.
var vendorDisplays = map[ProviderID]ProviderDisplay{
	Anthropic:      {Name: "Anthropic", Order: 10},
	OpenAI:         {Name: "OpenAI", Order: 20},
	Copilot:        {Name: "GitHub Copilot", Order: 25},
	Google:         {Name: "Google", Order: 30},
	DeepSeek:       {Name: "DeepSeek", Order: 40},
	SenseNova:      {Name: "SenseNova", Order: 50},
	MinMax:         {Name: "MiniMax", Order: 60},
	Moonshot:       {Name: "Moonshot", Order: 70},
	Alibaba:        {Name: "Alibaba", Order: 80},
	BigModel:       {Name: "Z.ai (GLM series)", Order: 90},
	Ollama:         {Name: "Ollama (Local)", Order: 100},
	Mimo:           {Name: "Xiaomi MiMo", Order: 110},
	Volcengine:     {Name: "Volcengine Ark", Order: 120},
	AgnesAI:        {Name: "Agnes-AI", Order: 130},
	OpenRouter:     {Name: "OpenRouter", Order: 135},
	CustomProvider: {Name: "Custom", Order: 140},
}

var vendorEntries = []vendorEntry{
	{
		meta:     Meta{Provider: Anthropic, AuthMethod: AuthAPIKey, EnvVars: []string{"ANTHROPIC_API_KEY"}, DisplayName: "Direct API"},
		vendorID: "anthropic",
	},
	{
		meta:     Meta{Provider: OpenAI, AuthMethod: AuthAPIKey, EnvVars: []string{"OPENAI_API_KEY"}, DisplayName: "Direct API"},
		vendorID: "openai",
	},
	{
		meta:      Meta{Provider: OpenAI, AuthMethod: AuthSubscription, DisplayName: "ChatGPT Subscription"},
		vendorID:  "openai-codex",
		configure: configureSignIn,
	},
	{
		meta:      Meta{Provider: Copilot, AuthMethod: AuthSubscription, DisplayName: "Copilot Subscription"},
		vendorID:  "copilot",
		configure: configureSignIn,
	},
	{
		meta:     Meta{Provider: Google, AuthMethod: AuthAPIKey, EnvVars: []string{"GOOGLE_API_KEY"}, DisplayName: "Direct API"},
		vendorID: "google",
	},
	{
		// A connection requires the project alone: the region is optional,
		// defaults to global, and is still read when set. Serves both Gemini
		// and Claude partner models over one GCP ADC setup.
		meta: Meta{
			Provider: Google, AuthMethod: AuthVertex, DisplayName: "Vertex AI",
			EnvVars: []string{"GOOGLE_CLOUD_PROJECT"},
			Hint:    vertexHintNeedsADC,
		},
		vendorID:      "google-vertex",
		customFactory: newVertexProvider,
	},
	{
		meta:     Meta{Provider: DeepSeek, AuthMethod: AuthAPIKey, EnvVars: []string{"DEEPSEEK_API_KEY"}, DisplayName: "Direct API"},
		vendorID: "deepseek",
	},
	{
		meta:     Meta{Provider: OpenRouter, AuthMethod: AuthAPIKey, EnvVars: []string{"OPENROUTER_API_KEY"}, DisplayName: "Direct API"},
		vendorID: "openrouter",
	},
	{
		meta:     Meta{Provider: SenseNova, AuthMethod: AuthAPIKey, EnvVars: []string{"SENSENOVA_API_KEY"}, DisplayName: "Bearer Token API"},
		vendorID: "sensenova",
	},
	{
		meta:     Meta{Provider: MinMax, AuthMethod: AuthAPIKey, EnvVars: []string{"MINIMAX_API_KEY"}, DisplayName: "Direct API"},
		vendorID: "minmax",
	},
	{
		meta:     Meta{Provider: Moonshot, AuthMethod: AuthAPIKey, EnvVars: []string{"MOONSHOT_API_KEY"}, DisplayName: "Direct API"},
		vendorID: "moonshot",
	},
	{
		meta:     Meta{Provider: Alibaba, AuthMethod: AuthAPIKey, EnvVars: []string{"DASHSCOPE_API_KEY"}, DisplayName: "Direct API"},
		vendorID: "alibaba",
	},
	{
		meta:     Meta{Provider: BigModel, AuthMethod: AuthAPIKey, EnvVars: []string{"BIGMODEL_API_KEY"}, DisplayName: "Direct API"},
		vendorID: "bigmodel",
	},
	{
		meta:      Meta{Provider: BigModel, AuthMethod: AuthCoding, EnvVars: []string{"BIGMODEL_API_KEY"}, DisplayName: "Coding Plan"},
		vendorID:  "bigmodel",
		configure: configureBigModelCoding,
	},
	{
		meta:     Meta{Provider: Ollama, AuthMethod: AuthAPIKey, EnvVars: []string{"OLLAMA_BASE_URL"}, DisplayName: "Local (Ollama)"},
		vendorID: "ollama",
	},
	{
		meta:     Meta{Provider: Mimo, AuthMethod: AuthAPIKey, EnvVars: []string{"MIMO_API_KEY"}, DisplayName: "Direct API"},
		vendorID: "mimo",
	},
	{
		meta:      Meta{Provider: Volcengine, AuthMethod: AuthAPIKey, EnvVars: []string{"VOLCENGINE_API_KEY"}, DisplayName: "Bearer Token API"},
		vendorID:  "volcengine",
		configure: configureVolcengine,
	},
	{
		meta:     Meta{Provider: AgnesAI, AuthMethod: AuthAPIKey, EnvVars: []string{"AGNESAI_API_KEY"}, DisplayName: "Direct API"},
		vendorID: "agnesai",
	},
	{
		meta: Meta{
			Provider:        CustomProvider,
			AuthMethod:      AuthAPIKey,
			EnvVars:         []string{CustomBaseURLEnvVar},
			OptionalEnvVars: []string{CustomAPIKeyEnvVar},
			DisplayName:     "OpenAI-Compatible",
			Hint:            "OpenAI-compatible endpoint (e.g. https://api.example.com/v1 or http://localhost:8000/v1). API key is optional for local servers.",
		},
		configure: configureCustom,
	},
}

// init makes every vendor in the table reachable through the registry above.
// Importing this package is enough; there is nothing to switch on.
func init() { registerVendors() }

func registerVendors() {
	for name, display := range vendorDisplays {
		RegisterProviderDisplay(name, display)
	}
	for _, e := range vendorEntries {
		Register(e.meta, e.factory())
		// A subscription or a coding plan is a flat fee: pricing its tokens
		// at the metered rate would invent a bill.
		if e.meta.Provider == Google && e.meta.AuthMethod == AuthVertex {
			RegisterCostEstimator(e.meta.Provider, e.meta.AuthMethod, vertexCostEstimator())
		} else if e.vendorID != "" && e.meta.AuthMethod == AuthAPIKey {
			RegisterCostEstimator(e.meta.Provider, e.meta.AuthMethod, costEstimator(e.vendorID))
		}
	}
	registerAuthenticators()
}

// factory returns the constructor San's registry calls to open this endpoint.
func (e vendorEntry) factory() Factory {
	if e.customFactory != nil {
		return e.customFactory
	}
	return func(context.Context) (Provider, error) {
		vendor, err := e.resolveVendor()
		if err != nil {
			return nil, err
		}

		// Prefer process env across all key aliases before falling back to secrets.json.
		key, _ := vendor.KeyFromEnv(os.Getenv)
		if key == "" {
			key, _ = vendor.KeyFromEnv(secret.Resolve)
		}
		baseURL, err := vendor.BaseURLFromEnv(secret.Resolve)
		if err != nil {
			return nil, fmt.Errorf("llm: %w", err)
		}
		vertex, err := vendor.VertexFromEnv(secret.Resolve)
		if err != nil {
			return nil, fmt.Errorf("llm: %w", err)
		}
		cfg := endpoint.Config{APIKey: key, BaseURL: baseURL, Vertex: vertex}
		if e.configure != nil {
			if err := e.configure(vendor, &cfg); err != nil {
				return nil, err
			}
		}
		return newVendorProvider(providerName(e.meta), vendor, cfg), nil
	}
}

// resolveVendor returns the catalog row this entry serves. An entry with no
// vendor ID builds its own, which is how the user-defined endpoint — a host
// that exists in no catalog — reaches the same code path as every other.
func (e vendorEntry) resolveVendor() (catalog.Vendor, error) {
	if e.vendorID == "" {
		return customVendor()
	}
	vendor, ok := catalog.Find(e.vendorID)
	if !ok {
		return catalog.Vendor{}, fmt.Errorf("llm: no catalog vendor %q", e.vendorID)
	}
	return vendor, nil
}

// providerName is San's provider identity for a registration, "vendor:auth".
func providerName(meta Meta) string {
	return providerKey(meta.Provider, meta.AuthMethod)
}

// ---------------------------------------------------------------------------
// The entries that need more than a key and a host
// ---------------------------------------------------------------------------

// configureBigModelCoding points Z.ai's GLM models at the Coding Plan path,
// which is the same endpoint under a different prefix.
func configureBigModelCoding(_ catalog.Vendor, cfg *endpoint.Config) error {
	cfg.BaseURL = secret.Resolve("BIGMODEL_CODING_BASE_URL")
	if cfg.BaseURL == "" {
		cfg.BaseURL = "https://open.bigmodel.cn/api/coding/paas/v4"
	}
	return nil
}

// VolcengineModelEnvVar names the Ark model this account is provisioned for.
//
// Ark serves models through per-account endpoints, so there is no catalog to
// list and its own listing answers for the account rather than for the
// product. Naming the one model is how an Ark user says what they have.
const VolcengineModelEnvVar = "VOLCENGINE_MODEL"

// configureVolcengine seeds the endpoint with the model this account names, so
// the picker has something to show even when Ark's listing says nothing.
func configureVolcengine(vendor catalog.Vendor, cfg *endpoint.Config) error {
	modelID := secret.Resolve(VolcengineModelEnvVar)
	if modelID == "" {
		return nil
	}
	cfg.Models = []ai.Model{newVendorModels(vendor).model(modelID)}
	return nil
}

// customVendor builds a catalog row for the OpenAI-compatible endpoint the
// user configured in the app. It exists in no catalog, so San supplies what a
// vendor entry would have said: the protocol, the host, and nothing else.
func customVendor() (catalog.Vendor, error) {
	rawURL := firstEnv(CustomBaseURLEnvVar)
	if rawURL == "" {
		store, err := NewStore()
		if err != nil {
			return catalog.Vendor{}, fmt.Errorf("llm: loading the provider store: %w", err)
		}
		rawURL = ResolveCustomBaseURL(store)
	}
	if rawURL == "" {
		return catalog.Vendor{}, fmt.Errorf("custom provider not configured: set %s in /models under Custom", CustomBaseURLEnvVar)
	}
	baseURL, err := ValidateCustomBaseURL(rawURL)
	if err != nil {
		return catalog.Vendor{}, err
	}
	return catalog.Vendor{
		ID:          string(CustomProvider),
		DisplayName: "Custom",
		API:         ai.APIOpenAIChat,
		BaseURL:     baseURL,
		KeyEnv:      []string{CustomAPIKeyEnvVar},
		Compat:      ai.OpenAIChatCompat{},
	}, nil
}

// configureCustom is a no-op beyond what the vendor row already carries: the
// host came from the store and the key from the secret store.
func configureCustom(catalog.Vendor, *endpoint.Config) error { return nil }

func vertexCostEstimator() CostEstimator {
	googleEst := costEstimator("google-vertex")
	anthropicEst := costEstimator("anthropic-vertex")
	return func(modelID string, usage Usage) (Money, bool) {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(modelID)), "claude") {
			if m, ok := anthropicEst(modelID, usage); ok {
				return m, true
			}
		}
		if m, ok := googleEst(modelID, usage); ok {
			return m, true
		}
		return anthropicEst(modelID, usage)
	}
}

// costEstimator prices a turn from the model's rate card in San's data. A
// model with no card reports unknown, which San renders as "--" rather than as
// free.
func costEstimator(vendorID string) CostEstimator {
	return func(modelID string, usage Usage) (Money, bool) {
		vendor, ok := catalog.Find(vendorID)
		if !ok {
			return Money{}, false
		}
		pricing := newVendorModels(vendor).model(modelID).Pricing
		if !pricing.Known() {
			return Money{}, false
		}
		cost := pricing.Cost(usage)
		return Money{Amount: cost.Total, Currency: Currency(cost.Currency)}, true
	}
}
