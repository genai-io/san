# Documentation

New to San? Follow [Getting started](guides/getting-started.md) to install it and run your first session.

| What do you want to do? | Start here |
|---|---|
| Find out what San can do | [Feature overview](features.md) · [中文功能清单](features.zh.md) |
| See a feature in use | [Feature stories in English and Chinese](blogs/index.md) |
| Configure or extend San | [Guides](guides/index.md), including [configuration](guides/configuration.md) and [slash commands](guides/slash-commands.md) |
| Understand how San works | [Concepts](concepts/index.md), including [context management](concepts/context-management.md) and [permissions](concepts/permission-model.md) |
| Find the implementation | [Package map](packages/package-map.md) and [package documentation](packages/index.md) |
| Build, test, or release | [Development setup](operations/development.md) and [operations](operations/index.md) |

## Maintaining these docs

Keep README focused on the product and quick start. Update feature and package
docs alongside code changes; update the package map and dependency rules when
ownership or layers change. Organize the feature overview by capability. Link to
`blogs/` for a reader's introduction, `features/` for feature-specific details,
and `concepts/` for explanations shared by several features. Label proposed
behavior explicitly so readers can distinguish it from what ships.

Work plans belong in `notes/active/` and `notes/completed/`, not in the user-facing
documentation. Known follow-ups live in `notes/tech-debt.md`.
