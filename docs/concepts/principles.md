# Design Principles

## Documentation

- Keep short navigation in `AGENTS.md`.
- Keep durable explanations in `docs/`.
- Prefer a single obvious index for each documentation area.
- Document package ownership and dependency direction before large refactors.
- Per-package details belong in `docs/packages/<pkg>.md`. Promote a topic
  to `docs/concepts/` only when three or more packages collaborate
  around the idea and the collaboration must be understood before any
  single package's docs make sense. Single-package internals stay in
  that package's page.

## Code Structure

- Favor cohesive capability packages over abstract layer names.
- Keep host packages beneath `internal/app` focused on composition. Feature packages own feature behavior.
- Keep `internal/core` stable and dependency-light.
- Move shared contracts downward only when multiple packages need them.
- Avoid large rewrites when a file split or small interface will solve the
  coupling problem.

## Message Visibility & Naming

Use three distinct primitives across storage, core projection, and TUI so
audience and persistence are never ambiguous:

- **`*-message` (`chat.Envelope`) — LLM + human**: structured external messages
  injected into the session conversation and rendered as collapsible cards
  (`<subagent-result>`, `<shell-result>`, `<hook-result>`, `<subagent-message>` / `<subagent-messages>`, `<peer-message>`,
  `<desk-message>`).
- **`Annotation` (`session.Annotation`, `core.ChatAnnotation`, `chat.Annotation`) — human only**:
  shown to the user and never sent to the LLM. Session-fact annotations
  (`/btw`, `/recap`, Memory recall/update, Desk inbound/outbound) persist via
  `session.AnnotationAddPayload` and replay on resume; transient UI feedback
  (usage hints, command errors, loading states) renders with the same
  `chat.Annotation` component without polluting the session log.
- **`Reminder` (`<system-reminder>` via `internal/runtime/reminder`) — LLM only**:
  runtime guidance appended for the model and stripped/hidden from the user's
  transcript.
