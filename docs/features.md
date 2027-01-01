# Feature Overview

[简体中文](features.zh.md)

[San blog](blogs/index.md) · [Minimal overhead (Chinese)](concepts/minimal-overhead.zh.md) · [Context management](concepts/context-management.md)

Browse by capability:

- [Memory and learning](#memory-and-learning) — memory, instructions, and skills learned from work.
- [Agent and session collaboration](#agent-and-session-collaboration) — delegate work and exchange messages across sessions.
- [Sessions, tasks, and automation](#sessions-tasks-and-automation) — resume work, schedule prompts, and supervise jobs.
- [Tools and extensions](#tools-and-extensions) — skills, plugins, MCP, hooks, and commands.
- [Models, behavior, and permissions](#models-behavior-and-permissions) — configure the agent and its limits.
- [Interaction and inspection](#interaction-and-inspection) — CLI, voice mode, ACP, and Inspector.

For ideas that haven't shipped, see [Design exploration](#design-exploration).

## Memory and learning

- [Auto memory](concepts/auto-memory.md) — Recall finds relevant notes and Update reviews completed turns. Both can look beyond the `MEMORY.md` preview without sending the index to the main conversation. Configure them in `/reflect`, run a one-off update with `/reflect memory`, or browse notes and instruction files with `/memory`.

- [Project instructions](concepts/context-management.md#reminders-and-hot-reload) — Keeps repository conventions in files so they can be reviewed alongside code. San reads user instructions, then the `AGENTS.md` chain from repo root to working directory, plus rules and local overrides. It sends them as reminders under a shared size limit.

  `User files + project files + local overrides -> bounded reminders`

- [Auto skill](packages/auto-skill.md) — Turns a reusable workflow into an agent-owned skill. When a skill action is allowed, a clean completed turn with tool or skill work starts a separate background review. It cannot edit user-authored skills.

  `Completed turn -> Aside review -> validated skill change`

## Agent and session collaboration

- [Subagents](packages/subagent.md) — Delegation separates a job from the parent's conversation. The `Subagent` tool starts a worker with its own context and effective tool permissions. Foreground work returns a tool result; background work gets a task ID so the parent can continue.

  `Agent call -> separate worker -> foreground result or background task`

- [Agent messaging](packages/mail.md) — Lets agents in one San process exchange messages without sharing a conversation. The broker routes to the main agent or a registered worker task ID. Ordinary messages need a recipient that can accept them; child completions can wait in memory for their owning worker.

  `Addressed message -> in-process broker -> recipient inbox`

- [Cross-session peers & Session desk](guides/desk.md) ([architecture & internals](features/session-desk.md)) — Interactive San sessions auto-register under `~/.san/desk/sessions/<name>/` with zero config. Online sessions in the same Git repo/worktree (or shared `group` tag) collaborate directly via `Peer` (`list` | `inspect` | `send`), or open `san desk` as an optional control room with live status cards, lock-free transcript flipping, centralized human-only approvals, zero-token direct sends/broadcasts, and a Chief-of-Staff AI backed by `SessionInspect`, `SessionSend`, `SessionControl`, and `SessionHandoff`.

  `[Peer sessions] <--> [~/.san/desk/sessions/<name>/] <--> [optional san desk control room]`

## Sessions, tasks, and automation

- [Sessions](blogs/session-management.md) — Resume a conversation after closing San, or fork it to try a different approach without changing the original thread. Compaction shortens what the model sees next without erasing earlier messages from the history.

  `Committed events -> validated replay -> history and active context`

- [Tasks and processes](packages/task.md) — Tracks actual running work separately from the agent's planning todos. Shell jobs and background workers are tied to their launching session; the manager tracks lifecycle state and streams shell output to task logs. The UI can inspect or stop live work.

  `Background work -> session-owned task -> status, output, or stop`

- [Autopilot](guides/autopilot.md) — Lets a side model take over selected decisions, not the whole permission policy. It can weigh eligible approvals; explicit denials and safety limits still apply. At turn end, a running mission within its limit can queue another instruction if the judge recommends continuing.

  `Turn ends -> mission and limit check -> judge -> next instruction or wait`

- [Loop scheduling](blogs/loop.md) — Ask San with `/loop` to check CI in twenty minutes, or repeat the check until you stop it. A scheduled prompt enters the same conversation and waits if the session is busy. `/loop` jobs last only for the session; [cron](packages/cron.md) also supports durable job definitions.

  `Cron tick -> due prompt -> run now or queue until idle`

## Tools and extensions

- [Built-in tools](packages/tool.md) — Gives the model named operations with structured arguments instead of direct access to the runtime. San exposes tool schemas, checks permissions on a requested operation, and dispatches it to the registered implementation. The result goes back into the conversation.

  `Schema -> model call -> permission gate -> tool result`

- [Web search](packages/search.md) — Separates web queries from any one search backend. `/search` selects the provider, with Exa as the default. Each adapter handles its own request format and returns the same title, URL, and snippet shape to `WebSearch`.

  `Query -> selected provider -> normalized results`

- [Image generation](packages/tool.md#image-generation) — Generates or edits images via `GenerateImage` (OpenAI, Google Gemini/Vertex, OpenRouter, or custom `imageModels` endpoints), saves full-resolution files to disk, and passes normalized previews through to the model, TUI inline display, `san inspector`, and `/export` HTML (with MCP image passthrough supported on the same pipeline).

  `Prompt [+ reference images] -> GenerateImage -> full-res file + inline preview`

- [Skills](packages/skill.md) — Keeps reusable procedures out of the default context until needed. San discovers `SKILL.md` files and advertises only metadata for active skills. Invocation loads the full instructions and points the agent to bundled resources.

  `SKILL.md -> metadata catalog -> full instructions on invocation`

- [Plugins](packages/plugin.md) — Packages related extensions so they can be installed and enabled together. The plugin registry tracks enablement by scope; only enabled plugins contribute skills, agents, commands, MCP servers, and hooks to their corresponding loaders.

  `Plugin bundle -> scoped enablement -> extension loaders`

- [Tool loading, ToolScript (Code Mode), and MCP](blogs/tool-loading-and-mcp.md) ([ToolScript blog](blogs/toolscript-code-mode.md) · [reference](features/tool-loading-and-mcp.md) · [internals](packages/mcp.md)) — Keeps initial context lean with progressive disclosure (`ToolSearch` proxy/promote modes, `★ direct` pinning, cache-boundary locking, and 24 KB structured JSON previews), standalone `/tools` (`Tools` | `Policy`) and `/mcp` (`Servers` | `Add` | server detail drill-down) management panels, SEP-2640 Skills over MCP (SHA-256 verified lazy loading via `ProviderSkillsDirectory`), user-triggered `/mcp__<server>__<prompt>` templates, and `san mcp tools` / `san mcp call` CLI debugging. Opting into `ToolScript` in `/tools` → `Policy` enables San's sandboxed JS Code Mode, orchestrating MCP and built-in tools (`Bash`, `Read`, `Edit`, …) concurrently inside `wazero` + QuickJS while enforcing San permissions and hooks on every inner call.

  `Discover schemas (ToolSearch) -> proxy/promote (ToolCall) or sandboxed JS orchestration (ToolScript)`

- [Hooks](packages/hook.md) — Adds behavior at lifecycle events without changing the agent loop. The engine matches handlers against the event and its input, such as a tool name. Synchronous results can affect whether an operation continues; async hooks run separately.

  `Lifecycle event -> matching handlers -> sync outcome or async work`

- [Commands](packages/command.md) — Provides one slash palette for both app actions and reusable prompts. The registry combines built-in handlers, dynamic entries, and custom Markdown commands. At invocation, San dispatches a handler or expands the prompt and submits it to the agent.

  `Slash input -> registry lookup -> handler or expanded prompt`

## Models, behavior, and permissions

- [Models and providers](packages/llm.md) — Separates model choice and credentials from the agent loop. `/models` manages provider connections, concrete models, role slots, and the Auto pool configuration.

  `Connections and credentials -> concrete models or Auto pool -> agent runtime`

- [Model routing](concepts/auto-voice-system.md) — Implements a **Talker-Reasoner (System 1 / System 2)** split pairing a **Fast model** (`models.fast`) with a **Reasoning pool** (`settings.auto`) and an editable `Switch rule` in `/models → Auto`. Covers three standard behaviors: **Fast path & cache-aware routing** (0ms gate sends coding/file/image prompts straight to System 2; simple questions are answered via `REPLY`/`CLARIFY` without mutating System 2's warm Prompt Cache and synced via a tail `<system-reminder>` on the next System 2 turn, with adaptive same-model effort escalation after consecutive failures and live session routing stats in `/models → Auto`), **Mid-turn steering** (while System 2 is running, incoming messages become a non-interrupting `REPLY` or a queued `STEER` injected after the current tool), and **Interrupt / barge-in** (`INTERRUPT` cancels the active turn and restarts). To answer status and error questions without waking System 2, the Fast model reads a bounded in-memory live context snapshot (active tool command and trailing output, foreground/background subagent progress, online peer sessions, `san desk` attention queue and recent worker reports, blocked approval/question/secret prompt summaries, last error, cached git branch and changed files, and session context/cost).

  `Input -> 0ms gate or Fast model with live snapshot (REPLY / CLARIFY / DELEGATE / STEER / INTERRUPT) -> Reasoning model`

- [Personas](concepts/persona.md) — Switches how the agent works without starting a new conversation. A persona supplies prompt parts, skills, and a settings overlay. Prompt and skill changes reach the next inference; tool and permission changes take effect when the agent is rebuilt.

  `Select persona -> prompt and skills now / tool policy on rebuild`

- [Settings](packages/setting.md) — Separates personal defaults from shared repo policy and local overrides. San reads scoped files, limits what untrusted project files can contribute, then merges fields according to their semantics. For example, restrictive permission rules can accumulate rather than being replaced by a higher-priority file.

  `Scoped configuration -> workspace trust filter -> field-specific merge`

- [Permissions](concepts/permission-model.md) — Separates a model's request from authority to execute it. The policy evaluates explicit rules, safety checks, session grants, and mode defaults in order. It returns allow, deny, or ask; if approval is still required and nobody can answer, the call is refused.

  ```text
  Tool request --> [Permission policy]
                           +-- allow --> execute
                           +-- deny  --> stop
                           +-- ask   --> approval, or deny if unavailable
  ```

## Interaction and inspection

- [Aside](concepts/aside.md) — A focused model call outside the main conversation. See when Auto Memory, Auto Skill, By the Way, AutoPilot, Recap, and Suggestion run and what they return.

- [CLI](guides/getting-started.md) — Offers both interactive work and one-shot use from scripts. `san` opens the terminal UI, where turns can pause for input or approvals. `san -p` or piped input selects the headless path, which runs one request and writes the answer to stdout.

  `Input -> interactive UI or one-shot run -> stdout for print mode`

- [Voice mode](guides/slash-commands.md) — Opt-in **Tap-to-Talk (half-duplex)** `/voice` card (`Input & Output` + async `Input Device` picker) backed by single-hop native audio models (`models.fast`: Gemini API/Vertex AI, Alibaba Qwen-Omni, or an audio-capable Custom OpenAI-compatible endpoint) instead of a multi-hop cascade pipeline. Shows a persistent `◉ voice` badge and inline `Tap Space to speak, or type a message…` prompt; tap `Space` (empty) or `Ctrl+Y` (preserving drafts) to capture 16kHz WAV with a live breathing wave and `Opening mic…` indicator, then `Space`/`Enter` to send (`Tab` edit, `Esc` cancel) for single-hop multimodal transcription and routing. Quiet text replies by default; opt-in OS TTS (`Voice output` / `/voice speak on`) also narrates proactive 1-sentence System 1 briefs on long turn completion (`>= 15s`), errors, docked approval/question prompts, and `san desk` conflict/fuse/error alerts with instant keypress barge-in.

  `/voice on -> Space / Ctrl+Y capture -> single-hop multimodal audio -> fast reply or Reasoning turn`

- [ACP: Agent Client Protocol](blogs/acp.md) — Separates the client interface from San's native agent runtime. A compatible desktop client can start `san acp` over stdin/stdout to send prompts, receive streamed text and tool progress, and answer approval requests. A phone or other remote client can use the same integration if it provides a bridge to the machine running San. `san acp` itself does not expose a network endpoint or synchronize live sessions across devices.

  ```text
  [Desktop ACP client] ---------------------------+
  [Phone or remote client] --> [External bridge] -+
                                                  |
                                                  v
                                        [san acp / stdio]
                                                  |
                                                  v
                                        [San runtime on host]
  ```

- [Inspector](packages/inspector.md) — Reads the original run record instead of maintaining a separate debug history. `san inspector` serves a read-only browser UI on loopback, using the native store to replay committed events and reconstruct requests, including an **Auto routing** view summarizing System 1 directives, latency, System 2 sticky/escalation reasons, and Prompt Cache hit rates. New committed batches reach the browser over SSE.

  `Native event store -> replay and SSE -> local browser`

## Design exploration

- [An autonomous development team](blogs/autonomous-development.md) follows a bug from triage through release and asks who owns each handoff. This is a proposed workflow, not a feature you can enable today.
- **Full-duplex native speech-to-speech (S2S) & cascade STT** — Proposed next steps for `/voice` ([roadmap #1055](https://github.com/genai-io/san/issues/1055), [pluggable STT #1065](https://github.com/genai-io/san/issues/1065)): continuous **full-duplex** realtime S2S over WebSockets (OpenAI Realtime / Gemini Live / Qwen-Omni-Realtime) with natural **barge-in** and semantic **turn-taking**, plus an optional **cascade** local STT path (`whisper-cli` / `Qwen3-ASR`) for text-only models. Not shipped yet.
