# Auto System 1 + Tap-to-Talk Voice

## Architecture

San pairs a **Fast model (System 1)** (`models.fast`) with a **Reasoning models (System 2)** pool (`settings.auto`) under **`Auto`** mode (`/models → Auto`):

- **`internal/auto`**: 0ms idle bypass gate (`ShouldBypassIdle`), streaming directive protocol (`REPLY`, `CLARIFY`, `DELEGATE`, `STEER`, `INTERRUPT`), unified System 1 → System 2 prompt builder (honoring the editable `Switch rule` / `autoInstruction`), anti-amnesia reminder formatting, and `TextBackend`.
- **`internal/voice`**: Tap-to-Talk microphone capture (`OSRecorder`: `sox rec` / Linux `arecord` / `ffmpeg` with automatic PulseAudio→ALSA fallback and Windows DirectShow, 16kHz mono WAV, 60s cap), `GeminiTranscriber` (strictly gated on `models.fast` audio modality via `internal/llm/audio.go`), and opt-in interruptible OS TTS (`OSSpeaker`: macOS `say` / Linux `espeak-ng` & `spd-say` / Windows PowerShell `System.Speech`, silent by default, opt-in via `/voice speak on`).
- **TUI (`internal/app/tui`)**:
  - `Models` lists only concrete connected providers; `Auto` owns the `[✓]`/`[ ] Use Auto` toggle, `Fast model (System 1)`, `Reasoning models (System 2)`, and inline cursor-editable `Switch rule`.
  - System 1 receives a zero-latency read-only snapshot including recent session files (`fileCache`) and prioritized plan todos (`tracker`), renders replies as native `UserMessage` + `AssistantMessage` turns (displaying `↳ <model> · fast` only on model switch), and shows the active Auto model subtly beside `✦ On it` / `✦ Thinking`.
  - Voice mode is opt-in via `/voice` (`/voice on` / `/voice off`, persisted to `voice.enabled`, default `false`). When enabled in Auto mode with an audio-capable Fast model, the Composer displays `◎ Space voice` on empty input and shifts to `◎ Ctrl+Y voice` while a draft is present; tapping `Space` (on empty input) or pressing `Ctrl+Y` (anytime) starts recording (`Space/Enter send · Tab fill · Esc cancel`), and stopping immediately restores the unlocked Composer while `✦ Transcribing…` spins in the `Wait` row above the separator. Sending (`Space`/`Enter`/`Ctrl+Y`) uses single-hop multimodal audio (`internal/auto/audio.go` → `llm.CompleteAudioPromptWithTarget`) to transcribe and decide in one Gemini round-trip, falling back to pure transcription if needed.
