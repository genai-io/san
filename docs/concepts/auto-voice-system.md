# Auto System 1 / System 2 & Voice

San's Auto mode pairs a lightweight, stateless **System 1** front-end (`models.fast`)
with the stateful **System 2** coding agent (`models.main` / Auto reasoning pool).
The same front-end also drives single-hop multimodal `/voice` input.

## Roles

- **System 1 (Fast model)**: stateless sidecar with **no tools** and **no direct
  access to the full history**. Receives only a compact live context snapshot
  (agent state, active tool command & live output tail, blocked approval/question
  prompt, last error, consecutive failure/steer escalation signals, cached
  git branch & changed files, session context usage & cost, active background
  tasks/subagent progress, online peer sessions in the same repo/group, `san desk`
  attention queue & recent worker reports when supervising a Desk, up to 6
  recent files, up to 6 todos, and truncated digests of the last 3 turns) plus
  the System 2 candidate pool when idle.
- **System 2 (Reasoning model)**: owns the canonical `messages[]` history, tool
  loop, and warm Prompt Cache.

## Context Flow

```text
1. IDLE (System 2 is waiting)
──────────────────────────────────────────────────────────────────────────────
  User Input (Voice WAV or Text)
   │
   ├─[Text hits coding / file / image (0ms gate)]─────────────────────────┐
   │                                                                      │
   └─[Voice WAV or general text]                                          │
       ▼                                                                  │
  ┌──────────────────────────────────────────────────────────────────┐    │
  │ System 1 · Fast Model (stateless, no tools)                      │    │
  │ Reads: WAV/Text + Live Snapshot (git, usage, errors, tasks, 3t)  │    │
  └────────────────────────────────┬─────────────────────────────────┘    │
                                   │                                      │
                 ┌─────────────────┴────────────────┐                     │
                 ▼                                  ▼                     │
  ┌──────────────────────────────┐  ┌────────────────────────────────┐    │
  │ Action: REPLY or CLARIFY     │  │ Action: DELEGATE #k            │    │
  │ • Direct reply (+ OS TTS)    │  │ • Discard S1 draft             │    │
  │ • Save Q&A to Fast Buffer    │  │ • Forward typed text or voice  │    │
  │   (keeps last 2 turns)       │  │   transcript + chosen S2 model │    │
  │ ■ TURN ENDS HERE             │  └───────────────┬────────────────┘    │
  │   (System 2 is NOT called)   │                  │                     │
  └──────────────────────────────┘                  ▼                     ▼
                                    ┌────────────────────────────────────────┐
                                    │ System 2 · Reasoning Model (starts)    │
                                    │                                        │
                                    │ Context sent to System 2 (messages[]): │
                                    │  1. Warm prefix          [unchanged]   │
                                    │  2. User: <typed or voice transcript>  │
                                    │  3. <system-reminder>    [optional]    │
                                    │     (drains Fast Buffer from earlier   │
                                    │      REPLY/CLARIFY turns, then clears) │
                                    └────────────────────────────────────────┘


2. BUSY (System 2 is running tools / streaming)
──────────────────────────────────────────────────────────────────────────────
  User Input (Voice WAV or Text)
       │
       ▼
  ┌──────────────────────────────────────────────────────────────────────────┐
  │ System 1 · Fast Model (stateless, no tools)                              │
  │ Reads: WAV/Text + Live Snapshot (tool tail, subagents, peers, prompt)    │
  └─────────┬────────────────────────┬──────────────────────────┬────────────┘
            │                        │                          │
            ▼                        ▼                          ▼
  ┌────────────────────┐  ┌──────────────────────┐  ┌────────────────────────┐
  │ Action: REPLY      │  │ Action: STEER        │  │ Action: INTERRUPT      │
  │ • Answer from snap │  │ • Keep S2 running    │  │ • Cancel current turn  │
  │ • Do NOT interrupt │  │ • Push to queue tail │  │ • Push to queue front  │
  │ • Save Q&A to Fast │  │ • Inject as next     │  │ • Restart System 2 now │
  │   Buffer           │  │   User msg after     │  │   with User msg +      │
  │ ■ S2 keeps running │  │   current tool ends  │  │   optional reminder    │
  └────────────────────┘  └──────────────────────┘  └────────────────────────┘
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

- **Lower TTFT & immediate streaming**: for text turns, as soon as line 1
  resolves to `REPLY`, line 2 streams straight to the transcript (with optional
  OS TTS on completion) without waiting for JSON completion or incremental JSON
  unescaping.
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
- **`REPLY`**: answer status, peer, or side questions immediately from the live
  snapshot without disturbing the running tool loop.
- **`STEER`**: queue follow-up constraints for the next LLM step once the current
  tool finishes.
- **`INTERRUPT`**: hard barge-in—cancel the running turn and restart immediately
  on explicit stop or direction changes.

### 5. Adaptive Escalation & Routing Observability
Consecutive failing turns (`>= 2`) or recent `STEER`/`INTERRUPT` signals nudge
Auto routing to escalate—preferring a higher thinking effort on the **same
model** first so System 2's warm Prompt Cache stays intact. Clean completed turns
clear those signals, and `/models → Auto` surfaces compact session routing stats
(`fast` / `sticky` / `escalated`). Every routed `turn` and `fast` inference also
records native `route` metadata (`name`, `reason`, `tier`) in `events.jsonl`,
which `san inspector` renders in its **Auto routing** panel (System 1 directive
mix, latency avg/p95, System 2 sticky/escalation counts, Prompt Cache read
ratio, per-model/effort usage, and clickable routing trace).

### 6. Proactive Spoken Briefs (`/voice speak on`) & `san desk` Supervision
When OS speech output is opted in (`/voice speak on`, silent by default with
zero extra LLM calls), System 1 narrates a single-sentence spoken brief on:
- Long turns (`>= 15s`) that finish cleanly with no follow-up queued,
- Failed turns (errors / `StopError`),
- Docked approval, question, or secret prompts (via `PromptSummary()`, never
  exposing secret input), and
- New `san desk` interrupt alerts (file conflicts, safety fuses, and worker
  errors, deduplicated per alert key).

In `san desk`, System 1 receives the live attention queue and recent worker
reports for instant status replies, delegates action commands to System 2, and
skips single-hop triage when speaking directly on a member page so transcripts
forward straight to that worker.

If no Fast model is active or the brief call times out, San falls back to a
deterministic one-sentence summary. Any keypress or voice recording triggers
instant barge-in, canceling both pending brief requests and active TTS playback.
