---
package: github.com/genai-io/san/internal/llm
layer: feature
---

# llm

Provider registry, model store, and active-connection handle for every LLM
backend (Anthropic, OpenAI, GitHub Copilot, Google, Moonshot, Alibaba, MiniMax,
Z.ai/GLM, DeepSeek, Ollama, SenseNova, Volcengine Ark, Xiaomi MiMo, Agnes-AI,
plus a user-defined OpenAI-compatible endpoint). Reaching them is one adapter,
the `vendor_*` files, over
[`genai-io/sdk-go`](https://github.com/genai-io/sdk-go); adding a vendor is a
row in `vendor_table.go`, not a package.

## Purpose

The agent loop streams through the SDK's own client (see
[`packages/core.md`](core.md)). This package owns *reaching an
endpoint and choosing one* — discovering providers, persisting the user's
chosen provider/model, switching between them at runtime, handing the loop the
client for a turn along with the settings that turn runs under, and tracking
cost for each call.

## ChatGPT subscription limits

Only **OpenAI → ChatGPT Subscription** shows Codex limits in the bottom-right
status bar: `ChatGPT 5h 90% left (2h 35m) / week 65% left (3d)`.
The label hides on narrow terminals and other routes.

`vendor_usage.go` supplies credentials to SDK `auth.FetchCodexUsage`;
`internal/app/tui/model_subscription_usage.go` fetches immediately on entering the
subscription route, then polls every 60/30/15/5 seconds at <75/≥75/≥90/≥99%
used, taking the highest usage across reported windows. Each read has a ten-second
timeout. Pending reads and refresh deadlines prevent duplicate requests; failures
wait at the last known cadence. `conv.RenderModeStatus` renders the result.
No extra configuration is needed. Switching routes cancels pending requests and
rejects stale replies. Missing data shows `unknown`; failures show `unavailable`.
These are polling snapshots; SDK model responses do not yet expose account-limit
updates.

The undocumented endpoint may change. These are Codex limits, not API billing
or all ChatGPT model quotas. Tests beside these files cover route gating,
refresh lifecycle, formatting, and narrow layouts; SDK auth tests cover parsing.

## Contract

`*Conn` is the handle to the active LLM: the connected Provider, the current
model, and the Store of available providers/models — all under one mutex. The
package exposes `*Conn` directly — no Service interface, no wrapper type.

```go
package llm

// Conn is the opaque handle. Type exported; fields unexported (every
// accessor is mutex-protected).
type Conn struct { /* internal fields */ }

func (c *Conn) Provider() Provider
func (c *Conn) SetProvider(p Provider)
func (c *Conn) ModelID() string
func (c *Conn) CurrentModel() *CurrentModelInfo
func (c *Conn) SetCurrentModel(info *CurrentModelInfo)
func (c *Conn) NewClient(model string, maxTokens int) *Client
func (c *Conn) Store() *Store

// Package-level access
func Initialize()
func Default() *Conn
```


## Internals

One file per subject:

```
provider.go    the contract: Provider, the types crossing it, the optional extensions
effort.go      which reasoning rung applies to a model, and cycling between them
registry.go    every provider/auth pair San can open, and its connection status
auth.go        interactive (OAuth) sign-in, as the registry sees it
conn.go        the package-level *Conn, provider resolution, the cross-vendor pool
client.go      Client: a Provider plus a model; hands the loop a per-turn *ai.Client
request_messages.go  per-inference capability filtering, retaining native history
store.go       providers.json — what the user connected and chose
modelcache.go  the cached listings, and the context window resolved from them
cost.go        Money, the multi-currency total, and per-provider/auth pricing
logging.go     CompletionOptions, as the log package reads it
vendor*.go     every vendor, over genai-io/sdk-go
data/          the model data built into the binary (see Model data)
```

The test double lives outside the binary, in
`tests/integration/testutil.FakeProvider`.

Worth knowing beyond the names:

- **One identity string.** `providerKey(provider, auth)` builds the
  `"vendor:auth_method"` form that the registry keys entries by, the store keys
  cached listings by, and a `Provider` reports as its own `Name()`. One
  function, so the three cannot drift.
- **Classification is nobody's here.** The SDK decides, from the provider's
  typed error, and `ai.IsRetryable` / `ai.IsContextExceeded` read that decision
  wherever it is needed — including for an error no driver ever wrapped. San
  keeps no second copy of the tables and no place for a failure to arrive
  untagged.
- **`modelcache.go` owns the window.** The status bar and agent share
  `EffectiveContextWindow`. `ContextBudget` reserves reply space and caps the
  [auto-compaction threshold](../concepts/token-limits.md#compaction-settings).
- **`ModelInfo.Reasoning`** carries live supported/default effort values when a
  provider advertises them; `effort.go` prefers that metadata and falls back to
  `ThinkingEffortProvider`, which answers from San's model data for listings
  (such as the standard OpenAI `/v1/models` response) that omit it.
- **Cached display names are stable.** Cross-provider lookup prefers a name
  over the raw ID. When listings disagree on the name, the lexically first
  alias wins, so repeated renders do not depend on map iteration order.
- **`vendor*.go` is one adapter, not one package per vendor.** The wire
  protocols, their streaming shapes and their reasoning dialects belong to the
  SDK's drivers; what stays here is the seam — `Provider` on one side,
  `ai.Client` on the other — the table saying which San provider is which
  catalog vendor, and the model data. `vendor.go` names the file each subject lives in.

## Lifecycle

- Construction: `Initialize()` loads user connections and the effective model
  through `NewStoreForCwd(cwd)`.
- Switching: `/models` seeds the user default once, then saves project-only
  choices. See [model selection](../guides/configuration.md#model-selection).
- Per-call: `NewClient(model, maxTokens)` produces a `*Client` for one
  inference; the client wraps `Provider.Infer`.

OpenAI subscription discovery uses the account's live ChatGPT Codex catalog.
The SDK resolves `client_version` from the official npm `@openai/codex/latest`
metadata, using an unauthenticated client separate from subscription credentials.
The version is cached across provider instances for 24 hours within the process;
a failed lookup retries after five minutes and keeps the last resolved version,
or a bundled fallback on a cold start. Metadata lookup has a two-second timeout
within the catalog fetch's eight-second budget. New model IDs and reasoning
levels come from the live catalog, not the built-in snapshot. `/models` shows
cached models immediately, then refreshes connected providers in the background.
SDK callers can pin `OpenAIResponsesCompat.CodexClientVersion` to skip discovery.
Provider descriptions are preserved in the model cache. The Models tab shows the
highlighted model's description below the list, capped at two plain-text rows;
models without a description keep the detail area empty.

Interactive credentials use the SDK's `auth.RefreshLocker`: a cross-process
lock covers reading the latest stored credential, refreshing it, and saving
the replacement. Reads bypass the secret store's startup cache; read failures
stop refresh rather than reuse a possibly spent token. Login and logout use
the same lock. Environment blobs (`OPENAI_CHATGPT_AUTH` and
`GITHUB_COPILOT_AUTH`) bootstrap an empty store; persisted rotations take
precedence afterward. API-key environment precedence is unchanged. A terminal
refresh error requires removing the subscription credential in `/models` and
signing in again; retrying the expired token cannot recover it.

## Copilot transport and account quota

`copilot_transport.go` wraps the SDK's Copilot HTTP transport to keep client
identity headers (`Editor-Version`, `Editor-Plugin-Version`, `User-Agent`)
current by discovering the latest stable VS Code and `GitHub.copilot-chat`
versions via unauthenticated metadata lookups (2s timeout, 24h TTL, 5m retry on
failure, bundled fallback when offline or `SAN_DISABLE_MODEL_REFRESH=1`). On
HTTP `466`, replayable requests negotiate `X-GitHub-Api-Version` across
fallback candidates (`2025-05-01`, `2026-03-10`, then omitted), caching the
winning version for subsequent requests. Non-JSON error bodies are wrapped into
a JSON error envelope compatible with both OpenAI and Anthropic drivers so
upstream messages are preserved rather than collapsing to `OpenAI API error: 466`.
`SAN_COPILOT_API_VERSION` (including `none`/`off` to omit the header) pins the
API version explicitly.

`copilot_routes.go` handles per-model Copilot protocol routing by reading each
model's live `supported_endpoints` from `GET /models` without extra network
calls: models advertising `/v1/messages` open on Anthropic Messages (with
Bearer auth and model-specific `AnthropicCompat` adjustment), models
advertising `/responses` open on OpenAI Responses (both Responses-only and dual
`/chat/completions` + `/responses` models), and models advertising only
`/chat/completions` (such as Gemini models or enterprise tenants omitting
`/v1/messages`) stay on OpenAI Chat Completions, enabling `ReasoningOpaque` on
reasoning-capable models for multi-turn `reasoning_opaque` / `reasoning_text`
replay. When `/models` advertises a narrower `capabilities.limits.max_prompt_tokens`
than `ContextWindow - OutputCap(MaxOutput)`, `ModelInfo.MaxPromptTokens` persists
the ceiling in the store cache and `Client.ContextBudget()` / `CompactionThreshold()`
clamp the budget and percentage headroom accordingly unless overridden by a
manual `/context limit`.

`copilot_quota.go` provides `FetchCopilotQuota(ctx)`, querying GitHub's internal
`/copilot_internal/user` endpoint with the existing GitHub OAuth credential and
an eight-second timeout. No extra configuration is needed.

Snapshots retain quota buckets and reset dates, not inferred dollars or request
counts. Keep unavailable, no quota, exhausted, and unlimited distinct: this
internal API may change or fail. `copilot_quota_test.go` covers decoding and
request failures without real credentials.

## Model data

The SDK's catalog says how to reach a vendor and speak its protocol — endpoint,
credential variable, wire dialect — and nothing about its models. Which models a
vendor serves, their windows, output caps, prices, input kinds and reasoning
efforts change every few weeks, so they are San's data, in layers
(`vendor_data.go`), each overriding the one before it field by field:

```
internal/llm/data/models.dev.json   models.dev, trimmed to San's vendors, built in
~/.san/cache/models.json            the same, refetched daily in the background
internal/llm/data/san.json          what models.dev lacks: per-vendor default
                                    effort and fallbacks, retired models and their
                                    replacements, a model that cannot stop reasoning
~/.san/models.json                  the user's own corrections, same shape
```

and the endpoint's live listing over all of them. The shape is models.dev's,
keyed by catalog vendor ID. `SAN_DISABLE_MODEL_REFRESH=1` skips the daily fetch;
`go test ./internal/llm -run TestModelDataSnapshot -update-model-data` refreshes
the built-in snapshot.

A few rules keep it honest:

- **Data describes; it never routes.** The trim keeps only the fields
  `modelSpec` reads — no endpoint, header or credential name survives it — and
  drops figures outside any plausible range, so a bad fetch reads as "unknown",
  not as a fact.
- **The data names reasoning efforts; the SDK spells them.** A model's ladder is
  the efforts its data names, cut to what its protocol can tell apart
  (`ai.Model.WireEfforts`), with the lineup's default marked. The wire value of
  each rung — `"none"`, `"enabled"`, `"HIGH"`, a token budget — is derived by the
  SDK from the protocol, so none of it is written here.
- **An unrecognised model reports 0**, not a guess, unless its lineup states a
  fallback. San treats 0 as "window unknown" and skips proactive compaction,
  which is recoverable; a guessed window is acted on silently and is wrong in
  both directions.
- **Cost is per way in.** An estimator is registered per provider/auth pair and
  only for metered access — a subscription or coding plan is a flat fee.

Model Studio is the exception that proves the shape: it publishes no window for
any of its hundreds of models and answers per model instead, which is what
`llm.ModelLimitsFetcher` exists for.

`ModelInfo` carries the rest of a catalog row as facts — `Lifecycle`,
`Replacement`, `TextOnly` — never as a rendering of them. Each flag is named for
the exception rather than the rule, so a listing cached by an older San decodes
as "nothing unusual" instead of as a claim.
The `/models` picker aligns the figures into columns and writes the labels
itself (`modelLabels`), because prose stored in the cache would fix the wording
in a file that outlives the release that wrote it, and because the `·` it
separates with is East Asian Ambiguous: a string measured anywhere but where it
is drawn measures wrong.

## Tests

```
internal/llm/client_test.go   — Client.Infer plumbing and its failure paths.
internal/llm/errors_test.go   — what the agent loop is told about a failure.
internal/llm/provider_test.go — the optional-extension defaults.
internal/llm/store_test.go    — provider config persistence.
internal/llm/store_scope_test.go — model scope and fallback.
internal/llm/store_trust_test.go — model routing trust.
internal/llm/cost_test.go     — pricing dispatch and the multi-currency total.
internal/llm/vendor_test.go   — the vendor seam, against stub endpoints.
internal/llm/vendor_models_test.go — Codex catalog requests and live capabilities.
internal/llm/vendor_credentials_test.go — fresh credential reads and environment bootstrap.
internal/llm/vendor_signin_test.go — cross-process token rotation through the SDK transport.
internal/llm/vendor_vertex_test.go — Vertex ADC/project discovery and auth error propagation.
internal/llm/vendor_data_test.go — the data layers, the models.dev trim, and
                                each model's ladder against its protocol.
internal/llm/copilot_quota_test.go — Copilot quota decoding and failures.
internal/llm/copilot_routes_test.go — Copilot supported_endpoints protocol routing.
internal/llm/copilot_transport_test.go — Copilot version discovery, 466 recovery, and non-JSON error normalization.
internal/llm/vendor_live_test.go — one real turn per configured vendor,
                                opt-in via SAN_SDK_LIVE.
```

## See Also

- Code: `internal/llm/`
- Primitive: [`packages/core.md`](core.md) (`LLM` interface)
- Cost tracking surfaced via [`packages/session.md`](session.md) writer.
- Layer: `feature`
