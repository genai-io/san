# Loop Scheduling Command

For a worked example, see [Scheduling prompts with `/loop`](../blogs/loop.md) · [中文](../blogs/loop.zh.md).

## Overview

`/loop` is the user-facing scheduling workflow built on top of the cron system.

It provides:

- Recurring scheduled prompts
- One-shot scheduled prompts
- Task management commands for listing and deleting scheduled jobs
- Immediate execution for recurring `/loop ...` requests
- Preserved slash-command visibility in the TUI transcript

`/loop` is implemented as a slash command in the interactive TUI and uses the cron store/scheduler under the hood.

Current scope:

- `/loop` is an interactive TUI feature
- `/loop` creates session-only scheduled jobs
- Durable persistence, catch-up, and scheduler recovery are currently provided by the underlying cron subsystem, not by extra `/loop` flags

## Command Forms

| Command | Function |
|---------|----------|
| `/loop 5m <prompt>` | Schedule a recurring prompt every 5 minutes and execute it immediately |
| `/loop <prompt> every 20m` | Schedule a recurring prompt using trailing interval syntax and execute it immediately |
| `/loop once 20m <prompt>` | Schedule a one-shot prompt 20 minutes from now |
| `/loop once <prompt> in 20m` | Schedule a one-shot prompt using trailing interval syntax |
| `/loop list` | List scheduled loop jobs |
| `/loop delete <id>` | Delete a scheduled loop job |
| `/loop delete all` | Delete all scheduled loop jobs |

For example, `/loop 5m check the deploy` runs the prompt now and schedules it to repeat. To wait before running it just once, use `/loop once 20m check the deploy` instead.

## Behavior

### Recurring

- Recurring `/loop ...` creates a cron job.
- The parsed prompt is executed immediately in the current session.
- The literal `/loop ...` input remains visible in the TUI transcript.
- Recurring jobs auto-expire after 7 days.

### One-Shot

- `/loop once ...` creates a one-shot cron job.
- It does not execute immediately.
- It fires on the first scheduler tick at or after the absolute deadline, then is automatically removed. The delay is measured from command entry, not the start of the current minute.

### Scheduling Semantics

- Multi-day loops count calendar days from the command date, without resetting at month boundaries or accumulating jitter. The seven-day expiry still applies.
- Minute-based recurring intervals map to 5-field cron when cleanly representable.
- Non-clean intervals are rounded to the nearest supported cadence, and the user-visible note explains the adjustment.
- Recurring schedules avoid clustering through:
  - off-minute generation in `/loop`
  - deterministic bounded jitter in the cron runtime
- `/loop` itself currently schedules session-only jobs. Durable catch-up behavior applies to cron jobs created through the lower-level cron subsystem with `durable=true`.

## Support Matrix

| Mode | Support |
|------|---------|
| Interactive TUI | Supported |
| Non-interactive `san "..."` | `/loop` slash-command workflow is not supported |

## Related Features

- Slash command dispatch: [`slash-commands.md`](slash-commands.md)
- Cron store and scheduler internals: [`packages/cron.md`](../packages/cron.md)

See [Testing loop scheduling](../operations/command-testing.md#loop-scheduling) for package tests and interactive checks.
