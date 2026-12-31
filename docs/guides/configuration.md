# Configuration System

## Shell and model catalog

- **Shell:** `SAN_SHELL` (name/path) → Unix `$SHELL` (Bash/zsh) → Bash (Unix) or PowerShell (Windows, `pwsh` first). Invalid overrides fail; unsupported/unavailable preferences warn and fall back. Windows also offers Git Bash via `/tools`.
- **Zsh:** Unix only; uses `-f` and the `Bash` tool/rule name. Complex or native syntax requires review; Autopilot can review it unless a human-only safety check applies.
- **Model catalog:** model lineups, context windows, and prices refresh daily from models.dev. Set `SAN_DISABLE_MODEL_REFRESH=1` to skip refreshes; override values in `~/.san/models.json`. [Source](https://models.dev)

## Credentials

Choose a provider in `/models`. OpenAI and GitHub Copilot also support subscription sign-in there. For headless or CI runs, passing an explicit `<vendor>/<model>` (e.g. `san --model openrouter/<model> -p "..."`) works directly in memory whenever that provider's environment variables are set, without requiring or writing `~/.san/providers.json`.

| Service | Environment variable |
|---|---|
| Anthropic | `ANTHROPIC_API_KEY` |
| OpenAI | `OPENAI_API_KEY` |
| Google | `GOOGLE_API_KEY` |
| DeepSeek | `DEEPSEEK_API_KEY` |
| OpenRouter | `OPENROUTER_API_KEY` |
| Moonshot | `MOONSHOT_API_KEY` |
| Alibaba | `DASHSCOPE_API_KEY` |
| MiniMax | `MINIMAX_API_KEY` |
| Z.ai | `BIGMODEL_API_KEY` |
| SenseNova | `SENSENOVA_API_KEY` |
| Mimo | `MIMO_API_KEY` |
| Volcengine | `VOLCENGINE_API_KEY` |
| Ollama | `OLLAMA_BASE_URL` (default `http://localhost:11434/v1`) |
| Agnes-AI | `AGNESAI_API_KEY` |
| Custom (OpenAI-compatible) | `SAN_CUSTOM_BASE_URL` (optional `SAN_CUSTOM_API_KEY`) |
| Exa search | None (default) |
| Tavily search | `TAVILY_API_KEY` |
| Brave search | `BRAVE_API_KEY` |
| Serper search | `SERPER_API_KEY` |
| Keenable search | None (optional `KEENABLE_API_KEY`) |

Google also supports Vertex AI (`google:vertex`) using Google Application Default
Credentials (ADC), serving both Gemini and Claude partner models over a single
connection. San auto-detects existing ADC and the default GCP project from
`GOOGLE_CLOUD_PROJECT`, `ANTHROPIC_VERTEX_PROJECT_ID`, ADC JSON, or the active
`gcloud` configuration (press `e` in `/models` to override). Region defaults to
`global` (override with `GOOGLE_CLOUD_LOCATION` or `CLOUD_ML_REGION`).
[Claude on Vertex AI](https://cloud.google.com/vertex-ai/generative-ai/docs/partner-models/claude) · [Google setup](https://cloud.google.com/vertex-ai/generative-ai/docs/start/quickstarts/quickstart-multimodal)

## Config files and layout

User configuration lives in `~/.san/`; project configuration in `.san/` overrides
it. Project instructions load from `~/.san/AGENTS.md`, repository-to-working-directory
`AGENTS.md` files (nearest wins), and the root's git-ignored `AGENTS.local.md`.

| File or directory | Purpose | Scope |
|---|---|---|
| `providers.json` | Connections (user), model selection (user / project) | User / project |
| `models.json` | Model windows, prices, and reasoning overrides | User |
| `settings.json` | Permissions, hooks, environment, persona, disabled tools | User / project |
| `skills.json` | Skill states | User / project |
| `personas/` | Prompt, skill, agent, and settings bundles | User / project |
| `skills/` | Skill definitions (`*/SKILL.md`) | User / project |
| `agents/` | Agent definitions (`*.md`) | User / project |
| `commands/` | Custom slash commands | User / project |
| `plugins/` | Installed plugins | User / project |
| `projects/` | Session transcripts and indexes | User |
| `desk/` | [Session Desk](desk.md) state, reports, and per-session message/control queues | User |
| `mcp.json` | Shared MCP server definitions | Project |
| `mcp.local.json` | Personal MCP definitions, git-ignored | Project |
| `plugins-local/` | Local plugins, git-ignored | Project |

## Reflection settings

Use `/reflect` to configure [Auto Memory](../concepts/auto-memory.md#settings-and-inspection),
[Auto Skill](../packages/auto-skill.md#settings), and [Recap](../concepts/aside.md#recap).
Recap settings are under `recap` in `settings.json`.

## Overview

Configuration files remain authoritative. Shared session project identity is separate
from configuration scope: linked Git worktrees share a session namespace, not a forced
settings source. San does not copy merged settings or credentials into a second
editable database authority.
Session overrides and historical request settings are not substitutes for current
permission and workspace-trust checks.

Configuration is loaded from multiple files at different scopes. Higher-priority files override lower-priority ones.

**Load priority** (lowest → highest):

| Priority | File |
|----------|------|
| 1 | `~/.claude/settings.json` (Claude user compat) |
| 2 | `~/.san/settings.json` (San user) |
| 3 | `./.claude/settings.json` (Claude project compat) |
| 4 | `./.san/settings.json` (San project) |
| 5 | `./.claude/settings.local.json` |
| 6 | `./.san/settings.local.json` |
| 7 | CLI arguments / environment variables |
| 8 | `managed-settings.json` (read-only system policy) |

For Git repositories, project `settings.json` files (San and Claude compatibility)
are read from the **current checkout root**, including when launched in a repository
subdirectory. Checked-out branch settings are respected. Non-Git directories use
the exact working directory, without searching ancestors. Relative paths and
symlinks resolve to the same checkout. Project-scope `settings.json` writes use that
same root. No files are copied or synchronized, and a missing project file does not
fall back to the original main checkout. Main-checkout configuration availability
does not block a valid linked worktree; session identity requires only its valid
Git metadata.

Local settings are read from the target working directory. For linked Git
worktrees, the loader also reads the main checkout's corresponding
`.claude/settings.local.json` and `.san/settings.local.json`, in that order,
after the worktree-local settings files, preserving existing precedence. Existing
local permission-grant and memory-directory writes also retain this main-checkout
`LocalDir` behavior; shared project identity does not introduce or remove that
compatibility policy. Nonstandard metadata that cannot identify a conventional
main checkout conservatively uses the current checkout for this helper.
Existing trust filtering (including eligibility of untracked local files) still
applies. Existing trust policy covers a repository and its worktrees; project
registration itself does not grant trust or restore historical authorizations.

### Model selection

- `Enter` saves to `<project>/.san/providers.json`, or seeds
  `~/.san/providers.json` if no user default exists.
- `Ctrl+G` sets the highlighted model as the user default, keeping project
  overrides unchanged. Project scope is the checkout, or the cwd outside Git.
- The `/models` card has three tabs (`Tab` / `Shift+Tab` switches between
  **Models**, **Auto**, and **Roles**):
  - **Models:** opens on the active **Main** selection. When at least one
    provider is connected, **Auto · Virtual Provider** appears at the top
    showing the configured Auto pool (`●` when active, `○` when inactive);
    press `Enter` to activate Auto for Main (or edit the pool when already
    active) and `Ctrl+E` to jump to the **Auto** tab. Switching Main between
    Auto and a fixed model does not alter `subagent` or other roles.
    Physical models below show their reasoning level (`←` / `→` step and save
    per model, the same preference `Ctrl+T` changes). Focus a connected provider
    header to fold/unfold its models (`←` / `→` / `Space`), refresh
    (`Enter` / `Ctrl+R`), edit credentials (`Ctrl+E`), or disconnect
    (`Ctrl+D`), or expand **+ Connect provider** at the bottom to add another
    provider or auth method.
  - **Auto:** searchable split view showing collapsible providers on the left
    and your pinned **Selected** pool summary on the right — type to filter,
    `Space` / `Enter` to toggle models, `←` / `→` / `Space` on provider headers
    to fold, and `→` + `Enter` on checked reasoning models to toggle allowed
    thinking levels (`low`, `medium`, `high`, …).
  - **Roles:** split view with roles on the left (`subagent`, `compaction`,
    `branchSummary`, `btw`, `suggest`, `reflect` + sub-roles, `autopilot` +
    sub-roles; plus `hook` if set in `settings.json`) and a live effective
    resolution detail pane on the right (`Enter` to pick, `a` to quick-toggle
    Auto, `←` / `→` to step effort, `s` to toggle `strict`, `Backspace` to
    reset to inherit). For example, Main can stay pinned to a specific model
    while `subagent` uses `auto` and `compaction` / `reflect` use a lightweight
    model.
- Multiple auth methods for the same provider (for example `openai:api_key` and
  `openai:subscription`, or `google:api_key` and `google:vertex`) can stay
  connected at once and appear under separate headers in `/models`.
- Startup prefers `--model`, then `models.main`, then the project model, then
  the user default. Connections and credentials remain user-wide.
- Repository-supplied overrides require workspace trust; untracked personal
  overrides do not.

### Per-role `models` assignment

Every AI call site can be assigned its own provider, auth method, model,
thinking effort, and strict fallback policy under `"models"` in `settings.json`
(or interactively in `/models` → **Roles**).

Model references accept:
- `provider:auth/model` (canonical multi-auth form, e.g. `google:vertex/claude-sonnet-4-6`, `openai:subscription/gpt-5`)
- `provider/model` (shorthand, e.g. `anthropic/claude-haiku-4-5`, `ollama/qwen3:32b`; when multiple auth methods are connected for the same provider, flat-rate subscriptions such as `subscription` and `coding` take precedence over metered `api_key` unless `:api_key` is written explicitly)
- `model` (inherits the active session's provider/auth)
- `"inherit"` (explicitly resets a sub-role to inherit the active session model)

Each role accepts either a string shorthand or an object `{ "model", "effort", "strict" }`.
By default, if an assigned provider is disconnected, San falls back to the active
session model; set `"strict": true` to fail closed instead.

Supported roles (sub-roles inherit their parent category, then the session model):
- `main`
- `subagent`
- `autopilot` (`autopilot.judge`, `autopilot.steer`)
- `compaction`
- `reflect` (`reflect.recall`, `reflect.memory`, `reflect.skill`, `reflect.recap`)
- `branchSummary`, `btw`, `suggest`, `hook`
- `image` — dedicated image generation & editing model for `GenerateImage` (does not inherit `main`; configurable in `/models` → **Roles** → **Image**, or auto-selected from connected OpenAI / Google Gemini / Vertex / OpenRouter / custom `imageModels`)

Custom image-generation endpoints can be declared under `"imageModels"` in
`settings.json` (keyed by alias and referenced from `models.image` or per-call
`model` overrides):

```json
{
  "models": {
    "image": "local-flux"
  },
  "imageModels": {
    "local-flux": {
      "api": "openai-images",
      "baseURL": "http://localhost:8188/v1",
      "model": "flux.2-pro",
      "apiKeyEnv": "LOCAL_FLUX_KEY"
    }
  }
}
```

Supported `"api"` values: `openai-images`, `google-genai`, `google-vertex`
(optional `"project"` / `"region"`, falling back to GCP env/ADC),
`openrouter-images`, and `openrouter-chat-images`.

CLI `--model` accepts the same `provider:auth/model` reference syntax (or
`auto`) across `san`, `san -p`, `san agent run`, and `san acp`.

### Auto pool (`auto`)

Configure one shared **Auto pool** under `"auto"` in `settings.json` (or edit
it interactively in `/models` → **Auto**) and assign `"auto"` to any role (such
as `"models": { "main": "auto", "subagent": "auto" }`) or `--model auto`:

- **Compact pool schema:** Each entry in `"auto"` is either a model ref string
  (`"google:vertex/gemini-2.5-flash"`) or `{ "model", "efforts", "note" }` to
  constrain thinking levels and optionally provide a short routing hint (for
  example `{ "model": "google:vertex/gemini-4-neon", "efforts": ["medium", "high"], "note": "everyday coding" }`).
  When all pool models have known pricing in the same currency (or share one
  model with multiple efforts), San orders candidates by base price and effort;
  otherwise it preserves your pool order without guessing model strength and
  surfaces any `note` (or cached model description) to the router. Disconnected,
  text-only (on multimodal turns), and context-overflowing candidates are
  skipped automatically. Keeping 3–4 clear tiers (a light model for simple
  tasks, a primary coding model at `medium`/`high`, and a flagship at `high`)
  generally routes more reliably than enabling every effort on every model.
- **Router classification & policy:** Auto routes each cold or non-top-tier turn
  via `models.fast` using the effective policy (`.san/autoInstruction.md` >
  `~/.san/autoInstruction.md` > `autoInstruction` > built-in default), along
  with compact session signals (approximate context size, turn count, image
  attachments, and recent errors/tool failures). By default, simple tasks use a
  lighter model, substantive engineering work favors a capable model with
  moderate-to-high effort to avoid rework, and top-tier models or maximum effort
  are reserved for genuinely complex work.
- **Cache-aware stickiness for Main:** For the main conversation, San pins one
  physical model across an entire turn (including all tool continuations).
  Across turns, while the KV cache is warm (`elapsed < 270s` and
  `prefixTokens >= 4096`), San refuses to downgrade to a cheaper model or lower
  effort — avoiding prompt cache invalidation — while guiding the router to
  prefer raising thinking effort on the active model before switching models,
  and re-evaluating freely at cold boundaries (new session, post-`/compact`, or
  cache expiry).
- **Per-task routing for Subagents:** When `models.subagent` is `"auto"` and
  your `"auto"` pool has connected models, each spawned subagent starts with a
  fresh context and routes independently without disturbing the main
  conversation's cache. The main conversation also receives a compact
  `subagent-models` reminder listing your whitelisted pool models and allowed
  thinking efforts, and the `Agent` tool exposes optional `model` and `effort`
  arguments strictly restricted to that whitelist (omitting them lets San pick
  automatically from the task prompt). When `models.subagent` is not `"auto"`,
  neither the reminder nor the `Agent` tool model arguments are exposed.
- **Status bar & transcript visibility:** When Auto is active, the status bar
  shows `◈ auto` before the first turn routes and `◈ <physical-model> (<effort>)`
  afterward (appending `· cached 18k` or `· fallback` when relevant and dropping
  it first on narrow terminals). While the router classifies a turn, the user
  message renders immediately with a `Routing…` indicator (cancellable via
  `Esc`). Whenever Auto picks or escalates to a different model or thinking
  level, San attaches a compact `↳` annotation directly beneath the user prompt
  (`↳  Gemini 4 Helium · fast` / `↳  ↑ Gemini 4 Neon (high) · complex`), staying
  silent on warm cached turns. Subagent activity lines likewise show
  `Model: auto → <model> (<effort>)`.

**settings.json schema:**

```json
{
  "permissions": {
    "allow": ["Read(**)", "Bash(go test:*)"],
    "deny":  ["Bash(rm -rf*)"],
    "ask":   ["Write(**)"]
  },
  "models": {
    "main": "auto",
    "subagent": "auto",
    "compaction": "google:vertex/gemini-2.5-flash",
    "reflect": "google:vertex/gemini-2.5-flash",
    "reflect.memory": "inherit"
  },
  "auto": [
    "google:vertex/gemini-2.5-flash",
    { "model": "google:vertex/gemini-4-neon", "efforts": ["low", "high"] },
    { "model": "openai:subscription/gpt-5.4", "efforts": ["medium", "high"] }
  ],
  "hooks": { "PreToolUse": [...] },
  "env": { "MY_VAR": "value" },
  "enabledPlugins": { "my-plugin": true },
  "disabledTools": { "WebSearch": true, "Cron": false },
  "theme": "dark",
  "contextBar": true,
  "gitBar": true,
  "thinkingDisplay": "collapsed",
  "bashPreviewLines": 3,
  "agentPreviewLines": 3
}
```

### `gitBar`

Optional plain-text Git row beneath the normal status line; defaults to `false`.
Set it in `/settings` → Appearance → STATUS BAR → Git information: Left / Right
previews Off / On; Enter saves to `~/.san/settings.json`. Project/local settings
can override this preference.

```text
  main · +2 ~3 ?1 · ↑1 ↓2 · github.com/owner/repo
```

- `+N`: staged paths; `~N`: unstaged modified paths; `?N`: untracked files;
  `!N`: conflicts. `↑N` / `↓N`: commits ahead / behind locally known tracking refs.
- Zero counts, `clean`, the `git` prefix and extra colors are omitted. Detached
  HEAD shows a short commit; narrow rows prioritize branch/status over repository.
- Repository labels prefer the tracking remote, then `origin`, then another
  remote; without remotes, the root name. Credentials, query/fragment data and
  local parent paths are omitted.

Reads are asynchronous (two-second timeout, three-second delay between polls),
local-only and never fetch. Workspace changes clear the snapshot and reread;
disabling cancels polling. The row hides outside a repository, without Git, or
on read failure.

### `bashPreviewLines`

How many of a shell command's last output lines its row shows while it runs
(default `3`, at most `20`; `0` shows only the line count), cut at the
terminal width. Once it finishes, a successful command keeps an output that
fits in these lines and folds a longer one to its line count, since the model
reports what it found; a failed one keeps its last 20 lines, wrapped, whatever
this is set to. Ctrl-O shows every full output. Also set in `/settings` → Appearance → Shell output.

### `agentPreviewLines`

How many lines an Agent row previews (default `3`, clamped to `0`–`20`).
Running agents show their latest activity; finished agents preview the tail of
their result, with an omission row above longer output. Elapsed time follows the
Agent title. `0` hides the preview; expanded views still show the full content.
This preference is independent of `bashPreviewLines` and does not change the
compact background tracker. Set it in `/settings` → Appearance → AGENT OUTPUT →
Agent preview; Left / Right adjusts the count and Enter saves to
`~/.san/settings.json`. Changes affect subsequent rendering, not already-committed
native scrollback.

### `thinkingDisplay`

How the model's reasoning is drawn. Display only — it does not change what the
provider is asked to reason about (that is thinking effort, `/think`).

| Value | Live tail | Scrollback |
| --- | --- | --- |
| `full` (default) | the reasoning body | the reasoning body |
| `collapsed` | a `Thinking…` indicator | one `Thought for 3.2 s` line |
| `hidden` | nothing | nothing |

The collapsed duration uses seconds with a space before `s`: short durations
round to tenths (`0.3 s`), then switch to whole seconds at `10 s` (`12 s`).
An unmeasured duration displays just `Thought`.

An unset or unrecognized value resolves to `full`, so the preference is opt-in:
nothing about an existing transcript changes until you ask for it. Set
`collapsed` when a reasoning model's thinking buries the operations and the
answer you actually wanted.

Reasoning that is suppressed is never drawn in the transcript: the active
setting controls both live streaming turns and settled assistant messages, and
toggling it in `/settings` re-renders existing transcript messages immediately.

Set it from `/settings` → Appearance → THINKING, or directly in
`~/.san/settings.json`.

## UI Interactions

- **`/tools` (`Tools` | `Policy`)**: manages per-tool `direct` / `deferred` / `off` states (`disabledTools` / `deferredTools`) on the `Tools` tab and unified loading/execution policy (`mcp.{toolLoading, autoDeferTools, autoDeferPercent}`, `ToolSearch` proxy/promote, and `ToolScript` Code Mode) on the `Policy` tab. Factory defaults live in `internal/setting/tool_defaults.go` (e.g. `Cron` and `ToolScript` ship off; `WebFetch`, `WebSearch`, `Peer`, `GenerateImage` ship deferred unless `mcp.toolLoading` is `"direct"`). See [Tool loading, ToolScript, and MCP](../features/tool-loading-and-mcp.md).
- **`/mcp` (`Servers` | `Add`)**: manages MCP server connections (search, connect/reconnect, disconnect, remove, and interactive server creation into `project` / `local` / `user` `mcp.json`). Project `.san/mcp.json` files require `/trust`.
- **Env vars**: injected into the Bash tool's environment automatically.
- **Theme**: applied at startup; no restart needed when changed via `/models` or similar commands.

## Automated Tests

```bash
go test ./internal/setting/... -v
```

Covered:

```
# Permission & rule matching
TestMatchRule                               — rule pattern matching (11 sub-tests)
TestBuildRule                               — rule building (5 sub-tests)
TestCheckPermission                         — permission checks (13+ sub-tests)
TestCheckPermissionWithReason               — permission with reason tracking
TestDenialTracking                          — denial fallback mechanism

# Config loading & merging
TestLoaderLoad                              — config file loading
TestConfig_LocalOverridesProject            — local.json overrides project
TestConfig_LocalOverridesProject_MergesNotReplaces — additive merge
TestConfig_UserLevelOverriddenByProject     — project overrides user

# Environment & tools
TestConfig_Env_InjectedIntoBashEnvironment  — env vars available in Bash
TestConfig_DisabledTools_HiddenFromModel    — disabled tools hidden from LLM

# Security
TestIsDestructiveCommand                    — dangerous command detection (13 sub-tests)
TestIsSensitivePath                         — sensitive path detection (13 sub-tests)
TestSensitivePathsRequireConfirmation       — sensitive paths need confirm
TestCheckBashSecurity                       — bash security checks (13 sub-tests)
TestBashSecurityRequiresConfirmation        — bash security needs confirm
TestDenyRulesPriorityOverSession            — deny rules override session
TestDestructiveCommandsRequireConfirmation  — destructive commands need confirm
TestWorkingDirectoryConstraint              — edits outside project root blocked

# Permission modes
TestBypassPermissionsMode                   — bypass permissions mode
TestDontAskMode                             — DontAsk mode
TestDenyRuleBlocksBypass                    — deny rules block bypass
TestSafeToolAllowlist                       — safe tool whitelist
TestPassthroughBehavior                     — passthrough behavior
TestCanApproveByHook                        — hook approval eligibility
TestOperationModeNext                       — operation mode cycling

# Suggestions
TestGenerateSuggestions_Bash                — bash rule suggestions
TestGenerateSuggestions_File                — file rule suggestions
TestGenerateSuggestions_Skill               — skill rule suggestions
TestSuggestBashRules_MaxLimit               — suggestion max limit
TestSuggestBashRules_DangerousFiltered      — dangerous rules filtered
TestSuggestBashRules_Dedup                  — deduplicated suggestions

# Path handling
TestIsInWorkingDirectory                    — working directory check
TestNormalizeMacOSPath                      — macOS path normalization
TestIsSubpath                               — subpath detection

# Bash AST
TestParseBashAST                            — bash command parsing
TestExtractCommandsAST                      — command extraction
TestExtractCommandsAST_Pipe                 — pipe command extraction
TestExtractCommandsAST_Redirect             — redirect extraction
TestExtractCommandsAST_PathStripping        — path stripping
TestCheckASTSecurity                        — AST security checks
TestCheckASTSecurity_ExcessiveCommands      — excessive command blocking
```

Cases to add:

```go
func TestConfig_ManagedSettings_ReadOnly(t *testing.T) {
    // managed-settings.json values must not be overridden by user settings
}

func TestConfig_CLIArgs_OverrideAll(t *testing.T) {
    // CLI arguments must override all file-based settings
}

func TestConfig_AllEightPriorities(t *testing.T) {
    // All 8 priority levels loaded simultaneously with correct precedence
}

func TestConfig_MalformedJSON_Error(t *testing.T) {
    // Malformed JSON in settings must produce a descriptive error
}

func TestConfig_Theme_AppliedAtStartup(t *testing.T) {
    // Theme setting must be applied when the TUI starts
}

func TestConfig_EnabledPlugins_ActivatesPlugin(t *testing.T) {
    // enabledPlugins: true must activate the plugin's components
}

```

## Interactive Tests (tmux)

```bash
mkdir -p /tmp/cfg_test/.san

# User-level env var (backup existing)
cp ~/.san/settings.json ~/.san/settings.json.bak 2>/dev/null || true
cat > ~/.san/settings.json << 'EOF'
{"env": {"SCOPE": "user"}}
EOF

# Project-level overrides it + disables a tool
cat > /tmp/cfg_test/.san/settings.json << 'EOF'
{"env": {"SCOPE": "project"}, "disabledTools": {"WebSearch": true}}
EOF

tmux new-session -d -s t_cfg -x 220 -y 60
tmux send-keys -t t_cfg 'cd /tmp/cfg_test && san' Enter
sleep 2

# Test 1: Verify env override (project wins over user)
tmux send-keys -t t_cfg 'run: echo $SCOPE' Enter
sleep 5
tmux capture-pane -t t_cfg -p
# Expected: output is "project" (project config wins)

# Test 2: Verify disabled tool
tmux send-keys -t t_cfg '/tools' Enter
sleep 2
tmux capture-pane -t t_cfg -p
# Expected: WebSearch shown as disabled

# Test 3: Local settings override project
tmux send-keys -t t_cfg C-c
cat > /tmp/cfg_test/.san/settings.local.json << 'EOF'
{"env": {"SCOPE": "local"}}
EOF
tmux send-keys -t t_cfg 'cd /tmp/cfg_test && san' Enter
sleep 2
tmux send-keys -t t_cfg 'run: echo $SCOPE' Enter
sleep 5
tmux capture-pane -t t_cfg -p
# Expected: output is "local" (local overrides project)

# Test 4: Allow rule auto-approves
tmux send-keys -t t_cfg C-c
cat > /tmp/cfg_test/.san/settings.json << 'EOF'
{"permissions": {"allow": ["Bash(echo*)"]}}
EOF
tmux send-keys -t t_cfg 'cd /tmp/cfg_test && san' Enter
sleep 2
tmux send-keys -t t_cfg 'run: echo auto-approved' Enter
sleep 5
tmux capture-pane -t t_cfg -p
# Expected: Bash runs without permission dialog

# Test 5: Deny rule blocks
tmux send-keys -t t_cfg C-c
cat > /tmp/cfg_test/.san/settings.json << 'EOF'
{"permissions": {"deny": ["Bash(rm*)"]}}
EOF
tmux send-keys -t t_cfg 'cd /tmp/cfg_test && san' Enter
sleep 2
tmux send-keys -t t_cfg 'run: rm -f /tmp/test' Enter
sleep 5
tmux capture-pane -t t_cfg -p
# Expected: Bash blocked by deny rule

# Test 6: Hooks from config
tmux send-keys -t t_cfg C-c
cat > /tmp/cfg_test/.san/settings.json << 'EOF'
{
  "hooks": {
    "SessionStart": [{
      "hooks": [{"type": "command", "command": "echo cfg-hook >> /tmp/cfg_hook.txt"}]
    }]
  }
}
EOF
tmux send-keys -t t_cfg 'cd /tmp/cfg_test && san' Enter
sleep 3
cat /tmp/cfg_hook.txt
# Expected: "cfg-hook"

tmux send-keys -t t_cfg C-c
tmux kill-session -t t_cfg
mv ~/.san/settings.json.bak ~/.san/settings.json 2>/dev/null || true
rm -rf /tmp/cfg_test /tmp/cfg_hook.txt
```
