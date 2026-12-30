package llm

import (
	"github.com/genai-io/sdk-go/pkg/ai"

	"context"
	"errors"
	"strings"

	"github.com/genai-io/san/internal/core"
)

// What San asks of a provider: one interface, the types that cross it, and a
// few optional extensions a provider implements only when its answer differs
// from the common one. One vendor's way of satisfying it is in vendor.go.

// ProviderID identifies a vendor by the lowercase slug it is stored and
// configured under. It is not what the user sees — ProviderDisplayName is.
type ProviderID string

const (
	AgnesAI    ProviderID = "agnesai"
	Anthropic  ProviderID = "anthropic"
	OpenAI     ProviderID = "openai"
	Copilot    ProviderID = "copilot"
	Google     ProviderID = "google"
	Moonshot   ProviderID = "moonshot"
	Alibaba    ProviderID = "alibaba"
	MinMax     ProviderID = "minmax"
	BigModel   ProviderID = "bigmodel"
	DeepSeek   ProviderID = "deepseek"
	OpenRouter ProviderID = "openrouter"
	SenseNova  ProviderID = "sensenova"
	Ollama     ProviderID = "ollama"
	Mimo       ProviderID = "mimo"
	Volcengine ProviderID = "volcengine"
)

// AuthMethod is how a provider is reached. The same models can be served
// several ways, differing in credentials, host and often catalog, so a
// connection is identified by provider *and* method.
type AuthMethod string

const (
	AuthAPIKey  AuthMethod = "api_key"
	AuthVertex  AuthMethod = "vertex"
	AuthBedrock AuthMethod = "bedrock"
	AuthCoding  AuthMethod = "coding"

	// AuthSubscription is a consumer subscription (OAuth) rather than a metered
	// API key — e.g. an OpenAI ChatGPT plan. Deliberately provider-agnostic, so
	// other subscription logins reuse it.
	AuthSubscription AuthMethod = "subscription"
)

// Meta is what the registry knows about one provider/auth-method pair: what it
// is called, and what it needs to work.
type Meta struct {
	Provider   ProviderID
	AuthMethod AuthMethod
	EnvVars    []string // what a connection requires, read through the secret store
	// OptionalEnvVars are read when set and never demanded — the Vertex
	// region. The credential form offers them as rows the user may leave blank.
	OptionalEnvVars []string
	DisplayName     string // per-auth-method name, e.g. "Direct API", "Vertex AI"
	// Hint is the one line shown above the credential form when entering the
	// variables alone is not the whole story — Vertex authenticates through
	// gcloud, not through anything typed here.
	Hint string
}

// ProviderDisplay is how a provider is presented, shared by its auth methods.
type ProviderDisplay struct {
	Name  string // e.g. "Anthropic"
	Order int    // display order in the picker; lower comes first
}

// Provider is one configured endpoint San can infer through.
type Provider interface {
	// Client hands over the SDK client for one model, built and cached by this
	// provider. Streaming is the SDK's; what a provider owns is reaching the
	// endpoint — credentials, headers, the model's own entry.
	Client(modelID string, headers map[string]string) (*ai.Client, error)

	ListModels(ctx context.Context) ([]ModelInfo, error)

	// Name is the provider's identity, "vendor:auth_method".
	Name() string
}

// Factory opens a connection, called when one is actually needed.
type Factory func(ctx context.Context) (Provider, error)

// CompletionFinish records one dispatched attempt's outcome. A successful result
// may be staged for its domain owner rather than committed by this callback.
type CompletionFinish func(context.Context, *ai.Response, error) error

// CompletionAdmission admits a prepared request before model dispatch.
type CompletionAdmission func(context.Context, string, ai.Model, *ai.Request) (CompletionFinish, error)

// RecordingError reports outcome persistence failure after model dispatch.
// Unlike an admission failure, the model may already have consumed tokens.
type RecordingError struct{ Err error }

func (e *RecordingError) Error() string { return "llm: record completion: " + e.Err.Error() }
func (e *RecordingError) Unwrap() error { return e.Err }

// CompletionOptions is one turn, as San hands it over.
type CompletionOptions struct {
	Model       string
	Messages    []core.Message
	MaxTokens   int
	Temperature float64
	// Tools is nil to inherit the client default; an empty slice removes tools.
	Tools []ToolSchema
	// Schema requests native JSON output unless the resolved model explicitly
	// disallows it. Callers still own prompt guidance and response validation.
	Schema         *ai.Schema
	SystemPrompt   string
	ThinkingEffort string
	ToolChoice     ai.ToolChoice
	CacheRetention ai.CacheRetention
	Admission      CompletionAdmission
}

// CompletionResponse aliases ai.Response so the streaming layer and the
// agent loop exchange one type, with no conversion between them to drift.
type CompletionResponse = ai.Response

// Usage and ToolSchema are likewise core's, defined once in the foundation
// layer rather than restated here.
type (
	Usage      = core.Usage
	ToolSchema = core.ToolSchema
)

// ChunkType is what a stream chunk carries.
type ChunkType string

const (
	ChunkTypeText     ChunkType = "text"
	ChunkTypeThinking ChunkType = "thinking"
	ChunkTypeDone     ChunkType = "done"
	ChunkTypeError    ChunkType = "error"
)

// StreamChunk is one piece of a turn in flight. Tool-call deltas are not
// streamed; completed tool calls ride in the final Response on the done chunk.
type StreamChunk struct {
	Type     ChunkType
	Text     string              // for text and thinking chunks
	Response *CompletionResponse // for the done chunk
	Error    error               // for an error chunk
}

// ModelLifecycle is where a model sits between announcement and retirement.
// A retired model never reaches here: ListModels drops it.
type ModelLifecycle string

const (
	ModelStable     ModelLifecycle = ""
	ModelPreview    ModelLifecycle = "preview"
	ModelDeprecated ModelLifecycle = "deprecated"
)

// ModelInfo is one model as the picker and the store see it.
//
// Cached fields are provider metadata, not UI labels. Missing fields from older
// caches retain their zero values; a zero token limit means unknown.
type ModelInfo struct {
	ID              string               `json:"id"`
	Name            string               `json:"name"`
	DisplayName     string               `json:"displayName,omitempty"`
	Description     string               `json:"description,omitempty"`
	ContextWindow   int                  `json:"inputTokenLimit,omitempty"`
	MaxPromptTokens int                  `json:"maxPromptTokens,omitempty"`
	MaxOutput       int                  `json:"outputTokenLimit,omitempty"`
	Reasoning       *ReasoningCapability `json:"reasoning,omitempty"`

	// Replacement is the actionable half of a deprecation.
	Lifecycle   ModelLifecycle `json:"lifecycle,omitempty"`
	Replacement string         `json:"replacement,omitempty"`

	// TextOnly is the exception: nearly every model listed takes an image.
	TextOnly bool `json:"textOnly,omitempty"`
}

// Complete sends one non-streaming call and returns the whole answer. The
// collection it used to do by hand is ai.Client.Complete.
func Complete(ctx context.Context, provider Provider, opts CompletionOptions) (CompletionResponse, error) {
	callOpts := completionCallOptions(opts)
	return complete(ctx, provider, opts.Model, opts.Messages, opts.Admission, opts.Schema, callOpts...)
}

// StreamComplete streams a one-shot call, invoking onText for incremental text
// deltas while returning the aggregated CompletionResponse and honoring
// CompletionAdmission recording.
func StreamComplete(ctx context.Context, provider Provider, opts CompletionOptions, onText func(string)) (CompletionResponse, error) {
	callOpts := completionCallOptions(opts)
	return streamComplete(ctx, provider, opts.Model, opts.Messages, opts.Admission, opts.Schema, onText, callOpts...)
}

func completionCallOptions(opts CompletionOptions) []ai.Option {
	callOpts := []ai.Option{ai.WithSystem(opts.SystemPrompt)}
	if len(opts.Tools) > 0 {
		callOpts = append(callOpts, ai.WithTools(opts.Tools...))
	} else if opts.Tools != nil {
		callOpts = append(callOpts, ai.WithTools(), ai.WithToolChoice(ai.ToolChoiceAuto))
	}
	if opts.ToolChoice != (ai.ToolChoice{}) {
		callOpts = append(callOpts, ai.WithToolChoice(opts.ToolChoice))
	}
	if opts.CacheRetention != "" {
		callOpts = append(callOpts, ai.WithCacheRetention(opts.CacheRetention))
	}
	return append(callOpts, callOptions(opts.MaxTokens, opts.ThinkingEffort, opts.Temperature)...)
}

// CompleteRequest makes an independent completion with a captured SDK request.
// It does not continue the original inference or share its transport state.
func CompleteRequest(ctx context.Context, provider Provider, model string, request *ai.Request, admission CompletionAdmission) (CompletionResponse, error) {
	return complete(ctx, provider, model, request.Messages, admission, nil, func(r *ai.Request) { *r = *request })
}

type contextClientProvider interface {
	client(ctx context.Context, modelID string, headers map[string]string) (*ai.Client, error)
}

func resolveAIClient(ctx context.Context, provider Provider, model string, messages []core.Message) (*ai.Client, error) {
	headers := TurnHeaders(provider, messages)
	if cp, ok := provider.(contextClientProvider); ok {
		return cp.client(ctx, model, headers)
	}
	return provider.Client(model, headers)
}

func appendSchemaOption(client *ai.Client, schema *ai.Schema, callOpts []ai.Option) []ai.Option {
	if schema == nil {
		return callOpts
	}
	unsupported := client.Model().Unsupported
	withSchema := ai.WithSchema(schema)
	return append(callOpts, func(req *ai.Request) {
		if unsupported.Schema || (unsupported.SchemaWithTools && len(req.Tools) > 0) {
			req.Schema = nil
			return
		}
		withSchema(req)
	})
}

func complete(ctx context.Context, provider Provider, model string, messages []core.Message, admission CompletionAdmission, schema *ai.Schema, callOpts ...ai.Option) (CompletionResponse, error) {
	client, err := resolveAIClient(ctx, provider, model, messages)
	if err != nil {
		return CompletionResponse{}, err
	}
	callOpts = appendSchemaOption(client, schema, callOpts)
	if admission != nil {
		var finish CompletionFinish
		resp, callErr := client.CompleteWithAdmission(ctx, messages, func(admitCtx context.Context, req *ai.Request) error {
			var err error
			finish, err = admission(admitCtx, provider.Name(), client.Model(), req)
			if err == nil && finish == nil {
				err = errors.New("llm: completion admission returned nil finish")
			}
			if err != nil {
				finish = nil
			}
			return err
		}, callOpts...)
		if finish != nil {
			if err := finish(context.WithoutCancel(ctx), resp, callErr); err != nil {
				callErr = errors.Join(callErr, &RecordingError{Err: err})
			}
		}
		if resp != nil {
			return *resp, callErr
		}
		return CompletionResponse{}, callErr
	}
	resp, err := client.Complete(ctx, messages, callOpts...)
	if err != nil {
		return CompletionResponse{}, err
	}
	return *resp, nil
}

func streamComplete(ctx context.Context, provider Provider, model string, messages []core.Message, admission CompletionAdmission, schema *ai.Schema, onText func(string), callOpts ...ai.Option) (CompletionResponse, error) {
	client, err := resolveAIClient(ctx, provider, model, messages)
	if err != nil {
		return CompletionResponse{}, err
	}
	callOpts = appendSchemaOption(client, schema, callOpts)

	var (
		finish CompletionFinish
		seq    func(func(ai.Event, error) bool)
	)
	if admission != nil {
		seq = client.StreamWithAdmission(ctx, messages, func(admitCtx context.Context, req *ai.Request) error {
			var err error
			finish, err = admission(admitCtx, provider.Name(), client.Model(), req)
			if err == nil && finish == nil {
				err = errors.New("llm: completion admission returned nil finish")
			}
			if err != nil {
				finish = nil
			}
			return err
		}, callOpts...)
	} else {
		seq = client.Stream(ctx, messages, callOpts...)
	}

	var (
		finalResp *CompletionResponse
		streamErr error
		sb        strings.Builder
	)
	for ev, err := range seq {
		if ev.Response != nil {
			finalResp = ev.Response
		}
		if err != nil {
			streamErr = err
			break
		}
		switch ev.Type {
		case ai.EventBlockDelta:
			if ev.Block.Type == ai.BlockText && ev.Block.Text != "" {
				sb.WriteString(ev.Block.Text)
				if onText != nil {
					onText(ev.Block.Text)
				}
			}
		}
	}

	if streamErr == nil && finalResp != nil && finalResp.Err != nil {
		streamErr = finalResp.Err
	}
	if finalResp == nil && sb.Len() > 0 {
		finalResp = &CompletionResponse{Content: ai.Content{ai.TextBlock(sb.String())}}
	}
	if streamErr == nil && finalResp == nil {
		streamErr = errors.New("llm: stream ended without response")
	}

	if finish != nil {
		if err := finish(context.WithoutCancel(ctx), finalResp, streamErr); err != nil {
			streamErr = errors.Join(streamErr, &RecordingError{Err: err})
		}
	}
	if streamErr != nil {
		if finalResp != nil {
			return *finalResp, streamErr
		}
		return CompletionResponse{}, streamErr
	}
	return *finalResp, nil
}

// callOptions turns San's per-call settings into the SDK's options.
//
// A setting is only passed when San actually set it: passing an option is what
// marks it explicit, so sending a zero would override the model's own default
// rather than inherit it. Effort is the exception — an empty rung *is*
// ai.EffortDefault, which says the same thing.
func callOptions(maxTokens int, effort string, temperature float64) []ai.Option {
	var out []ai.Option
	if maxTokens > 0 {
		out = append(out, ai.WithMaxTokens(maxTokens))
	}
	if temperature > 0 {
		out = append(out, ai.WithTemperature(temperature))
	}
	return append(out, ai.WithEffort(ai.Effort(effort)))
}

// The optional extensions. Each has a default that suits most providers, so it
// is opted into rather than added to Provider — and read through the helper
// beside it, never by asserting at the call site.

// ImageSupportProvider lets a text-only provider (e.g. DeepSeek) opt out of
// image input, which everyone else is assumed to accept.
type ImageSupportProvider interface {
	SupportsImages(model string) bool
}

func SupportsImages(p Provider, model string) bool {
	if ip, ok := p.(ImageSupportProvider); ok {
		return ip.SupportsImages(model)
	}
	return true
}

// ModelLimitsFetcher is implemented by an endpoint that answers about one model
// at a time rather than in its listing — Model Studio serves hundreds and
// publishes a window for none. Reached for only when a listing came back
// without one.
type ModelLimitsFetcher interface {
	FetchModelLimits(ctx context.Context, modelID string) (contextWindow, maxOutput int, err error)
}

// TurnHeaderProvider is implemented by an endpoint whose headers depend on
// what the turn sends. Copilot is the only one: it meters an agent's follow-up
// differently from a turn the user typed, and it rejects image content unless
// the request opts into vision.
type TurnHeaderProvider interface {
	TurnHeaders(msgs []core.Message) map[string]string
}

// TurnHeaders returns the headers this turn needs beyond the endpoint's fixed
// ones. Nil for every provider whose headers never vary, which is all but one.
func TurnHeaders(p Provider, msgs []core.Message) map[string]string {
	th, ok := p.(TurnHeaderProvider)
	if !ok {
		return nil
	}
	return th.TurnHeaders(msgs)
}

// PromptLimitProvider reports an explicit prompt token ceiling when an endpoint
// caps input below ContextWindow - MaxOutput (0 when unset).
type PromptLimitProvider interface {
	MaxPromptTokens(model string) int
}

func MaxPromptTokens(p Provider, model string) int {
	pl, ok := p.(PromptLimitProvider)
	if !ok {
		return 0
	}
	return pl.MaxPromptTokens(model)
}
