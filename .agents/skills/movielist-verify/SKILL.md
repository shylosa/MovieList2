---
name: movielist-verify
description: Choose and run proportional checks after MovieList code or build changes, or when verification is requested.
---

# MovieList Verification

1. Identify affected behavior and entry points from the diff. Follow [AGENTS.md](../../../AGENTS.md) and select checks from the [verification matrix](../../../docs/operations/DEVELOPMENT.md#вибір-перевірки).
2. Cover the changed behavior and regressions. Include the root Go package for App orchestration or exported behavior. Expand for shared contracts. Use [offline A/B](../../../docs/operations/DEVELOPMENT.md#контрольоване-ab-порівняння) for recognition algorithms.
3. For docs-only changes, check links, encoding, scope and diff, and validate changed Skills with the available `skill-creator` validator. For compiled checks, prepare embedded assets if needed. Avoid a redundant standalone frontend build when the production wrapper checks the same state.
4. Report exact commands, failures and coverage gaps. Follow the [production acceptance criteria](../../../AGENTS.md#wails-вихідні-дані-та-перевірки) for local checklist items.
