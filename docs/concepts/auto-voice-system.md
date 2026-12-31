# Auto System 1 / System 2 & Voice

San's Auto mode pairs a lightweight, stateless **System 1** front-end (`models.fast`)
with the stateful **System 2** coding agent (`models.main` / Auto reasoning pool).
The same front-end also drives single-hop multimodal `/voice` input.

## Roles

- **System 1 (Fast model)**: stateless sidecar with **no tools** and **no direct
  access to the full history**. Receives only a compact live snapshot (agent
  state, System 1 & System 2 model IDs, warm cache size, up to 6 recent files,
  up to 6 todos, and truncated digests of the last 3 turns) plus the System 2
  candidate pool when idle.
- **System 2 (Reasoning model)**: owns the canonical `messages[]` history, tool
  loop, and warm Prompt Cache.

## Context Flow

```mermaid
flowchart TD
    IN["User Input (Voice WAV or Text)"] --> MODE{"Main Agent State?"}

    MODE -- "IDLE + coding/file/image text (0ms gate)" --> ATTACH
    MODE -- "IDLE (Voice single-hop or general text)" --> S1_IDLE
    MODE -- "BUSY (System 2 running)" --> S1_BUSY

    subgraph S1 ["System 1 · Fast Model (Stateless Sidecar, No Tools)"]
        S1_IDLE["Idle Triage: Input + Snapshot + S2 Pool"]
        S1_BUSY["Busy Triage: Input + Live BUSY Snapshot"]
        S1_IDLE --> IDLE_DEC{"Action"}
        S1_BUSY --> BUSY_DEC{"Action"}
    end

    IDLE_DEC -- "REPLY / CLARIFY" --> FAST_REPLY["Direct reply + optional OS TTS (S2 messages[] untouched)"]
    BUSY_DEC -- "REPLY (non-interrupting)" --> FAST_REPLY
    FAST_REPLY --> EXCH["Buffer in autoFast.exchanges (keep last 2)"]

    IDLE_DEC -- "DELEGATE #k" --> DELEG["Discard S1 draft; hand off Transcript + chosen S2 model"]
    DELEG --> ATTACH["Drain autoFast.exchanges into tail system-reminder (if any)"]
    EXCH -. "Synced on next S2 turn" .-> ATTACH

    BUSY_DEC -- "STEER" --> Q_TAIL["Enqueue pendingQueue tail (inject after current tool step)"]
    BUSY_DEC -- "INTERRUPT" --> Q_HEAD["Cancel running turn; push pendingQueue front & restart"]
    Q_HEAD --> ATTACH

    subgraph S2 ["System 2 · Reasoning Model (Stateful Main Context)"]
        S2_CTX["Append to messages[] tail: Warm Prefix (unchanged) + User Msg + optional system-reminder"]
        S2_LOOP["Full coding loop with tools & preserved Prompt Cache"]
        S2_CTX --> S2_LOOP
    end

    ATTACH --> S2_CTX
    Q_TAIL --> S2_CTX
```

## Key Engineering Tradeoffs

### 1. Sidecar Snapshot + Tail Reminder (Not Mutating `messages[]`)
System 1 quick replies (`REPLY` / `CLARIFY`) are **never inserted into System 2's
`messages[]`**. Instead, up to 2 recent fast exchanges are buffered in memory and
appended at the **tail** of the next System 2 request as a `<system-reminder>`.
This keeps System 2's long prefix byte-identical so Prompt Cache hits survive
arbitrary side questions.

### 2. Single-Hop Multimodal Voice & Model Self-Identity
When `/voice` uses an audio-capable Fast model (Gemini, Alibaba Qwen-Omni, or an
audio-capable Custom OpenAI-compatible server), San sends one multimodal request
that returns both the verbatim `TRANSCRIPT:` and the System 1 action directive in
a single round-trip. The snapshot explicitly labels both
`Your model (Fast / System 1)` and `Active main model (System 2)` so System 1
never confuses its own identity with the active System 2 model.

### 3. First-Line Streaming Directives vs Function Calling / Structured JSON
System 1 uses a lightweight line-oriented directive protocol (`Line 1: ACTION`,
`Line 2+: streaming body`) rather than Tool Calling or JSON Schema:

- **Lower TTFT & immediate streaming**: as soon as line 1 resolves to `REPLY`,
  line 2 streams straight to the transcript and optional TTS without waiting for
  JSON completion or incremental JSON unescaping.
- **Broad multimodal compatibility**: audio-native models (such as Qwen-Omni
  streaming mode and local vLLM / MLX / `llama.cpp` servers) frequently reject or
  degrade when combining `input_audio` with `tools` or `response_format`.
- **Safe fallback**: malformed or ambiguous outputs deterministically fall back
  to `DELEGATE` (idle) or `STEER` (busy), and a 0ms local gate (`ShouldBypassIdle`)
  skips System 1 altogether for obvious coding/file/image prompts.
- **Evolution trigger**: if System 1 later needs parameterized actions (e.g.
  spawning a specific subagent, cancelling a specific tool, or mutating state),
  migrate text-only triage to Function Calling / Structured Output while keeping
  the line protocol as the multimodal fallback.

### 4. Busy-Turn Three-Way Split (`REPLY` / `STEER` / `INTERRUPT`)
Mid-turn user input maps to three distinct intents without requiring manual key
chords during voice input:
- **`REPLY`**: answer status or side questions immediately without disturbing the
  running tool loop.
- **`STEER`**: queue follow-up constraints for the next LLM step once the current
  tool finishes.
- **`INTERRUPT`**: hard barge-in—cancel the running turn and restart immediately
  on explicit stop or direction changes.
