# Autopilot

A copilot model keeps routine work moving and hands control back only when
something needs you. Configure it with `/autopilot`, engage it with `shift+tab`
(the amber `⏵⏵ autopilot`), or start a run in one line with [`/goal`](#goal).

## The panel

```
ALWAYS
▸ [✓] Suggest   your next input · Tab to accept

WHILE IT DRIVES · shift+tab to drive
      Mission                 the goal it works toward           not set · Enter to write
      System                  how it thinks and decides (system prompt)         built-in
      Model                   which model makes the calls                same as session
  [✓] Review tool calls       within permission rules
  [ ] Shell prompts           reply to running commands
  [ ] Answer agent questions  choose on your behalf
  [ ] Advance mission         needs a mission

      Save preset…            reuse this setup in other sessions
      Load preset…            3 saved
```

`Enter` or `Space` edits or toggles a row. `←`/`→` adjusts the limit on
**Advance mission**. `Esc` saves and closes without starting a run.

**Suggest** is editable in every mode. It offers ghost-text next input after a
turn outside Autopilot. When Autopilot is active, no suggestion request is sent
and the panel says `while you drive`. Mission start and resume offers are
unaffected.

[Recap](../concepts/aside.md#recap) works in every mode. Configure it in
`/reflect`; by default it requires 5 minutes away and 3 completed user turns
since the last recap (or since session start before the first).

While it drives — these act only in Autopilot mode, and are drawn dim outside it:

- **Mission** — the goal every decision leans on.
- **System** — the editable part of the copilot's system prompt. The safety
  rules are fixed and always apply.
- **Model** — optional; pick provider, model, then thinking rung. Stored as
  `vendor/model`, so it keeps its provider when the session model changes.
- **Review tool calls** — on by default. Routine project edits and Git work (local
  branches, staging, commits, and ordinary fetches) can proceed without a
  separate prompt. A running mission that explicitly asks to publish to a
  named task branch on an expected remote can authorize a one-branch push.
  The approval is for that call only. Force pushes, remote deletes and updates
  to shared branches aren't routine. When a safer approach still advances the
  task, the judge suggests it instead of asking. Explicit ask and deny rules
  and human-only safety checks still apply.
- **Shell prompts** — chooses only from explicit yes/no prompts such as `[y/N]`
  for a command already running. San maps the choice to the input. Free-form,
  uncertain, or out-of-scope prompts are skipped; credentials stay human-only.
- **Answer agent questions** — makes one short attempt before opening the modal.
  It selects offered option IDs for routine main-agent questions. Preferences,
  costly choices, unusable replies, and timeouts go to you. Worker questions
  always go to you.
- **Advance mission** — chooses the first step on start, picks up unfinished work
  on resume, and reassesses after a turn ends or fails recoverably. It continues,
  marks the mission done, or pauses for you. The turn limit (default 20) still applies.

The copilot makes decisions, not tool calls. San sends a native output schema by
default unless the resolved model is marked as incompatible. In that case it
asks for JSON in the prompt instead. Both paths validate the reply locally. A
valid reply is not authorization: the main agent still uses the ordinary
permission checks.

## Running a mission

Only a **running** mission is driven, so your own messages are never continued
toward it.

| State | Meaning | Composer |
|---|---|---|
| ready | written, not started | `Start the mission? enter` |
| running | the copilot drives it | — |
| paused | you stepped in, or it handed back | `Resume the mission? enter` |
| done | accomplished; never driven again | — |

Sending your own message pauses a running mission. Editing the mission or
loading a preset makes it ready again. A resumed session brings it back paused.

## /goal

```
/goal add table-driven tests for internal/setting until go test ./... passes
```

Sets the mission running, enables both reply switches and **Advance mission**,
and starts with no turn limit. `/goal clear` drops the mission. The switches
rewind to what `/goal` found when the mission ends or is cleared.

## Configuration

```jsonc
{
  "autoPilot": {
    "model": "anthropic/claude-haiku-4-5", // empty = session model
    "thinkingEffort": "low",               // empty = model default
    "systemPromptFile": "~/prompts/pilot.md",
    "maxContinuations": 20,                // -1 = no limit
    "steers": {
      "suggest": true,     // Suggest
      "permission": true,  // Review tool calls
      "question": true,    // Answer agent questions
      "bashPrompt": true,  // Shell prompts
      "turnEnd": true      // Advance mission
    }
  }
}
```

The mission, its state and an inline system prompt are per session and never
written here; presets (`~/.san/autopilot/<name>.json`) carry them across
sessions, without the state.
