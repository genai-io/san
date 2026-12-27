# Context Management

San keeps the start of each request unchanged when it can, so the provider can reuse cached input. When something changes, San sends the new state instead of preserving a stale prompt for the sake of a cache hit.

## Principles

- **Keep the prefix predictable.** The same inputs should produce the same text and order. Don't reorder tools or rewrite old messages on a no-op reload.
- **Send details when needed.** Keep `AGENTS.md` to rules and pointers, load skill bodies on demand, and point to materialized San docs (`~/.san/docs`) in `<docs>` so guides are read only when asked about San itself. [Auto Memory Asides](auto-memory.md#index-preview) keep the `MEMORY.md` preview and lookups out of the main conversation; only selected note previews reach the main model.
- **Keep permissions live.** A schema tells the model what it can ask for, not what it may execute. Check permissions at execution time.

[Asides](aside.md#context-and-caching) follow these rules whether they reuse the main conversation's prefix or build their own request.

## Request layout

| Request field | What goes in it |
|---|---|
| `tools` | Schemas for the tools San advertises, including direct/pinned tools (and fixed `ToolSearch`/`CallTool` when deferred tool loading is active). |
| `system` | **Agent instructions** (identity, behavior, San's rules) and the **static environment** (platform, shell). A Persona can add guidance but cannot remove San's base rules. |
| `messages` | User input, assistant replies, tool results, and reminders (volatile `date`/`cwd`, project instructions, skill descriptions, deferred tool bare-name directory, recalled note previews). |

In main sessions, `date` and `cwd` travel as `environment` reminders rather than in `system`, so directory changes and midnight rollovers do not invalidate the cached prefix (subagents still carry them in their own `system`). Check Git branch and status on demand. Anthropic caches prefixes in `tools → system → messages` order: changing a tool schema can invalidate the rest. Use `cache_read` to verify reuse.

## Reminders and hot reload

San preserves the user input and appends each reminder as a separate `content[]` text block in the same user message. User and project instructions label each file by path and scope. San reads user instructions, then the `AGENTS.md` chain from the repository root to the working directory, plus rules and `AGENTS.local.md`, under a shared size cap. Skills and auto memory are separate sources; full skill bodies and memory notes load when needed.

The SDK's Anthropic driver keeps the block list. Its OpenAI Chat and Responses drivers, also used by Copilot, may flatten text-only messages on the wire. Blank lines preserve the boundaries in that case. Inspector's **Raw SDK request** shows the native block list before provider encoding.

On reload, unchanged reminder text isn't appended again. A new value supersedes the old one; a removal is explicit. Changes apply at the next inference boundary supported by the host, not to a request already in flight. The `<system-reminder>` tag formats the text; it does not confer authority.

## Compaction and resume

```text
summarize dialogue → commit context.compact → replace active messages → continue
```

Auto-compact can run near the [context limit](token-limits.md) or after a provider rejects an oversized request. It keeps up to 20k tokens (capped at a quarter of the effective compaction budget) of the newest complete turns verbatim, summarizes only the older prefix with prompt-cache writes disabled, and attaches fresh reminders before continuing. Subsequent compactions merge new turns incrementally against `<previous-summary>` rather than re-summarizing older summaries as plain user text, isolate any split-turn prefix into `<current-turn-prefix>`, accumulate deterministic `<read-files>` / `<modified-files>` footprints across compactions, and reject truncated (`max_tokens`) or tool-calling summary responses before committing. When no clean turn boundary leaves enough older messages to summarize, it compacts the full conversation. Manual `/compact` summarizes the full conversation so the next user input starts from the summary.

The full transcript stays intact. Resume loads only the active messages, adds any missing or changed reminders, and doesn't rerun old tools. The TUI reports changes to recorded agent instructions, not environment-only changes.

## Implementation and checks

| Where | Responsibility |
|---|---|
| `internal/core/system` and `internal/core/run.go` | Assemble and refresh the system prompt. |
| Hosts and [`reminder.Queue`](../packages/reminder.md) | Hosts register sources; the queue prepares reminder updates for input. |
| `internal/core/compact.go` and `internal/runtime/compaction.go` | Trigger compaction and restore context. |
| `internal/session` | Record requests and reconstruct active messages. |

Use the [Inspector](../guides/inspector.md) to check that no-op reloads preserve the prefix, published changes reach the next request, and compact or resume doesn't duplicate unchanged reminders.
