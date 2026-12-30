# Blink — San Native System 1 Design

> **Status**: Phase 1 implemented (`notes/active/blink.md`)  
> **Scope**: Native System 1 fast-brain layer inside `san`, unified with `Auto` model routing in Phase 1, with a pluggable backend architecture ready for real-time voice (Jarvis-style) in Phases 2–3.

---

## 1. First Principles

A coding agent's latency and UX failures come from coupling two fundamentally different cognitive loops into one synchronous turn:
- **System 2 (Main Agent)**: Deep reasoning, large repository context, multi-step tools, prompt-cache sensitive, slow TTFT, blocks while working.
- **System 1 (`Blink`)**: Low-TTFT fast model, strictly bounded summary context (≤ 2k tokens), zero repo-tool execution, always available to talk, triage, steer, or interrupt.

Every design choice in `Blink` follows **five invariants**:

1. **At Most One Fast Hop**: Never run two serial fast-model calls (e.g., Blink triage followed by Auto Router). When `Blink` and `Auto` are both active, a **single** fast-brain call decides *both* whether to handle directly and which System 2 candidate to pick.
2. **Protect System 2 Prompt Cache**: System 1 replies render as human-only `Annotation`s and never enter System 2's message prefix. Warm System 2 sessions never downgrade to a different model.
3. **Zero Added Latency on Obvious Work**: A `0ms` deterministic gate bypasses System 1 for explicit commands, attachments, code/log pastes, warm-cache continuations, and clear engineering requests.
4. **Unidirectional Escalation & Fail-Safe**: Escalation is strictly one-way (`Blink → System 2`). On timeout, parse error, or uncertainty, Blink **always fails safe to System 2**—never hallucinates code answers.
5. **Channel-Agnostic Core**: Routing, context snapshots, and action execution live in `internal/blink` behind a pluggable `Backend` interface so text (Phase 1), Push-to-Talk voice (Phase 2), and full-duplex Realtime Voice (Phase 3) share the exact same System 1 ↔ System 2 contract.

---

## 2. User-Facing Surface (Minimal)

One concept (**`Blink`**), one toggle, one fast-model slot (no `off / busy / auto` mode enum, no separate `router` vs `blink` slot):

- **Slash command**: `/blink` toggles `Blink` interactive System 1 on/off (also supports `/blink on` | `/blink off`).
- **Status indicator**: Subtle `⚡` badge in `StatusBar` when enabled.
- **Settings (`settings.json`)**:
  ```jsonc
  {
    "models": {
      "blink": { "model": "anthropic/claude-haiku-4-5", "effort": "low" }
    },
    "blink": {
      "enabled": true
    }
  }
  ```
- **Single Fast-Model Slot (`SlotBlink`)**:
  - `models.blink` is the **one and only** fast-brain slot in `san`, powering both `Auto` model-pool routing and `Blink` System 1 interaction (and future voice backends), configured under `/models → Auto → Fast model (System 1)`.
  - If `models.blink` is unset when enabling `/blink` or `Auto`, `/models` prompts the user to pick one fast model.
- **Desk Integration & Independent Desk Model (`SlotDesk`)**:
  - `/blink` is available in both regular `san` sessions and `san desk`.
  - `san desk` uses its own strictly user-scoped `models.desk` slot (`SlotDesk`, defaulting to `models.blink` when unset). Switching models or thinking effort inside `san desk` writes only to `~/.san/settings.json` (`models.desk`) and never overwrites project or global coding-session models (`models.main`, `providers.json`); likewise, project `.san/settings.json` / `.san/providers.json` never override `san desk`.

---

## 3. Unifying `Blink` with Existing `Auto` Mode (Phase 1)

Today, `Auto` mode ([`internal/llm/router_auto.go`](../../internal/llm/router_auto.go)) calls a fast model (`classifyWithRouter`) before an idle turn to select candidate `1..N` from `settings.auto`. By unifying that slot into **`SlotBlink`**, `Auto` routing becomes one capability of the same single fast brain.

Unifying `Blink` and `Auto` yields a clean 2×2 matrix with **zero duplicate LLM calls** and **one fast-model slot**:

| `blink.enabled` | `Auto` active (`h.activeRoute != ""`) | Idle-Turn Behavior | Busy-Turn Behavior |
| :---: | :---: | :--- | :--- |
| `false` | `false` | 0 fast calls → pinned System 2 | Existing queue (`pendingQueue`) |
| `false` | `true` | Existing `Auto` router (`1..N`) | Existing queue (`pendingQueue`) |
| `true` | `false` | Gate → **1 Blink call** (`REPLY` \| `CLARIFY` \| `DELEGATE`) | **1 Blink call** (`REPLY` \| `STEER` \| `INTERRUPT`) |
| `true` | `true` | Gate → **1 unified Blink+Auto call** (`REPLY` \| `CLARIFY` \| `DELEGATE <1..N>`) | **1 Blink call** (`REPLY` \| `STEER` \| `INTERRUPT`) |

Warm-cache short-circuit preserved: if `Auto` is active, the warm session is already at top tier, and the deterministic gate marks the input as System 2 work (e.g., warm continuation or code edit), **0 fast calls** are made.

---

## 4. Trigger Flow & Two-Level Gate

```text
User Input (Host.Submit)
   │
   ├── System 2 BUSY (foregroundBusy == true)
   │      ├── Side slash command (/btw, /recap) ──▶ existing handler
   │      ├── Other slash command (/...)        ──▶ enqueue (unchanged)
   │      └── Natural language (when blink.enabled)
   │             └──▶ Blink.DecideBusy(snapshot, input)
   │                    ├── REPLY     ──▶ stream ⚡ blink Annotation (S2 uninterrupted)
   │                    ├── STEER     ──▶ enqueue to pendingQueue (drainMidTurnQueue) + brief ⚡ ack
   │                    └── INTERRUPT ──▶ Cancel S2 + dispatch new turn
   │
   └── System 2 IDLE (foregroundBusy == false)
          └── Level 0: 0ms Deterministic Gate
                 ├── Bypass Blink direct-reply (force System 2):
                 │     • slash commands / @peer
                 │     • image attachments or @file references
                 │     • multi-line code / diff / stack-trace paste
                 │     • warm-cache short continuation ("ok", "continue", "yes", "继续", "改吧", "1")
                 │     • clear repo-action requests (edit/fix/refactor/run/test/commit)
                 │     └──▶ if Auto active: existing Auto route; else: pinned S2 directly
                 │
                 └── Eligible for Blink (when blink.enabled)
                        └──▶ Blink.DecideIdle(snapshot, autoCandidates, input)
                               ├── REPLY             ──▶ stream ⚡ blink Annotation (S2 untouched)
                               ├── CLARIFY           ──▶ stream concise ⚡ question (prevents S2 blind run)
                               └── DELEGATE [choice] ──▶ launch S2 immediately (applying chosen Auto candidate)
```

---

## 5. Action Space & Low-Latency Wire Protocol

To minimize TTFT and support live streaming of `REPLY` / `CLARIFY` without waiting for a full JSON object, the text backend uses a **line-1 directive protocol**:

- Line 1 (directive — ~3–6 tokens, finishes in ~150–250ms):
  - `REPLY`
  - `CLARIFY`
  - `STEER`
  - `INTERRUPT`
  - `DELEGATE <choice_1_based> <1-3 word reason>` (when Auto pool is present, `<choice>` selects candidate `1..N`; when pinned, `<choice>` is omitted)
- Line 2+ (body — streamed immediately to UI for `REPLY` and `CLARIFY`; omitted or short ack for `STEER` / `INTERRUPT` / `DELEGATE`).

**Safety & fallback rules**:
- If Line 1 is malformed, empty, times out (e.g. idle timeout 5s, busy timeout 6s), or the fast model fails:
  - **Idle**: fail safe to `DELEGATE` (existing Auto fallback or pinned System 2).
  - **Busy**: fail safe to `STEER` (enqueue into `pendingQueue`, matching current behavior).
- `DELEGATE` with an out-of-range choice falls back to the standard `Auto` walk order / warm sticky candidate.

---

## 6. Context Snapshot, Continuity & Observability

### Bounded Snapshot (≤ ~2k tokens)
Blink never loads full history or raw source files. `Host` builds a read-only `blink.Snapshot`:
- `Busy bool`, `ActiveTool string`, `ActivePhase string` (streaming / tool / waiting approval)
- `ActiveTasks []TaskSummary` (running bash/subagent tasks)
- `RecentTurns []TurnDigest` (last 2–3 user/assistant turns, head+tail truncated)
- `WarmCache bool`, `WarmPrefixTokens int`, `ActiveModel string`
- `AutoPool []Candidate` (only when `Auto` is active on idle turns, reusing `Router`'s candidate metadata and warm-stickiness hints)

### UI Rendering & Persistence
- When Blink returns `REPLY` or `CLARIFY`:
  - Render the user prompt + a streaming `⚡ blink` `chat.Annotation` card.
  - Persist via `session.AnnotationAddPayload` so `/resume` shows the exchange cleanly, while keeping System 2's LLM message history untouched.
- **Anti-amnesia bridge**: Keep at most the last 2 unconsumed Blink Q&A pairs in session memory. The next time System 2 is actually invoked (`DELEGATE` or normal turn), attach them as a single compact `<system-reminder source="blink">` block at the tail of the submitted turn and clear the buffer. Prefix cache stays intact; System 2 still knows what the user and Blink just discussed.
- **Inspector**: Record every Blink call through `internal/aside` (`Aside — Blink`), showing exact snapshot, directive, latency (TTFT + total), and whether it was accepted or fell back.

---

## 7. Package Architecture & Dependency Compliance

Follows [`docs/operations/dependency-rules.md`](../../docs/operations/dependency-rules.md) (`cmd → app → feature → core → infrastructure`):

| Package | Layer | Responsibility |
| --- | --- | --- |
| `internal/blink` *(new)* | `feature` | `Gate` (0ms rules), `Snapshot`, `Decision`, `Action`, `Backend` interface, `TextBackend` (streaming line-1 parser), prompt builder, anti-amnesia reminder formatter. |
| `internal/setting` | `feature` | Single `SlotBlink = "blink"` fast-model slot + `SlotDesk = "desk"` + `BlinkSettings{Enabled bool}` (`blink.enabled`). |
| `internal/llm` | `feature` | Expose shared Auto-pool candidate expansion & warm-stickiness resolution helper so `internal/blink` and `Router` share one source of truth (no duplicated pricing/sticky logic). |
| `internal/app/tui` | `app` | Wire `/blink` command, status bar `⚡` badge, `Submit()` busy/idle hooks, `Snapshot` assembly, `Annotation` rendering, and `<system-reminder source="blink">` injection. |
| `internal/app/acp` *(later)* | `app` | Reuse `internal/blink` with zero TUI coupling. |

### Pluggable Backend Contract (Voice-Ready from Day 1)

```go
type Backend interface {
    DecideIdle(ctx context.Context, req IdleRequest, onDelta func(string)) (Decision, error)
    DecideBusy(ctx context.Context, req BusyRequest, onDelta func(string)) (Decision, error)
}
```

For full-duplex voice (Phase 3), an optional `LiveSession` extension interface adds bidirectional audio + proactive event push (`NotifyEvent(Event)` so Jarvis can announce test completion, errors, or pending approvals) while emitting the exact same `Decision` values (`REPLY`, `CLARIFY`, `STEER`, `INTERRUPT`, `DELEGATE`).

---

## 8. Phased Roadmap

### Phase 1 — Text `Blink` + Unified `Auto` Routing (MVP)
1. Unify on a single `SlotBlink` (`models.blink`) fast-model slot and add `blink.enabled` in `internal/setting` + update `/models` (presenting `Fast model (System 1)` and `Reasoning models (System 2)` in the Auto tab).
2. Refactor `internal/llm/router_auto.go` candidate expansion & warm-stickiness helpers for reuse without behavior regression when `blink.enabled == false`.
3. Implement `internal/blink`: `Gate`, `Snapshot`, `TextBackend` (streaming directive parser), prompt templates, and table-driven tests.
4. Wire into `internal/app/tui`: `/blink` toggle, busy-turn interception (`REPLY` / `STEER` / `INTERRUPT`), idle-turn unified Blink+Auto dispatch (`REPLY` / `CLARIFY` / `DELEGATE`), `⚡ blink` streaming card, anti-amnesia `<system-reminder>`, and `Aside` recording for `san inspector`.
5. Update `docs/packages/package-map.md`, `docs/operations/dependency-rules.md`, and feature docs (`devtools/layercheck` + full test suite pass).

### Phase 2 — Push-to-Talk Voice Prototype (Implemented)
- **Capability-gated by `models.blink` (`Fast model (System 1)`)**: voice mode activates only when Blink is enabled **and** the selected `models.blink` model supports native audio input (currently Gemini API / Google Vertex AI audio models, verified against model modalities). Choosing a text-only fast model keeps Blink strictly text-only with no voice UI or hidden fallback to another provider.
- **Composer voice UI**: when voice is ready, the composer shows a right-aligned `◎ Ctrl+Y voice` badge; pressing `Ctrl+Y` (or `/voice`) transforms the composer row into an animated `● REC 00:00  Listening…` bar with right-aligned `Enter send · Tab fill · Esc cancel` while preserving any underlying draft (`Esc`/`Ctrl+C` cancels without interrupting System 2). Stopping to send (`Enter`/`Ctrl+Y`) or fill (`Tab`) immediately restores the normal unlocked composer while `✦ Transcribing…` spins in the `Wait` row above the separator.
- **Zero-cgo audio + Gemini native transcription + OS TTS**: captures 16kHz mono PCM WAV via `sox rec` / `ffmpeg` / Linux `arecord` (60s cap), transcribes via `internal/llm/audio.go` using `models.blink`, dispatches through the Blink busy/idle pipeline, and optionally speaks voice-triggered `REPLY`/`CLARIFY` answers via OS-native TTS (`say` / `espeak-ng` / `spd-say`, toggleable via `/blink speak [on|off]`, instant barge-in).

### Phase 3 — Full-Duplex Real-Time Voice Jarvis (`RealtimeBackend`)
- Add `RealtimeSession` (WebSocket bidirectional audio + tool calls) in `genai-io/sdk-go` (Gemini Live API, OpenAI Realtime API, Qwen-Omni Realtime).
- Connect a local audio bridge with hardware acoustic echo cancellation (AEC, e.g., macOS `VoiceProcessingIO`) for true hands-free barge-in.
- Map real-time voice tool calls directly onto `Blink`'s existing `get_status`, `delegate`, `steer`, and `interrupt` actions, plus proactive voice announcements on System 2 turn completion, errors, and human-only permission prompts.
