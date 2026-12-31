package llm

import (
	"github.com/genai-io/sdk-go/pkg/ai"

	"context"
	"errors"
	"sync"

	"github.com/genai-io/san/internal/core"
)

// A Provider plus a model, as the agent loop sees it. Everything above talks
// about "the LLM"; everything below talks about a vendor.

const (
	// defaultMaxTokens applies when neither the caller nor the provider caps
	// the output.
	defaultMaxTokens = 8192
	// maxOutputReserve caps what one reply may claim of the window. A request
	// needs prompt + max_tokens within the window, so every token of cap is a
	// token the prompt cannot use; a reply cut off here is continued, not lost.
	maxOutputReserve = 32_000
	// completeMaxAttempts bounds in-place retries for utility completions.
	completeMaxAttempts = 3
)

// Client is the only implementation of core.LLM, and what the loop and app
// layers stream and complete through. SetThinkingEffort may be called while the
// agent is running; it takes effect on the next call.
type Client struct {
	// provider, model and maxTokens are fixed at construction and read without
	// the lock. Only thinkingEffort changes over a client's life, which is what
	// mu guards.
	provider  Provider
	model     string
	maxTokens int

	mu             sync.RWMutex
	thinkingEffort string
	imagesDisabled bool

	limits modelLimits
}

// modelLimits memoizes what the provider says a model takes and produces. The
// lookup is a live listing, and ContextWindow sits inside the agent's step loop,
// so what it memoizes matters: a provider that could not answer is transient
// and asked again, but one that answered "I don't know" is settled — re-asking
// re-fetches an entire catalog to be told the same thing.
type modelLimits struct {
	mu sync.Mutex
	// answered records that the provider replied. in and out are then final
	// for this client's lifetime, zero included.
	answered bool
	in, out  int
}

func (c *modelLimits) input(p Provider, model string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.resolve(p, model)
	return c.in
}

func (c *modelLimits) output(p Provider, model string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.resolve(p, model)
	return c.out
}

// resolve asks the provider, once it has answered. Callers hold c.mu.
func (c *modelLimits) resolve(p Provider, model string) {
	if c.answered {
		return
	}
	c.in, c.out, c.answered = resolveModelLimits(p, model)
}

// resolveModelLimits asks the provider, falling back to its per-model endpoint
// for the vendors whose listing says nothing (see ModelLimitsFetcher).
//
// answered reports whether the provider replied, not whether it knew: a 0
// alongside answered=true is the provider saying it publishes no figure.
func resolveModelLimits(p Provider, model string) (contextWindow, maxOutput int, answered bool) {
	if p == nil {
		return 0, 0, false
	}
	models, err := p.ListModels(context.TODO())
	if err != nil {
		return 0, 0, false
	}
	// The status bar sizes the window from the store alone; caching the listing
	// keeps it on the window compaction uses (issue #338).
	if store := Default().Store(); store != nil {
		provider, auth := storeIdentity(store, p)
		if store.IsConnected(provider, auth) {
			_ = store.CacheModels(provider, auth, models)
		} else {
			store.setCachedModels(provider, auth, models)
		}
	}
	for _, m := range models {
		if m.ID == model {
			contextWindow, maxOutput = m.ContextWindow, m.MaxOutput
			break
		}
	}

	// Either the listing stated everything, or it is all there is to ask.
	fetcher, ok := p.(ModelLimitsFetcher)
	if (contextWindow > 0 && maxOutput > 0) || !ok {
		return contextWindow, maxOutput, true
	}
	fetchedWindow, fetchedOutput, err := fetcher.FetchModelLimits(context.TODO(), model)
	if err != nil {
		return contextWindow, maxOutput, false // incomplete for a reason that may pass
	}
	return max(contextWindow, fetchedWindow), max(maxOutput, fetchedOutput), true
}

// NewClient fixes a model on a provider. maxTokens=0 means resolve the cap
// from the model's own metadata, falling back to defaultMaxTokens.
func NewClient(p Provider, model string, maxTokens int) *Client {
	return &Client{provider: p, model: model, maxTokens: maxTokens}
}

// TurnClient hands over the SDK client that answers one turn. Streaming is the
// SDK's job; what this package owns is reaching the endpoint — credentials,
// headers, which model — and choosing one. The messages are a parameter
// because the headers can depend on them: see TurnHeaders.
func (l *Client) TurnClient(msgs []core.Message) (*ai.Client, error) {
	l.mu.RLock()
	p, model := l.provider, l.model
	l.mu.RUnlock()
	if p == nil {
		return nil, errors.New("llm: no provider")
	}
	return p.Client(model, TurnHeaders(p, msgs))
}

// CallOptions are the settings this client carries into every inference: the
// output cap, and the reasoning rung a person may change mid-session.
func (l *Client) CallOptions() []ai.Option {
	return callOptions(l.effectiveMaxTokens(), l.ThinkingEffort(), 0)
}

func (l *Client) SetThinkingEffort(effort string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.thinkingEffort = effort
}

func (l *Client) ThinkingEffort() string {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.thinkingEffort
}

// Complete sends a one-shot completion. maxTokens 0 keeps the client's cap.
func (l *Client) Complete(ctx context.Context,
	sysPrompt string, msgs []core.Message, tools []ToolSchema, maxTokens int, admission ...CompletionAdmission,
) (CompletionResponse, error) {
	return l.complete(ctx, sysPrompt, msgs, tools, maxTokens, "", admission...)
}

// CompleteUncached sends a one-shot completion with cache writes disabled.
func (l *Client) CompleteUncached(ctx context.Context,
	sysPrompt string, msgs []core.Message, tools []ToolSchema, maxTokens int, admission ...CompletionAdmission,
) (CompletionResponse, error) {
	return l.complete(ctx, sysPrompt, msgs, tools, maxTokens, ai.CacheNone, admission...)
}

// StreamCompleteUncached streams a one-shot tool-free completion with cache writes
// disabled, invoking onText for incremental text deltas.
func (l *Client) StreamCompleteUncached(ctx context.Context,
	sysPrompt string, msgs []core.Message, maxTokens int, onText func(string), admission ...CompletionAdmission,
) (CompletionResponse, error) {
	if len(admission) > 1 {
		return CompletionResponse{}, errors.New("llm: at most one completion admission is allowed")
	}
	opts := l.completionOpts(msgs, []ToolSchema{}, sysPrompt)
	opts.CacheRetention = ai.CacheNone
	if len(admission) == 1 {
		opts.Admission = admission[0]
	}
	if maxTokens > 0 {
		opts.MaxTokens = maxTokens
	}
	return StreamComplete(ctx, l.provider, opts, onText)
}

func (l *Client) complete(ctx context.Context,
	sysPrompt string, msgs []core.Message, tools []ToolSchema, maxTokens int, cacheRetention ai.CacheRetention, admission ...CompletionAdmission,
) (CompletionResponse, error) {
	if len(admission) > 1 {
		return CompletionResponse{}, errors.New("llm: at most one completion admission is allowed")
	}
	opts := l.completionOpts(msgs, tools, sysPrompt)
	if cacheRetention != "" {
		opts.CacheRetention = cacheRetention
	}
	if len(admission) == 1 {
		opts.Admission = admission[0]
	}
	if maxTokens > 0 {
		opts.MaxTokens = maxTokens
	}

	// Utility calls (e.g. compaction) are not streamed to the UI, so retry
	// them in place on transient failures, sharing the agent loop's backoff.
	var resp CompletionResponse
	var err error
	for attempt := 1; attempt <= completeMaxAttempts; attempt++ {
		if resp, err = Complete(ctx, l.provider, opts); err == nil {
			return resp, nil
		}
		// No wrapping first: ai.IsRetryable answers about a bare error too, and
		// a dropped connection is worth another go whether or not it passed a
		// driver on the way here.
		var admissionErr *ai.AdmissionError
		var recordingErr *RecordingError
		if errors.As(err, &admissionErr) || errors.As(err, &recordingErr) || !ai.IsRetryable(err) || attempt == completeMaxAttempts {
			return resp, err
		}
		if werr := core.BackoffSleep(ctx, attempt, ai.RetryAfter(err)); werr != nil {
			return resp, werr
		}
	}
	return resp, err
}

func (l *Client) Name() string {
	if l.provider == nil {
		return ""
	}
	return l.provider.Name()
}

func (l *Client) ModelID() string { return l.model }

// ContextWindow returns the model's context window — prompt and reply
// together — or 0 when it cannot be determined; callers then skip the size
// check rather than act on a guess.
//
// It goes through EffectiveContextWindow rather than an injected value, so
// every client resolves the window the same way the status bar does.
func (l *Client) ContextWindow() int {
	p, model := l.provider, l.model
	store := Default().Store()
	provider, auth := storeIdentity(store, p)
	if n := store.EffectiveContextWindow(provider, auth, model); n > 0 {
		return n
	}
	return l.limits.input(p, model)
}

// storeIdentity is the provider and auth method the store files p under. Split
// rather than cast whole: a provider names itself "vendor:auth_method" while
// the store keys connections by the bare vendor, so the composite string misses
// every lookup. store may be nil; its methods are nil-receiver safe.
func storeIdentity(store *Store, p Provider) (ProviderID, AuthMethod) {
	var provider ProviderID
	var auth AuthMethod
	if p != nil {
		provider, auth = ParseProviderKey(p.Name())
	}
	if auth == "" {
		auth = store.ConnectionAuthMethod(provider)
	}
	return provider, auth
}

// ContextBudget is the largest prompt that leaves room for the requested reply,
// clamped by the endpoint's explicit prompt token ceiling when lower.
func (l *Client) ContextBudget() int {
	return ContextBudgetWithPromptCap(l.ContextWindow(), l.effectiveMaxTokens(), l.effectiveMaxPromptTokens())
}

func (l *Client) effectiveMaxPromptTokens() int {
	p, model := l.provider, l.model
	store := Default().Store()
	provider, auth := storeIdentity(store, p)
	if store != nil {
		if in, _, ok := store.ContextLimitFor(provider, auth, model); ok && in > 0 {
			return 0
		}
	}
	if cap := MaxPromptTokens(p, model); cap > 0 {
		return cap
	}
	return store.EffectiveMaxPromptTokens(provider, auth, model)
}

// CompactionThresholdFunc resolves the current policy and model limits at each
// preflight. Nil policy uses the default, including for unconfigured hosts.
func (l *Client) CompactionThresholdFunc(policy func() core.CompactionPolicy) func() int {
	return func() int {
		var p core.CompactionPolicy
		if policy != nil {
			p = policy()
		}
		return CompactionThreshold(p, l.ContextWindow(), l.effectiveMaxTokens(), l.effectiveMaxPromptTokens())
	}
}

// effectiveMaxTokens is the max_tokens every request carries: the caller's cap,
// else the model's, else the default — never more than maxOutputReserve.
func (l *Client) effectiveMaxTokens() int {
	n := l.maxTokens
	if n <= 0 {
		n = l.limits.output(l.provider, l.model)
	}
	return OutputCap(n)
}

// OutputCap is the max_tokens a request asks for given the model's output
// limit (0 when unknown).
func OutputCap(maxOutput int) int {
	if maxOutput <= 0 {
		return defaultMaxTokens
	}
	return min(maxOutput, maxOutputReserve)
}

// ContextBudget is the largest prompt that still leaves room for the reply: a
// request needs prompt + max_tokens within the window. 0 when the window is
// unknown.
func ContextBudget(contextWindow, maxOutput int) int {
	if contextWindow <= 0 {
		return 0
	}
	return max(contextWindow-OutputCap(maxOutput), 0)
}

// ContextBudgetWithPromptCap clamps ContextBudget to an endpoint's explicit
// prompt token ceiling when lower.
func ContextBudgetWithPromptCap(contextWindow, maxOutput, maxPromptTokens int) int {
	budget := ContextBudget(contextWindow, maxOutput)
	if maxPromptTokens > 0 && (budget == 0 || maxPromptTokens < budget) {
		return maxPromptTokens
	}
	return budget
}

// CompactionThreshold computes the effective compaction trigger, applying the
// policy percentage against maxPromptTokens when the endpoint enforces a prompt
// ceiling below the full context window so compaction leaves headroom.
func CompactionThreshold(policy core.CompactionPolicy, contextWindow, maxOutput, maxPromptTokens int) int {
	budget := ContextBudgetWithPromptCap(contextWindow, maxOutput, maxPromptTokens)
	window := contextWindow
	if maxPromptTokens > 0 && maxPromptTokens < window {
		window = maxPromptTokens
	}
	return policy.Threshold(window, budget)
}

// completionOpts builds CompletionOptions from the Client's current configuration.
func (l *Client) completionOpts(msgs []core.Message, tools []ToolSchema, sysPrompt string) CompletionOptions {
	return CompletionOptions{
		Model:          l.model,
		Messages:       l.RequestMessages(msgs),
		MaxTokens:      l.effectiveMaxTokens(),
		Tools:          tools,
		SystemPrompt:   sysPrompt,
		ThinkingEffort: l.ThinkingEffort(),
	}
}
