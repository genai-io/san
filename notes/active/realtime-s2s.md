# Phase 3: Full-Duplex Native Speech-to-Speech (Gemini Live First)

## Goal

Evolve `/voice` from half-duplex Tap-to-Talk into an opt-in, continuous
**full-duplex native speech-to-speech (S2S)** session with sub-second spoken
replies, instant barge-in, and seamless System 1 ↔ System 2 collaboration—while
keeping San free of CGO audio dependencies and preserving Tap-to-Talk as the
default mode.

## Repository Boundary

Per `AGENTS.md`, transport and wire protocols live in `genai-io/sdk-go`; product
audio I/O, routing policy, and UI live in `genai-io/san`:

```text
Mic (16kHz PCM) ──► voice.EchoGuardedInput   ──► auto.RealtimeBridge ──► sdk-go pkg/realtime (Gemini Live WS)
Speaker (24kHz) ◄── voice.OutputStream  ◄──  (Flush on barge-in) ◄── Audio / Transcript / ToolCall events
                                                          │
                                                          ▼ (delegate / steer / interrupt / get_live_snapshot)
                                                  System 2 (Reasoning Agent & san desk)
```

### 1. `genai-io/sdk-go` (`pkg/realtime` — shipped in `sdk-go#135`)

- **Driver #1: Google Gemini Live API (`BidiGenerateContent`)**
  - Endpoints: Gemini API WebSocket (`v1beta.GenerativeService.BidiGenerateContent`
    with `x-goog-api-key`) and Vertex AI `BidiGenerateContent` (OAuth2 bearer).
  - Setup message: `model`, `generationConfig.responseModalities: ["AUDIO"]`,
    `systemInstruction`, `tools[].functionDeclarations`, `inputAudioTranscription: {}`,
    `outputAudioTranscription: {}`.
  - Audio uplink: `realtimeInput.audio` (`audio/pcm;rate=16000`, base64 40ms frames).
  - Server events normalized into `realtime.Event`:
    - `serverContent.interrupted == true` → `EventInterrupted` (immediate local flush)
    - `serverContent.inputTranscription.text` → `EventUserTranscript`
    - `serverContent.outputTranscription.text` → `EventAssistantText`
    - `serverContent.modelTurn.parts[].inlineData` (24kHz PCM) → `EventAssistantAudio`
    - `toolCall.functionCalls[]` → `EventToolCall` → `toolResponse.functionResponses[]`
    - `serverContent.turnComplete == true` → `EventTurnComplete`
- **Driver #2 (follow-up):** OpenAI Realtime / Alibaba Qwen-Omni-Realtime (shared
  OpenAI Realtime JSON WebSocket envelope).

### 2. `genai-io/san` (implemented in this PR)

- **`internal/voice/duplex.go`**: Zero-CGO continuous PCM input (`OSDuplexAudio`:
  `ffmpeg` / `sox` / `arecord` raw `s16le` pipe via `os.Pipe`, 16kHz mono, 40ms /
  1280B frames with live `PCM16Level` metering) and streaming PCM playback
  (`ffplay` / `sox play` / `aplay` raw `s16le` pipe, 24kHz mono) with lock-free
  barge-in `Flush()` and automatic restart on broken pipe.
  - **Echo guard (`EchoGuardedInput`)**: defaults to `EchoGuardDucking` (zeroes
    uplink mic frames in-place while speaker playback is active + 250ms tail
    holdoff) so laptop speakers never trigger self-barge-in; switchable live via
    `/voice live headphones` for simultaneous full-duplex with headphones.
- **`internal/auto/realtime.go`**: Consumer-side `RealtimeSession` contract,
  canonical 4 System 1 ↔ System 2 tool declarations (`delegate_task`, `steer_task`,
  `interrupt_task`, `get_live_snapshot`), `BuildRealtimeSystemPrompt`, and
  `RealtimeBridge` managing concurrent uplink/downlink loops, serialized outbound
  session writes, barge-in flush, proactive `InjectSystemUpdate` frames, and idle
  auto-disconnect (`5m` default).
- **`internal/llm/realtime.go`**: Resolves Gemini API (`GOOGLE_API_KEY` / `GEMINI_API_KEY`) or Vertex AI (`GOOGLE_CLOUD_PROJECT` + ADC) credentials, honors `SAN_VOICE_LIVE_MODEL` / `SAN_VOICE_LIVE_VOICE`, and opens `sdk-go` `pkg/realtime` sessions.
- **`internal/app/tui/host_voice_realtime.go`, `host_voice.go`, `chat/status_bar.go`**: `/voice live`
  command (`on|off|ducking|headphones`), `sdkRealtimeAdapter`, `● LIVE` / `○ LIVE…`
  status bar badge, async device/session startup with generation & session-owner
  fencing, speaking-gated keypress barge-in, proactive brief forwarding into live
  sessions, and safe System 2 tool dispatch (bypassing slash-command execution on
  model-generated arguments).

## Safety & Cost Guardrails

- **Opt-in only**: Tap-to-Talk stays the default; Live mode requires explicit opt-in
  via `/voice live on` and surfaces a dedicated `● LIVE` status bar badge while active.
- **No silent approvals**: Realtime voice never auto-approves dangerous tool or
  Desk permissions; approvals remain explicit docked prompts.
- **Idle timeout**: `RealtimeBridge` auto-closes after `DefaultRealtimeIdleTimeout`
  (5 minutes of inactivity) so unattended sessions never burn realtime WebSocket
  minutes.
- **Untrusted data boundary**: `get_live_snapshot` and `InjectSystemUpdate` preserve
  System 1's untrusted-data framing for worker reports and Desk alerts, and
  model-generated tool instructions never execute local slash commands.
