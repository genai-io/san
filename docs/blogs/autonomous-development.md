# Who picks up the bug after the fix?

[中文版](autonomous-development.zh.md)

“Fix the highest-priority bugs” sounds like a single request. For a maintainer, the work includes deciding what counts as fixed, finding someone other than the author to check it, and making sure the verified change actually ships. San’s autonomous development proposal asks what would happen if you gave that request to a team instead of steering each conversation yourself. **It is a design proposal, not a team you can launch today.**

## Follow one fix

In the proposed team, you would speak to the **Leader**. Rather than patch the bug, the Leader would agree on the intended behavior with you, using a state diagram if the distinction is subtle. It would write an implementation task to a shared queue. **Dev** would claim it and return a pull request. **QE** would check the change against the agreed behavior; a failing case would go back for another fix rather than counting as a finished task. **Release** would handle shipping the verified change. You would get the outcome from the Leader, not four transcripts to reconcile.

The queue matters because each role would run in its own San instance. A link to a patch and a verification result would survive the handoff without relying on one conversation’s memory. The proposed `san-team` repository would keep the team’s instructions separate from San’s source. If QE repeatedly found the same missing test, the team could propose a rule change there as a reviewable, reversible pull request. A worker would not get to grant itself new permissions.

## What you can use now

A [Persona](../concepts/persona.md) already lets you switch a session’s instructions, skills, and settings together. That gives you a reviewer’s working setup; it does not give the reviewer a backlog or dispatch work to it. [Autopilot](../guides/autopilot.md) can continue a session toward a mission, but it is not a release team. The separate team repository, role-claimed queue, and end-to-end issue-to-release handoffs describe the vision. The [design record](../features/autonomous-dev-management.md) preserves the proposed launch syntax, queue format, and rollout plan.
