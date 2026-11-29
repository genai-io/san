# Working with San without leaving your editor

[中文](acp.zh.md)

Suppose a test fails only in your checkout. You want San to investigate, but you want to read its findings and approve any edits in the editor where you spotted the failure. That is the job of `san acp`: an editor that speaks the Agent Client Protocol can launch San over standard input and output. The editor presents the conversation; San runs the tools and enforces the checkout’s permission rules. Your usual `san` terminal session does not need to change.

## From a failing test to a patch

The client opens a session for the checkout and sends a text prompt naming the failing test. San can search the source, read the test and run it with Bash. The client receives streamed text and tool updates. If an edit needs approval, the client presents the request; displaying a proposed change is not permission to write it. If San needs to know which behavior you intended, a client advertising form support can show the choices. These forms are not for passwords.

A long test can run as a background job. Cancelling the prompt does not stop an already launched job: San can poll it with `TaskOutput` or cancel it with `TaskStop`. Disconnecting is different: San cancels session-owned tasks. Later, a client with the session ID can use `session/load` to replay text and tool history, not to reattach to a running test.

## What the proposal promises—and what works today

The [design record](../features/acp-agent-entrypoint.md) maps San’s wider capabilities onto possible protocol operations. It is not the list of features an editor can use today. The current host accepts text prompts, not image prompts; it can load a known session, not list sessions. It does not expose Workflow or Cron. The goal is to share execution behavior, not to turn the TUI into a protocol client or offer a remote multi-client server. Consult the [current host capabilities](../packages/app.md#acp-stdio-host) when choosing what your client should offer.
