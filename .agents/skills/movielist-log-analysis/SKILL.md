---
name: movielist-log-analysis
description: Analyze MovieList scan or correction logs and assess whether evidence warrants code changes for recognition, localization, cancellation, quota failures, or request usage.
---

# MovieList Log Analysis

Use [AGENTS.md](../../../AGENTS.md) and the supplied log or requested session. MovieList appends to `logs/app.jsonl` under the running installation’s base directory. Locate the relevant log without launching MovieList. [Log locations](../../../docs/operations/DEVELOPMENT.md#налаштування-логи-й-експорт)

1. Run `python tools/analyze_logs.py <log.jsonl> --format json` from the repository root. The default selects the latest scan with an end event. Use `--scan-id ID` for a specific scan, `--file KEY` for an exact catalog key or its SHA-256, and two log arguments for comparison. Two scans in one file use `--scan-id ID --compare-scan-id ID`. [CLI and field semantics](../../../docs/operations/DEVELOPMENT.md#аналіз-jsonl)
2. Verify boundaries and counting coverage. Schema 2 uses UTC, `session_id`, `scan_id`, and `operation_id`. Schema 1 uses `trace_id` with partial correlation and timestamps without an offset. Check malformed rows, missing start/end, scope, outcome and counter differences. `disk_total` describes inventory, `planned_total` the worklist, and `recognition_completed` the actual terminal units.
3. Join `recognition_id` to parsing, TMDB and persistence. Join `search_attempt_id` to typed candidate decisions in DEBUG. Join `ai_batch_member` to provider calls by `batch_id`. Shared batch tokens belong to each API call once. Use usage coverage to distinguish unknown from zero and examine retries and fallback reasons. An API request event measures the documented client boundary.
4. Investigate anomalies using the relevant raw records and emitters. Keep accepted identity, committed state and independently verified correctness distinct. Report scope, actual counters, sanitized line references and uncertainties in Ukrainian. Give a code-change decision and the smallest useful next evidence. Follow the read-only analysis scope. [Observability report](../../../docs/reports/OBSERVABILITY_IMPROVEMENT.md)
