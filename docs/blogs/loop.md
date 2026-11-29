# Scheduling prompts with `/loop`

[简体中文](loop.zh.md)

A CI run has started, but the result won't be ready for twenty minutes. You could keep checking the terminal. Instead, in the interactive San session that already knows which change you're working on, schedule one more turn:

```text
/loop once 20m Check whether the CI run has finished and summarize any failures.
```

Nothing runs immediately. When the delay has passed, the scheduler submits the prompt to the session, or queues it if the session is busy. The job then disappears. The prompt doesn't grant access to CI: San still needs the same tools and permissions it would need if you typed the request yourself.

If you don't know how long the run will take, use `/loop 5m Check the status of the CI run.` instead. A recurring loop runs the prompt **now** as well as on its schedule. When you have your answer, use `/loop list` to find its ID and `/loop delete <id>` to stop it.

Keep the session open: `/loop` jobs are session-only, not reminders that wake a stopped San process. See the [command reference](../guides/loop.md) for supported intervals, expiry, and timing rules.
