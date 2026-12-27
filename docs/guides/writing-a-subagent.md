# Writing a Subagent

A subagent definition is a markdown file providing a system prompt, tool subset,
and permission mode for isolated tasks launched via the `Subagent` tool.

## Where to Put It

| Scope | Path |
|---|---|
| Project | `<project>/.san/agents/<name>.md` |
| User | `~/.san/agents/<name>.md` |
| Claude-compat | `<project>/.claude/agents/<name>.md`, `~/.claude/agents/<name>.md` |

Priority: project `.san` > user `~/.san` > project `.claude` > user `~/.claude` > plugins.

## Example

`./.san/agents/test-runner.md`:

```markdown
---
name: test-runner
description: Run the test suite and surface failures
allow_tools: [Bash, Read]
mode: bypass
---

Detect the project's test command, run it, and report only failing tests with
`file:line` and one-line causes (or "all green").
```

## Frontmatter Fields

| Field | Required | Purpose |
|---|---|---|
| `name` | yes | Definition name; pass it in `Subagent(name=...)` to load this config. |
| `description` | yes | Helps the main model decide when to delegate to this agent. |
| `allow_tools` | no | Allowed tools or `mcp__<server>__*` server wildcards (aliases: `allowed-tools`, `tools`). |
| `deny_tools` | no | Excluded tools, `mcp__<server>__*` wildcards, or `Tool(pattern)` rules (wins over `allow_tools`). |
| `mode` | no | `default`, `explore`, `edit` (`acceptEdits`), or `bypassPermissions` (alias: `permission-mode`). |
| `model` | no | `inherit` (default), alias/bare ID on parent provider, or `vendor/model` on a connected provider. |
| `max-steps` | no | Maximum LLM steps; default `500` (alias: `max_steps`). |
| `skills` | no | Skills preloaded into the agent charter. |

## Permission Modes

| Mode | Behavior |
|---|---|
| `explore` | Read-only; mutating tools are excluded. |
| `default` | Reads allowed; prompts become `deny` unless matched by `allow_tools` (interactive foreground/TUI workers forward prompts to the UI). |
| `edit` | `Edit`/`Write` allowed; other gated tools prompt/deny. |
| `bypassPermissions` | Allows everything after `deny_tools` except root/home removal. |

Both `Subagent` and `Peer` are parent-only: subagents cannot spawn child
agents or message horizontal peers/Desk, and return findings on completion.

## Managing Subagents

The main agent manages workers through the single 5-action `Subagent` tool,
addressed solely by `name`:

| Action | Behavior |
|---|---|
| `Subagent(action="start", name=..., prompt=...)` | Default action. Launches a new foreground or background (`run_in_background: true`) subagent. Matching a predefined name loads its definition. |
| `Subagent(action="continue", name=..., prompt=...)` | Steers a running subagent with new instructions, or resumes an idle/failed one in its original session. |
| `Subagent(action="inspect", name=...)` | Read-only check of status, steps, output, and transcript path. |
| `Subagent(action="list")` | Read-only list of subagents in the current session. |
| `Subagent(action="kill", name=...)` | Permanently terminates a subagent so it cannot be resumed. |

- Foreground runs return findings directly as the tool result; background runs
  deliver `<subagent-result name="..." status="...">` on completion.
- A `name` cannot collide with a currently running agent in the same session.
  Once an agent finishes or is killed, `start` can reuse that name to launch a
  fresh, isolated instance (so predefined templates like `test-runner` can be
  invoked repeatedly in one session).
- Generic workers omit parent-deferred MCP tools to stay lean; specify
  `allow_tools: ["mcp__<server>__*"]` (or exact tool names) to grant them.

## See Also

- [`packages/subagent.md`](../packages/subagent.md) — registry and executor internals.
- [`packages/task.md`](../packages/task.md) — task lifecycle and continuation rules.
- [`concepts/permission-model.md`](../concepts/permission-model.md) — full permission pipeline.
