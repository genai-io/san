# Dependency Rules

Use these rules when adding imports or moving code. They are intentionally simple
so they can become automated checks later.

## Layers

Every package is assigned exactly one layer. `../packages/package-map.md` records the
assignment for each package.

| Layer | Members | Role |
| --- | --- | --- |
| `cmd` | `cmd/*` | Process entrypoints, flag parsing, host dispatch and service wiring. |
| `app` | Packages beneath `internal/app` (directory only) | `tui` owns the interactive shell, `cli` print execution and `acp` the protocol host. |
| `feature` | Business-domain packages: runtime, runtime/mail, runtime/reminder, autopilot (including autopilot/judge), auto, voice, aside, reflect/{memory,skill,recap}, group, desk, llm, tool, session, task, todo, subagent, cron, command, skill, plugin, mcp, hook, setting, persona, search, image, upgrade | Cohesive product capabilities with their own state and lifecycle. |
| `core` | `internal/core` | Stable contracts shared across feature packages. |
| `infrastructure` | `internal/infra/{atomicfile,confdir,filecache,git,launcher,log,markdown,process,secret,shell}` | Stateless helpers usable by any layer above. |

`internal/image` is provisionally classified as `feature` because it
currently produces `core.Image` values directly. The pure-infra
extraction (a separate adapter consuming both `image` and `core`) is
tracked in `notes/tech-debt.md`.

## Layer Direction

```text
cmd
  -> app
     -> feature
        -> core
        -> infrastructure
```

Allowed upward composition happens through interfaces and constructor arguments,
not by lower layers importing higher layers.

## Rules

1. `cmd/san` selects the host. Command packages may import host packages and
   services needed for CLI subcommands, but should not own long-running business logic.
2. Host packages may import feature packages for composition. Expose small
   runtime interfaces instead of coupling hosts to one another. In particular, ACP
   must not import the CLI print host or TUI.
3. `internal/core` must stay dependency-light. It should not import `app`,
   `session`, `tool` implementations, provider packages, or extension packages.
4. Feature packages should not import packages under `internal/app`.
   `internal/app/ask` owns request lifetimes and human-permission preparation,
   scopes and audit-before-reply, not execution, transport or presentation. It may
   use agent/tool, settings and native session contracts, but not `tui-go` or ACP.
   Rule, hook and judge policy stays with its existing owners. Adapters serialize
   each approval, map only offered options and pass the current session owner.
   Owner identity fences session generations; request contexts preserve independent
   background lifetimes. Audit callbacks are best effort, not durability guarantees;
   grant persistence is nontransactional and cancellation does not roll back grants.
5. Extension packages should own their registries and loaders. Cross-extension
   composition belongs in host packages or a narrow integration function.
   `internal/setting` owns workspace trust policy and state. Only entrypoints
   that need a cross-feature review should use `internal/setting/trust`; feature
   loaders consult settings directly, not the review collector.
6. Tool implementation packages under `internal/tool/*` should remain adapters.
   Complex behavior belongs in the feature package that owns the capability.
7. Infrastructure helpers (`log`, `secret`, `markdown`, `filecache`, `git`, `launcher`, `process`,
   `shell`, `confdir`, `atomicfile`) should not import feature packages. The low-level
   `internal/upgrade` feature must not import other feature packages either.
8. Provider implementations should register with `internal/llm`; product logic
   should not depend directly on concrete provider packages.

9. `internal/session` owns product event validation, native projections and
   historical request reconstruction. Hosts and the inspector consume its typed
   read/write APIs; they must not introduce another persistence projector or
   older-format fallback. Generic framing, writer leases and transport recovery
   remain in sdk-go.

10. Hosts and reminder block consumers import `internal/runtime/reminder`. It owns
    provider registration, queueing, input preparation and the block format,
    and must not depend on the foreground `internal/runtime` package.

`devtools/layercheck` applies these rules to production, internal-test, and
external-test imports. It also rejects repository packages that have no entry
in `../packages/package-map.md` within the checker scope (`internal/...` and `cmd/...`).

## Preferred Techniques

- Define interfaces at the consumer side.
- Put shared contracts in `internal/core` only when multiple packages need the
  same stable type.
- Split large files by lifecycle or responsibility before splitting packages.
- Prefer constructors and dependency structs over runtime singleton lookups.
- Keep tests in the package that owns the behavior unless the test is explicitly
  cross-package integration coverage.

## Review Checklist

- Does the new import point from a higher layer to a lower layer?
- Could the dependency be replaced by a small interface?
- Is this package now responsible for more than one capability?
- Should a feature document or architecture document be updated?
- Is this change adding a new singleton access path that should be injected?
