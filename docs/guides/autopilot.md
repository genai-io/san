# Autopilot

A copilot model keeps routine work moving and hands control back only when
something needs you. Configure it with `/autopilot`, engage it with `shift+tab`
(the amber `⏵⏵ autopilot`), or start a run in one line with [`/goal`](#goal).

## The panel

```
ALWAYS
▸ [✓] Suggest   your next input · Tab to accept

WHILE IT DRIVES · shift+tab to drive
      Mission   the goal it works toward          not set · Enter to write
      System    how it thinks and decides (system prompt)       built-in
      Model     which model makes the calls              same as session
  [✓] Approve   routine tool calls
  [ ] Answer    questions and [y/N] prompts
  [ ] Continue  to the next turn · needs a mission

      Save preset…  reuse this setup in other sessions
      Load preset…  3 saved
```

`Enter` or `Space` edits or toggles a row, `←`/`→` adjusts Continue's limit,
and `Esc` saves and closes. Saving never starts a run.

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
- **Approve** — on by default. Routine project edits and Git work (local
  branches, staging, commits, and ordinary fetches) can proceed without a
  separate prompt. A running mission that explicitly asks to publish to a
  named task branch on an expected remote can authorize a one-branch push.
  The approval is for that call only. Force pushes, remote deletes and updates
  to shared branches aren't routine. When a safer approach still advances the
  task, the judge suggests it instead of asking. Explicit ask and deny rules
  and human-only safety checks still apply.
- **Answer** — answers `AskUserQuestion` and a command's `[y/N]` prompts.
- **Continue** — after each turn of a running mission, sends the next step until
  it is done or the limit (default 20) is reached.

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

Sets the mission running, turns Answer and Continue on with no limit, and starts.
`/goal clear` drops it. Either way the switches rewind to what `/goal` found.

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
      "permission": true,  // Approve
      "question": true,    // Answer
      "bashPrompt": true,  // Answer
      "turnEnd": true      // Continue
    }
  }
}
```

The mission, its state and an inline system prompt are per session and never
written here; presets (`~/.san/autopilot/<name>.json`) carry them across
sessions, without the state.
