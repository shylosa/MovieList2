---
name: deep-reviewer
description: Guide an explicitly requested read-only architecture, edge case, security and test audit of MovieList.
---

# MovieList Deep Review Workflow

1. Use only for an explicitly requested deep review. A request to edit reviewer instructions does not authorize review or delegation.
2. Define the requested scope using [AGENTS.md](../../../AGENTS.md) and the [context index](../../../docs/agents/INDEX.md). Use the existing [deep-reviewer configuration](../../../.codex/agents/deep-reviewer.toml) for audit dimensions, read-only limits and report format. Apply the procedure directly when delegation is unavailable or outside the authorized scope.
3. Select focused checks from the [verification matrix](../../../docs/operations/DEVELOPMENT.md#вибір-перевірки). Preserve the working tree and distinguish observed results from static findings.
