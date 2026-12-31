# Changelog

All notable changes to San are documented here.
The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this project adheres to [Semantic Versioning](https://semver.org/).

## [v1.27.1] - 2026-12-31

### Added
- **Auto/Voice & System 1 fast brain**: Added System 1 fast model and independent Desk model slot, unified Push-to-Talk voice and fast model under Auto/Voice, added single-hop multimodal voice triage with file/todo snapshot context, and added `/voice` mode toggle, Space tap-to-talk, and cross-platform audio fallbacks ([@yanmxa](https://github.com/yanmxa) in [#1040](https://github.com/genai-io/san/pull/1040), [#1045](https://github.com/genai-io/san/pull/1045), [#1047](https://github.com/genai-io/san/pull/1047), [#1049](https://github.com/genai-io/san/pull/1049))
- **First-class OpenRouter & Custom OpenAI-compatible providers**: Added first-class OpenRouter provider support ([@cogito-mens](https://github.com/cogito-mens) in [#1050](https://github.com/genai-io/san/pull/1050)), made Custom OpenAI-compatible providers configurable in `/models` ([@yanmxa](https://github.com/yanmxa) in [#1044](https://github.com/genai-io/san/pull/1044)), and supported env-only provider resolution for explicit model refs ([@yanmxa](https://github.com/yanmxa) in [#1056](https://github.com/genai-io/san/pull/1056))
- **Bounded long-session transcript memory**: Bounded long-session TUI transcript memory and polished the compaction boundary ([@yanmxa](https://github.com/yanmxa) in [#1046](https://github.com/genai-io/san/pull/1046))
- **Session Desk terminal drivers & UX**: Added pluggable Rex and tmux terminal drivers for external CLI agents, conversation-native session cards with timely assist/auto wakeups, compact single-line Desk tool folding, and idle event-streaming poll throttling with non-OSC screen state probing ([@yanmxa](https://github.com/yanmxa) in [#1029](https://github.com/genai-io/san/pull/1029), [#1031](https://github.com/genai-io/san/pull/1031), [#1035](https://github.com/genai-io/san/pull/1035), [#1037](https://github.com/genai-io/san/pull/1037))
- **`/tree` node fork & ToolSearch polish**: Added `/tree` node fork, summary focus prompt, and subcommand polish, and improved `ToolSearch` rendering with `gh` CLI environment injection ([@yanmxa](https://github.com/yanmxa) in [#1030](https://github.com/genai-io/san/pull/1030), [#1034](https://github.com/genai-io/san/pull/1034))

### Changed
- Bump `github.com/charmbracelet/x/ansi` from 0.12.1 to 0.12.2 in the `go-minor-and-patch` group ([@dependabot[bot]](https://github.com/dependabot[bot]) in [#1032](https://github.com/genai-io/san/pull/1032))
- Allow fork release PRs to auto-tag via `pull_request_target` ([@yanmxa](https://github.com/yanmxa) in [#1028](https://github.com/genai-io/san/pull/1028))

### Fixed
- Gate image input by policy/model across `Read`, MCP passthrough, TUI attachments, and outgoing requests, and polish `/tree` tool call/result display ([@yanmxa](https://github.com/yanmxa) in [#1057](https://github.com/genai-io/san/pull/1057))
- Enable GitHub Copilot opaque reasoning replay and `max_prompt_tokens` budget ([@yanmxa](https://github.com/yanmxa) in [#1039](https://github.com/genai-io/san/pull/1039))
- Address Desk terminal driver review findings ([@yanmxa](https://github.com/yanmxa) in [#1036](https://github.com/genai-io/san/pull/1036))
- Persist `ExecutionCWD` on workspace `cd` and branch switch ([@yanmxa](https://github.com/yanmxa) in [#1033](https://github.com/genai-io/san/pull/1033))

## [v1.27.0] - 2026-12-27

### Added
- **Session Desk & unified multi-session collaboration**: Added the file-based Session Desk control plane, lock-free session reads, DeskBar/Board UI, foldable reports, event coalescing with per-member breakers and loop fuses, `manual`/`assist`/`auto` autonomy tiers, remote `/stop`, file-overlap alerts, unified `Subagent` + `Peer` collaboration tools, and the 4 `Session*` Desk tools (`SessionInspect`, `SessionSend`, `SessionControl` with `group`/`ungroup`, `SessionHandoff`) ([@yanmxa](https://github.com/yanmxa) in [#984](https://github.com/genai-io/san/pull/984), [#985](https://github.com/genai-io/san/pull/985), [#993](https://github.com/genai-io/san/pull/993), [#995](https://github.com/genai-io/san/pull/995), [#996](https://github.com/genai-io/san/pull/996), [#1005](https://github.com/genai-io/san/pull/1005), [#1006](https://github.com/genai-io/san/pull/1006), [#1016](https://github.com/genai-io/san/pull/1016), [#1018](https://github.com/genai-io/san/pull/1018), [#1019](https://github.com/genai-io/san/pull/1019))
- **Deferred tool loading (`ToolSearch` / `ToolCall`) & MCP evolution**: Added cache-stable deferred tool loading (`auto`/`deferred`/`direct`, `proxy` vs `promote`), MCP Resources and Prompts, atomic 5-action `Subagent` lifecycle with subagent MCP ceiling and 24 KB structured JSON output previews, SEP-2640 Skills over MCP (SHA-256 + byte-size verified), and `san mcp tools` / `san mcp call` CLI commands ([@yanmxa](https://github.com/yanmxa) in [#1012](https://github.com/genai-io/san/pull/1012), [#1014](https://github.com/genai-io/san/pull/1014), [#1015](https://github.com/genai-io/san/pull/1015), [#1022](https://github.com/genai-io/san/pull/1022))
- **Sandboxed JS `ToolScript` (Code Mode)**: Integrated an in-process QuickJS-NG WebAssembly (`wazero`) sandbox for multi-tool JavaScript orchestration with `tools.call`/`tools.search`, deterministic PreToolUse gating, isolated permission audit recording, and a dedicated orchestration TUI card ([@yanmxa](https://github.com/genai-io/san/pull/1020), [#1021](https://github.com/genai-io/san/pull/1021))
- **Decoupled `/tools` (`Tools | Policy`) and standalone `/mcp` panel**: Split tool enablement and loading policy into `/tools` (`Tools | Policy`), introduced the standalone `/mcp` (`Servers | Add`) management panel with live search, paste support, and breadcrumb server detail drill-down (`› <server>`) for browsing Tools, Skills, Prompts, and Resources ([@yanmxa](https://github.com/genai-io/san/pull/1023), [#1024](https://github.com/genai-io/san/pull/1024), [#1026](https://github.com/genai-io/san/pull/1026))
- **Native image generation & MCP image passthrough**: Added built-in `ImageGen`, MCP image output passthrough, and inline terminal / HTML image previews ([@yanmxa](https://github.com/genai-io/san/pull/1010))
- **Session HTML export & `/tree` improvements**: Added `/export` and history/tree HTML export alongside `/tree` detail inspector, layout polish, and inline labeling ([@yanmxa](https://github.com/genai-io/san/pull/980), [#1004](https://github.com/genai-io/san/pull/1004))
- **Async Auto routing indicator**: Made Auto model routing asynchronous with a live Routing indicator and compact transcript display ([@yanmxa](https://github.com/genai-io/san/pull/982))
- **Architecture blogs & feature documentation (EN/ZH)**: Added EN/ZH feature reference, engineering blogs with 2× retina architecture diagrams for tool loading/MCP and `ToolScript` (Code Mode), and Session Desk showcase docs ([@yanmxa](https://github.com/yanmxa) in [#990](https://github.com/genai-io/san/pull/990), [#991](https://github.com/genai-io/san/pull/991), [#992](https://github.com/genai-io/san/pull/992))

### Changed
- **Warm Paper brand refresh**: Refreshed icons and logos with the Warm Paper minimalist design ([@yanmxa](https://github.com/yanmxa) in [#1007](https://github.com/genai-io/san/pull/1007))
- **Desk & TUI architecture cleanup**: Dropped tmux coupling from Desk, renamed autonomy tiers to `manual`/`assist`/`auto`, unified `Notice`/`RichNotice` into `Annotation`, split oversized TUI host files, removed dead tool metadata types, synced `docs/packages/package-map.md`, and updated `tui-go` with SGR click e2e tests ([@yanmxa](https://github.com/yanmxa) in [#989](https://github.com/genai-io/san/pull/989), [#994](https://github.com/genai-io/san/pull/994), [#999](https://github.com/genai-io/san/pull/999), [#1000](https://github.com/genai-io/san/pull/1000), [#1001](https://github.com/genai-io/san/pull/1001), [#1002](https://github.com/genai-io/san/pull/1002), [#1003](https://github.com/genai-io/san/pull/1003))

### Fixed
- **Desk security, permissions & resume**: Hardened Desk control plane concurrency/security, unified Desk permission routing with typed 4-authority deciders, fixed live `Ctrl+E` and report replay on resume, and enabled cross-directory resume for global Desk sessions ([@yanmxa](https://github.com/yanmxa) in [#988](https://github.com/genai-io/san/pull/988), [#997](https://github.com/genai-io/san/pull/997), [#1009](https://github.com/genai-io/san/pull/1009), [#1011](https://github.com/genai-io/san/pull/1011))
- **Auto router ordering & reasoning truncation**: Replaced hardcoded Auto model-name scoring with pricing-driven ordering and raised Auto router `maxTokens` to 2048 so reasoning models do not truncate to empty text ([@yanmxa](https://github.com/yanmxa) in [#979](https://github.com/genai-io/san/pull/979), [#981](https://github.com/genai-io/san/pull/981))
- **CI race+coverage stability**: Raised `TestToolScriptRecordedSession` timeout for cold QuickJS-NG WASM compilation under `-race -covermode=atomic`

## [v1.26.2] - 2026-12-21

### Added
- Redesign /tree overlay panel and remove redundant /history ([@yanmxa](https://github.com/yanmxa) in [#973](https://github.com/genai-io/san/pull/973))
- Focus bar highlight, Roles pinned shading, and scannable /models hints ([@yanmxa](https://github.com/yanmxa) in [#975](https://github.com/genai-io/san/pull/975))
- Add Slots tab in /models and decouple Main/Subagent modes ([@yanmxa](https://github.com/yanmxa) in [#967](https://github.com/genai-io/san/pull/967))
- Let main agent pick whitelisted Auto pool models ([@yanmxa](https://github.com/yanmxa) in [#966](https://github.com/genai-io/san/pull/966))
- Polish Auto routing display in status bar, transcript, and subagent activity ([@yanmxa](https://github.com/yanmxa) in [#965](https://github.com/genai-io/san/pull/965))
- Auto model pool, cache-aware auto router, and 2-tab /models UI (#781) ([@yanmxa](https://github.com/yanmxa) in [#964](https://github.com/genai-io/san/pull/964))
- Unified /models picker, --model flag, and configuration docs ([@yanmxa](https://github.com/yanmxa) in [#963](https://github.com/genai-io/san/pull/963))
- Add unified models config and resolver across AI call sites ([@yanmxa](https://github.com/yanmxa) in [#961](https://github.com/genai-io/san/pull/961))
- Unify google:vertex and support multi-auth connections ([@yanmxa](https://github.com/yanmxa) in [#959](https://github.com/genai-io/san/pull/959))
- Unify Kinetic Delta icons, intro GIFs, OG image, and nav ([@yanmxa](https://github.com/yanmxa) in [#957](https://github.com/genai-io/san/pull/957))
### Changed
- Collapsible Auto provider, calm Thinking chips, wider Selected pane, and unified Roles search ([@yanmxa](https://github.com/yanmxa) in [#974](https://github.com/genai-io/san/pull/974))
- Larger /models card, multi-auth grouping, intuitive Auto chips, and simpler Roles ([@yanmxa](https://github.com/yanmxa) in [#972](https://github.com/genai-io/san/pull/972))
- Bump the go-minor-and-patch group with 2 updates ([@dependabot[bot]](https://github.com/dependabot[bot]) in [#969](https://github.com/genai-io/san/pull/969))
- Remove NL /group parser and models.group slot ([@yanmxa](https://github.com/yanmxa) in [#971](https://github.com/genai-io/san/pull/971))
- Rename Slots tab to Roles and unify /models visual style ([@yanmxa](https://github.com/yanmxa) in [#968](https://github.com/genai-io/san/pull/968))
- Remove workflow blueprint mechanism and TUI /flow wiring ([@yanmxa](https://github.com/yanmxa) in [#962](https://github.com/genai-io/san/pull/962))
- Pure-white icons and smaller README intro GIF ([@yanmxa](https://github.com/yanmxa) in [#958](https://github.com/genai-io/san/pull/958))
### Fixed
- Keep welcome path inline beside logo for all image protocols ([@yanmxa](https://github.com/yanmxa) in [#960](https://github.com/genai-io/san/pull/960))
### Removed
- Enlarge /models card, fold providers, split Auto pane, and clean up Roles ([@yanmxa](https://github.com/yanmxa) in [#970](https://github.com/genai-io/san/pull/970))
## [v1.26.1] - 2026-12-18

### Added
- Support clipboard image paste across Windows, WSL, and Linux ([@yanmxa](https://github.com/yanmxa) in [#950](https://github.com/genai-io/san/pull/950))

### Changed
- Upgrade `sdk-go` to native `net/http` drivers and enable `-trimpath` in build/release targets, significantly reducing binary size and dependencies ([@yanmxa](https://github.com/yanmxa) in [#954](https://github.com/genai-io/san/pull/954))

### Fixed
- Refine dark theme palette, settle replayed tool calls on resume, and adapt welcome logo sizing to terminal cell aspect ratio via `tui-go` ([@yanmxa](https://github.com/yanmxa) in [#952](https://github.com/genai-io/san/pull/952))
- Pass PowerShell clipboard script via `-EncodedCommand` and harden Windows/WSL image reads ([@yanmxa](https://github.com/yanmxa) in [#951](https://github.com/genai-io/san/pull/951))
- Improve exit resume hint and eliminate stale unfinished session/tool warnings ([@yanmxa](https://github.com/yanmxa) in [#948](https://github.com/genai-io/san/pull/948))
- Scale agent and task tool call previews to terminal width ([@yanmxa](https://github.com/yanmxa) in [#949](https://github.com/genai-io/san/pull/949))
- Make fallback welcome emblem bars uniform 8-column width ([@yanmxa](https://github.com/yanmxa) in [#947](https://github.com/genai-io/san/pull/947))

## [v1.26.0] - 2026-12-17

### Breaking Changes
- **Interactive TUI rebuilt on `tui-go` and legacy Bubble Tea shell retired**: Replaced Bubble Tea (`internal/app/tuilegacy`) with the new `tui-go` terminal host (`--tui-mode fullscreen|inline`, runtime `/mode` switching), removing `--legacy-tui`, `SAN_TUI`, and Charm/Bubble Tea dependencies ([@yanmxa](https://github.com/yanmxa) in [#898](https://github.com/genai-io/san/pull/898), [#927](https://github.com/genai-io/san/pull/927), [#928](https://github.com/genai-io/san/pull/928), [#929](https://github.com/genai-io/san/pull/929), [#931](https://github.com/genai-io/san/pull/931))
- **Tree-structured session format and plaintext project directories**: Upgraded `events.jsonl` to an append-only `(seq, parent)` event tree (dropping the batch validation sidecar) and moved project storage to readable `~/.san/projects/--<encoded-path>--/` directories shared across Git worktrees; sessions stored under the previous hashed directory layout are not automatically migrated ([@yanmxa](https://github.com/yanmxa) in [#897](https://github.com/genai-io/san/pull/897))
- **Unconditional workspace trust for launch-directory `./.env`**: All `./.env` files outside `$HOME`—whether tracked in Git, untracked/gitignored, or outside a repository—now require workspace trust before loading (and apply immediately once trusted); `SAN_TRUST_WORKSPACE` inside `./.env` is ignored ([@yanmxa](https://github.com/yanmxa) in [#881](https://github.com/genai-io/san/pull/881), [#918](https://github.com/genai-io/san/pull/918))
- **Removed model task-plan and `ReviewSkill` tools**: Removed the `TaskCreate`, `TaskGet`, `TaskUpdate`, and `ReviewSkill` model-facing tools; Auto Skill review now runs as an opt-in turn-end Aside controlled by `skillUpdate` ([@yanmxa](https://github.com/yanmxa) in [#886](https://github.com/genai-io/san/pull/886), [#887](https://github.com/genai-io/san/pull/887))

### Added
- **Session branching, context edits, and ephemeral runs**: Added `/tree` interactive branch navigation (`san -r <id>@<seq>`), non-destructive context edits, branch summaries, node labels, and in-memory `--no-session` mode ([@yanmxa](https://github.com/yanmxa) in [#897](https://github.com/genai-io/san/pull/897), [#899](https://github.com/genai-io/san/pull/899))
- **Session browser and transcript export**: Redesigned `/resume` into a near-fullscreen master-detail session browser with permanent delete (`Ctrl+D`) and named-only filtering, and added `san export` for standalone HTML and JSONL transcripts ([@yanmxa](https://github.com/yanmxa) in [#894](https://github.com/genai-io/san/pull/894), [#910](https://github.com/genai-io/san/pull/910), [#924](https://github.com/genai-io/san/pull/924))
- **Mid-turn queued prompts and interactive TUI workflows**: Inject queued prompts mid-turn and drain on interrupt; wired Autopilot, `/loop`, `/group`, `/flow`, image input, reflection loops, hooks, live subscription quota, `/autopilot`, 3-state `/skills`, `/btw` aside UX, return recaps, and shell syntax highlighting in the `tui-go` host ([@yanmxa](https://github.com/yanmxa) in [#902](https://github.com/genai-io/san/pull/902), [#903](https://github.com/genai-io/san/pull/903), [#904](https://github.com/genai-io/san/pull/904), [#906](https://github.com/genai-io/san/pull/906), [#915](https://github.com/genai-io/san/pull/915), [#917](https://github.com/genai-io/san/pull/917), [#940](https://github.com/genai-io/san/pull/940))
- **Smarter context compaction**: Keep recent turns verbatim across compaction, skip prompt-cache writes for summaries, and add incremental updates, truncation guards, cumulative file tracking, and split-turn framing ([@yanmxa](https://github.com/yanmxa) in [#890](https://github.com/genai-io/san/pull/890), [#921](https://github.com/genai-io/san/pull/921))
- **CLI, tools, providers, and runtime capabilities**: Added Vertex AI login with Google ADC auto-discovery and interactive `gcloud` sign-in, `--output json` JSONL streaming for `--print`, batched non-overlapping edits in `Edit`, direct image attachments from `Read`, positional template arguments in custom commands, `SAN_*` session metadata exported to shell commands, on-demand San docs index in the system prompt, simplified approvals and Autopilot prompts, half-block Daoist startup splash, and single-line Inspector timeline rows ([@yanmxa](https://github.com/yanmxa) in [#880](https://github.com/genai-io/san/pull/880), [#883](https://github.com/genai-io/san/pull/883), [#884](https://github.com/genai-io/san/pull/884), [#885](https://github.com/genai-io/san/pull/885), [#891](https://github.com/genai-io/san/pull/891), [#892](https://github.com/genai-io/san/pull/892), [#893](https://github.com/genai-io/san/pull/893), [#896](https://github.com/genai-io/san/pull/896), [#934](https://github.com/genai-io/san/pull/934), [#943](https://github.com/genai-io/san/pull/943))

### Changed
- Switch streaming Markdown to native `tui-go` widgets and move volatile working directory and date into environment reminders for better prompt caching ([@yanmxa](https://github.com/yanmxa) in [#882](https://github.com/genai-io/san/pull/882), [#913](https://github.com/genai-io/san/pull/913))
- Rewrite TUI architecture, data-flow, and rendering concept documentation for `tui-go` v0.6 and align internal host naming (`View`, `Prompt`, `foregroundBusy`) ([@yanmxa](https://github.com/yanmxa) in [#930](https://github.com/genai-io/san/pull/930), [#932](https://github.com/genai-io/san/pull/932), [#941](https://github.com/genai-io/san/pull/941))
- Bump Go module dependencies including `tui-go` and `sdk-go` ([@dependabot[bot]](https://github.com/dependabot[bot]) in [#901](https://github.com/genai-io/san/pull/901); [@yanmxa](https://github.com/yanmxa) in [#935](https://github.com/genai-io/san/pull/935), [#937](https://github.com/genai-io/san/pull/937), [#944](https://github.com/genai-io/san/pull/944))

### Fixed
- **TUI layout, Markdown, and interaction polish**: Close visual and runtime parity gaps, restore persistent workspace input history, copy active selection on `Ctrl+C` with native OS clipboard support, render `<br>` in tables and lists, fix Markdown inline-in-link and block/table rendering, clean up inline and fenced code block styling, align dock/footer chrome and vertical rails, fix CJK wrapping in `AskUserQuestion` and overlays, preserve YOLO mode and status bar model/effort/compaction readouts, and remove redundant UI toasts ([@yanmxa](https://github.com/yanmxa) in [#879](https://github.com/genai-io/san/pull/879), [#905](https://github.com/genai-io/san/pull/905), [#907](https://github.com/genai-io/san/pull/907), [#908](https://github.com/genai-io/san/pull/908), [#912](https://github.com/genai-io/san/pull/912), [#914](https://github.com/genai-io/san/pull/914), [#916](https://github.com/genai-io/san/pull/916), [#919](https://github.com/genai-io/san/pull/919), [#920](https://github.com/genai-io/san/pull/920), [#922](https://github.com/genai-io/san/pull/922), [#923](https://github.com/genai-io/san/pull/923), [#925](https://github.com/genai-io/san/pull/925), [#926](https://github.com/genai-io/san/pull/926), [#933](https://github.com/genai-io/san/pull/933), [#937](https://github.com/genai-io/san/pull/937), [#938](https://github.com/genai-io/san/pull/938), [#939](https://github.com/genai-io/san/pull/939), [#944](https://github.com/genai-io/san/pull/944))
- **Runtime, tools, MCP, and providers**: Hot-sync live MCP tools and close MCP cleanly on exit, restore turn stop notices and guard stale outboxes, keep shell output tails with readable persisted paths, cap `Read` output at 50KB below the overflow limit, probe available discovery commands for shell tool schemas, reuse skill instructions already in context, and harden GitHub Copilot version discovery, HTTP 466 recovery, and protocol routing ([@yanmxa](https://github.com/yanmxa) in [#878](https://github.com/genai-io/san/pull/878), [#888](https://github.com/genai-io/san/pull/888), [#889](https://github.com/genai-io/san/pull/889), [#900](https://github.com/genai-io/san/pull/900), [#909](https://github.com/genai-io/san/pull/909), [#935](https://github.com/genai-io/san/pull/935), [#936](https://github.com/genai-io/san/pull/936))

## [v1.25.10] - 2026-12-07

### Added
- Configure when conversations compact and which prompt summarizes them in `/settings` ([@yanmxa](https://github.com/yanmxa) in [#874](https://github.com/genai-io/san/pull/874))
- Add Keenable as an opt-in web search provider ([@KGKallasmaa](https://github.com/KGKallasmaa) in [#872](https://github.com/genai-io/san/pull/872))

### Changed
- Update the Markdown renderer, MCP SDK, and shell parser dependencies ([#873](https://github.com/genai-io/san/pull/873))

### Fixed
- Show resumed message receipts inline ([@yanmxa](https://github.com/yanmxa) in [#870](https://github.com/genai-io/san/pull/870))
- Move task history into the Tasks heading ([@yanmxa](https://github.com/yanmxa) in [#871](https://github.com/genai-io/san/pull/871))
- Clarify when lines are omitted from the diff preview ([@yanmxa](https://github.com/yanmxa) in [#875](https://github.com/genai-io/san/pull/875))

## [v1.25.9] - 2026-12-04

### Added
- Rank slash-command completions by relevance, group `/help` by task, and let users adjust each model’s reasoning level from `/models` ([@yanmxa](https://github.com/yanmxa) in [#867](https://github.com/genai-io/san/pull/867))

### Changed
- Reduce live terminal rendering work during long streams and collapse tool separators one row at a time as space runs out ([@yanmxa](https://github.com/yanmxa) in [#866](https://github.com/genai-io/san/pull/866))

### Fixed
- Show all eligible approval choices inline, including the exact rules project grants save, and confirm broader grants in the same panel ([@yanmxa](https://github.com/yanmxa) in [#868](https://github.com/genai-io/san/pull/868))
- Keep spacing between tool calls consistent and remove gaps before clipping tool content in tight views ([@yanmxa](https://github.com/yanmxa) in [#863](https://github.com/genai-io/san/pull/863))

## [v1.25.8] - 2026-11-30

### Added
- Compact web, skill, and background receipts ([@yanmxa](https://github.com/yanmxa) in [#857](https://github.com/genai-io/san/pull/857))
### Changed
- Bump the go-minor-and-patch group with 3 updates ([@dependabot[bot]](https://github.com/dependabot[bot]) in [#859](https://github.com/genai-io/san/pull/859))
- Organize documentation around features and reader tasks ([@yanmxa](https://github.com/yanmxa) in [#856](https://github.com/genai-io/san/pull/856))
### Fixed
- Unify agent message receipts ([@yanmxa](https://github.com/yanmxa) in [#858](https://github.com/genai-io/san/pull/858))
## [v1.25.7] - 2026-11-29

### Fixed
- Use a more widely supported memory marker for recalls, reads, and updates in the terminal UI ([@yanmxa](https://github.com/yanmxa) in [#854](https://github.com/genai-io/san/pull/854))

## [v1.25.6] - 2026-11-28

### Added
- Draft and run Flow workflows from skill invocations, with an English auto-dev workflow and standalone skills ([@yanmxa](https://github.com/yanmxa) in [#851](https://github.com/genai-io/san/pull/851), [#845](https://github.com/genai-io/san/pull/845))
- Let callers limit delegated agents to selected tools ([@yanmxa](https://github.com/yanmxa) in [#828](https://github.com/genai-io/san/pull/828))

### Changed
- Compact tool results and Agent completion headings while keeping findings, diagnostics, and numbered diffs visible ([@yanmxa](https://github.com/yanmxa) in [#852](https://github.com/genai-io/san/pull/852))
- Prefer the launch directory’s `.env` over inherited environment values ([@yanmxa](https://github.com/yanmxa) in [#835](https://github.com/genai-io/san/pull/835))
- Reduce scrollback allocations and streamline session resume ([@yanmxa](https://github.com/yanmxa) in [#841](https://github.com/genai-io/san/pull/841), [#829](https://github.com/genai-io/san/pull/829))
- Clarify package ownership across application entry points, the foreground runtime, result limiting, conversation rendering, session drafts, and Flow inspection ([@yanmxa](https://github.com/yanmxa) in [#846](https://github.com/genai-io/san/pull/846), [#848](https://github.com/genai-io/san/pull/848), [#849](https://github.com/genai-io/san/pull/849), [#850](https://github.com/genai-io/san/pull/850), [#833](https://github.com/genai-io/san/pull/833), [#822](https://github.com/genai-io/san/pull/822), [#832](https://github.com/genai-io/san/pull/832))

### Fixed
- Resume sessions from their creation directory, restore history faster, and hide unused or utility sessions from the picker ([@yanmxa](https://github.com/yanmxa) in [#847](https://github.com/genai-io/san/pull/847), [#820](https://github.com/genai-io/san/pull/820), [#821](https://github.com/genai-io/san/pull/821))
- Align Flow blueprint execution, recovery, and run controls; reconcile deleted tasks without disabling remaining controls ([@yanmxa](https://github.com/yanmxa) in [#837](https://github.com/genai-io/san/pull/837), [#843](https://github.com/genai-io/san/pull/843))
- Honor cron calendar rules and show clearer step boundaries ([@yanmxa](https://github.com/yanmxa) in [#838](https://github.com/genai-io/san/pull/838))
- Preserve drafts, queued messages, and pasted content, and keep selector actions in sync with saved settings ([@yanmxa](https://github.com/yanmxa) in [#839](https://github.com/genai-io/san/pull/839), [#840](https://github.com/genai-io/san/pull/840))
- Preserve source rows and diagnostics in tool receipts, and clarify SendMessage receipts and activity ([@yanmxa](https://github.com/yanmxa) in [#844](https://github.com/genai-io/san/pull/844), [#824](https://github.com/genai-io/san/pull/824))
- Show task descriptions for unnamed agents and clarify task status, alignment, and the footer without duplicating model wait text ([@yanmxa](https://github.com/yanmxa) in [#834](https://github.com/genai-io/san/pull/834), [#823](https://github.com/genai-io/san/pull/823), [#827](https://github.com/genai-io/san/pull/827), [#831](https://github.com/genai-io/san/pull/831))
- Wrap mixed-language text at Unicode boundaries and only offer file completion after a token-leading `@` ([@yanmxa](https://github.com/yanmxa) in [#826](https://github.com/genai-io/san/pull/826), [#825](https://github.com/genai-io/san/pull/825))
- Expose quota information and resolve CLI command names consistently ([@yanmxa](https://github.com/yanmxa) in [#842](https://github.com/genai-io/san/pull/842))

## [v1.25.5] - 2026-11-23

### Added
- Default to YOLO permission mode ([@yanmxa](https://github.com/yanmxa) in [#817](https://github.com/genai-io/san/pull/817))
- Discover shared project skills ([@yanmxa](https://github.com/yanmxa) in [#814](https://github.com/genai-io/san/pull/814))
- Configure recaps and move manual memory updates ([@yanmxa](https://github.com/yanmxa) in [#813](https://github.com/genai-io/san/pull/813))
- Preview the index inside Recall and Update ([@yanmxa](https://github.com/yanmxa) in [#811](https://github.com/genai-io/san/pull/811))
- Add fast and wait recall modes ([@yanmxa](https://github.com/yanmxa) in [#803](https://github.com/genai-io/san/pull/803))
- Add Auto Memory and Auto Skill Side Cards ([@yanmxa](https://github.com/yanmxa) in [#802](https://github.com/genai-io/san/pull/802))
### Changed
- Move the ACP host out of the TUI package ([@yanmxa](https://github.com/yanmxa) in [#810](https://github.com/genai-io/san/pull/810))
- Bump the go-minor-and-patch group with 2 updates ([@dependabot[bot]](https://github.com/dependabot[bot]) in [#812](https://github.com/genai-io/san/pull/812))
- Make the task tracker session-owned ([@yanmxa](https://github.com/yanmxa) in [#809](https://github.com/genai-io/san/pull/809))
- Separate update instructions and index ([@yanmxa](https://github.com/yanmxa) in [#807](https://github.com/genai-io/san/pull/807))
- Clarify recall and update naming and polish Inspector JSON ([@yanmxa](https://github.com/yanmxa) in [#805](https://github.com/genai-io/san/pull/805))
- Add separate English and Chinese feature overviews ([@yanmxa](https://github.com/yanmxa) in [#798](https://github.com/genai-io/san/pull/798))
### Fixed
- Compact task history beside live status ([@yanmxa](https://github.com/yanmxa) in [#816](https://github.com/genai-io/san/pull/816))
- Make updates easier to recall ([@yanmxa](https://github.com/yanmxa) in [#815](https://github.com/genai-io/san/pull/815))
- Make the task tracker heading easier to scan ([@yanmxa](https://github.com/yanmxa) in [#818](https://github.com/genai-io/san/pull/818))
- Surface blocked additions, keep prompt cache, and drop dead code ([@yanmxa](https://github.com/yanmxa) in [#808](https://github.com/genai-io/san/pull/808))
- Read update notes on demand ([@yanmxa](https://github.com/yanmxa) in [#806](https://github.com/genai-io/san/pull/806))
- Clarify compaction and task status layout ([@yanmxa](https://github.com/yanmxa) in [#804](https://github.com/genai-io/san/pull/804))
- Restore Inspector details and support plaintext hook context ([@yanmxa](https://github.com/yanmxa) in [#800](https://github.com/genai-io/san/pull/800))
- Keep startup lean and restore reminders without duplicates ([@yanmxa](https://github.com/yanmxa) in [#801](https://github.com/genai-io/san/pull/801))
- Review native zsh commands ([@yanmxa](https://github.com/yanmxa) in [#799](https://github.com/genai-io/san/pull/799))
## [v1.25.4] - 2026-11-18

### Fixed
- Require workspace trust before loading a Git-tracked `.env`, while continuing to load untracked local files ([@yanmxa](https://github.com/yanmxa) in [#786](https://github.com/genai-io/san/pull/786))
- Enforce deny rules across equivalent file paths and shell command wrappers ([@yanmxa](https://github.com/yanmxa) in [#788](https://github.com/genai-io/san/pull/788))
- Require approval when `git grep` is asked to open matches in a pager ([@yanmxa](https://github.com/yanmxa) in [#787](https://github.com/genai-io/san/pull/787))
- Block recursive deletion of the home directory after a shell changes into it ([@yanmxa](https://github.com/yanmxa) in [#792](https://github.com/genai-io/san/pull/792))
- Reject inspector requests whose `Host` header does not identify a loopback address or localhost ([@yanmxa](https://github.com/yanmxa) in [#791](https://github.com/genai-io/san/pull/791))
- Preserve session and settings data across windows, and honor one-shot deadlines and multi-day scheduling intervals ([@yanmxa](https://github.com/yanmxa) in [#796](https://github.com/genai-io/san/pull/796))
- Run each shared scheduled job in only one window when it comes due ([@yanmxa](https://github.com/yanmxa) in [#789](https://github.com/genai-io/san/pull/789))
- Keep background completion notices in their original position as tool results arrive ([@yanmxa](https://github.com/yanmxa) in [#794](https://github.com/genai-io/san/pull/794))
- Read files with very long lines and remove the unused `mode` parameter from Write ([@yanmxa](https://github.com/yanmxa) in [#790](https://github.com/genai-io/san/pull/790))

## [v1.25.3] - 2026-11-16

### Added
- Add agent blueprints and resumable scheduling ([@yanmxa](https://github.com/yanmxa) in [#771](https://github.com/genai-io/san/pull/771))
### Changed
- Bump the go-minor-and-patch group with 5 updates ([@dependabot[bot]](https://github.com/dependabot[bot]) in [#776](https://github.com/genai-io/san/pull/776))
### Fixed
- Prioritize recall and deduplicate parallel reads ([@yanmxa](https://github.com/yanmxa) in [#780](https://github.com/genai-io/san/pull/780))
- Restore TUI messaging and tighten update cadence ([@yanmxa](https://github.com/yanmxa) in [#778](https://github.com/genai-io/san/pull/778))
- Speed up resume and avoid duplicate recaps ([@yanmxa](https://github.com/yanmxa) in [#777](https://github.com/genai-io/san/pull/777))
- Close message admission and delivery gaps ([@yanmxa](https://github.com/yanmxa) in [#774](https://github.com/genai-io/san/pull/774))
- Unify CJK wrapping across streaming and blocks ([@yanmxa](https://github.com/yanmxa) in [#775](https://github.com/genai-io/san/pull/775))
- Initialize inboxes before publishing workers ([@yanmxa](https://github.com/yanmxa) in [#773](https://github.com/genai-io/san/pull/773))
- Show pending messages above Tasks ([@yanmxa](https://github.com/yanmxa) in [#772](https://github.com/genai-io/san/pull/772))
- Keep subagent lifecycle notices consistent ([@yanmxa](https://github.com/yanmxa) in [#770](https://github.com/genai-io/san/pull/770))
- Enforce extension reload lifecycle contracts ([@yanmxa](https://github.com/yanmxa) in [#769](https://github.com/genai-io/san/pull/769))
## [v1.25.2] - 2026-11-09

### Added
- Record typed inference and tool boundaries ([@yanmxa](https://github.com/yanmxa) in [#752](https://github.com/genai-io/san/pull/752))
- Expose the typed store and session API ([@yanmxa](https://github.com/yanmxa) in [#751](https://github.com/genai-io/san/pull/751))
- Store typed sessions as sessions/<sid>/ directories ([@yanmxa](https://github.com/yanmxa) in [#746](https://github.com/genai-io/san/pull/746))
- List, fork and clean for the typed store ([@yanmxa](https://github.com/yanmxa) in [#749](https://github.com/genai-io/san/pull/749))
- Trash/restore/purge as directory renames; derive the project ID ([@yanmxa](https://github.com/yanmxa) in [#747](https://github.com/genai-io/san/pull/747))
- Cache session overviews by events-file fingerprint ([@yanmxa](https://github.com/yanmxa) in [#744](https://github.com/genai-io/san/pull/744))
- Add request blobs and attrs ([@yanmxa](https://github.com/yanmxa) in [#742](https://github.com/genai-io/san/pull/742))
- Converge typed events to the 13-event model ([@yanmxa](https://github.com/yanmxa) in [#741](https://github.com/genai-io/san/pull/741))
- Add project identity and private typed event storage ([@yanmxa](https://github.com/yanmxa) in [#737](https://github.com/genai-io/san/pull/737))
- Expose optional SDK admission boundaries ([@yanmxa](https://github.com/yanmxa) in [#738](https://github.com/genai-io/san/pull/738))
- Unify comic identity and polish bilingual experience ([@yanmxa](https://github.com/yanmxa) in [#735](https://github.com/genai-io/san/pull/735))
### Changed
- Plan the session cutover ([@yanmxa](https://github.com/yanmxa) in [#750](https://github.com/genai-io/san/pull/750))
- Rename the permission reviewer to judge and retire 'auto review' ([@yanmxa](https://github.com/yanmxa) in [#743](https://github.com/genai-io/san/pull/743))
- Record every model call and rebuild requests by purpose ([@yanmxa](https://github.com/yanmxa) in [#740](https://github.com/genai-io/san/pull/740))
- Define file-backed session and event design ([@yanmxa](https://github.com/yanmxa) in [#736](https://github.com/genai-io/san/pull/736))
### Fixed
- Show a recap as soon as it is written while away ([@yanmxa](https://github.com/yanmxa) in [#748](https://github.com/genai-io/san/pull/748))
- Keep automatic recovery quiet and transient ([@yanmxa](https://github.com/yanmxa) in [#734](https://github.com/genai-io/san/pull/734))
- Follow conversational intent through action ([@yanmxa](https://github.com/yanmxa) in [#733](https://github.com/genai-io/san/pull/733))
- Move update notice above the input box ([@yanmxa](https://github.com/yanmxa) in [#732](https://github.com/genai-io/san/pull/732))
## [v1.25.1] - 2026-11-06

### Added
- Serve ACP sessions over stdio with native extensions, workers, and session controls ([@yanmxa](https://github.com/yanmxa) in [#723](https://github.com/genai-io/san/pull/723), [#729](https://github.com/genai-io/san/pull/729)).
- Show Copilot and ChatGPT subscription limits; configure Agent activity previews ([@yanmxa](https://github.com/yanmxa) in [#709](https://github.com/genai-io/san/pull/709), [#697](https://github.com/genai-io/san/pull/697), [#705](https://github.com/genai-io/san/pull/705)).
- Continue delegated sessions through SendMessage and recover background workers in their original sessions ([@yanmxa](https://github.com/yanmxa) in [#692](https://github.com/genai-io/san/pull/692), [#680](https://github.com/genai-io/san/pull/680)).

### Changed
- Share agent execution, permission, and compaction policies across entrypoints; reuse ACP runtimes ([@yanmxa](https://github.com/yanmxa) in [#717](https://github.com/genai-io/san/pull/717), [#718](https://github.com/genai-io/san/pull/718), [#721](https://github.com/genai-io/san/pull/721), [#725](https://github.com/genai-io/san/pull/725)).
- Stream session history loading and simplify task controls, tool output, and documentation ([@yanmxa](https://github.com/yanmxa) in [#690](https://github.com/genai-io/san/pull/690), [#679](https://github.com/genai-io/san/pull/679), [#669](https://github.com/genai-io/san/pull/669), [#728](https://github.com/genai-io/san/pull/728)).

### Fixed
- Route background Bash results to the owning agent and keep task identity and status consistent ([@yanmxa](https://github.com/yanmxa) in [#730](https://github.com/genai-io/san/pull/730), [#727](https://github.com/genai-io/san/pull/727)).
- Preserve queued input across cancellation and compaction; fence stale hooks and compaction requests ([@yanmxa](https://github.com/yanmxa) in [#714](https://github.com/genai-io/san/pull/714), [#691](https://github.com/genai-io/san/pull/691), [#712](https://github.com/genai-io/san/pull/712), [#720](https://github.com/genai-io/san/pull/720)).
- Correct CJK wrapping, resized history, image context, and subscription credential rotation ([@yanmxa](https://github.com/yanmxa) in [#707](https://github.com/genai-io/san/pull/707), [#698](https://github.com/genai-io/san/pull/698), [#673](https://github.com/genai-io/san/pull/673), [#689](https://github.com/genai-io/san/pull/689)).

## [v1.25.0] - 2026-10-23

### Added
- Fold a successful command; keep a failure's end as it interleaved ([@yanmxa](https://github.com/yanmxa) in [#667](https://github.com/genai-io/san/pull/667))
- Preview a command's last output lines, live and after ([@yanmxa](https://github.com/yanmxa) in [#663](https://github.com/genai-io/san/pull/663))
- Recap on return, Suggest as a cached side request ([@yanmxa](https://github.com/yanmxa) in [#662](https://github.com/genai-io/san/pull/662))
- /btw asks a side question the main agent never sees ([@yanmxa](https://github.com/yanmxa) in [#660](https://github.com/genai-io/san/pull/660))
- /name names the member; say when a session switch leaves the group ([@yanmxa](https://github.com/yanmxa) in [#659](https://github.com/genai-io/san/pull/659))
- One live indicator for every running state ([@yanmxa](https://github.com/yanmxa) in [#652](https://github.com/genai-io/san/pull/652))
### Changed
- Live marks breathe instead of blinking ([@yanmxa](https://github.com/yanmxa) in [#665](https://github.com/genai-io/san/pull/665))
### Fixed
- Time a queued tool call from its run, not the batch's announcement ([@yanmxa](https://github.com/yanmxa) in [#666](https://github.com/genai-io/san/pull/666))
- Follow symlinks in config folders; keep ~/.san links on save ([@yanmxa](https://github.com/yanmxa) in [#664](https://github.com/genai-io/san/pull/664))
- Paste into the free-text answer row ([@yanmxa](https://github.com/yanmxa) in [#661](https://github.com/genai-io/san/pull/661))
- Read refuses non-regular files; /clear and /resume forget touched files ([@yanmxa](https://github.com/yanmxa) in [#658](https://github.com/genai-io/san/pull/658))
- Close gaps in rule precedence, Bash allow matching and settings merge ([@yanmxa](https://github.com/yanmxa) in [#657](https://github.com/genai-io/san/pull/657))
- Close WebFetch DNS rebinding and a Windows job-kill race ([@yanmxa](https://github.com/yanmxa) in [#656](https://github.com/genai-io/san/pull/656))
- Merge secret writes with the file and surface store errors ([@yanmxa](https://github.com/yanmxa) in [#655](https://github.com/genai-io/san/pull/655))
- Settle model limits on vendors without a per-model lookup ([@yanmxa](https://github.com/yanmxa) in [#654](https://github.com/genai-io/san/pull/654))
- Stop wide rows flashing and frames copying into history ([@yanmxa](https://github.com/yanmxa) in [#653](https://github.com/genai-io/san/pull/653))
- Resume replays the whole conversation ([@yanmxa](https://github.com/yanmxa) in [#651](https://github.com/genai-io/san/pull/651))
- Compact instead of resending a request body too large to send ([@yanmxa](https://github.com/yanmxa) in [#650](https://github.com/genai-io/san/pull/650))
- Commit history by scrolling, and not twice on resize ([@yanmxa](https://github.com/yanmxa) in [#648](https://github.com/genai-io/san/pull/648))
- Show a running shell call's command ([@yanmxa](https://github.com/yanmxa) in [#647](https://github.com/genai-io/san/pull/647))
## [v1.24.4] - 2026-10-19

### Added
- Keep memory bookkeeping out of the chat; d changes a store's directory ([@yanmxa](https://github.com/yanmxa) in [#643](https://github.com/genai-io/san/pull/643))
- User + project auto-memory stores ([@yanmxa](https://github.com/yanmxa) in [#639](https://github.com/genai-io/san/pull/639))
- Check the index on write, stamp modified, work headless ([@yanmxa](https://github.com/yanmxa) in [#633](https://github.com/genai-io/san/pull/633))
- Split auto memory out of Evolve, Claude Code style ([@yanmxa](https://github.com/yanmxa) in [#631](https://github.com/genai-io/san/pull/631))
### Changed
- One source list per loader, plugins read settings ([@yanmxa](https://github.com/yanmxa) in [#638](https://github.com/genai-io/san/pull/638))
- Store transcripts in sdk-go's session log ([@yanmxa](https://github.com/yanmxa) in [#635](https://github.com/genai-io/san/pull/635))
- Sync sdk-go to main and follow its last review changes ([@yanmxa](https://github.com/yanmxa) in [#636](https://github.com/genai-io/san/pull/636))
- Adapt to sdk-go's package audit ([@yanmxa](https://github.com/yanmxa) in [#634](https://github.com/genai-io/san/pull/634))
- Sync sdk-go to main ([@yanmxa](https://github.com/yanmxa) in [#632](https://github.com/genai-io/san/pull/632))
- Pin bubbletea to the genai-io fork on v2.1.0 ([@yanmxa](https://github.com/yanmxa) in [#630](https://github.com/genai-io/san/pull/630))
- Retry dev tool installs and cache them ([@yanmxa](https://github.com/yanmxa) in [#629](https://github.com/genai-io/san/pull/629))
### Fixed
- One store per checkout behind a symlink, plus two small fixes ([@yanmxa](https://github.com/yanmxa) in [#641](https://github.com/genai-io/san/pull/641))
- Fall back when $EDITOR is missing; let the editor draw ([@yanmxa](https://github.com/yanmxa) in [#642](https://github.com/genai-io/san/pull/642))
- Keep the live content still while tools run ([@yanmxa](https://github.com/yanmxa) in [#640](https://github.com/genai-io/san/pull/640))
- Apply a folder's own configuration only once it is trusted ([@yanmxa](https://github.com/yanmxa) in [#637](https://github.com/genai-io/san/pull/637))
## [v1.24.3] - 2026-10-14

### Added
- Forward subagent interactions to the session UI ([@yanmxa](https://github.com/yanmxa) in [#623](https://github.com/genai-io/san/pull/623))

### Changed
- Keep native history across persistence and resume ([@yanmxa](https://github.com/yanmxa) in [#626](https://github.com/genai-io/san/pull/626))
- Unify durable writes and simplify ownership ([@yanmxa](https://github.com/yanmxa) in [#625](https://github.com/genai-io/san/pull/625))

### Fixed
- Isolate conversations and harden transcript replay ([@yanmxa](https://github.com/yanmxa) in [#627](https://github.com/genai-io/san/pull/627))
- Simplify the native transcript flow and session lifecycle ([@yanmxa](https://github.com/yanmxa) in [#624](https://github.com/genai-io/san/pull/624))
- Prevent headless streams from blocking on the outbox ([@yanmxa](https://github.com/yanmxa) in [#619](https://github.com/genai-io/san/pull/619))
- Simplify subagent configuration and surface failure reasons ([@yanmxa](https://github.com/yanmxa) in [#620](https://github.com/genai-io/san/pull/620))
- Stabilize terminal startup and streaming rendering ([@yanmxa](https://github.com/yanmxa) in [#618](https://github.com/genai-io/san/pull/618))

## [v1.24.2] - 2026-10-12

### Added
- Add an optional Git information bar to the TUI ([@yanmxa](https://github.com/yanmxa) in [#611](https://github.com/genai-io/san/pull/611))
- Inspect completed tool results in session history, including wrapped output and folded file diffs ([@yanmxa](https://github.com/yanmxa) in [#606](https://github.com/genai-io/san/pull/606))
- Add live workflow progress, command completion, quoted inputs, and immediate cancellation ([@yanmxa](https://github.com/yanmxa) in [#603](https://github.com/genai-io/san/pull/603))

### Changed
- Make Group and Evolve opt-in, enabling them when group participation or saved learning capabilities need them ([@yanmxa](https://github.com/yanmxa) in [#596](https://github.com/genai-io/san/pull/596))

### Fixed
- Preserve worker identities, activity, and runtime diagnostics; isolate worker cwd changes, tighten read-only Git checks, and report incomplete output logs ([@yanmxa](https://github.com/yanmxa) in [#615](https://github.com/genai-io/san/pull/615))
- Honor configured and requested subagent step budgets ([@yanmxa](https://github.com/yanmxa) in [#616](https://github.com/genai-io/san/pull/616))
- Keep subagent failures inspectable, preserve unfinished results, and retain sibling activity and group batch metadata ([@yanmxa](https://github.com/yanmxa) in [#614](https://github.com/genai-io/san/pull/614))
- Surface task notices and errors during inference without misrouting streamed output, and block compound shell redirects in explore mode ([@yanmxa](https://github.com/yanmxa) in [#613](https://github.com/genai-io/san/pull/613))
- Stabilize live task rendering and the footer, preserve command spacing, and retire workers after their completion notice appears ([@yanmxa](https://github.com/yanmxa) in [#610](https://github.com/genai-io/san/pull/610))
- Anchor the composer and preserve recent output across layout changes while bounding activity and canceling cleared history ([@yanmxa](https://github.com/yanmxa) in [#609](https://github.com/genai-io/san/pull/609))
- Keep background task status compact and readable ([@yanmxa](https://github.com/yanmxa) in [#608](https://github.com/genai-io/san/pull/608))
- Harden permissions, persistence, cron, and shell execution, including file paths and Windows output decoding ([@yanmxa](https://github.com/yanmxa) in [#607](https://github.com/genai-io/san/pull/607))
- Bound task tracker rows and keep parallel tool results paired with their calls ([@yanmxa](https://github.com/yanmxa) in [#605](https://github.com/genai-io/san/pull/605))
- Show built-in Agent permission modes, preserve configured tool toggles when mode names collide, and keep narrow-terminal previews readable ([@yanmxa](https://github.com/yanmxa) in [#604](https://github.com/genai-io/san/pull/604))

## [v1.24.1] - 2026-10-05

### Changed
- Redo the intro animation in a black-and-white comic style ([@yanmxa](https://github.com/yanmxa) in [#598](https://github.com/genai-io/san/pull/598))
## [v1.24.0] - 2026-10-01

### Added
- Sessions on one machine message each other ([@yanmxa](https://github.com/yanmxa) in [#586](https://github.com/genai-io/san/pull/586))
- Keep notices across a resume ([@yanmxa](https://github.com/yanmxa) in [#595](https://github.com/genai-io/san/pull/595))

## [v1.23.2] - 2026-10-01

### Changed
- One message queue, the SDK agent's ([@yanmxa](https://github.com/yanmxa) in [#589](https://github.com/genai-io/san/pull/589))
- Bump sdk-go to v0.7.7 ([@yanmxa](https://github.com/yanmxa) in [#593](https://github.com/genai-io/san/pull/593))
- Bump sdk-go to v0.8.0 ([@yanmxa](https://github.com/yanmxa) in [#594](https://github.com/genai-io/san/pull/594))

### Fixed
- A message sent right after Esc starts its turn ([@yanmxa](https://github.com/yanmxa) in [#592](https://github.com/genai-io/san/pull/592))
- Open Copilot's Responses-only models on Responses ([@yanmxa](https://github.com/yanmxa) in [#590](https://github.com/genai-io/san/pull/590))
- Tell the model not to redo work it delegated ([@yanmxa](https://github.com/yanmxa) in [#587](https://github.com/genai-io/san/pull/587))

## [v1.23.1] - 2026-09-28

### Changed
- Bump sdk-go to v0.7.2 — Anthropic caches the conversation ([@yanmxa](https://github.com/yanmxa) in [#584](https://github.com/genai-io/san/pull/584))
- Bump sdk-go to v0.7.1 ([@yanmxa](https://github.com/yanmxa) in [#581](https://github.com/genai-io/san/pull/581))
- Drop hand-rolled truncation and one-off seams ([@yanmxa](https://github.com/yanmxa) in [#576](https://github.com/genai-io/san/pull/576))
### Fixed
- Keep requests, instructions and files across compaction ([@yanmxa](https://github.com/yanmxa) in [#582](https://github.com/genai-io/san/pull/582))
- Cache a live model listing so the status bar sees its window ([@yanmxa](https://github.com/yanmxa) in [#583](https://github.com/genai-io/san/pull/583))
- Resuming a YOLO session keeps YOLO ([@yanmxa](https://github.com/yanmxa) in [#580](https://github.com/genai-io/san/pull/580))
- Keep the task verbatim across auto-compaction ([@yanmxa](https://github.com/yanmxa) in [#579](https://github.com/genai-io/san/pull/579))
- Ctrl+C on an empty prompt arms exit instead of clearing ([@yanmxa](https://github.com/yanmxa) in [#578](https://github.com/genai-io/san/pull/578))
- Label background rows by kind; progress counts the plan only ([@yanmxa](https://github.com/yanmxa) in [#577](https://github.com/genai-io/san/pull/577))
## [v1.23.0] - 2026-09-27

### Added
- Default Windows shells to PowerShell under Constrained Language Mode ([@yanmxa](https://github.com/yanmxa) in [#570](https://github.com/genai-io/san/pull/570))
- Unroll bounded workflow back edges into plain chains ([@yanmxa](https://github.com/yanmxa) in [#544](https://github.com/genai-io/san/pull/544))
- Persist workflow definitions and fan out a plan ([@yanmxa](https://github.com/yanmxa) in [#540](https://github.com/genai-io/san/pull/540))
- Add an auto-update switch to the General settings tab ([@yanmxa](https://github.com/yanmxa) in [#562](https://github.com/genai-io/san/pull/562))
- Run markdown-defined subagent graphs as one task ([@yanmxa](https://github.com/yanmxa) in [#538](https://github.com/genai-io/san/pull/538))
- Classify PowerShell commands in PowerShell's terms ([@yanmxa](https://github.com/yanmxa) in [#559](https://github.com/genai-io/san/pull/559))
- Add a PowerShell shell tool for Windows ([@yanmxa](https://github.com/yanmxa) in [#558](https://github.com/genai-io/san/pull/558))
- Rename `/config` to `/settings` ([@yanmxa](https://github.com/yanmxa) in [#561](https://github.com/genai-io/san/pull/561))
- Add a one-page autopilot panel with mission lifecycle and optional judge model ([@yanmxa](https://github.com/yanmxa) in [#560](https://github.com/genai-io/san/pull/560))

### Changed
- Remove unreachable code and single-implementation interfaces ([@yanmxa](https://github.com/yanmxa) in [#566](https://github.com/genai-io/san/pull/566))
- Exercise workflow tools through the real subagent executor ([@yanmxa](https://github.com/yanmxa) in [#545](https://github.com/genai-io/san/pull/545))
- Require sdk-go v0.7.0 ([@yanmxa](https://github.com/yanmxa) in [#554](https://github.com/genai-io/san/pull/554))

### Fixed
- Dock prompts at the composer while preserving the conversation ([@yanmxa](https://github.com/yanmxa) in [#573](https://github.com/genai-io/san/pull/573))
- Preserve Windows CRLF diff rows and diffs on resume ([@yanmxa](https://github.com/yanmxa) in [#572](https://github.com/genai-io/san/pull/572))
- Show conversation size over the model context window in the status readout ([@yanmxa](https://github.com/yanmxa) in [#571](https://github.com/genai-io/san/pull/571))
- Settle ponytail deferrals, wire subagent mode, and unify naming ([@yanmxa](https://github.com/yanmxa) in [#569](https://github.com/genai-io/san/pull/569))
- Save exact allow rules with “Always allow” permissions ([@yanmxa](https://github.com/yanmxa) in [#568](https://github.com/genai-io/san/pull/568))
- Make Enter activate the autopilot panel row and prevent the `/goal` acknowledgement from hanging ([@yanmxa](https://github.com/yanmxa) in [#565](https://github.com/genai-io/san/pull/565))
- Leave reply room before compacting the context window ([@yanmxa](https://github.com/yanmxa) in [#563](https://github.com/genai-io/san/pull/563))
- Terminate the complete Windows shell process tree ([@yanmxa](https://github.com/yanmxa) in [#557](https://github.com/genai-io/san/pull/557))
- Run Windows shell commands and hooks under a native shell ([@yanmxa](https://github.com/yanmxa) in [#556](https://github.com/genai-io/san/pull/556))

## [v1.22.11] - 2026-09-23

### Added
- Collapse reasoning into a summary line by default and bound the resume replay ([@zhujian7](https://github.com/zhujian7) in [#543](https://github.com/genai-io/san/pull/543))
- Keep model data in San and let the SDK keep protocols ([@yanmxa](https://github.com/yanmxa) in [#552](https://github.com/genai-io/san/pull/552))
- Record inference.failed so failed calls state their cause ([@yanmxa](https://github.com/yanmxa) in [#551](https://github.com/genai-io/san/pull/551))

### Changed
- Build the release signing key into the binary ([@yanmxa](https://github.com/yanmxa) in [#550](https://github.com/genai-io/san/pull/550))
- Drop the repeated tagline and fix the Aider link ([@yanmxa](https://github.com/yanmxa) in [#547](https://github.com/genai-io/san/pull/547))

### Fixed
- Drop the interrupt reminder and attach skills and memory once per conversation ([@yanmxa](https://github.com/yanmxa) in [#548](https://github.com/genai-io/san/pull/548))

## [v1.22.10] - 2026-09-21

### Added
- Credential form for Vertex — project in the clear, region, ADC hint ([@yanmxa](https://github.com/yanmxa) in [#536](https://github.com/genai-io/san/pull/536))
- Install only releases the project signed ([@yanmxa](https://github.com/yanmxa) in [#533](https://github.com/genai-io/san/pull/533))
- Install newer releases in the background and ask for a restart ([@yanmxa](https://github.com/yanmxa) in [#532](https://github.com/genai-io/san/pull/532))
- Serve Gemini through Vertex AI ([@yanmxa](https://github.com/yanmxa) in [#531](https://github.com/genai-io/san/pull/531))
### Changed
- Separate the engine from its instances in PROP-0001 ([@yanmxa](https://github.com/yanmxa) in [#537](https://github.com/genai-io/san/pull/537))
- Name tool subpackages after what they expose ([@yanmxa](https://github.com/yanmxa) in [#535](https://github.com/genai-io/san/pull/535))
- Point sdk-go at the v0.6.0 tag ([@yanmxa](https://github.com/yanmxa) in [#534](https://github.com/genai-io/san/pull/534))
- Say lean context, not small context ([@yanmxa](https://github.com/yanmxa) in [#530](https://github.com/genai-io/san/pull/530))
## [v1.22.9] - 2026-09-14

### Changed
- Bump the go-minor-and-patch group with 3 updates ([@dependabot[bot]](https://github.com/dependabot[bot]) in [#525](https://github.com/genai-io/san/pull/525))
## [v1.22.8] - 2026-09-14

### Changed
- Simplify MCP resource and prompt counts and reuse SDK test helpers ([@yanmxa](https://github.com/yanmxa) in [#510](https://github.com/genai-io/san/pull/510))
- Document the subagent workflow orchestration proposal ([@yanmxa](https://github.com/yanmxa) in [#513](https://github.com/genai-io/san/pull/513))
- Separate design proposals from decision records and consolidate translated documentation ([@yanmxa](https://github.com/yanmxa) in [#514](https://github.com/genai-io/san/pull/514))
- Build and lint with Go 1.27.1 ([@yanmxa](https://github.com/yanmxa) in [#516](https://github.com/genai-io/san/pull/516))

### Fixed
- Refresh the running agent's tools when an MCP server announces changes ([@yanmxa](https://github.com/yanmxa) in [#509](https://github.com/genai-io/san/pull/509))
- Open the sign-in page in the browser and report the current Codex client version ([@mannsion](https://github.com/mannsion) in [#515](https://github.com/genai-io/san/pull/515))
- Render every overlay in the alternate screen so closing a picker restores the transcript cleanly ([@yanmxa](https://github.com/yanmxa) in [#517](https://github.com/genai-io/san/pull/517))
- Serialize agent generations and preserve hook context, forked todos, and task metadata ([@yanmxa](https://github.com/yanmxa) in [#518](https://github.com/genai-io/san/pull/518))
- Persist every parallel tool-call result in session and subagent transcripts ([@yanmxa](https://github.com/yanmxa) in [#519](https://github.com/genai-io/san/pull/519))
- Use the resumed session's identity for hooks and task storage ([@yanmxa](https://github.com/yanmxa) in [#520](https://github.com/genai-io/san/pull/520))
- Keep Bash descriptions in balanced parentheses ([@yanmxa](https://github.com/yanmxa) in [#522](https://github.com/genai-io/san/pull/522))
- Prevent shrinking frames from duplicating scrollback and erase rewrapped rows correctly under tmux ([@yanmxa](https://github.com/yanmxa) in [#523](https://github.com/genai-io/san/pull/523))

## [v1.22.7] - 2026-09-07

### Changed
- Refactor(tool)!: permission is a gate, and five defects running it found ([@yanmxa](https://github.com/yanmxa) in [#504](https://github.com/genai-io/san/pull/504))
- Refactor(core)!: the loop's events are San's, not a translation of them ([@yanmxa](https://github.com/yanmxa) in [#503](https://github.com/genai-io/san/pull/503))
- Refactor(core)!: the response is ai.Response, so nothing flattens it back ([@yanmxa](https://github.com/yanmxa) in [#502](https://github.com/genai-io/san/pull/502))
- Refactor(core)!: the loop is the SDK's ([@yanmxa](https://github.com/yanmxa) in [#500](https://github.com/genai-io/san/pull/500))
- Refactor(core)!: the tool vocabulary is the SDK's ([@yanmxa](https://github.com/yanmxa) in [#499](https://github.com/genai-io/san/pull/499))
- Reach the model through one stream, not three ([@yanmxa](https://github.com/yanmxa) in [#495](https://github.com/genai-io/san/pull/495))
### Fixed
- Fix(app)!: the overflow guard stopped protecting the context window ([@yanmxa](https://github.com/yanmxa) in [#505](https://github.com/genai-io/san/pull/505))
- Three scrollback rendering defects found verifying #495 ([@yanmxa](https://github.com/yanmxa) in [#497](https://github.com/genai-io/san/pull/497))
## [v1.22.6] - 2026-08-31

### Added
- Adopt the AGENTS.md standard for project instructions ([@yanmxa](https://github.com/yanmxa) in [#492](https://github.com/genai-io/san/pull/492))
### Changed
- Bump the go-minor-and-patch group with 2 updates ([@dependabot[bot]](https://github.com/dependabot[bot]) in [#493](https://github.com/genai-io/san/pull/493))
- One subject per file, and one answer per question ([@yanmxa](https://github.com/yanmxa) in [#488](https://github.com/genai-io/san/pull/488))
- Tag releases automatically when the release PR merges ([@hchenxa](https://github.com/hchenxa) in [#491](https://github.com/genai-io/san/pull/491))
## [v1.22.5] - 2026-08-24

### Added
- Serve every provider through genai-io/sdk-go ([@yanmxa](https://github.com/yanmxa) in [#485](https://github.com/genai-io/san/pull/485))
### Changed
- Bump the go-minor-and-patch group across 1 directory with 11 updates ([@dependabot[bot]](https://github.com/dependabot[bot]) in [#487](https://github.com/genai-io/san/pull/487))
- Scan for reachable vulnerabilities and track Go dependencies ([@yanmxa](https://github.com/yanmxa) in [#482](https://github.com/genai-io/san/pull/482))
- Gate on errcheck and ineffassign ([@yanmxa](https://github.com/yanmxa) in [#481](https://github.com/genai-io/san/pull/481))
- Modernize Go idioms with the modernize analyzer ([@yanmxa](https://github.com/yanmxa) in [#483](https://github.com/genai-io/san/pull/483))
- Run CI on release PRs and request OWNERS review after it passes ([@hchenxa](https://github.com/hchenxa) in [#479](https://github.com/genai-io/san/pull/479))
### Fixed
- Refresh model catalogs against vendor docs and fix Claude 4.6+ thinking ([@yanmxa](https://github.com/yanmxa) in [#484](https://github.com/genai-io/san/pull/484))
- Stop overwriting settings when the file cannot be parsed ([@yanmxa](https://github.com/yanmxa) in [#480](https://github.com/genai-io/san/pull/480))
## [v1.22.4] - 2026-08-18

### Added
- Rename bypass permissions to YOLO mode, gate it from /config ([@yanmxa](https://github.com/yanmxa) in [#470](https://github.com/genai-io/san/pull/470))
### Fixed
- Derive current version from main.go to avoid re-releasing old versions ([@hchenxa](https://github.com/hchenxa) in [#476](https://github.com/genai-io/san/pull/476))
- Correct V4 pricing and default to the API's own thinking effort ([@yanmxa](https://github.com/yanmxa) in [#473](https://github.com/genai-io/san/pull/473))
## [v1.22.3] - 2026-08-11

### Added
- Add /context to show what fills the context window ([@yanmxa](https://github.com/yanmxa) in [#467](https://github.com/genai-io/san/pull/467))
- Add GitHub Copilot as a subscription provider ([@yanmxa](https://github.com/yanmxa) in [#466](https://github.com/genai-io/san/pull/466))
- Remove the stale workflows and use the san-ci to manage the issue and pr ([@hchenxa](https://github.com/hchenxa) in [#462](https://github.com/genai-io/san/pull/462))
### Fixed
- Fix the issues of failing to get the Merged PR info by release bot ([@hchenxa](https://github.com/hchenxa) in [#464](https://github.com/genai-io/san/pull/464))
## [v1.22.2] - 2026-08-04

### Added
- Hand image paths to text-only models instead of blocking the message ([@hsain9357](https://github.com/hsain9357) in [#439](https://github.com/genai-io/san/pull/439))
- Deliver background task results as soon as the conversation can accept them ([@yanmxa](https://github.com/yanmxa) in [#445](https://github.com/genai-io/san/pull/445))

### Changed
- Correct the slot table, mode table, and stale source references in the documentation ([@yanmxa](https://github.com/yanmxa) in [#447](https://github.com/genai-io/san/pull/447))

### Fixed
- Keep assistant text visible while a docked modal is open ([@yanmxa](https://github.com/yanmxa) in [#437](https://github.com/genai-io/san/pull/437))
- Tell the agent to continue working until the task is complete ([@yanmxa](https://github.com/yanmxa) in [#455](https://github.com/genai-io/san/pull/455))
- Keep input separators one column short of the terminal ([@yanmxa](https://github.com/yanmxa) in [#456](https://github.com/genai-io/san/pull/456))
- Report calls awaiting permission as waiting rather than running ([@yanmxa](https://github.com/yanmxa) in [#449](https://github.com/genai-io/san/pull/449))
- Preserve the permission gate when a `PreToolUse` hook allows a call ([@yanmxa](https://github.com/yanmxa) in [#446](https://github.com/genai-io/san/pull/446))
- Keep inlined image paths resolvable and honor `ProcessImageRefs` errors ([@yanmxa](https://github.com/yanmxa) in [#457](https://github.com/genai-io/san/pull/457))
- Let Shift+Tab cycle modes mid-turn and keep `-r` from demoting the mode ([@yanmxa](https://github.com/yanmxa) in [#459](https://github.com/genai-io/san/pull/459))
- Prevent narrowing the terminal from stranding frame rows, and count rewrapped rows from actual wrapping ([@yanmxa](https://github.com/yanmxa) in [befdd3a](https://github.com/genai-io/san/commit/befdd3ab06c892ebbd3b1e59738ebe8ede9b0c9a), [d459676](https://github.com/genai-io/san/commit/d459676978e2ce3e1bb7f13794e873495e324cf9))
- Keep input separators inside the terminal after resize corrections ([@yanmxa](https://github.com/yanmxa) in [5b383e2](https://github.com/genai-io/san/commit/5b383e281111d404a40273fa33cf9c58c28356ca), [a229b08](https://github.com/genai-io/san/commit/a229b0811cec12af38b1e2135f8b6a6bfe840b0f))

## [v1.22.1] - 2026-07-30

### Added
- Detect bare image paths when files are dragged into the terminal ([@hsain9357](https://github.com/hsain9357) in [#429](https://github.com/genai-io/san/pull/429))
- Show all files in `@` autocomplete while respecting `.gitignore` ([@hsain9357](https://github.com/hsain9357) in [#430](https://github.com/genai-io/san/pull/430))

### Changed
- Rebuild the website homepage around 三 ([@yanmxa](https://github.com/yanmxa) in [#426](https://github.com/genai-io/san/pull/426))
- Restructure the README around San's small, fast, and open design ([@yanmxa](https://github.com/yanmxa) in [#424](https://github.com/genai-io/san/pull/424))

### Fixed
- Make cancellation stop the agent loop ([@yanmxa](https://github.com/yanmxa) in [#434](https://github.com/genai-io/san/pull/434))
- Drop history images when the active model is text-only ([@hsain9357](https://github.com/hsain9357) in [#432](https://github.com/genai-io/san/pull/432))
- Align the composer cursor with wrapped input rows ([@yanmxa](https://github.com/yanmxa) in [#425](https://github.com/genai-io/san/pull/425))

## [v1.22.0] - 2026-07-24

### Added
- Add user-defined OpenAI- and Claude-compatible providers, configured with a base URL and API key ([@skeeey](https://github.com/skeeey) in [#404](https://github.com/genai-io/san/pull/404))
- Add `/simplify` as a built-in prompt command ([@yanmxa](https://github.com/yanmxa) in [#395](https://github.com/genai-io/san/pull/395))
- Show elapsed time and output size while Bash commands are running ([@yanmxa](https://github.com/yanmxa) in [#378](https://github.com/genai-io/san/pull/378))

### Changed
- Simplify agent selection around one implicit default runtime while preserving named custom agents and using unknown names as display labels ([@yanmxa](https://github.com/yanmxa) in [#410](https://github.com/genai-io/san/pull/410), [#417](https://github.com/genai-io/san/pull/417))
- Trim the built-in tool surface, consolidate Cron and task lookup actions, and ship optional Cron, task-tracker, and SendMessage tools disabled by default ([@yanmxa](https://github.com/yanmxa) in [#380](https://github.com/genai-io/san/pull/380), [#386](https://github.com/genai-io/san/pull/386), [#387](https://github.com/genai-io/san/pull/387))
- Rebuild `/tool` on the shared tabbed overlay and apply tool toggles on the next turn ([@yanmxa](https://github.com/yanmxa) in [#387](https://github.com/genai-io/san/pull/387))
- Reduce the system prompt and move tool-specific guidance into tool schemas ([@yanmxa](https://github.com/yanmxa) in [#390](https://github.com/genai-io/san/pull/390))
- Restrict bypass mode only with a root- and home-removal circuit breaker ([@yanmxa](https://github.com/yanmxa) in [#392](https://github.com/genai-io/san/pull/392))
- Nest and visually connect Bash and file results beneath their tool calls, with compact single-line Bash previews and full wrapped commands ([@yanmxa](https://github.com/yanmxa) in [#396](https://github.com/genai-io/san/pull/396), [#399](https://github.com/genai-io/san/pull/399), [#400](https://github.com/genai-io/san/pull/400), [#419](https://github.com/genai-io/san/pull/419))
- Expose Evolve through tool management and enable Autopilot Suggest by default while honoring explicit disablement ([@yanmxa](https://github.com/yanmxa) in [#419](https://github.com/genai-io/san/pull/419))

### Fixed
- Make Edit recover from whitespace mismatches and stale views, enforce current file observations, render inline diffs, and make Read truncation and empty-file results explicit ([@yanmxa](https://github.com/yanmxa) in [#388](https://github.com/genai-io/san/pull/388))
- Split agent stop control from spawning and stop background Bash process groups reliably ([@yanmxa](https://github.com/yanmxa) in [#393](https://github.com/genai-io/san/pull/393))
- Prevent stale, duplicated, reordered, or oversized commits from damaging native terminal scrollback ([@yanmxa](https://github.com/yanmxa) in [#401](https://github.com/genai-io/san/pull/401), [#403](https://github.com/genai-io/san/pull/403), [#405](https://github.com/genai-io/san/pull/405))
- Retry transient HTTP/2 and opaque stream-termination failures without retrying semantic or client errors ([@yanmxa](https://github.com/yanmxa) in [#406](https://github.com/genai-io/san/pull/406))
- Make MCP connections safe for concurrent per-agent use and preserve connection intent across reconnects, adoption, and reloads ([@hchenxa](https://github.com/hchenxa) in [#418](https://github.com/genai-io/san/pull/418))
- Honor globally disabled tools in subagents and avoid delegating clear, bounded work unnecessarily ([@yanmxa](https://github.com/yanmxa) in [#414](https://github.com/genai-io/san/pull/414))
- Preserve tool-result ordering by releasing queued input only after the complete tool-call batch finishes ([@yanmxa](https://github.com/yanmxa) in [#419](https://github.com/genai-io/san/pull/419))

## [v1.21.11] - 2026-07-21

### Added
- Add `/goal` for setting Autopilot goals and address related Autopilot defects ([@yanmxa](https://github.com/yanmxa) in [#349](https://github.com/genai-io/san/pull/349))
- Raise the Autopilot autonomy level ([@yanmxa](https://github.com/yanmxa) in [#347](https://github.com/genai-io/san/pull/347))
- Tint agent-owned tracker rows and fold finished-item overflow ([@yanmxa](https://github.com/yanmxa) in [#372](https://github.com/genai-io/san/pull/372))

### Changed
- Write files atomically through a shared helper ([@yanmxa](https://github.com/yanmxa) in [#354](https://github.com/genai-io/san/pull/354))

### Fixed
- Remove the streaming caret and its stranded vertical line ([@yanmxa](https://github.com/yanmxa) in [093765a](https://github.com/genai-io/san/commit/093765a231d0e7ec1628bfdd5949b9bd87a14b68), [7f5931a](https://github.com/genai-io/san/commit/7f5931a9a6594a07b2db11f3303374de2501f0fa))
- Prevent provider switches from crashing TUI cost accounting ([@yanmxa](https://github.com/yanmxa) in [#357](https://github.com/genai-io/san/pull/357))
- Keep MCP servers connected when the working directory changes ([@yanmxa](https://github.com/yanmxa) in [#361](https://github.com/genai-io/san/pull/361))
- Preserve plugin hooks across reloads ([@yanmxa](https://github.com/yanmxa) in [#362](https://github.com/genai-io/san/pull/362))
- Bound hooks awaited by the UI goroutine ([@yanmxa](https://github.com/yanmxa) in [#370](https://github.com/genai-io/san/pull/370))
- Rebuild damaged transcript indexes instead of hiding sessions ([@yanmxa](https://github.com/yanmxa) in [#363](https://github.com/genai-io/san/pull/363))
- Recover sessions with a torn final transcript record ([@yanmxa](https://github.com/yanmxa) in [#364](https://github.com/genai-io/san/pull/364))
- Keep lock-protected plugin state from escaping as live pointers ([@yanmxa](https://github.com/yanmxa) in [#366](https://github.com/genai-io/san/pull/366))
- Prevent MCP server teardown from freezing the TUI and agent ([@yanmxa](https://github.com/yanmxa) in [#367](https://github.com/genai-io/san/pull/367))
- Keep scheduled jobs in one San window from deleting another window's jobs ([@yanmxa](https://github.com/yanmxa) in [#371](https://github.com/genai-io/san/pull/371))
- Prevent a permission check from racing a mode switch ([@yanmxa](https://github.com/yanmxa) in [4b303c3](https://github.com/genai-io/san/commit/4b303c34736fb4480457514c883eecc05923d7f4))
- Measure TUI panel layouts in display columns ([@yanmxa](https://github.com/yanmxa) in [e16adfd](https://github.com/genai-io/san/commit/e16adfd3197ea92855196fdd28a415bc97821c90))
- Avoid signaling a reissued process group when stopping a task ([@yanmxa](https://github.com/yanmxa) in [f7d346b](https://github.com/genai-io/san/commit/f7d346ba1e2332000d027e44396a9a60e2afd2a1))
- Surface hooks that exit non-zero ([@yanmxa](https://github.com/yanmxa) in [970576f](https://github.com/genai-io/san/commit/970576f4c9db39e59b76bd279fcd28e24a0045d3))
- Keep `/fork` from writing fork history into its parent session ([@yanmxa](https://github.com/yanmxa) in [dc64c01](https://github.com/genai-io/san/commit/dc64c01271d9f6dbde1ec59008544277a9a549ae))
- Return a result and suppress `TurnEvent` when a turn fails ([@yanmxa](https://github.com/yanmxa) in [39794fd](https://github.com/genai-io/san/commit/39794fd2c23383a3ab886d63dd2e87827ff9942b), [81a2ef6](https://github.com/genai-io/san/commit/81a2ef62f74e713341af8c9c67e82de4b85005e6))
- Guard the package-level skill registry during concurrent reinitialization ([@yanmxa](https://github.com/yanmxa) in [4daeec4](https://github.com/genai-io/san/commit/4daeec4958166acce12e23e4247591aad846a113))
- Keep the task tracker parent-only for subagents ([@yanmxa](https://github.com/yanmxa) in [#373](https://github.com/genai-io/san/pull/373))
- Make graceful task stops complete gracefully and bound Bash task output ([@yanmxa](https://github.com/yanmxa) in [#350](https://github.com/genai-io/san/pull/350))
- Report model output whenever a turn exits ([@yanmxa](https://github.com/yanmxa) in [#351](https://github.com/genai-io/san/pull/351))
- Join tracker workers to task lifecycles rather than tool results ([@yanmxa](https://github.com/yanmxa) in [#348](https://github.com/genai-io/san/pull/348))
- Keep the tracker task list windowed on its newest items ([@yanmxa](https://github.com/yanmxa) in [#346](https://github.com/genai-io/san/pull/346))

## [v1.21.10] - 2026-07-20

### Fixed
- Derive tracker in-progress state from live executors ([@yanmxa](https://github.com/yanmxa) in [#342](https://github.com/genai-io/san/pull/342))
- Base auto-compaction on the full prompt, including cached tokens ([@yanmxa](https://github.com/yanmxa) in [#339](https://github.com/genai-io/san/pull/339))
- Bind Shift+Enter, place the real cursor, and size the input box by wrapping ([@yanmxa](https://github.com/yanmxa) in [#340](https://github.com/genai-io/san/pull/340))

## [v1.21.9] - 2026-07-20

### Added
- Support batched file edits and align the Edit tool with Pi format ([@yanmxa](https://github.com/yanmxa) in [#336](https://github.com/genai-io/san/pull/336))
- Release queued user messages at step boundaries and clarify background-agent output ([@yanmxa](https://github.com/yanmxa) in [#336](https://github.com/genai-io/san/pull/336))

### Changed
- Make built-in tools self-describing through their schemas ([@yanmxa](https://github.com/yanmxa) in [#331](https://github.com/genai-io/san/pull/331))
- Unify provider responses on the core inference response type ([@yanmxa](https://github.com/yanmxa) in [#332](https://github.com/genai-io/san/pull/332))
- Cache and compact session transcript indexes while simplifying session persistence ([@yanmxa](https://github.com/yanmxa) in [#334](https://github.com/genai-io/san/pull/334))
- Cap transcript index previews and reduce repeated conversation and agent rendering work ([@yanmxa](https://github.com/yanmxa) in [#335](https://github.com/genai-io/san/pull/335), [#336](https://github.com/genai-io/san/pull/336))
- Clarify the README, tool feedback, and subagent model-override documentation ([@yanmxa](https://github.com/yanmxa) in [#336](https://github.com/genai-io/san/pull/336))

### Fixed
- Synchronize provider state and model metadata ([@yanmxa](https://github.com/yanmxa) in [#333](https://github.com/genai-io/san/pull/333))
- Show queued messages when they are released and preserve Edit permission-rule path suggestions ([@yanmxa](https://github.com/yanmxa) in [#336](https://github.com/genai-io/san/pull/336))
- Preserve OpenAI reasoning summaries, auto-compaction progress, and the configured subagent model fallback ([@yanmxa](https://github.com/yanmxa) in [#336](https://github.com/genai-io/san/pull/336))

## [v1.21.8] - 2026-07-19

### Fixed
- Snapshot permission audit input before releasing the gate to prevent concurrent map access ([@yanmxa](https://github.com/yanmxa) in [#329](https://github.com/genai-io/san/pull/329))
- Inset and align the Bash prompt marker with result markers ([@yanmxa](https://github.com/yanmxa) in [9dbb4f5](https://github.com/genai-io/san/commit/9dbb4f59))

## [v1.21.7] - 2026-07-18

### Added
- Add JSON version output ([@hchenxa](https://github.com/hchenxa) in [#324](https://github.com/genai-io/san/pull/324))
- Add broker message routing and a flat subagent spawn-to-result model ([@yanmxa](https://github.com/yanmxa) in [bbde764](https://github.com/genai-io/san/commit/bbde7646))

### Changed
- Run subagents in the session working directory and simplify result delivery ([@yanmxa](https://github.com/yanmxa) in [63142c3](https://github.com/genai-io/san/commit/63142c30))
- Memoize model token limits per client ([@yanmxa](https://github.com/yanmxa) in [#322](https://github.com/genai-io/san/pull/322))

### Fixed
- Preserve live context and the agent chain across rebuilt sessions and restarts ([@yanmxa](https://github.com/yanmxa) in [b40d63e](https://github.com/genai-io/san/commit/b40d63e1))
- Give edit-mode subagents project instructions ([@yanmxa](https://github.com/yanmxa) in [31db935](https://github.com/genai-io/san/commit/31db935d))

## [v1.21.6] - 2026-07-18

### Added
- Render multi-line and long Bash commands as readable terminal blocks ([@yanmxa](https://github.com/yanmxa) in [#319](https://github.com/genai-io/san/pull/319))

## [v1.21.5] - 2026-07-17

### Added
- Add a dedicated `/evolve` panel for model-decided self-learning triggers ([@yanmxa](https://github.com/yanmxa) in [#311](https://github.com/genai-io/san/pull/311))
- Redesign queued-message interaction ([@yanmxa](https://github.com/yanmxa) in [#313](https://github.com/genai-io/san/pull/313))
- Add session naming features ([@hchenxa](https://github.com/hchenxa) in [3438c2c](https://github.com/genai-io/san/commit/3438c2c6))

### Changed
- Add contributor ladder documentation ([@yanmxa](https://github.com/yanmxa) in [#301](https://github.com/genai-io/san/pull/301))

### Fixed
- Fix agent timeout issue ([@hchenxa](https://github.com/hchenxa) in [66102d0](https://github.com/genai-io/san/commit/66102d0b))
- Fix installation issues when rate limited ([@hchenxa](https://github.com/hchenxa) in [1c879ae](https://github.com/genai-io/san/commit/1c879ae8))

## [v1.21.4] - 2026-07-11

### Added
- Discover OpenAI model reasoning capabilities dynamically ([@yanmxa](https://github.com/yanmxa) in [f67f5ba](https://github.com/genai-io/san/commit/f67f5bac15b47251031457021d6f4fe435c6df34))
- Show model descriptions in the provider picker ([@yanmxa](https://github.com/yanmxa) in [5e7d6b5](https://github.com/genai-io/san/commit/5e7d6b5612000493d3c3a5d8404fe8431d402836))

### Changed
- Resolve OpenAI reasoning capabilities live and simplify capability and authentication handling ([@yanmxa](https://github.com/yanmxa) in [0f6af4e](https://github.com/genai-io/san/commit/0f6af4ef825eb37372b004ef55c5fb2a5ad56a97))

## [v1.21.3] - 2026-07-10

### Added
- Guard Autopilot LLM steers with an immutable control-plane policy ([@yanmxa](https://github.com/yanmxa) in [26fc698](https://github.com/genai-io/san/commit/26fc698a5c1c310c95a0a79523687b8b119df2cb))

### Fixed
- Handle paste in the Autopilot overlay ([@yanmxa](https://github.com/yanmxa) in [160d772](https://github.com/genai-io/san/commit/160d772424f77cb0234402b9bae87119782c852c))
- Hold committed scrollback blocks visible across the print handoff ([@yanmxa](https://github.com/yanmxa) in [e02ed42](https://github.com/genai-io/san/commit/e02ed422d64c76c634cba4463049feefde99a9f4))

## [v1.21.2] - 2026-07-10

### Fixed
- Keep Autopilot system prompts session-scoped, preserve mission-only saves without rebuilding the reviewer, and refresh the Autopilot panel layout on terminal resize ([@yanmxa](https://github.com/yanmxa) in [339df84](https://github.com/genai-io/san/commit/339df8481d5c6ae3885c3d2a026ea7d47c591c96))
- Align the Autopilot continuation marker with tool-result trailers ([@yanmxa](https://github.com/yanmxa) in [d8bb6f6](https://github.com/genai-io/san/commit/d8bb6f64))
- Hide redundant successful Edit result summaries while keeping errors visible ([@yanmxa](https://github.com/yanmxa) in [787950b](https://github.com/genai-io/san/commit/787950bb))
- Thread Autopilot mission context into permission and bash prompt reviewers ([@yanmxa](https://github.com/yanmxa) in [2eb87bb](https://github.com/genai-io/san/commit/2eb87bb2))

## [v1.21.1] - 2026-07-10

### Changed
- Replace legacy PR workflows with the GitHub Apps flow ([@hchenxa](https://github.com/hchenxa) in [#291](https://github.com/genai-io/san/pull/291))
- Make the Autopilot mission dialog a direct editor with paste-friendly save, clear, and refine controls ([@yanmxa](https://github.com/yanmxa) in [#292](https://github.com/genai-io/san/pull/292))

## [v1.21.0] - 2026-07-09

### Added
- Add configurable Autopilot copilot settings, panel, and lifecycle steers ([@yanmxa](https://github.com/yanmxa) in [#286](https://github.com/genai-io/san/pull/286))
- Add Autopilot follow-ups with Suggest steer, hands-free start, and mission lifecycle ([@yanmxa](https://github.com/yanmxa) in [#287](https://github.com/genai-io/san/pull/287))

### Changed
- Improve Autopilot start flow and interactive bash handling ([@yanmxa](https://github.com/yanmxa) in [a320e52](https://github.com/genai-io/san/commit/a320e52c))

## [v1.20.11] - 2026-07-05

### Added
- Add comments in PRs when title lint fails ([@hchenxa](https://github.com/hchenxa) in [#281](https://github.com/genai-io/san/pull/281))

### Fixed
- Fix the chat window height ([@hchenxa](https://github.com/hchenxa) in [#283](https://github.com/genai-io/san/pull/283))
- Fix TUI display correctness across streaming, wrapping, and resume ([@yanmxa](https://github.com/yanmxa) in [#279](https://github.com/genai-io/san/pull/279))
- Order the tasks list by ID ([@hchenxa](https://github.com/hchenxa) in [#282](https://github.com/genai-io/san/pull/282))
- Correct the QA skill working path ([@hchenxa](https://github.com/hchenxa) in [#280](https://github.com/genai-io/san/pull/280))

## [v1.20.10] - 2026-07-05

### Added
- Auto-review permission mode ([@yanmxa](https://github.com/yanmxa) in [#270](https://github.com/genai-io/san/pull/270))
- Auto-review activity in the UI ([@yanmxa](https://github.com/yanmxa) in [#274](https://github.com/genai-io/san/pull/274))

### Changed
- Clarify codebase structure boundaries ([@yanmxa](https://github.com/yanmxa) in [#272](https://github.com/genai-io/san/pull/272))
- Render streaming markdown blocks off the UI goroutine ([@yanmxa](https://github.com/yanmxa) in [#275](https://github.com/genai-io/san/pull/275))
- Shorten the auto-review reason and scope per-frame result precompute ([@yanmxa](https://github.com/yanmxa) in [#276](https://github.com/genai-io/san/pull/276))
- Present the review mode to users as "Autopilot" and relax the judge ([@yanmxa](https://github.com/yanmxa) in [#277](https://github.com/genai-io/san/pull/277))

### Fixed
- Stop status-bar context limit flickering between provider windows ([@yanmxa](https://github.com/yanmxa) in [#271](https://github.com/genai-io/san/pull/271))

## [v1.20.9] - 2026-07-03

### Added
- ChatGPT subscription OAuth authentication for the OpenAI provider ([@yanmxa](https://github.com/yanmxa) in [#268](https://github.com/genai-io/san/pull/268))

## [v1.20.8] - 2026-07-03

### Added
- Binary self-update and upgrade support ([@hchenxa](https://github.com/hchenxa) in [#263](https://github.com/genai-io/san/pull/263))

### Fixed
- Keep interactive commands from hanging the TUI ([@yanmxa](https://github.com/yanmxa) in [#264](https://github.com/genai-io/san/pull/264))

## [v1.20.7] - 2026-06-27

### Added
- Chinese website translation ([@hchenxa](https://github.com/hchenxa) in [#251](https://github.com/genai-io/san/pull/251))

### Changed
- Refresh the README hero and consolidate intro copy ([@yanmxa](https://github.com/yanmxa) in [0274432](https://github.com/genai-io/san/commit/0274432e))
- Collapse the features overview image in README ([@yanmxa](https://github.com/yanmxa) in [041f730](https://github.com/genai-io/san/commit/041f730b))
- Fold the overview diagram under the open-architecture heading ([@yanmxa](https://github.com/yanmxa) in [5e9de7c](https://github.com/genai-io/san/commit/5e9de7c7))
- Drop the arrow in the overview-diagram summary ([@yanmxa](https://github.com/yanmxa) in [e4d971f](https://github.com/genai-io/san/commit/e4d971ff))

### Fixed
- Startup banner now visible from launch and tracks the selected model ([@yanmxa](https://github.com/yanmxa) in [3cb94e7](https://github.com/genai-io/san/commit/3cb94e7e))
- Defer the startup banner until a model is selected ([@yanmxa](https://github.com/yanmxa) in [be08db9](https://github.com/genai-io/san/commit/be08db9d))
- Hide the ctrl+o hint on frozen tool output ([@yanmxa](https://github.com/yanmxa) in [99914a3](https://github.com/genai-io/san/commit/99914a37))
- Stop re-rendering committed scrollback history ([@yanmxa](https://github.com/yanmxa) in [1b1ddb1](https://github.com/genai-io/san/commit/1b1ddb19))

## [v1.20.6] - 2026-06-18

### Added
- Subagent model overrides route across providers ([@yanmxa](https://github.com/yanmxa) in [#237](https://github.com/genai-io/san/pull/237))
- Z.ai GLM Coding Plan provider endpoint ([@wangke19](https://github.com/wangke19) in [#239](https://github.com/genai-io/san/pull/239))
- Agnes-AI provider ([@wangke19](https://github.com/wangke19) in [#236](https://github.com/genai-io/san/pull/236))

### Changed
- Add provider writing guide ([@onyx679](https://github.com/onyx679) in [#240](https://github.com/genai-io/san/pull/240))
- Document cross-provider model routing in the subagent guide ([@yanmxa](https://github.com/yanmxa) in [#237](https://github.com/genai-io/san/pull/237))
- Document `make ci` in contributing guide ([@onyx679](https://github.com/onyx679) in [#238](https://github.com/genai-io/san/pull/238))
- Guard release skill against running off main ([@yanmxa](https://github.com/yanmxa) in [#244](https://github.com/genai-io/san/pull/244))
- Add Product Hunt launch kit ([@yanmxa](https://github.com/yanmxa) in [88ccfbd](https://github.com/genai-io/san/commit/88ccfbd7))

### Fixed
- Resolve context window by model ID across all caches ([@yanmxa](https://github.com/yanmxa) in [#243](https://github.com/genai-io/san/pull/243))
- Gate vendor/model routing on registered providers ([@yanmxa](https://github.com/yanmxa) in [#237](https://github.com/genai-io/san/pull/237))
- Use ApplyPersonaOverlay and guard model override in `-p --persona` ([@dangpeng](https://github.com/dangpeng) in [#231](https://github.com/genai-io/san/pull/231))
- Make `--persona` take effect in `-p` print mode ([@dangpeng](https://github.com/dangpeng) in [#231](https://github.com/genai-io/san/pull/231))

## [v1.20.5] - 2026-06-16

### Fixed
- Split cached prompt tokens from fresh input for OpenAI-compatible providers, so per-turn input usage no longer multi-counts the re-read cache and cost applies the cache-read rate ([@yanmxa](https://github.com/yanmxa) in [#234](https://github.com/genai-io/san/pull/234))

## [v1.20.4] - 2026-06-16

### Fixed
- Truncate by display width so CJK rows don't overflow ([@yanmxa](https://github.com/yanmxa) in [6685385](https://github.com/genai-io/san/commit/66853859))
- Stop ToolToggleMsg from leaking into sub-model routing ([@yanmxa](https://github.com/yanmxa) in [9aaf344](https://github.com/genai-io/san/commit/9aaf3448))
- Enable Ctrl+V paste to API key input ([@dangpeng](https://github.com/dangpeng) in [edbe190](https://github.com/genai-io/san/commit/edbe1907))
- Count cached system prompt in context usage ([@yanmxa](https://github.com/yanmxa) in [3804db8](https://github.com/genai-io/san/commit/3804db85))
- Keep conversation cost across compaction ([@yanmxa](https://github.com/yanmxa) in [07bdce3](https://github.com/genai-io/san/commit/07bdce37))
- Clear native scrollback on /clear ([@yanmxa](https://github.com/yanmxa) in [2b94daa](https://github.com/genai-io/san/commit/2b94daa9))
- Exclude system-reminder blocks from resumed display text ([@yanmxa](https://github.com/yanmxa) in [7790790](https://github.com/genai-io/san/commit/77907907))
- Stop reprinting the brand banner on model switch ([@yanmxa](https://github.com/yanmxa) in [dfe0b71](https://github.com/genai-io/san/commit/dfe0b71c))
- Always treat typed keys as search in list selectors ([@yanmxa](https://github.com/yanmxa) in [e6cca10](https://github.com/genai-io/san/commit/e6cca107))
- Hold images back from text-only models instead of erroring ([@yanmxa](https://github.com/yanmxa) in [75fbe58](https://github.com/genai-io/san/commit/75fbe581))

## [v1.20.3] - 2026-06-15

### Fixed
- Sanitize plugin MCP server names to avoid invalid LLM tool names ([@yanmxa](https://github.com/yanmxa) in [822c400](https://github.com/genai-io/san/commit/822c4008))
- Deduplicate installed plugin entries, inline action status, fix list layout ([@yanmxa](https://github.com/yanmxa) in [2d21022](https://github.com/genai-io/san/commit/2d210229))
- Forward MCP server stderr to the log instead of the terminal ([@yanmxa](https://github.com/yanmxa) in [ea8fc5e](https://github.com/genai-io/san/commit/ea8fc5e1))
- Don't re-sync marketplace on plugin install; keep spinner inline ([@yanmxa](https://github.com/yanmxa) in [c4dafc3](https://github.com/genai-io/san/commit/c4dafc34))
- Source plugin skills from the enabled-plugin registry instead of all loaded plugins ([@yanmxa](https://github.com/yanmxa) in [#213](https://github.com/genai-io/san/pull/213))

## [v1.20.2] - 2026-06-13

### Added
- Persona system: switchable bundles of custom prompt parts (identity/behavior/rules), bundled skills, settings overlay, and a subagent allow-list. `/persona <name>` switches directly; bare `/persona` opens an interactive picker (Enter to switch, Ctrl+O to open files, Ctrl+D to delete). `/identity` is now a `/persona` alias. ([@yanmxa](https://github.com/yanmxa) in [f4947cf](https://github.com/genai-io/san/commit/f4947cf), [9ff746f](https://github.com/genai-io/san/commit/9ff746f), [317c9fd](https://github.com/genai-io/san/commit/317c9fd), [5f0cf63](https://github.com/genai-io/san/commit/5f0cf63), [33ebb6f](https://github.com/genai-io/san/commit/33ebb6f), [cc2fa45](https://github.com/genai-io/san/commit/cc2fa45), [befb2fa](https://github.com/genai-io/san/commit/befb2fa), [ef9b407](https://github.com/genai-io/san/commit/ef9b407), [ac90b90](https://github.com/genai-io/san/commit/ac90b90), [f262ed3](https://github.com/genai-io/san/commit/f262ed3)))
- PreToolUse hook: run hooks in the main-session tool path before permission checks and execution ([@zhfeng](https://github.com/zhfeng) in [cdaee75](https://github.com/genai-io/san/commit/cdaee75))

### Changed
- Split monolithic `on_provider.go` into convention-named siblings by concern (select, credentials, connect, nav, data, types) ([@yanmxa](https://github.com/yanmxa) in [9e239ca](https://github.com/genai-io/san/commit/9e239ca))
- Merge prompt template files to mirror the four system-prompt parts ([@yanmxa](https://github.com/yanmxa) in [a2cbaec](https://github.com/genai-io/san/commit/a2cbaec))
- Tune system-prompt content: align security stance, deduplicate reversibility rules, rename "Behavior" to "Honesty" ([@yanmxa](https://github.com/yanmxa) in [4be9d29](https://github.com/genai-io/san/commit/4be9d29))
- Drop legacy identity back-compat and remove dead identity selector / `internal/identity` package ([@yanmxa](https://github.com/yanmxa) in [029e021](https://github.com/genai-io/san/commit/029e021), [6bbdc21](https://github.com/genai-io/san/commit/6bbdc21))
- Split installation instructions by platform in README and site ([@yanmxa](https://github.com/yanmxa) in [80a452f](https://github.com/genai-io/san/commit/80a452f))
- Move persona design note from active notes into `docs/concepts` ([@yanmxa](https://github.com/yanmxa) in [0901aa9](https://github.com/genai-io/san/commit/0901aa9))

### Fixed
- PreToolUse permission edge cases: skip decider when hook forces a prompt, let "ask" reach the user, consistent "blocked:" error prefix ([@yanmxa](https://github.com/yanmxa) in [c73525e](https://github.com/genai-io/san/commit/c73525e))
- `make install` replaces the binary via a fresh inode to fix macOS AMFI code-signature cache rejection ([@yanmxa](https://github.com/yanmxa) in [6bf0277](https://github.com/genai-io/san/commit/6bf0277))
- Persona switch persists at the correct scope when a project-pinned persona is active ([@yanmxa](https://github.com/yanmxa) in [99473ab](https://github.com/genai-io/san/commit/99473ab))

## [v1.20.1] - 2026-06-11

### Added
- Volcengine Ark LLM provider ([@zhfeng](https://github.com/zhfeng) in [#178](https://github.com/genai-io/san/pull/178))
- Windows PowerShell installer and zip release artifacts ([@yanmxa](https://github.com/yanmxa) in [#159](https://github.com/genai-io/san/pull/159))
- Appearance panel to switch color theme in TUI ([@yanmxa](https://github.com/yanmxa) in [#149](https://github.com/genai-io/san/pull/149))
- Ctrl+D to remove API key with confirmation ([@zhfeng](https://github.com/zhfeng) in [#158](https://github.com/genai-io/san/pull/158))
- Ctrl+E to edit API key in place ([@laisongls](https://github.com/laisongls) in [#154](https://github.com/genai-io/san/pull/154))
- Windows builds in release artifacts ([@zhfeng](https://github.com/zhfeng) in [#148](https://github.com/genai-io/san/pull/148))
- Persona system design documentation ([@yanmxa](https://github.com/yanmxa) in [#144](https://github.com/genai-io/san/pull/144))

### Changed
- Simplify system prompt to four-part structure ([@yanmxa](https://github.com/yanmxa) in [#171](https://github.com/genai-io/san/pull/171))
- Derive provider list from LLM registry instead of embedded catalog ([@zhfeng](https://github.com/zhfeng) in [#151](https://github.com/genai-io/san/pull/151))
- Unify and deduplicate message, agent, and tool types across the codebase ([@yanmxa](https://github.com/yanmxa) in [#132](https://github.com/genai-io/san/pull/132), [#138](https://github.com/genai-io/san/pull/138), [#139](https://github.com/genai-io/san/pull/139), [#141](https://github.com/genai-io/san/pull/141))
- Remove dead fields: `Config.Color`, `Message.Meta`, `HookInput.IsInterrupt`, `SessionPermissions.IsBypassAvailable` ([@yanmxa](https://github.com/yanmxa) in [#140](https://github.com/genai-io/san/pull/140), [#137](https://github.com/genai-io/san/pull/137), [#146](https://github.com/genai-io/san/pull/146), [#142](https://github.com/genai-io/san/pull/142))
- Unify token-usage naming; report agent input/output separately ([@yanmxa](https://github.com/yanmxa) in [#136](https://github.com/genai-io/san/pull/136))
- Rename compaction `Focus` to `SummaryFocus` ([@yanmxa](https://github.com/yanmxa) in [#143](https://github.com/genai-io/san/pull/143))
- Drop `Message.From`, pass agent ID to `MessageEvent` explicitly ([@yanmxa](https://github.com/yanmxa) in [#147](https://github.com/genai-io/san/pull/147))
- Update provider documentation ([@wangke19](https://github.com/wangke19) in [#174](https://github.com/genai-io/san/pull/174))

### Fixed
- Sync install.ps1 logic with install.sh ([@lonicerae](https://github.com/lonicerae) in [cd8f81d](https://github.com/genai-io/san/commit/cd8f81d))
- Install script hardening ([@lonicerae](https://github.com/lonicerae) in [#162](https://github.com/genai-io/san/pull/162))
- Clear runtime model/provider state on credential removal ([@skeeey](https://github.com/skeeey) in [#161](https://github.com/genai-io/san/pull/161))
- Persist OLLAMA_BASE_URL across sessions ([@lonicerae](https://github.com/lonicerae) in [#122](https://github.com/genai-io/san/pull/122))
- Add Mimo provider to UI list and resolve base URL from secrets ([@zhfeng](https://github.com/zhfeng) in [#150](https://github.com/genai-io/san/pull/150))
- Update welcome header model name on model switch ([@zhfeng](https://github.com/zhfeng) in [#153](https://github.com/genai-io/san/pull/153))
- Skip pages deploy workflow in forked repos ([@zhfeng](https://github.com/zhfeng) in [#145](https://github.com/genai-io/san/pull/145))
- Fix flaky concurrency-cap retry test hang ([@yanmxa](https://github.com/yanmxa) in [#135](https://github.com/genai-io/san/pull/135))

## [v1.20.0] - 2026-06-06

### Added
- Xiaomi MiMo LLM provider ([@zhfeng](https://github.com/zhfeng) in [#106](https://github.com/genai-io/san/pull/106))
- SenseNova (商汤日日新) LLM provider ([@wangke19](https://github.com/wangke19) in [#115](https://github.com/genai-io/san/pull/115))
- Ollama as LLM provider ([@zhiweiyin](https://github.com/zhiweiyin) in [#90](https://github.com/genai-io/san/pull/90))
- Blank model selection via blank input in TUI ([@hchenxa](https://github.com/hchenxa) in [#85](https://github.com/genai-io/san/pull/85))
- Inspector user guide in English and Chinese ([@ldpliu](https://github.com/ldpliu) in [#86](https://github.com/genai-io/san/pull/86))
- WeChat 公众号 and Slack QR codes in the community section ([@yanmxa](https://github.com/yanmxa) in [#104](https://github.com/genai-io/san/pull/104))

### Changed
- **Breaking:** Rename project from gen-code/gen to san (三) ([@yanmxa](https://github.com/yanmxa) in [#96](https://github.com/genai-io/san/pull/96))
- Website: reposition as a unified agent runtime; editorial-terminal landing fused with the animated intro ([@yanmxa](https://github.com/yanmxa) in [#93](https://github.com/genai-io/san/pull/93), [#100](https://github.com/genai-io/san/pull/100))
- Rename the in-turn loop counter to "steps", reserve "turn" for the Think→Act cycle ([@yanmxa](https://github.com/yanmxa) in [#94](https://github.com/genai-io/san/pull/94))
- Merge LLM ClientFactory + Setup into a single Conn handle ([@yanmxa](https://github.com/yanmxa) in [#116](https://github.com/genai-io/san/pull/116))
- Move plugin install + marketplace-sync orchestration into internal/plugin ([@yanmxa](https://github.com/yanmxa) in [#125](https://github.com/genai-io/san/pull/125))
- Unify selector list-filter method to updateFilter ([@yanmxa](https://github.com/yanmxa) in [#124](https://github.com/genai-io/san/pull/124))
- Display timestamps in a more readable format ([@lonicerae](https://github.com/lonicerae) in [#117](https://github.com/genai-io/san/pull/117))
- Report test coverage to Codecov; add Go Report Card and Codecov badges ([@yanmxa](https://github.com/yanmxa) in [#128](https://github.com/genai-io/san/pull/128))
- Harden CI: PR commands, title lint, stale bot, and dependabot ([@ldpliu](https://github.com/ldpliu) in [#103](https://github.com/genai-io/san/pull/103))

### Fixed
- Banner shows model display name, status bar shows model ID ([@yanmxa](https://github.com/yanmxa) in [#101](https://github.com/genai-io/san/pull/101))
- Persist provider base URLs and Vertex region/project across sessions ([@yanmxa](https://github.com/yanmxa) in [#107](https://github.com/genai-io/san/pull/107))
- Disable cgo for static builds to support older glibc ([@yanmxa](https://github.com/yanmxa) in [#109](https://github.com/genai-io/san/pull/109))
- Clean up gen-code/gen legacy references in code, docs, and assets ([@yanmxa](https://github.com/yanmxa) in [#97](https://github.com/genai-io/san/pull/97))
- Drop gen backward compatibility, finish rebrand touches ([@yanmxa](https://github.com/yanmxa) in [#98](https://github.com/genai-io/san/pull/98))

## [v1.19.3] - 2026-06-03

### Added
- Scroll command suggestions in TUI ([@hchenxa](https://github.com/hchenxa) in [9dbb55a](https://github.com/genai-io/san/commit/9dbb55a))
- Quit/exit commands ([@hchenxa](https://github.com/hchenxa) in [#83](https://github.com/genai-io/san/pull/83))
- OWNERS file ([@hchenxa](https://github.com/hchenxa) in [9dbb55a](https://github.com/genai-io/san/commit/9dbb55a))

## [v1.19.2] - 2026-06-02

### Added
- Self-learning system: L1 background reviewer, project-partitioned memory store, skill_manage tool, action permission system, and runtime UI with braille progress spinner
- /config Self-Learning panel with extensible layout, scope/value controls, and persistence
- Skip `<system-reminder>` blocks during compaction and re-attach them after
- Inspector: expandable active message chain rows
- Landing page with GitHub Pages deploy, Getting Started page, and Chinese README

### Changed
- Rename compaction `BoundaryID` to `SummaryMessageID` across transcript and compact packages
- Rename provider `IsBusy`→`IsConnecting` and spinner tick→`ProviderConnectingMsg`
- Rename reminder helpers for clarity (`RefreshSystemReminders`→`RequeueSystemReminders`, etc.)
- Tighten system-reminders guideline to two bullets
- Simplify `waitForInput` with an `ingestBatch` helper
- Self-learn refactors: invert permission polarity to deny-encoded defaults, structured recap from action log, dead export cleanup

### Fixed
- Self-learn: config persistence, lifecycle hardening, CI layer violations, security and correctness fixes
- Compaction: use ≡ icon, show summary as system notice (not user turn), drop completed SESSION SUMMARY box, unify manual /compact in place, record summary + boundary in transcript, robust reminder stripping
- Provider: single-flight connect/refresh, drop dead style branch, tidy list layout with animated refresh status
- Windows: handle drive letter and backslash in session path encoding; make build compile by isolating Unix-only syscalls; handle-based kill with group-aware shutdowns
- Drop unused `path/filepath` import in session package

## [v1.19.1] - 2026-05-23

### Fixed
- Broaden @-file recall, cache scans, and smooth viewport in suggest

## [v1.19.0] - 2026-05-23

### Added
- Welcome splash screen with ❭ input prompt glyph
- "auto" theme to match terminal appearance automatically (zhujian)
- Persist thinking effort per model across launches
- Concept documentation: data-flow (en + zh), rendering (en + zh)

### Changed
- Rotate the thinking spinner and agent task indicator instead of flickering
- Cancel/interrupt flow: quiescence handshake, pending latch, defensive fixes across agent/llm/conv layers
- Refactor app model: split model.go (1103 lines) and update.go (821 lines)
- Collapse submit-path indirection; centralize agent submission into SubmitToAgent
- Drop Service interfaces across 7 packages; use concrete types (session, subagent, skill, plugin, mcp, hook)
- Rename Command* → SlashCommand*, overlay → popup, Pairs → InlinedResults, for clarity
- Restructure docs into goal-axis taxonomy with per-package contracts

### Fixed
- Drop thinking-only assistant messages before sending to LLM
- /agent and /skills tab switching skips empty tabs despite help hint (zhujian)
- Preserve old agent IDs across ResyncMessages reconciliation
- Skip interrupt marker in ExtractLastUserText
- Wake Update loop on background hub events
- Remove dead autoTheme variable from theme init (zhujian)

## [v1.18.0] - 2026-05-17

### Added
- Add native DeepSeek provider with updated model catalog and V4 readiness checks (zhujian)
- Add Claude model catalog updates including 1M context support (zhujian)
- Add trace recorder for inference, system, tools, and content provenance (Meng Yan)
- Add web viewer for session tracing and inspection (Meng Yan)

### Changed
- Rename trace concepts to inspector and update related system prompts (Meng Yan)
- Unify record/payload naming and append-only transcript persistence with fsync batching (Meng Yan)
- Refine README feature, usage, configuration, skills, extensions, and open-architecture documentation (Meng Yan)

### Fixed
- Canonicalize `/model` command usage and remove the `/provider` alias (zhujian, Meng Yan)
- Fix stable message IDs, unconditional state patches, and early `session.started` telemetry writes (Meng Yan)
- Escape session IDs in the viewer and deduplicate SSE records across reconnects (Meng Yan)
- Address DeepSeek provider review feedback (zhujian)

## [v1.17.4] - 2026-05-06

### Changed
- Simplify input queue to single-source-of-truth FIFO model, removing SentToInbox/WaitingCount tracking and the "waiting" badge

## [v1.17.3] - 2026-05-06

### Added
- Tavily search provider

### Changed
- Rename BigModel provider display to Z.ai (GLM series)

### Fixed
- Restore Exa search provider after MCP endpoint changes

## [v1.17.2] - 2026-05-06

### Added
- BigModel (Zhipu GLM) LLM provider

### Changed
- Add queue depth metrics and improve queue processing

## [v1.17.1] - 2026-05-05

### Added
- Manual feature documentation for v1.17

### Changed
- Remove dead code and modernize Go patterns

## [v1.17.0] - 2026-05-04

### Added
- Reminder system for proactive context injection during agent execution

### Changed
- Streamlined extensibility documentation in README
- Updated benchmark documentation title
- Updated CHANGELOG with latest changes

## [v1.16.0] - 2026-05-04

### Added
- Open Identity: configurable assistant personas as markdown files at user or project scope; switch with `/identity`. Built-in `identity create` / `identity edit` workflows and auto-generated user-level template.
- Structured system prompt catalog: layered Slot/Section model with hot-patching (`Use` / `Drop` / `Refresh`).
- Reusable panel rendering for input-view selectors.

### Changed
- System prompt assembly refactored around `Section` and `Scope` types; subagent identity is replaced rather than overlaid.
- Documentation reorganized; new `docs/system-prompt.md` consolidates prompt design.

### Removed
- Agent fork mode (`Agent(fork: true)`) — subagents always start with fresh context.
- Legacy prompt template files (`base.txt`, `tools-*.txt`); replaced by `prompts/identity.txt`, `prompts/policy.txt`, `prompts/guidelines/*.txt`.

## [v1.15.14] - 2026-05-02

### Fixed
- Operation mode indicator icon and hint text.

## [v1.15.13] - 2026-05-02

### Removed
- Obsolete permission documentation.

## [v1.15.12] - 2026-05-02

### Added
- Permission system with mode-based access control for agents and tools.
- Subagent matching and routing logic.
- Permission docs (`docs/claude-permission.md`, `docs/san-permission.md`).

### Changed
- Subagent executor / loader / registry refactored for type safety.
- Improved bash AST parsing and settings merger.

## [v1.15.11] - 2026-05-01

### Added
- Permission modes for agent execution: `explore`, `edit`, `default`.
- Agent name display logic with generic vs. custom name handling.

### Changed
- Renamed `continueagent` to `continuation`; removed deferred tool.
- Improved progress tracking and queue preview UX.

## [v1.15.10] - 2026-05-01

### Fixed
- Test signatures aligned with updated `renderTask` and queue preview design.

## [v1.15.9] - 2026-05-01

### Added
- Queue methods `DequeuePending` and `RemoveSentToInbox` for precise sent-item lifecycle.
- `HandleAgentMessage` for processing agent-injected user messages.

### Fixed
- Queue input injection: properly remove injected queued items and hold turn boundary until agent confirms.

## [v1.15.8] - 2026-04-30

### Added
- Queue selection: `Up` / `Down` navigate between queue items and history entries.
- OpenAI model token limits fetched from official docs with caching.

### Changed
- Tool execution: parallel only for read-only batches; sequential when side effects are possible.
- Edit tool: clearer error messages when `old_string` is missing or non-unique.
- System prompts: clarify that dependent tool calls must not be batched.
- Queue selected-item styling.

### Fixed
- Release workflow: full git history checkout for CHANGELOG section parsing.

## [v1.15.7] - 2026-04-30

### Changed
- Bind thinking effort to `Ctrl+T`.

### Fixed
- Conversation message handling.

## [v1.15.6] - 2026-04-29

### Fixed
- Min / max item constraints in `AskUserQuestion` schemas.

### Changed
- Release metadata.

## [v1.15.5] - 2026-04-26

### Removed
- Timer model render.

## [v1.15.4] - 2026-04-25

### Added
- MiniMax LLM provider (M2.x family, including Highspeed variants).

### Changed
- README updated with MiniMax provider information.

## [v1.15.3] - 2026-04-25

### Changed
- Refactored Anthropic and OpenAI clients with catalog support.
- Added catalog tests for Anthropic and OpenAI providers.

### Removed
- Thinking-level handling and related model configuration.

### Fixed
- Vertex AI integration for Anthropic models.

## [v1.15.2] - 2026-04-24

### Changed
- CI: use the current changelog section as release notes.
- Build: add `release-push` make target.

### Fixed
- v1.15.1 release notes show only the current version section.

## [v1.15.1] - 2026-04-24

### Fixed
- Hide queue badges and preview entries for items already sent.
- Keep queue selection focused on the last pending item; exit selection when no longer pending.
- Preserve assistant tool-call rendering while tool results are still arriving.
- Summarize repeated tool calls instead of duplicating output.
- Attach `CHANGELOG.md` to GitHub release artifacts.

## [v1.15.0] - 2026-04-24

### Added
- MiniMax provider (initial integration: API key, catalog, client).
- LLM cost tracking via `Money` and `Cost` types.
- Per-message cost tracking in conversations.
- Provider selection and model enrichment.

### Fixed
- API compatibility error handling.
