# Flow: save the way you review a change

[中文版](flow.zh.md)

A good review often starts with one question: what changed? Once someone has read the diff, two reviewers can look for different things. The person writing the final report needs both sets of findings. Asking three agents to help is easy; remembering those handoffs on *every* review is the part worth automating.

In San, open `/flow` and describe that review. San drafts a blueprint for you to inspect, not a job that immediately starts. Look for this shape in the draft:

```mermaid
flowchart LR
  diff --> security & performance --> report
```

Read the arrows as promises about timing. Neither reviewer starts before the diff summary is ready; the report waits for both reviewers. The arrows don't copy text. In the report prompt, `{{security}}` and `{{performance}}` insert the reviewers’ final answers. That distinction matters: a fresh subagent doesn't share the other reviewers’ conversation, so give it the findings you want it to weigh.

Refine the prompts, run the draft, or save it for the next change. A project blueprint is a Markdown file in `.san/workflows/`, so a teammate can review a change to the review process just as they would a change to the code. If you save it as `review` and use `{{input.base}}` for the comparison branch, `/flow show review` previews it and `/flow run review base=main` launches it. San validates the graph and tracks the work as one parent task rather than posting each worker’s answer into your chat.

Use an ordinary Agent for a one-off second opinion. Use Flow when the handoffs themselves are worth keeping. The scheduler and `/flow` are implemented; the optional full-screen graph envisioned in the [original design](../features/workflow-orchestration.md) is not required to run a blueprint. For working definitions, conditional routes, and bounded retries, see the [Flow guide](../guides/flow.md).
