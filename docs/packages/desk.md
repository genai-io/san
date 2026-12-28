---
package: github.com/genai-io/san/internal/desk
layer: feature
---

# desk

Machine-local file-based control plane backing cross-session `Peer` messaging and `san desk` supervision.

## Purpose

`internal/desk` owns the on-disk state under `~/.san/desk/`, process-level session membership and host lock, peer & Desk message/broadcast queues, control-command queues, and lock-free session tail inspection. `internal/app/tui` (worker sessions and `san desk` host) and `internal/tool/agent` (`Peer`) depend on it so sessions coordinate without a daemon or network socket.

## Contract

`internal/desk` exposes concrete types and package-level functions rather than speculative interfaces. Key exported surface from `internal/desk/desk.go` and `internal/desk/text.go`:

```go
package desk

type BroadcastMeta struct {
	ID           string `json:"id"`
	RequireReply bool   `json:"requireReply,omitempty"`
}

type Message struct {
	From      string         `json:"from"`
	Subject   string         `json:"subject,omitempty"`
	Content   string         `json:"content"`
	Broadcast *BroadcastMeta `json:"broadcast,omitempty"`
	SentAt    time.Time      `json:"sentAt"`
	File      string         `json:"-"`
}

type Control struct {
	From      string            `json:"from"`
	Action    ControlAction     `json:"action"`
	Configure *ConfigurePatch   `json:"configure,omitempty"`
	Approval  *ApprovalDecision `json:"approval,omitempty"`
	SentAt    time.Time         `json:"sentAt"`
	File      string            `json:"-"`
}

type Member struct {
	Name            string           `json:"name"`
	Role            string           `json:"role"`
	Hold            bool             `json:"hold,omitempty"`
	SessionID       string           `json:"sessionID"`
	SessionPath     string           `json:"sessionPath,omitempty"`
	PID             int              `json:"pid"`
	ProcStart       string           `json:"procStart"`
	Cwd             string           `json:"cwd"`
	State           State            `json:"state,omitempty"`
	LastOutcome     Outcome          `json:"lastOutcome,omitempty"`
	StatusText      string           `json:"statusText,omitempty"`
	Group           string           `json:"group,omitempty"`
	Mode            string           `json:"mode,omitempty"`
	Model           string           `json:"model,omitempty"`
	PendingApproval *PendingApproval `json:"pendingApproval,omitempty"`
}
```

Primary operations:
- Host lifecycle: `ClaimDesk() error`, `ReleaseDesk()`, `HostOnline() bool`, `DeskInbox() []Message`, `PruneStale(maxAge time.Duration) []string`
- Worker lifecycle: `BindSession(func() string)`, `Join(Member) (Member, error)`, `Reclaim(name) (Member, error)`, `Release()`, `Leave() error`, `Update(func(*Member)) error`, `Rename(newName) error`, `CheckMembership() Status`, `Current() (Member, bool)`, `Forget()`
- Messaging & controls: `SendTo`, `SendToWithOrigin`, `SendPeer`, `FindMember`, `Broadcast`, `Report`, `Inbox`, `Delivered`, `SendConfigure`, `SendApprovalDecision`, `SendAbort`, `SendRecapRequest`, `Controls`, `ControlDone`, `RemoveMember`
- Terminal drivers: `TerminalBackend`, `DiscoverTerminalBackends`, `TerminalCoordinator`, `RexBackend`, `TmuxBackend` (`internal/desk/terminal.go`, `internal/desk/terminal_rex.go`, `internal/desk/terminal_tmux.go`) — pluggable multi-backend external CLI supervision with PID deduplication, native `TerminalRef` enrichment, capture, sanitized push input, `Ctrl+C`, focus, and manual attach/detach
- Live & recap snapshots: `WriteLive`, `ClearLive`, `ReadLive`, `WriteRecap`, `ReadRecap`
- Framing & inspection: `SystemReminder`, `FormatInbound`, `FormatReport`, `FormatInspect`, `FormatBroadcastResult`, `MemberSummaryLine`, `MemberSummaryWithRecap`, `InspectSessionTail`

## Internals

- **Directory layout**: `~/.san/desk/desk.json` (exclusive host lock via temp-file + `os.Link`), `~/.san/desk/inbox/` (worker reports), and `~/.san/desk/sessions/<name>/{state.json, live.json, recap.json, inbox/, ctrl/}` (per-session state, transient live activity, turn-scoped recap/diagnostic, chat queue, and control queue).
- **Atomic writes & naming**: `Join` claims `sessions/<name>` atomically with `os.Mkdir`, `Rename` moves the session directory with `os.Rename`, and all JSON mutations go through `internal/infra/atomicfile`. Queue filenames combine `UnixNano`, an `atomic.Uint64` sequence counter, and sender name to prevent collisions.
- **Presence**: `Member.Online()` and host liveness verify both PID existence and OS process start time via `internal/infra/process.StartTime`.
- **Untrusted framing**: `text.go` applies case-insensitive XML tag escaping (`desk-message`, `peer-message`, `desk-report`, `system-reminder`, `desk`) and single-line attribute sanitization before exposing worker output to a model, and `InspectSessionTail` slices UTF-8 safely via `utf8.RuneStart`.

## Lifecycle

- Package state (`current`, `deskHost`, `sessionIDFn`) is guarded by an internal `sync.Mutex`; `Member` values returned from `Current()` are deep-cloned (including `PendingApproval`).
- Workers bind their session ID provider at TUI startup (`BindSession`), call `Join` or `Reclaim`, update state on transitions, and call `Release()` (persisted sessions) or `Leave()` (empty sessions) on exit, clearing `BindSession(nil)` in `Host.Close`.
- The `san desk` host calls `ClaimDesk()` on startup (enforcing a single live host per machine via `ErrDeskOnline`) and `ReleaseDesk()` on exit.

## Tests

```
internal/desk/desk_test.go     — host lock, join/update/reclaim/rename, Message/Control queues, broadcast, stale pruning, UTF-8 tail inspection, and framing escape tests.
internal/desk/terminal_test.go — TerminalCoordinator multi-backend reconciliation, PID dedup, native enrichment, attach/detach, capability bounds, and RexBackend/TmuxBackend CLI protocol tests.
```

## See Also

- Code: `internal/desk/`
- Design & internals: [`features/session-desk.md`](../features/session-desk.md) ([中文](../features/session-desk.zh.md))
- User guide: [`guides/desk.md`](../guides/desk.md) ([中文](../guides/desk.zh.md))
- Feature overview: [`features.md`](../features.md)
