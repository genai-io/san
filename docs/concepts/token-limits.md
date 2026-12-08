# Token Limits

A model publishes two figures, and San uses them as the vendor means them:

- **context window**: the most tokens one request may use, prompt and reply
  together (OpenAI: "includes input, output, and reasoning tokens").
- **max output**: the most one reply may produce. It is part of the window,
  not added to it.

So the prompt a request can carry depends on how much it keeps for the reply:
`prompt + max_tokens ≤ window`.

## How San uses them

| Figure | Rule | Where |
|---|---|---|
| `max_tokens` sent | `min(max output, 32k)`; 8192 when unknown | `llm.OutputCap` |
| Safe prompt budget | `window − max_tokens` | `llm.ContextBudget` |
| Auto-compact point | Earliest configured trigger, capped by the safe prompt budget | `core.CompactionPolicy` |
| Prompt size | the provider's count for the last call + an estimate of what followed | `core.promptMeasure` |

A reply cut off at `max_tokens` is continued, not lost, so holding the cap to
32k costs nothing but frees the rest of the window for the prompt. The status
bar's `X/Y` context figure is the last call's prompt plus its reply, read against the
window itself — the figure the model is sold with and `/context limit` sets —
and hints "auto-compact near" as it closes on the compact point; `/context`
shows both.

### Setting the auto-compaction point

Open `/settings` → **Compaction**. By default San compacts at **90% of the model's
context window**, or earlier if the reply reservation leaves a smaller prompt budget.
Set a percentage, a whole number of thousands of tokens (e.g. `120k`), or both;
whichever limit is reached first triggers compaction. Clearing the percentage while
keeping a token cap uses only the cap. Clearing both restores the default.
Confirm threshold edits with Enter. Under **How**, select the built-in prompt
or a named custom prompt; `+ New prompt` starts a copy of Default. Save prompt
text with Ctrl+S, then press Enter on its row to activate it. The active prompt
applies to manual compaction, threshold-based compaction, and overflow recovery.
These settings live in `~/.san/settings.json`:

```json
{ "compaction": { "percent": 90, "tokensK": 120 } }
```

A higher-priority settings file can override the entire `compaction` block.
Setting `disableAuto` to `true` skips threshold-based compaction, not overflow
recovery or manual `/compact`. With an unknown model window, only an explicit
token threshold can trigger proactively.

## Where the figures come from

In order, first hit wins (`llm.Store.EffectiveContextWindow`):

1. A hand-set override: `/context limit`, stored under `tokenLimits` in
   `~/.san/providers.json`.
2. This provider's cached model listing, which the model data under it fills
   in (models.dev, San's own corrections, then `~/.san/models.json`).
3. The largest window cached for the same model ID under any provider.

## Setting them by hand

```
/context                          # usage, window, and where it auto-compacts
/context limit 200000 64000       # override the current model's window and max output
/context limit reset              # drop the override
```

Use the vendor's figures as published. To correct a model for every session,
`~/.san/models.json` takes the models.dev shape, keyed by vendor:

```json
{ "openai": { "models": { "<model-id>": { "limit": { "context": 1050000, "output": 128000 } } } } }
```

A live listing that states a window outranks `models.json`; the override
outranks both.
