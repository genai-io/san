# Picking up a San conversation the next day

[中文](session-management.zh.md)

Yesterday you asked San to diagnose a failing test. Today you reopen the terminal in the same checkout. Use `/resume` to pick the conversation: closing San released its writer, not its history. Opening the TUI by mistake and closing it without saying anything leaves no transcript to clutter the list.

## Same repository, different checkout

Suppose you also have a linked Git worktree for the fix. The worktrees share a project and its session history, but not checkout-local settings, instructions or trust. Finding yesterday’s session in the project is not a request to switch directories. To continue it in the TUI, start in its initial working directory or its last execution directory; subsequent tools run where you resumed. A separate clone has its own history. Outside Git, the exact startup directory identifies the project.

## Looking back should not run the test again

While San works, an inspector can read committed history without taking the session’s single writer lease. Before a model request goes out, San commits what it is asking; before an authorized tool runs, it records the decision. Reopening the conversation reconstructs what happened from those events. It neither reruns yesterday’s commands nor turns yesterday’s approval into a new grant.

This is the file-backed design **in use today**, not a plan to move sessions to SQLite. If you back up a session, keep its whole directory: `events.jsonl` records the conversation, blobs hold referenced content such as complete tool output, and `attrs.json`, when present, preserves choices such as a renamed title. The separate overview cache can be rebuilt. The cutover does not discover or automatically convert older transcript formats. See the [current storage guide](../packages/session.md) for operational details and [why sessions use files](../features/session-management.md) for the design and alternatives.
