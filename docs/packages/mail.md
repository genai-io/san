---
package: github.com/genai-io/san/internal/runtime/mail
layer: feature
---

# mail

In-process message router connecting the main loop, running subagent inboxes,
and background task completion notifications.

## Purpose

Routes direct messages between registered in-process addresses (`Main` and
active subagent task IDs). Session persistence, permissions, and continuation
belong to `subagent` and `tool/agent`.

## Contract

```go
package mail

const Main = "main"

type Message struct {
	SessionID      string
	From           string
	To             string
	Subject        string
	Content        string
	TaskCompletion *TaskCompletion
}

func Register(addr string, deliver func(Message) bool) func()
func RegisterAccept(addr string, accept func(Message) error) func()
func Unregister(addr string)
func Send(m Message) bool
func SendErr(m Message) error
func SendCompletion(m Message) bool
func WakeCompletions(addr string)
func Reset() // test-only
```

## Internals

- Process-wide mutex-protected address map (`Main` or a subagent's task ID).
  Each `Register` / `RegisterAccept` returns a scoped cleanup closure that
  cannot unregister a later replacement route.
- Delivery callbacks execute outside the broker lock to avoid lock inversion
  with task or session locks. `RegisterAccept` lets receivers return structured
  rejections (`ErrInboxFull`, `ErrInboxClosing`, `ErrRejected`).
- `SendCompletion` retains undelivered child-owned shell results in memory
  until the owning worker calls `WakeCompletions` or re-registers; it never
  redirects child results to `Main` or starts an agent.

## Lifecycle

| Sender | Destination | Purpose |
|---|---|---|
| Task lifecycle (`app/tui`) | `Main` (or `OwnerAgentID`) | `<agent-result>` and `<shell-result>` completion envelopes |
| `Agent(action="continue")` | Running worker task ID | Mid-run steering input (`<agent-message>`) |

- Cross-session Group and San Desk messaging do not use `mail`; they route
  through filesystem queues via `SendMessage`.
- Main validates `SessionID` before applying any queued notice so session
  switches never leak old worker results.

## Tests

```
internal/runtime/mail/completion_test.go — completion retention, ordering, deduplication, cleanup.
internal/runtime/mail/wake_test.go       — inbox-room recovery and reentrant wake handling.
```

## See Also

- Code: `internal/runtime/mail/`
- Related: [`packages/subagent.md`](subagent.md), [`packages/task.md`](task.md)
- Layer: `feature`
