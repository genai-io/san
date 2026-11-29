# Session groups: multi-agent collaboration across sessions

[简体中文](session-groups.zh.md)

One terminal is adding coupons to the orders API. Another is wiring up the checkout page. The API is ready, but the checkout session still doesn't know what to send. You could copy the field name and an example request across terminals. Or you could put the sessions in a group and ask the API agent to tell its counterpart directly.

## When to split the work

**Keep each conversation focused.** The checkout agent needs the coupon field and an example request, not the API agent's debugging history. In separate sessions you can also enable a database skill or an MCP server only where it's needed, rather than exposing unrelated tools in every context. The group doesn't configure those tools or merge the histories. It replaces the part you used to do by hand: carrying the answer from one terminal to the other.

**Work with peers, not just subagents.** A subagent fits when one agent owns a task and delegates part of it. A group fits when the API and checkout agents each own an ongoing piece of work: either can ask the other a question, and you can step into either conversation. For example, while checkout is wiring up the field, you can ask the API agent to check what happens with an expired coupon. Keep routine handoffs between agents; intervene directly where a decision needs you.

**Get an independent review.** Give a reviewer the proposed API contract and ask what a client could misinterpret. The reviewer can approach it without inheriting the discussion that produced it. Send enough detail to review: a field name alone won't tell the reviewer whether an empty value is valid.

**Hand off without interrupting.** The sender may be ready before the recipient is. A member can hold messages during a supervised migration, or pick up queued messages after coming back online. Neither requires you to remember the handoff later.

## Make the first handoff

In the API session, run `/group join shop --as api`. In the checkout session, run `/group join shop --as web`. The first join creates `shop`; the second joins it. Run `/group members` from either terminal to see who's there.

Now give `@api` an ordinary prompt:

> Tell @web which field to send when applying a coupon, and include an example request.

The API agent can use `SendMessage` to deliver the answer to `@web`. The checkout agent gets the message, not the API conversation. Each keeps working in its own directory with its own history.

## Choose when a message becomes work

An idle member can act on an incoming message without waiting for you to type. That's useful for checkout, but perhaps a third terminal is running a database migration you want to supervise. Join it with `/group join shop --as migrate --hold`. Messages still arrive; the session takes them up with your next input. Use `/group hold off` to return to automatic handling.

Closing a terminal isn't the same as leaving the group. Messages for an offline member wait in its local inbox; resume that session with `san -c` from its directory to pick them up. Use `/group leave` when the handoff is finished and you no longer want messages.

For the details behind delivery, offline members, and local inboxes, see [how session groups work](../features/session-groups.md).

Groups connect interactive San sessions on the same machine. A session belongs to at most one group. To delegate a job to a worker inside the current session instead, use a [subagent](../packages/subagent.md).
