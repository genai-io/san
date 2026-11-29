# Testing slash commands and loop scheduling

## Slash commands

From the repository root, run the registry, command handler, and TUI tests:

```sh
go test ./internal/command ./internal/app/tui/input ./internal/app/tui
```

For a manual check of the [slash command guide](../guides/slash-commands.md), start the `san` build under test in a disposable workspace. Use a configured model for checks that need a completed turn.

```sh
work=$(mktemp -d)
tmux new-session -d -s t_cmds -c "$work" -x 220 -y 60 san
# Wait until capture-pane shows the input prompt before continuing.
tmux capture-pane -p -t t_cmds
tmux send-keys -t t_cmds -l '/mod'
tmux capture-pane -p -t t_cmds
```

Wait for the prompt before sending input. `/mod` should suggest `/models` before submission. Attach with `tmux attach -t t_cmds` for the remaining checks; dismiss each picker before entering another command.

| Input | What to check |
|---|---|
| `/help` | The available commands are listed. |
| `/models`, `/search`, `/skills`, `/agents`, `/mcp`, `/plugin`, `/memory`, `/resume`, `/tools` | Each opens its corresponding picker or panel. |
| `/think` | With multiple advertised efforts, the status bar changes to the next one. |
| `/context limit` | Usage explains how to set or reset the limit. |
| `/init` | Check for `AGENTS.md` in the disposable workspace after initialization. |
| `/fork`, `/compact`, `/clear` | Start with conversation history. Check that the fork retains it, compaction summarizes it, and clearing resets the visible conversation. |

End the test session with `tmux kill-session -t t_cmds`.

## Loop scheduling

```sh
go test ./internal/cron
```

These tests exercise interval parsing and rounding, absolute one-shot deadlines, recurring cadence, and scheduler behavior. Durable recovery tests cover the underlying cron store, not persistence of session-only `/loop` jobs. Passing the scheduler suite does not verify TUI submission or transcript rendering.

For the [loop guide](../guides/loop.md), use a fresh interactive session with a configured model and no jobs you want to keep. `san "/loop ..."` is not a non-interactive scheduling test.

```sh
tmux new-session -d -s t_loop -x 220 -y 60 san
```

1. Once San is ready, enter `/loop 5m reply with OK`. Check that the literal command remains visible, the notice includes cadence and expiry, and the prompt runs immediately.
2. When idle, enter `/loop list`. Check for the literal command followed by the job ID, prompt, schedule, and next fire time.
3. Enter `/loop once 20m reply with OK`. Check for a scheduling notice but no immediate assistant turn. List jobs again to confirm both exist.
4. Paste the deletion command literally. Capture the input **before** submitting so a missing `delete` cannot be mistaken for a scheduler failure:

   ```sh
   tmux set-buffer '/loop delete all'
   tmux paste-buffer -t t_loop
   tmux capture-pane -p -t t_loop
   tmux send-keys -t t_loop Enter
   ```

5. Check that the transcript shows `/loop delete all` unchanged and confirms cancellation. Run `/loop list` again to verify there are no jobs left, then close the session with `tmux kill-session -t t_loop`.
