---
name: movielist-log-analysis
description: Analyze MovieList scan or correction logs and assess whether evidence warrants code changes for recognition, localization, cancellation, quota failures, or request usage.
---

# MovieList Log Analysis

Use [AGENTS.md](../../../AGENTS.md) and the supplied log or requested session. MovieList appends to `logs/app.jsonl` under the running installation’s base directory. Locate the relevant log without launching MovieList. [Log locations](../../../docs/operations/DEVELOPMENT.md#налаштування-логи-й-експорт)

1. Stream JSONL programmatically. Retain line numbers and group `msg` counts by `trace_id`, operation and time window. Count malformed or truncated records and events without a trace separately. Timestamps lack an offset. Confirm the session timezone before conversion.
2. Extract a compact summary. For scans, use `scan_completed`, `cancelled`, `scan_cancelled` and preceding errors to assess completeness. Compare `processed_total` with `tmdb_accepted + ai_accepted + unresolved` and check `resolved = tmdb_accepted + ai_accepted`. Use `disk_total` as inventory size. `needs_review` can include confirmed records. Investigate discrepancies using `batch_save_success` and `recognition_saved`. A deferred completion event establishes finalization.
3. Identify anomalies in persistence, recognition and localization, cancellation or provider usage. Compare `tmdb_search_calls`, `tmdb_details_calls`, Gemini counters, `groq_calls` and legacy `grok_calls` where present. TMDB search/details count HTTP attempts for those endpoint classes, including retries. Alias, IMDb and poster traffic is outside these counters. Distinguish absent fields from zero and consider concurrent operations sharing client counters.
4. Inspect only relevant raw records and their emitters. Correlate parsing, typed lookup, rescue, AI verification and persistence. Separate quota, throttling, request-size, model availability, transport and cancellation from final failure. Redact secrets and private data, raw errors, URLs and provider payloads in evidence. [Scan summary](../../../app.go#L671), [Persistence](../../../app_recognition_log.go), [Request counters](../../../internal/tmdb/client.go#L881), [Recognition](../../../docs/architecture/RECOGNITION.md)
5. Report scope, counters, anomalies, redacted trace or file/line references and gaps in Ukrainian. A confirmed saved identity requires evidence of typed TMDB verification and persistence. End with a code-change decision (required fix, optional improvement, none, or insufficient evidence). Give actionable items priority, scope, expected behavior and verification, including API costs where relevant. Flag policy changes for a separate decision and give the smallest missing evidence when needed. Implementation requires a separate request.

The 3.0.3 workflow uses a local streaming reader. After acceptance of [Observability](../../../ROADMAP.md), update this procedure to match the delivered analyzer and schema.
