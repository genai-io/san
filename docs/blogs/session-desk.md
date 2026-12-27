# Session desk: let AI help you manage your sessions

[简体中文](session-desk.zh.md)

Running three or four AI sessions in parallel sounds productive until you spend half your time being the human router. One pane is rewriting the API, another is updating the frontend, a third is running tests. Even with `tmux` or split panes, your attention is still fragmented: flipping tabs to check who finished, relaying decisions from one window to another, and discovering three minutes late that one session has been blocked on a permission prompt.

Terminal multiplexers arrange panes; they don't protect your attention. **Session desk (`san desk`)** gives your live San sessions one terminal-native control room where AI helps coordinate the work—while you decide how hands-on or hands-off to be.

![Session desk — AI-assisted multi-session control room](../../assets/session-desk.gif)

## Zero setup, any terminal

You don't need to launch sessions inside a special wrapper or switch terminals. Run `san` as usual in `tmux`, Ghostty, VS Code, or any shell. Interactive sessions automatically register with Desk; when `san desk` isn't open, they carry zero extra prompt overhead and zero status-bar clutter.

Whenever you want a unified view, open one more terminal and run:

```bash
san desk
```

A compact two-row top bar (`DeskBar`) lists every online session on the left and paused or offline sessions past a divider on the right. Animated state icons show at a glance who is ready (`●`), actively working (`◜`), waiting on a permission check (`◉`), or failed (`⊘`). Sessions linked into a peer group automatically cluster into an inline pill like `[ shop · ● api ─━●━─ ◜ web ]`.

## Choose how much Desk AI handles

Different tasks—and different habits—call for different levels of autonomy. Session desk doesn't force an all-or-nothing workflow:

- **Stay hands-on (zero Desk AI tokens).** Click any member in the top bar (or press `Tab` / `Alt+M`) to flip to its live read-only transcript and type directly to that session. From the `Desk` page, send direct notes with `@api ...`, broadcast context without triggering a reply storm using `/all ...`, or collect one structured update per session with `/all? ...`. Rename sessions with `/name` or drop ones you don't want to track with `/drop`.
- **Hand the coordination to Desk AI.** Type a plain-language request on the `Desk` page instead:

  > Tag `api` and `web` with group `shop`, ask `api` to add the coupon endpoint and send the request contract directly to `@web`, have `web` wire up checkout once it receives the contract, and let me know when both finish.

  Desk AI has four dedicated orchestration tools—`SessionInspect`, `SessionSend`, `SessionControl`, and `SessionHandoff`—to inspect progress, group/ungroup sessions, adjust a session's model or thinking effort, broadcast updates, and chain follow-up handoffs automatically when upstream sessions finish cleanly.

You can switch freely between the two in the same minute: let Desk AI set up the group and watch the handoff, then flip straight into `api` to steer one tricky decision yourself.

## Centralized approvals, always human-only

One of the biggest attention drains in multi-session work is discovering that a background pane has been sitting idle waiting for tool approval.

With `san desk` open, any permission request from an attached session docks directly at the bottom of the control room, labeled with the session name and queue count. You can allow once, allow for the session, always allow in the project, or reject without leaving Desk. If you happen to approve it in the original terminal instead, the Desk card clears automatically.

Just as important: **Desk AI cannot approve permissions on your behalf.** It has no approval tool, and escalating a worker into `yolo` mode always triggers an explicit human confirmation gate.

## How Session desk and Peer collaboration fit together

Both share one plain-file directory (`~/.san/desk/`):

- **Peer (`Peer` tool)**: Online sessions in the same Git repository/worktree automatically discover and message each other with zero config; unrelated repos stay isolated unless bridged with the same `group` tag (`/desk group <tag>`).
- **Desk (`san desk`)**: An optional full-screen control room spanning all repos on the machine—adding centralized approvals, broadcasts, handoffs, and `SessionControl(action="group"|"ungroup")` to link or unlink cross-repo peers anytime.

To explore every shortcut, tool, and configuration option, read the [Session desk guide](../guides/desk.md) or dive into [how Session desk works](../features/session-desk.md).
