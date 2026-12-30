# Rendering: Component Tree → Terminal

> 中文版本：[`rendering.zh.md`](rendering.zh.md)

Companion to [`data-flow.md`](data-flow.md). Data flow covers how input and
background events become state; this doc covers how `tui-go` turns persistent
components into terminal frames.

## Mental model: container layout + cached `tui.Node` leaves + line-diff rendering

San's interactive shell runs on [`github.com/genai-io/tui-go`](https://github.com/genai-io/tui-go) —
a lightweight, line-based differential terminal UI engine designed for streaming
AI agent CLIs — in two selectable screen modes (`--tui-mode fullscreen|inline`):

- **Fullscreen (default)** — renders in the alternate screen with native mouse
  scroll, copy selection, in-page search, and smooth scrolling; on exit,
  `ExitDumpTranscript` writes the rendered conversation transcript cleanly back
  onto the primary terminal buffer so history stays in terminal scrollback.
- **Inline (`--tui-mode inline`)** — renders directly in the primary terminal
  without entering the alternate screen, sharing the exact same `View` tree.

In both modes, every UI element implements `tui.Component` (`Render(ctx, width) []string`),
organized into two clean layers:

- **Containers on top** (`Box`, `Stack`, `ScrollView`, `List`) handle layout,
  sizing constraints, conditional visibility, scrolling, and viewport
  virtualization.
- **Stateful leaf components underneath** embed `tui.Node`, calling `Changed()`
  (or `Invalidate()`) on state mutations to mark themselves dirty and notify any
  parent `tui.List` in `O(1)`. Unchanged leaves hit `Node.Cache(ctx, width, build)`
  keyed on `(width, theme.Version)` instead of rebuilding output.

When a frame renders, `tui.App` compares `nextScreen` against `prevScreen`
row-by-row, skips unchanged rows completely, and flushes only differing rows
(`ESC[<row>;1H` + `ESC[2K` + line) inside a single DEC 2026 synchronized output
envelope (`\x1b[?2026h ... \x1b[?2026l`). If a node's height changes and shifts
neighboring lines, only the shifted terminal rows repaint while unchanged nodes
stay cached in memory.

### Declarative view (`internal/app/tui/view.go`)

`tui-go` v0.6 composes layouts from four unified containers (`Box`, `Stack`,
`ScrollView`, and `List`) with chainable sizing, scrolling, and visibility
modifiers:

```
Root (tui.VStack)
 ├── Transcript (tui.ScrollView).PinBottom().Primary().Fill()
 │     └── Document (tui.List — virtualized O(viewport))
 │           ├── chat.Welcome
 │           ├── chat.UserMessage
 │           ├── chat.AssistantMessage (thinking + widget.Markdown)
 │           ├── chat.ToolCall         (expand/collapse in place)
 │           ├── chat.Annotation       (memory / recap / system)
 │           ├── chat.BtwCard
 │           └── chat.ContextUsageView
 └── Dock (tui.VStack).Min(1)
       ├── tui.Box(chat.QueuePreview).WhenSize(...)         (queued prompts & !Prompt.Active)
       ├── tui.Box(chat.Tracker).WhenSize(...)              (active tasks & height >= 16)
       ├── tui.Box(chat.Suggestions).WhenSize(...)          (/ and @ completions)
       ├── tui.Box(chat.WaitIndicator).WhenSize(...)        (breathing spinner / retry / update)
       ├── tui.Box(chat.Separator).Fixed(1)
       ├── Prompt (*tui.BoxView).When(Active)           (docked Approval / Question / Secret)
       ├── tui.Box(chat.Composer).Min(1).Max(8).When(...)   (!Prompt.Active)
       ├── tui.Box(chat.Separator).Fixed(1)
       ├── tui.Box(chat.StatusBar).Min(1)                   (model, effort, usage, quota, mode)
       └── tui.Box(chat.GitBar).WhenSize(...)               (enabled & height >= 10)
```

Centered panels (`/models`, `/resume`, `/settings`, `/reflect`, `/tasks`,
`/memory`, `/tree`, `/mcp`, `/plugin`, `/skills`, `/agents`, `/persona`,
`/autopilot`) render inside `tui.Box(...).Border(tui.BorderRounded).Pad(...)`
(`internal/app/tui/overlay/panel.go`) and mount above `Root` via
`engine.ShowOverlay(...)`. Docked human-in-the-loop prompts
(`overlay.Approval`, `overlay.Question`, `overlay.Secret`) mount inside
`View.Prompt` (`*tui.BoxView`) so the live transcript and `chat.Tracker`
remain visible above them.

## Virtualization, caching, resize, and live theme switching

- **Virtualized `tui.List`, compaction boundaries & bounded transcript window**:
  `View.Document` slices only rows intersecting the visible viewport, keeping
  streaming O(log N + viewport) per frame. Compaction renders as a collapsible
  horizontal chapter divider (`chat.CompactBoundary`, expandable via click or
  `Ctrl+O` to inspect the cleaned summary): manual `/compact` clears
  pre-compaction UI nodes cleanly, while auto-compaction keeps a short recent
  tail for visual continuity. In `ModeFullscreen`, a hysteresis window also
  trims oldest settled nodes in batches (preserving active nodes, scroll offset,
  and active selection/search) while `ModeInline` avoids mid-turn scrollback
  wipes. Full history always stays persisted in the session log; `/resume` and
  Desk member pages replay only the tail window using stored tool-result
  previews instead of loading offloaded disk blobs back into memory.
- **Settled Markdown cache release**: Streaming `AssistantMessage` and `SideNote`
  nodes keep block-level Markdown caches warm while tokens arrive, then release
  those caches once settled so historical replies retain only their cached output
  rows and rebuild on demand if width or theme changes.
- **Live resize**: When the terminal resizes, `tui-go` passes the new width
  into every visible node. Because `Node.Cache` keys on `(width, theme.Version)`,
  Markdown tables, prose, code blocks, and diffs rewrap cleanly at the new width
  without immutable-scrollback drift.
- **Live theme switching**: `tui-go/theme` (configured via `chat/palette.go`)
  tracks terminal dark/light palette state (including OSC 11 / Mode 2031
  detection). Calling `engine.SetTheme(...)` bumps the theme generation and
  re-renders all visible nodes — including historical messages, syntax-highlighted
  code blocks, and diffs — immediately.
- **In-place expand/collapse (`Ctrl+O`)**: Each `chat.ToolCall` owns its own
  expanded state and cached lines. Toggling expansion invalidates affected tool
  nodes in place with zero scrollback rebuilds.

## Markdown and syntax highlighting

`chat.AssistantMessage` renders assistant text through `tui-go/widget.Markdown`
paired with San's zero-dependency syntax highlighter `chat.HighlightCodeBlock`
(`internal/app/tui/chat/code_highlight.go`):

- Closed Markdown blocks are cached per block by `widget.Markdown`, keeping
  streaming O(1) while only re-parsing the unfinished tail block.
- Literal tabs in fenced code blocks expand to four spaces so terminal tab stops
  never drift against `tui-go`'s column-width accounting.
- Prose wrapping uses Unicode display-width boundaries (CJK-aware) via
  `internal/app/tui/chat/wrap.go` and `github.com/charmbracelet/x/ansi`.
- Inline images render through `chat.Image` (`internal/app/tui/chat/image.go`),
  auto-detecting Kitty / iTerm2 / Sixel support (or respecting `SAN_IMAGE_PROTOCOL`).

## Thinking display

Reasoning blocks are governed by `thinkingDisplay`
([configuration.md](../guides/configuration.md)):

| Value | Streaming & settled rendering |
| --- | --- |
| `full` (default) | Full reasoning body rendered above the answer |
| `collapsed` | Compact `Thought for 3.2 s` summary line (`Thinking…` while streaming) |
| `hidden` | Suppressed completely |

Because every `chat.AssistantMessage` retains its thinking text and timing,
changing `thinkingDisplay` via `/settings` or cycling thinking display updates
existing transcript messages immediately in place.

## Tool calls and results

The `chat.ToolCall` family lives across domain-focused files in
`internal/app/tui/chat/`:

- `tool.go` — `ToolCall` node, lifecycle (`running` / `done` / `error` / `cancelled`), caching, and expand/collapse dispatch.
- `tool_header.go` — status icon, tool label, inline summaries, and elapsed time.
- `tool_shell.go` / `tool_shell_syntax.go` — `$` command blocks with continuous `CommandBg` surface, syntax coloring, rolling `bashPreviewLines` output tail, and exact omission counts (`│ … (28)`).
- `tool_diff.go` — numbered inline diffs for `Edit` and `Write`, red/green semantic backgrounds, `+N`/`-M` summaries, and `new file · +N lines`.
- `tool_agent.go` / `envelope.go` — subagent launch identity, live worker activity, completion receipts, inbound peer/desk envelopes, and `Peer` / `Subagent(continue)` (`Queued` / `Resumed`) compact rows.
- `tool_memory.go` — `✢ Memory` recall/update formatting.
- `tool_generic.go` — structured argument/result fallbacks for `Read`, `Glob`, `Grep`, `WebSearch`, `WebFetch`, `Skill`, and MCP tools.

```
● Read(src/foo.go)                      ← tool name + summary args
  └ 128 lines                          ← collapsed result summary
● Bash (run the tests)
    $ cd web                           ← "$" only on the first command row
      npm test
  │ ✓ src/foo.test.ts (12)             ← rolling bashPreviewLines tail
  │ ✓ src/bar.test.ts (8)
  └ ✓ src/bar.test.ts (8)
```

## Production rendering and interaction contracts

- **Command & diff surfaces**: Command input uses a continuous rectangular
  `CommandBg` surface shared between the transcript and approval preview (two-column
  outer inset, two-column inner padding). Edit and Write diffs share the same
  two-column outer inset aligned with the `  └` connector; numbered `-`/`+` rows
  keep red/green backgrounds and wrap long lines without inventing fake line
  numbers. New files report `└ new file · +29 lines` (`line` for singular, `0 lines`
  for empty); zero/zero edits report `no changes`.
- **Agent identity & receipts**: Agent calls keep one round-prefix identity from
  launch through completion. Foreground completion replaces activity with bounded
  result prose without a redundant `Completed` row. Background launch is a handoff
  acknowledgment (`└ Background`) whose final outcome arrives later as one concise
  completion notice. Compact `Peer` / `Subagent(continue)` receipts show `Queued` or `Resumed`
  inline; expanded view retains original text.
- **Inference waiting indicator**: `chat.WaitIndicator` stays above the composer
  divider (or flush-right on `chat.Tracker`'s `≣ Tasks` header when tasks are
  visible) and never enters the transcript. Routine `✦ On it · 17s` yields to
  visible queued prompts or tasks; after 30 s of real silence it explains
  `Waiting for model`; real retries show `Retrying · attempt N`. Docked
  approval/question prompts suppress the foreground waiting row.
- **Task tracker (`chat.Tracker`)**: Shows at most 8 active rows plus an overflow
  summary, prioritizing in-progress → failed/interrupted → pending → completed
  plan items while preserving original display order. Announced terminal worker
  failures surface as a right-aligned `/tasks · N failed` hint.
- **Approvals (`overlay.Approval`)**: Names operations in reader terms
  (`codegraph · explore (MCP)` rather than `mcp__codegraph__explore`), omits
  routine mode boilerplate, and shows worker mode/cwd only for worker requests.
  Lists **Allow once**, **Allow for session**, **Always allow (project)**, and
  **Deny** below the preview (omitting ineligible grants; worker approvals stay
  `OnceOnly`). Broader grants require confirming their exact scope before
  persisting exact `AllowRules` to `.san/settings.local.json`.
- **Footer (`chat.StatusBar` & `chat.GitBar`)**: Status bar separates model,
  reasoning effort, context usage, subscription quota (Copilot / ChatGPT), and
  transient notices with ` · `, clipping lower-priority segments on narrow
  terminals. `GitBar` renders asynchronously beneath the status bar when enabled.

## File pointers

| Concern | File |
| --- | --- |
| Declarative screen view | [`internal/app/tui/view.go`](../../internal/app/tui/view.go) |
| Theme palettes & dark/light tokens | [`internal/app/tui/chat/palette.go`](../../internal/app/tui/chat/palette.go) |
| Welcome banner, user/assistant messages | [`internal/app/tui/chat/welcome.go`](../../internal/app/tui/chat/welcome.go), [`message.go`](../../internal/app/tui/chat/message.go) |
| Zero-dependency syntax highlighting | [`internal/app/tui/chat/code_highlight.go`](../../internal/app/tui/chat/code_highlight.go) |
| Tool call, shell, diff, memory, agent blocks | [`internal/app/tui/chat/tool.go`](../../internal/app/tui/chat/tool.go), [`tool_shell.go`](../../internal/app/tui/chat/tool_shell.go), [`tool_diff.go`](../../internal/app/tui/chat/tool_diff.go), [`tool_agent.go`](../../internal/app/tui/chat/tool_agent.go) |
| Annotations, recap, `/btw`, `/context` | [`internal/app/tui/chat/annotation.go`](../../internal/app/tui/chat/annotation.go), [`recap.go`](../../internal/app/tui/chat/recap.go), [`btw.go`](../../internal/app/tui/chat/btw.go), [`context_usage.go`](../../internal/app/tui/chat/context_usage.go) |
| Dock: composer, queue, tracker, wait, status, git | [`internal/app/tui/chat/composer.go`](../../internal/app/tui/chat/composer.go), [`queue.go`](../../internal/app/tui/chat/queue.go), [`tracker.go`](../../internal/app/tui/chat/tracker.go), [`wait.go`](../../internal/app/tui/chat/wait.go), [`status_bar.go`](../../internal/app/tui/chat/status_bar.go), [`git_bar.go`](../../internal/app/tui/chat/git_bar.go) |
| Docked prompts & centered overlays | [`internal/app/tui/overlay/`](../../internal/app/tui/overlay/) |
