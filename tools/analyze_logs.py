"""Analyze MovieList JSONL locally without loading raw logs into memory."""

import argparse
from collections import Counter, defaultdict
from dataclasses import dataclass, field
import hashlib
import json
from pathlib import Path
import re
import sys


LEGACY_RECOGNITION = (
    "processed_total", "tmdb_accepted", "ai_accepted", "unresolved", "needs_review",
    "resolved", "suspicious",
)
LEGACY_HTTP = (
    "tmdb_search_calls", "tmdb_details_calls", "gemini_generate_calls", "groq_calls",
    "grok_calls", "gemini_batch_calls", "gemini_retry_calls", "gemini_disambiguation_calls",
)
BUILD = ("version", "git_commit", "build_dirty", "build_mode", "log_schema_version")
MANUAL = {"manual_correction_completed", "movie_review_confirmed", "candidate_confirmed",
          "manual_type_confirmed", "manual_title_resolved", "imdb_hint_resolved"}
TOKENS = ("input_tokens", "output_tokens", "total_tokens")
FILE_EVENTS = (
    "filename_parsed", "tmdb_search_started", "candidate_evaluated", "candidate_score_breakdown",
    "candidate_hard_rejected", "candidate_type_rejected", "best_candidate_rejected",
    "locale_candidate_selected", "candidate_selected", "preview_candidate_evaluated",
    "preview_candidate_selected", "manual_exact_candidate_evaluated", "manual_exact_candidate_selected",
    "recognition_saved", "recognition_completed", "manual_correction_completed", "api_request_completed",
    "ai_batch_started", "ai_batch_member", "ai_batch_completed", "ai_fallback", "year_mismatch_blocking",
    "gemini_merge_post_verify_rejected", "gemini_merge_tmdb_accepted", "ai_semantic_retry_filename_unverified",
)
TIMELINE_FIELDS = (
    "msg", "time", "trace_id", "search_attempt_id", "recognition_id", "batch_id", "api_request_id",
    "provider", "model", "ai_operation", "operation", "category", "attempt", "outcome", "http_status",
    "duration_ms", "input_count", "valid_count", "received_count", "usage", "tmdb_id", "media_type",
    "query", "search_language", "query_year", "target_year", "candidate_year", "year", "result_index",
    "score", "threshold", "identity_score", "titleScore", "yearScore", "langScore", "popBonus",
    "diamond_bonus", "type_score", "reason_code", "needs_review", "review_reason", "persistence",
    "reason", "finalScore", "recognition_phase", "member_recognition_id",
)


def file_key(value):
    """Use the exact catalog key, normalized only for separator differences."""
    return hashlib.sha256(value.replace("\\", "/").encode("utf-8")).hexdigest()


def key(event, name):
    value = event.get(name)
    return value if isinstance(value, str) else ""


def file_keys(event):
    keys = {key(event, name) for name in ("file_key", "member_file_key")} - {""}
    for name in ("file", "filename"):
        value = key(event, name)
        if value:
            keys.add(value if re.fullmatch(r"[a-f0-9]{64}", value) else file_key(value))
    return keys


def records(path, errors=None):
    with path.open("rb") as stream:
        for line, raw in enumerate(stream, 1):
            try:
                repeated = [0]
                def first_values(pairs):
                    result = {}
                    for name, value in pairs:
                        if name in result:
                            repeated[0] += 1
                        else:
                            result[name] = value
                    return result
                event = json.loads(raw, object_pairs_hook=first_values)
                if repeated[0] and errors is not None:
                    errors["duplicate_json_keys"] += repeated[0]
                if not isinstance(event, dict) or not key(event, "msg"):
                    raise ValueError("expected structured event")
            except (UnicodeError, ValueError, RecursionError):
                if errors is not None:
                    errors["malformed_lines"] += 1
                    if not raw.endswith(b"\n"):
                        errors["truncated_tail"] += 1
                continue
            yield line, event


def number(value):
    return type(value) is int and value >= 0


@dataclass
class Scan:
    scan_id: str
    session_id: str
    schema: int
    build: dict
    start: dict = field(default_factory=dict)
    end: dict = field(default_factory=dict)
    stages: dict = field(default_factory=lambda: defaultdict(list))
    units: dict = field(default_factory=dict)
    started_units: set = field(default_factory=set)
    api_ids: set = field(default_factory=set)
    searches: set = field(default_factory=set)
    searches_with_http: set = field(default_factory=set)
    http: Counter = field(default_factory=Counter)
    retries: Counter = field(default_factory=Counter)
    http_outcomes: Counter = field(default_factory=Counter)
    unit_http: dict = field(default_factory=lambda: defaultdict(Counter))
    ai: dict = field(default_factory=dict)
    batches: dict = field(default_factory=dict)
    fallback: Counter = field(default_factory=Counter)
    anomalies: Counter = field(default_factory=Counter)

    def batch(self, batch_id):
        return self.batches.setdefault(batch_id, {"requests": 0, "members": set()})

    def add(self, line, event):
        message = event["msg"]
        unit = key(event, "recognition_id")
        batch = key(event, "batch_id")
        if message in ("scan_session_start", "scan_completed"):
            attr = "start" if message == "scan_session_start" else "end"
            if getattr(self, attr):
                self.anomalies["duplicate_" + attr] += 1
            setattr(self, attr, {**event, "line": line})
        elif message == "scan_stage_completed":
            self.stages[key(event, "stage")].append(event.get("duration_ms"))
        elif message == "start_processing" and unit:
            if unit in self.started_units:
                self.anomalies["duplicate_unit_start"] += 1
            self.started_units.add(unit)
        elif message == "recognition_completed" and unit:
            if unit in self.units:
                self.anomalies["duplicate_unit_end"] += 1
            self.units[unit] = event
        elif message == "recognition_saved" and self.schema == 1:
            keys = file_keys(event)
            if len(keys) == 1:
                self.units[next(iter(keys))] = {**event, "file_key": next(iter(keys)), "persistence": "committed"}
        elif message == "tmdb_search_started":
            search = key(event, "search_attempt_id")
            if not search or search in self.searches:
                self.anomalies["missing_or_duplicate_search_attempt_id"] += 1
            else:
                self.searches.add(search)
        elif message == "api_request_completed":
            self.add_request(event, unit, batch)
        elif message.startswith("ai_batch_") and batch:
            state = self.batch(batch)
            if message == "ai_batch_member":
                state["members"].add((key(event, "member_file_key"), key(event, "request_id")))
            elif message in ("ai_batch_started", "ai_batch_completed"):
                phase = "started" if message.endswith("started") else "completed"
                if phase in state:
                    self.anomalies["duplicate_ai_batch_" + phase] += 1
                state[phase] = {name: event.get(name) for name in (
                    "ai_operation", "input_count", "received_count", "valid_count", "api_calls", "outcome",
                )}
        elif message == "filter_unprocessed_get_movies_failed":
            self.anomalies["storage_filter_errors"] += 1
        elif message == "ai_fallback":
            self.fallback[key(event, "reason_code") or "unknown"] += 1

    def add_request(self, event, unit, batch):
        api_id = key(event, "api_request_id")
        if not api_id or api_id in self.api_ids:
            self.anomalies["missing_or_duplicate_api_request_id"] += 1
            return
        self.api_ids.add(api_id)
        provider, category = key(event, "provider"), key(event, "category")
        if not provider or not category:
            self.anomalies["missing_api_category"] += 1
            return
        if provider == "tmdb" and category == "search":
            self.searches_with_http.add(key(event, "search_attempt_id"))
        name = provider + "." + category
        self.http[name] += 1
        self.http_outcomes[name + "." + (key(event, "outcome") or "unknown")] += 1
        if event.get("retry") is True:
            self.retries[name] += 1
        if unit:
            if not batch:
                self.unit_http[unit][name] += 1
        if provider in ("gemini", "groq", "grok") and category == "generation":
            group = (key(event, "ai_operation"), provider, key(event, "model"))
            metrics = self.ai.setdefault(group, {"requests": 0, "sum": Counter(), "known": Counter()})
            metrics["requests"] += 1
            if batch:
                self.batch(batch)["requests"] += 1
            usage = event.get("usage")
            if isinstance(usage, dict):
                for token, value in usage.items():
                    if number(value):
                        metrics["sum"][token] += value
                        metrics["known"][token] += 1
                    else:
                        self.anomalies["invalid_usage_value"] += 1

    def selected_files(self):
        result = {}
        for unit in self.units.values():
            filename = key(unit, "file_key")
            if filename and filename not in result:
                result[filename] = unit
            elif filename:
                result[filename] = None  # Ambiguous comparison key.
        return result

    def report(self):
        issues = self.anomalies.copy()
        if not self.start:
            issues["missing_scan_start"] += 1
        if not self.end:
            issues["missing_scan_end"] += 1
        outcomes = Counter(key(unit, "outcome") for unit in self.units.values())
        persistence = Counter(key(unit, "persistence") for unit in self.units.values())
        queued = Counter(key(unit, "ai_reason") or "unknown" for unit in self.units.values()
                         if unit.get("ai_queued") is True)
        needs_review = sum(unit.get("saved_needs_review") is True for unit in self.units.values())
        saved_unresolved = sum(number(unit.get("saved_tmdb_id")) and unit["saved_tmdb_id"] == 0
                               for unit in self.units.values())
        saved_unknown = sum(unit.get("persistence") == "committed" and not number(unit.get("saved_tmdb_id"))
                            for unit in self.units.values())
        unlinked_searches = len(self.searches_with_http - self.searches)
        if unlinked_searches:
            issues["unlinked_tmdb_search_attempts"] += unlinked_searches
        for unit_id, unit in self.units.items():
            reported_unit = unit.get("requests")
            if isinstance(reported_unit, dict):
                observed = self.unit_http[unit_id]
                categories = (reported_unit.keys() | observed.keys()) - {"tmdb.logical_search"}
                if any(reported_unit.get(name, 0) != observed[name] for name in categories):
                    issues["unit_request_count_mismatch"] += 1
        metrics = dict(self.http)
        metrics["tmdb.logical_search"] = len(self.searches)
        metrics["scan.storage_filter_error"] = issues["storage_filter_errors"]
        metrics["recognition.started"] = len(self.started_units)
        metrics["recognition.completed"] = len(self.units)
        metrics["recognition.ai_queued"] = queued.total()
        metrics["recognition.saved_needs_review"] = needs_review
        for name, count in outcomes.items():
            metrics["recognition." + name] = count
        for name, count in persistence.items():
            metrics["persistence." + name] = count
        unpaired = len(self.started_units ^ self.units.keys())
        if self.schema >= 2 and unpaired:
            issues["unpaired_recognition"] += unpaired
        batch_groups = defaultdict(Counter)
        for state in self.batches.values():
            start, end = state.get("started"), state.get("completed")
            operation = key(start or end or {}, "ai_operation") or "unknown"
            totals = batch_groups[operation]
            totals["started"] += bool(start)
            totals["completed"] += bool(end)
            totals["observed_api_calls"] += state["requests"]
            for name in ("input_count", "received_count", "valid_count"):
                event = start if name == "input_count" else end
                value = event.get(name) if event else None
                if number(value):
                    totals[name] += value
            if start:
                name = "ai.batch." + operation
                metrics[name] = metrics.get(name, 0) + 1
            if not start or not end:
                issues["unpaired_ai_batch"] += 1
            if end and end["api_calls"] != state["requests"]:
                issues["ai_batch_request_count_mismatch"] += 1
            # Localization may intentionally contain multiple fields or rows for a file.
            if start and (not number(start["input_count"]) or len(state["members"]) > start["input_count"]):
                issues["ai_batch_membership_mismatch"] += 1
        reported = self.end.get("requests_and_outcomes")
        differences = {}
        if self.schema >= 2 and self.end:
            if not isinstance(reported, dict):
                issues["missing_scan_counters"] += 1
            else:
                differences = {
                    name: {"reported": reported.get(name, 0), "events": metrics.get(name, 0)}
                    for name in sorted(reported.keys() | metrics.keys())
                    if reported.get(name, 0) != metrics.get(name, 0)
                }
            if differences:
                issues["scan_counter_mismatch"] += len(differences)
            for name, value in (("tmdb_accepted", outcomes["tmdb_accepted"]),
                                ("ai_accepted", outcomes["ai_accepted"]), ("unresolved", outcomes["unresolved"]),
                                ("needs_review", needs_review)):
                if self.end.get(name) != value:
                    issues["scan_outcome_count_mismatch"] += 1
            planned = self.end.get("planned_total")
            if not number(planned) or len(self.started_units) > planned or (
                    self.end.get("outcome") == "completed" and len(self.started_units) != planned):
                issues["scan_planned_count_mismatch"] += 1
        legacy = self.schema == 1
        if legacy:
            issues["legacy_trace_and_counts_partial"] += 1
            if self.end.get("processed_total") is not None:
                values = [self.end.get(name) for name in LEGACY_RECOGNITION[:4]]
                if all(number(value) for value in values) and values[0] != sum(values[1:]):
                    issues["legacy_processed_total_mismatch"] += 1
            if all(number(self.end.get(name)) for name in ("resolved", "tmdb_accepted", "ai_accepted")):
                if self.end["resolved"] != self.end["tmdb_accepted"] + self.end["ai_accepted"]:
                    issues["legacy_resolved_count_mismatch"] += 1
        costly = sorted(
            ({
                "file_key": unit.get("file_key"), "recognition_id": unit_id,
                "duration_ms": unit.get("duration_ms") if number(unit.get("duration_ms")) else None,
                "requests": dict(self.unit_http[unit_id]),
                "request_count": self.unit_http[unit_id].total(), "outcome": unit.get("outcome"),
            } for unit_id, unit in self.units.items() if not legacy),
            key=lambda unit: (-unit["request_count"], -(unit["duration_ms"] or 0), unit["file_key"] or ""),
        )[:10]
        ai = []
        for (operation, provider, model), values in sorted(self.ai.items()):
            known = values["known"]
            ai.append({
                "operation": operation or "unknown", "provider": provider, "model": model or "unknown",
                "requests": values["requests"],
                "usage": {name: {"sum": values["sum"].get(name), "known": known[name],
                                 "unknown": values["requests"] - known[name]}
                          for name in sorted(set(TOKENS) | known.keys())},
            })
        duration = self.end.get("duration_ms")
        if legacy and number(self.end.get("duration")):
            duration = self.end["duration"] / 1_000_000  # slog JSON duration was nanoseconds.
        return {
            "scan_id": self.scan_id, "session_id": self.session_id or None, "build": self.build,
            "schema": self.schema, "start": self.start.get("time"), "end": self.end.get("time"),
            "start_line": self.start.get("line"), "end_line": self.end.get("line"),
            "outcome": self.end.get("outcome") or ("cancelled" if self.end.get("cancelled") is True else "unknown"),
            "duration_ms": duration, "stage_durations_ms": dict(self.stages), "finalization": self.end.get("finalization"),
            "disk_total": self.end.get("disk_total"), "planned_total": self.end.get("planned_total"),
            "recognition": ({name: self.end.get(name) for name in LEGACY_RECOGNITION} if legacy else {
                "started": len(self.started_units), "completed": len(self.units),
                "outcomes": {name: outcomes[name] for name in (
                    "tmdb_accepted", "ai_accepted", "unresolved", "api_error", "cancelled", "storage_error", "incomplete",
                )}, "persistence": dict(persistence), "saved_needs_review": needs_review,
                "saved_unresolved": saved_unresolved, "committed_without_snapshot": saved_unknown,
                "ai_queued": queued.total(), "ai_queue_reasons": dict(queued),
                "ai_fallback_rate": queued.total() / len(self.started_units) if self.started_units else None,
            }),
            "tmdb_logical_searches": None if legacy else len(self.searches),
            "http": None if legacy else dict(self.http), "http_outcomes": dict(self.http_outcomes),
            "http_retries": dict(self.retries), "ai_requests": ai, "ai_batches": dict(batch_groups),
            "ai_provider_fallbacks": dict(self.fallback),
            "legacy_counters": {name: self.end.get(name) for name in LEGACY_HTTP} if legacy else {},
            "most_expensive_units": costly, "counter_differences": differences, "anomalies": dict(issues),
        }


def analyze(path, selected_id=None, selected_file=None):
    scans = {}
    active_legacy = {}
    session_versions = {}
    legacy_session, legacy_build = "", {}
    errors = Counter()
    manual = []
    operations = defaultdict(Counter)
    matched_traces, matched_units, matched_batches = set(), set(), set()
    matched_operations = set()
    wanted = selected_file.lower() if selected_file and re.fullmatch(r"[a-fA-F0-9]{64}", selected_file) else (
        file_key(selected_file) if selected_file else None)
    for line, event in records(path, errors):
        message = event["msg"]
        session = key(event, "session_id")
        scan_id = key(event, "scan_id")
        trace = key(event, "trace_id")
        operation = key(event, "operation_id")
        schema = event.get("log_schema_version") if number(event.get("log_schema_version")) else 1
        if message == "app_started":
            if schema == 1:
                legacy_session = f"legacy@{line}"
                legacy_build = {"version": event.get("version")}
                active_legacy.clear()
            elif session:
                session_versions[session] = event.get("version")
        if not scan_id and schema == 1:
            session = legacy_session
            if message in ("scan_session_start", "scan_completed") and trace:
                scan_id = trace
                if message == "scan_session_start":
                    active_legacy[trace] = line
                else:
                    active_legacy.pop(trace, None)
            elif trace in active_legacy:
                scan_id = trace
        if scan_id:
            build = {name: event.get(name) for name in BUILD} if schema >= 2 else legacy_build
            if schema >= 2 and build["version"] is None:
                build["version"] = session_versions.get(session)
            scan = scans.setdefault((session, scan_id), Scan(scan_id, session, schema, build))
            scan.add(line, event)
        if message == "manual_correction_completed" or (message in MANUAL and schema == 1):
            if wanted is None or wanted in file_keys(event):
                manual.append({name: event.get(name) for name in (
                    "msg", "time", "operation", "operation_id", "correction_kind", "persistence", "outcome",
                    "old_tmdb_id", "old_media_type", "old_needs_review", "new_tmdb_id", "new_media_type",
                    "new_needs_review", "tmdb_id", "media_type",
                ) if name in event})
        if operation and not scan_id and message == "api_request_completed":
            operations[(session, operation, key(event, "operation"))][
                key(event, "provider") + "." + key(event, "category")] += 1
        if wanted is not None and wanted in file_keys(event):
            if trace and schema == 1 and trace != "unknown":
                matched_traces.add((session, trace))
            if operation and not scan_id:
                matched_operations.add((session, operation))
            if unit := key(event, "recognition_id"):
                matched_units.add(unit)
            if batch := key(event, "batch_id"):
                matched_batches.add(batch)
    candidates = [scan for scan in scans.values() if selected_id is None or scan.scan_id == selected_id]
    if selected_id and len(candidates) != 1:
        raise ValueError("scan_id absent or ambiguous")
    selected = max(candidates, key=lambda scan: scan.end.get("line", 0), default=None)
    if selected and not selected.end and selected_id is None:
        selected = None
    timeline = []
    if wanted is not None:
        legacy_session = ""
        for line, event in records(path):
            session = key(event, "session_id")
            if not session and event.get("msg") == "app_started":
                legacy_session = f"legacy@{line}"
            if wanted in file_keys(event) or (
                key(event, "recognition_id") in matched_units or key(event, "batch_id") in matched_batches
                or (session or legacy_session, key(event, "trace_id")) in matched_traces
            ):
                if event["msg"] in FILE_EVENTS and (not selected_id or key(event, "scan_id") in ("", selected_id)):
                    timeline.append({"line": line, **{name: event[name] for name in TIMELINE_FIELDS if name in event}})
    return {
        "scan": selected.report() if selected else None,
        "scans": [{"scan_id": scan.scan_id, "session_id": scan.session_id or None,
                   "started": bool(scan.start), "end_event_seen": bool(scan.end)} for scan in scans.values()],
        "log_anomalies": dict(errors), "manual_corrections": manual,
        "other_operations": [{"session_id": session, "operation_id": operation, "operation": kind, "http": dict(counts)}
                             for (session, operation, kind), counts in operations.items()
                             if wanted is None or (session, operation) in matched_operations],
        "file": {"file_key": wanted, "timeline": timeline, "shared_ai_batches": len(matched_batches)} if wanted else None,
    }, selected


def compare(before, after):
    if not before or not after or before.schema != after.schema:
        return {"comparable": False, "reason": "missing_scan_or_schema_mismatch"}
    a, b = before.selected_files(), after.selected_files()
    pairs = {name for name in a.keys() & b.keys() if a[name] and b[name]}
    if not pairs:
        return {"comparable": False, "reason": "no_unambiguous_catalog_keys",
                "before_only": len(a.keys() - b.keys()), "after_only": len(b.keys() - a.keys())}
    changes = []
    unknown = 0
    prefix = "saved_" if before.schema >= 2 else ""
    fields = [prefix + field for field in ("tmdb_id", "media_type", "needs_review", "review_reason")]
    for name in sorted(pairs):
        if any(any(field not in row for field in fields) for row in (a[name], b[name])):
            unknown += 1
        elif any(a[name][field] != b[name][field] for field in fields):
            changes.append({"file_key": name, "before": {field: a[name][field] for field in fields},
                            "after": {field: b[name][field] for field in fields}})
    return {
        "comparable": len(pairs) > unknown, "matched": len(pairs), "unknown_persistence": unknown,
        "ambiguous_keys": len((a.keys() & b.keys()) - pairs),
        "before_only": len(a.keys() - b.keys()), "after_only": len(b.keys() - a.keys()),
        "same_observed_file_set": set(a) == set(b), "observed_catalog_changes": changes,
        "disk_totals": [before.end.get("disk_total"), after.end.get("disk_total")],
        "http_delta": ({name: after.http[name] - before.http[name] for name in sorted(before.http.keys() | after.http.keys())}
                       if before.schema >= 2 and before.end.get("outcome") == after.end.get("outcome") == "completed"
                       and before.end.get("disk_total") == after.end.get("disk_total") and set(a) == set(b) else None),
        "scope": "observed recognition records; inventory and identity accuracy require independent evidence",
    }


def markdown(data, depth=2):
    """Render every report section without embedding any raw JSONL records."""
    lines = []
    for name, value in data.items():
        title = name.replace("_", " ").capitalize()
        if isinstance(value, dict) and depth < 5 and value:
            lines.extend([f"{'#' * depth} {title}", "", *markdown(value, depth + 1), ""])
        else:
            rendered = json.dumps(value, ensure_ascii=False, sort_keys=True).replace("`", "\\u0060")
            lines.append(f"- **{title}** `{rendered}`")
    return lines


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("logs", type=Path, nargs="+", metavar="JSONL")
    parser.add_argument("--scan-id")
    parser.add_argument("--compare-scan-id", help="scan in the second log, or a second scan in the same log")
    parser.add_argument("--file", help="exact catalog filename (slashes interchangeable) or SHA-256 file key")
    parser.add_argument("--format", choices=("markdown", "json"), default="markdown")
    args = parser.parse_args(argv)
    if len(args.logs) > 2:
        parser.error("provide one log or two logs to compare")
    try:
        first, scan = analyze(args.logs[0], args.scan_id, args.file)
        if len(args.logs) == 2 or args.compare_scan_id:
            second, other = analyze(args.logs[-1], args.compare_scan_id, args.file)
            data = {"before": first, "after": second, "comparison": compare(scan, other)}
        else:
            data = first
    except (OSError, ValueError) as exc:
        parser.exit(2, f"{type(exc).__name__}: {exc.strerror if isinstance(exc, OSError) else exc}\n")
    if args.format == "json":
        print(json.dumps(data, indent=2, ensure_ascii=False))
    else:
        print("# MovieList log analysis\n\n" + "\n".join(markdown(data)))


if __name__ == "__main__":
    sys.stdout.reconfigure(encoding="utf-8")
    main()
