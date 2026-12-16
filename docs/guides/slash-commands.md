# Slash Commands

## Overview

Slash commands are typed directly in the TUI input box. They trigger local UI actions or inject structured prompts without sending a regular chat message.

| Command | Function |
|---------|----------|
| `/quota` | Show the current model’s latest subscription quota snapshot (the same reading as the status bar); does not send a model request |
| `/models` | Select model and manage provider connections |
| `/persona` | Switch the active persona (alias: `/identity`) |
| `/clear` | Clear chat history |
| `/tree` | Browse and switch branches in this session (`/tree label <name>` \| `clear` bookmarks the current head) |
| `/fork` | Fork the active branch into a new independent session |
| `/resume` | Resume a previous session (`/resume named` opens named sessions only; press `Tab` to toggle, `Ctrl+D` twice to delete permanently) |
| `/history` | Browse session history and expand tool results |
| `/help` | Show commands grouped by task, then skills, custom commands and keys |
| `/tools` | Enable / disable tools |
| `/skills` | Manage skill states |
| `/agents` | Manage agents |
| `/tasks` | Inspect background tasks, review approvals and stop a task |
| `/context` | Show what is filling the context window; `/context limit <window> <output>` \| `reset` overrides it |
| `/compact` | Compress conversation history |
| `/btw <question>` | Ask a side question, even mid-turn, without adding it to the conversation |
| `/recap` | Recap where this session stands: the goal, now, and the next step |
| `/init` | Create AGENTS.md and config files |
| `/memory` | View or edit instruction files and the repository's Auto Memory; `t` toggles Auto Memory and `d` repoints its directory without moving notes |
| `/reflect` | Configure Auto Memory (Recall, Update, and [index preview options](../concepts/auto-memory.md#index-preview)), Auto Skill, and [Recap](../concepts/aside.md#recap); press Tab to switch tabs |
| `/reflect memory` | Run a one-off [Auto Memory Update](../concepts/auto-memory.md#update) after an eligible completed turn, even when automatic Update is off; does not edit project instructions |
| `/mcp` | Manage MCP servers |
| `/plugin` | Manage plugins |
| `/reload-plugins` | Reload plugins and refresh plugin-backed components |
| `/trust` | Trust the current folder so its own hooks, MCP servers, plugins and allow rules apply without restarting |
| `/think` | Cycle the active model's advertised reasoning efforts; `/think <effort>` selects one directly |
| `/loop` | Schedule recurring or one-shot prompts and manage loop jobs |
| `/flow` | Describe a goal to generate a blueprint for Review; `run <name>` launches a saved blueprint. Inspect, retry and stop through explicit subcommands. |
| `/search` | Select search engine for web search |
| `/settings` | Configure appearance, permissions and other settings |
| `/autopilot` | Configure the autopilot copilot (steers, system prompt, mission) |
| `/goal` | State a goal and let autopilot drive until it's met (`/goal <text>`, `/goal clear`) |
| `/name` | Name this session; in a group also sets your member name (`--role TEXT`) |
| `/group` | Team up with your other sessions and message them |
| `/quit` | Exit the application (`/exit` also works) |

`/reflect memory` replaces `/memory update`; the old command is no longer accepted.

## UI Interactions

- Commands are matched against the registry as the user types; a suggestion dropdown appears. A space after a command opens its subcommands (for example `/flow `, `/plugin `, `/mcp `, `/reflect `, `/memory `, `/loop `). Tab or Enter completes the highlighted path; another space opens the next level. `/flow show ` and `/flow run ` offer saved blueprint names; after `/flow run <name> ` the referenced input keys are offered as `key=` so the value can be typed immediately.
- Selector commands (`/models`, `/skills`, `/search`, etc.) open a scrollable picker overlay.
- `/clear` immediately resets the visible conversation.
- `/history`, or **Ctrl+O when idle**, opens the session transcript in the
  alternate screen, with the most recent tool result expanded. **Left/Right**
  (also `p`/`n` or Shift+Tab/Tab) selects a tool; **Enter** expands or collapses
  that result independently. Up/Down and PgUp/PgDn scroll; Home/End jumps to
  the transcript's ends. **Esc** returns with the prompt draft and cursor
  unchanged. While a turn runs, Ctrl+O keeps its existing inline expansion.
  The viewer includes messages skipped by resume and messages before context
  compaction. Loading is asynchronous, and the view is a snapshot when opened.
  It does not execute tools or print history back into native scrollback.
- `/think` cycles through the active model's advertised efforts and updates the
  status bar indicator. Available values depend on the model and connection:
  OpenAI API models may offer `max`, while a ChatGPT subscription model offers
  `ultra` only if its live Codex catalog lists it. An unsupported value prints
  the values available for the current model. `/think ultra` selects a catalog
  effort; it does not enable Codex Ultra's multi-agent mode.
- `/context` prints a stacked bar and a per-category breakdown into the transcript. The status bar's `X/Y` context figure says how full the window is; `/context` says what filled it. The total is the provider's measured size of the last call — its prompt plus its reply, which the next call sends back. The split across categories is estimated and scaled to that total.
- `/loop` has a dedicated reference page: see [Loop Scheduling Command](./loop.md).

See [Testing slash commands](../operations/command-testing.md#slash-commands) for package tests and interactive checks.

## Custom command templates

Markdown files under `~/.san/commands/` and `.san/commands/` expand positional placeholders before submission (using shell-style quoting, with whitespace fallback when quotes are unclosed):

- `$1`, `$2`, … — positional arguments
- `$@` — parsed arguments joined by spaces
- `$ARGUMENTS` — raw trimmed argument string
- `${1:-default}`, `${@:-default}`, `${ARGUMENTS:-default}` — fallback when missing or empty
- `${@:N}`, `${@:N:L}` — argument slices from 1-based index `N`

Prefix a recognized placeholder with `\` (for example `\$1`, `\$@`) to keep it literal. Unrecognized `$VAR` references are left untouched.
