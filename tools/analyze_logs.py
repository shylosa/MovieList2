"""Analyze MovieList JSONL locally without loading raw logs into memory."""

import argparse
from collections import Counter, defaultdict
from dataclasses import dataclass, field
from datetime import datetime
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
    "mistral_calls", "gemini_batch_calls", "gemini_retry_calls", "gemini_disambiguation_calls",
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
    "localization_result",
    "ai_recognition_contract", "ai_recognition_slot", "ai_recognition_payload", "ai_missing_slots_fallback",
    "ai_tmdb_search", "ai_typed_details_reused", "ai_verification_result", "fix_individual_completed",
    "candidate_search_pagination", "candidate_search_reverse_transliteration",
    "ai_batch_started", "ai_batch_member", "ai_batch_completed", "ai_fallback", "year_mismatch_blocking",
    "gemini_merge_post_verify_rejected", "gemini_merge_tmdb_accepted", "ai_semantic_retry_filename_unverified",
    "recognition_candidate_evaluated", "recognition_candidate_selected", "recognition_candidate_budget",
    "recognition_candidate_unverified", "recognition_details_verified", "recognition_root_reused",
    "recognition_competitor", "recognition_search_row_rejected", "ai_title_metadata_unavailable", "ai_stage_deadline",
    "recognition_policy_unresolved", "recognition_credits_unavailable", "recognition_b1_decision",
    "ai_recognition_input", "ai_recognition_input_candidate", "ai_recognition_object",
    "ai_recognition_object_fields", "ai_recognition_decode_failed", "ai_recognition_slot_completed",
    "recognition_recovery_started", "recognition_recovery_search", "recognition_recovery_completed",
    "recognition_recovery_forms", "recognition_recovery_skipped", "recognition_statistical_tiebreaker",
    "recognition_search_candidate", "recognition_candidate_priority", "recognition_vote_count_conflict",
    "ai_hypothesis_title_mismatch", "ai_verification_details_started", "recognition_recovery_evidence",
    "ai_tmdb_year_decision", "ai_hypothesis_ranked",
    "ai_verification_started", "ai_verification_candidate", "ai_verification_competitor", "ai_tmdb_search_results",
    "tmdb_search_page", "candidate_search_query", "candidate_search_locale", "candidate_search_row",
    "candidate_search_reverse_forms", "candidate_search_fallback_skipped", "candidate_search_query_skipped",
    "candidate_search_pagination_skipped", "candidate_search_filtered", "candidate_search_b1",
    "candidate_search_cascade_completed", "candidate_search_completed", "candidate_confirmed",
    "review_candidate_formed", "review_candidate_saved", "review_candidate_replaced", "review_candidate_loaded",
    "review_candidate_displayed", "review_candidate_confirmed", "review_candidate_cleared",
    "recognition_media_type", "recognition_folder_evidence", "grouped_tv_applied", "ai_recognition_contract",
    "ai_tmdb_propose_route", "ai_tmdb_typed_fallback", "ai_tmdb_year_conflict",
    "manual_exact_candidate_rejected", "candidate_search_rank", "candidate_search_b1_rank",
)
TIMELINE_FIELDS = (
    "msg", "time", "trace_id", "search_attempt_id", "recognition_id", "batch_id", "api_request_id",
    "provider", "model", "ai_operation", "operation", "category", "attempt", "outcome", "http_status",
    "duration_ms", "input_count", "valid_count", "received_count", "usage", "tmdb_id", "media_type",
    "query", "search_language", "query_year", "target_year", "candidate_year", "year", "result_index",
    "score", "threshold", "identity_score", "titleScore", "yearScore", "langScore", "popBonus",
    "diamond_bonus", "type_score", "reason_code", "needs_review", "review_reason", "persistence",
    "reason", "finalScore", "recognition_phase", "member_recognition_id", "operation_id",
    "title_evidence", "title_class", "year_role", "movie_year_class", "runtime", "flpr",
    "production_countries", "country_priority", "strict_type", "append_to_response",
    "limit", "used", "reserved", "next_class", "alias_state", "translation_state",
    "model_timeout_ms", "batch_remaining_ms", "stage_remaining_ms", "thinking_or_reasoning",
    "undelivered_count", "search_year", "winner_tmdb_id", "saved_tmdb_id", "saved_media_type", "saved_needs_review",
    "request_id", "object_index", "action", "validation", "reason_codes", "candidate", "candidate_ids", "candidate_count", "details_identity",
    "search_title", "field_states", "field_errors", "normalization", "contract", "prompt_version", "technical_attempt",
    "json_error_type", "json_error_offset", "json_structure", "clean_title", "transliterated_hint", "folder_title", "strict_tv",
    "media_type_hint", "ai_reason", "display_title", "original_title", "titles", "verified",
    "whitelist_validated", "b1_available", "b1_eligible", "competitor", "title_match", "transformed",
    "strong_threshold", "prior_search_title_evidence", "prior_search_title_class", "source", "endpoint_type",
    "lang", "page", "total_pages", "total_results", "count", "forms", "transformations", "partial",
    "invalid_terminal_count", "missing_terminal_count", "undelivered_terminal_count", "recovered_count",
    "type_reliability", "marker", "primary_video_count", "auxiliary_video_count", "release_folder", "episode_count",
    "schema_version", "detected_media_type", "year_source", "search_reused", "ai_year", "year_delta", "rank", "exact",
    "search_used", "search_limit", "verification_result", "unique_candidates", "compatible_candidates",
    "verification_candidates", "details_budget_remaining", "equivalent_outside_budget",
    "search_remaining", "details_remaining", "criterion", "candidates", "minimum_votes", "minimum_ratio",
    "dominant_candidate", "unverified_competitor", "statistical_tiebreaker",
    "file_title_class", "hypothesis_title_class", "year_class",
    "vote_count", "vote_count_state", "vote_source", "row_vote_count", "row_vote_count_state",
    "title_source", "plot_source", "initial_title", "need_title", "need_plot", "returned_title",
    "returned_title_language", "returned_plot_language", "title_outcome", "plot_outcome",
    "saved_title", "saved_title_language", "localization_complete",
    "pool_size", "details_limit", "outside_budget", "unverified_candidates", "details_slot", "priority_reason",
    "leader_tmdb_id", "leader_vote_count", "winner_vote_count", "hypothesis_title",
    "first_source", "first_vote_count", "second_source", "second_vote_count",
    "details_order", "outside_hypothesis_budget", "outside_budget_candidates",
)
HASH = re.compile(r"[a-f0-9]{64}")


def file_key(value):
    """Use the exact catalog key, normalized only for separator differences."""
    return hashlib.sha256(value.replace("\\", "/").encode("utf-8")).hexdigest()


def key(event, name):
    value = event.get(name)
    return value if isinstance(value, str) else ""


def file_keys(event, schema):
    keys = {key(event, name) for name in ("file_key", "member_file_key")} - {""}
    for name in ("file", "filename"):
        value = key(event, name)
        if value:
            keys.add(value if schema >= 2 and HASH.fullmatch(value) else file_key(value))
    return keys


def catalog_keys(event, schema):
    """Only use fields whose emitters identify a catalog record."""
    if schema >= 2:
        value = key(event, "file_key")
        return {value} if HASH.fullmatch(value) else set()
    return {file_key(value) for name in ("file", "filename") if (value := key(event, name))}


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


def typed_identity(event, prefix):
    identity, media_type = event.get(prefix + "tmdb_id"), event.get(prefix + "media_type")
    if not number(identity):
        return None
    if identity == 0:
        return (None, 0)
    return (media_type, identity) if media_type in ("movie", "tv") else None


def saved_prefix(schema):
    return "saved_" if schema >= 2 else ""


def duration_ms(scan):
    if scan.schema == 1 and number(scan.end.get("duration")):
        return scan.end["duration"] / 1_000_000  # Legacy slog duration was nanoseconds.
    value = scan.end.get("duration_ms")
    return value if number(value) else None


@dataclass
class RecoveryDiagnostics:
    counts: dict = field(default_factory=lambda: defaultdict(Counter))
    batches: dict = field(default_factory=dict)
    terminal: dict = field(default_factory=dict)
    requests: set = field(default_factory=set)

    def add(self, event):
        message = event["msg"]
        batch_id = key(event, "batch_id")
        reason = key(event, "reason_code")
        validation = key(event, "validation")
        if message in ("ai_recognition_object", "ai_recognition_decode_failed"):
            if message == "ai_recognition_object":
                self.counts["objects"]["received"] += 1
                self.counts["objects"][validation or "unknown"] += 1
                normalization = event.get("normalization")
                if isinstance(normalization, list):
                    self.counts["normalization"].update({item for item in normalization if isinstance(item, str)})
            reasons = event.get("reason_codes")
            if isinstance(reasons, list):
                self.counts["validation_reasons"].update({r for r in reasons if isinstance(r, str)})
            if reason:
                self.counts["validation_reasons"][reason] += 1
        elif message == "ai_batch_started" and event.get("ai_operation") == "recognition":
            self.batches.setdefault(batch_id, {})["requested"] = event.get("input_count")
        elif message == "ai_batch_completed" and event.get("ai_operation") == "recognition":
            batch = self.batches.setdefault(batch_id, {})
            batch["completed"] = True
            for name in ("received_count", "recovered_count", "valid_count", "invalid_terminal_count",
                         "missing_terminal_count", "undelivered_terminal_count"):
                if number(event.get(name)):
                    batch[name] = event[name]
        elif message == "ai_recognition_slot_completed":
            slots = self.terminal.setdefault(batch_id, {})
            slot = key(event, "request_id")
            if not slot or slot in slots:
                self.counts["reconciliation_issues"]["duplicate_or_missing_slot_id"] += 1
            slots[slot] = validation or "unknown"
        elif message == "api_request_completed" and event.get("ai_operation") == "recognition":
            request = key(event, "api_request_id")
            if request:
                self.requests.add(request)
        elif message == "ai_missing_slots_fallback":
            self.counts["technical_fallback"]["subsets"] += 1
        elif message == "recognition_media_type":
            self.counts["media_type_decisions"][f'{key(event, "media_type")}.{key(event, "type_reliability")}.{reason}'] += 1
        elif message == "ai_tmdb_propose_route":
            self.counts["propose_routes"][f'{key(event, "media_type")}.{key(event, "year_source")}'] += 1
        elif message in ("recognition_recovery_started", "recognition_recovery_completed", "recognition_recovery_skipped"):
            source = key(event, "source")
            self.counts[message][reason or "unknown"] += 1
            if source:
                self.counts[message + "_by_source"][f"{source}.{reason or 'unknown'}"] += 1
        elif message in ("ai_tmdb_year_decision", "recognition_statistical_tiebreaker"):
            self.counts[message][reason or "unknown"] += 1
            if message == "recognition_statistical_tiebreaker":
                unverified = event.get("unverified_candidates")
                if isinstance(unverified, list):
                    for row in unverified:
                        if isinstance(row, dict):
                            state = row.get("vote_count_state")
                            self.counts["statistical_tiebreaker_unverified"][state if isinstance(state, str) else "unknown"] += 1
        elif message == "recognition_candidate_selected" and event.get("statistical_tiebreaker") is True:
            self.counts["statistical_selections"]["vote_count"] += 1
        elif message == "recognition_candidate_unverified":
            self.counts["candidate_unverified"][reason or "unknown"] += 1
        elif message == "recognition_recovery_evidence":
            self.counts["recovery_evidence"][key(event, "source") or "unknown"] += 1
        elif message == "ai_verification_details_started":
            self.counts["candidate_priority"]["ai_details_started"] += 1
        elif message == "recognition_candidate_priority":
            pool = event.get("candidates")
            if isinstance(pool, list):
                for row in pool:
                    if isinstance(row, dict):
                        priority = row.get("priority_reason")
                        self.counts["candidate_priority"][priority if isinstance(priority, str) else "unknown"] += 1
                        if row.get("details_slot") is True:
                            self.counts["candidate_priority"]["details_slot"] += 1
        elif message == "recognition_search_candidate":
            state = event.get("vote_count_state")
            self.counts["search_candidate_votes"][state if isinstance(state, str) else "unknown"] += 1
        elif message == "recognition_vote_count_conflict":
            pair = f'{key(event, "first_source") or "unknown"}->{key(event, "second_source") or "unknown"}'
            self.counts["vote_count_conflicts"][pair] += 1
        elif message == "ai_hypothesis_title_mismatch":
            self.counts["hypothesis_title_mismatch"][reason or "unknown"] += 1
        elif message == "recognition_recovery_search":
            reuse = event.get("search_reused")
            route = "reused" if reuse is True else "executed" if reuse is False else "unknown"
            if reason in ("already_verified_in_propose", "search_budget_exhausted"):
                route = reason
            self.counts[message][f'{key(event, "source") or "unknown"}.{route}'] += 1
        elif message == "ai_hypothesis_ranked":
            for field_name in ("unique_candidates", "compatible_candidates"):
                if number(event.get(field_name)):
                    self.counts[message][field_name] += event[field_name]
            if event.get("equivalent_outside_budget") is True:
                self.counts[message]["equivalent_outside_budget"] += 1
        elif message in ("ai_tmdb_typed_fallback", "ai_tmdb_year_conflict", "candidate_search_fallback_skipped",
                         "candidate_search_reverse_transliteration", "manual_exact_candidate_rejected", "candidate_search_b1_rank"):
            self.counts[message][reason or "unknown"] += 1
        elif message == "manual_exact_candidate_evaluated" and reason == "filename_year_mismatch":
            self.counts["manual_exact_candidate_rejected"][reason] += 1
        elif message == "ai_verification_result":
            action, outcome = key(event, "action"), key(event, "outcome")
            if action and outcome:
                self.counts["verification_outcomes"][f"{action}.{outcome}"] += 1
            if reason and outcome not in ("accepted", "accepted_with_review"):
                self.counts["verification_rejections"][reason] += 1
        elif message == "candidate_search_completed" and event.get("count") == 0:
            self.counts["empty_variants"][reason or "unknown"] += 1
        elif message.startswith("review_candidate_"):
            self.counts["b1"][message.removeprefix("review_candidate_")] += 1
        if reason and ("deadline" in reason or "timeout" in reason or reason == "cancelled"):
            if message in ("ai_batch_completed", "recognition_completed", "ai_recognition_slot_completed",
                           "api_request_completed", "candidate_search_completed", "ai_stage_deadline"):
                self.counts["budget_outcomes"][f"{message}.{reason}"] += 1

    def report(self):
        counts = {kind: dict(values) for kind, values in self.counts.items()}
        if not self.batches:
            return counts
        logical = Counter()
        coverage = Counter()
        for batch_id, batch in self.batches.items():
            requested = batch.get("requested")
            if number(requested):
                logical["requested"] += requested
                coverage["requested"] += 1
            for name in ("received_count", "recovered_count"):
                if name in batch:
                    logical[name] += batch[name]
                    coverage[name] += 1
            if batch_id not in self.terminal:
                continue
            for state in self.terminal[batch_id].values():
                logical[state] += 1
            coverage["terminal_batches"] += 1
            if batch.get("completed"):
                observed = Counter(self.terminal[batch_id].values())
                expected = {"valid": batch.get("valid_count"), "invalid": batch.get("invalid_terminal_count"),
                            "missing": batch.get("missing_terminal_count"),
                            "undelivered": batch.get("undelivered_terminal_count")}
                if len(self.terminal[batch_id]) != requested or any(observed[state] != count for state, count in expected.items()):
                    coverage["reconciliation_failures"] += 1
        counts.update(logical_slots=dict(logical), slot_coverage=dict(coverage),
                      logical_batches=len(self.batches), physical_inference=len(self.requests))
        return counts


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
    duplicate_units: set = field(default_factory=set)
    ambiguous_file_keys: set = field(default_factory=set)
    started_units: set = field(default_factory=set)
    api_ids: set = field(default_factory=set)
    searches: set = field(default_factory=set)
    searches_with_http: set = field(default_factory=set)
    http: Counter = field(default_factory=Counter)
    tmdb_combined: Counter = field(default_factory=Counter)
    tmdb_appended: Counter = field(default_factory=Counter)
    retries: Counter = field(default_factory=Counter)
    http_outcomes: Counter = field(default_factory=Counter)
    unit_http: dict = field(default_factory=lambda: defaultdict(Counter))
    unit_searches: Counter = field(default_factory=Counter)
    unit_ai_searches: Counter = field(default_factory=Counter)
    ai: dict = field(default_factory=dict)
    batches: dict = field(default_factory=dict)
    fallback: Counter = field(default_factory=Counter)
    recognition_v2: Counter = field(default_factory=Counter)
    recovery: RecoveryDiagnostics = field(default_factory=RecoveryDiagnostics)
    ai_request_reasons: Counter = field(default_factory=Counter)
    anomalies: Counter = field(default_factory=Counter)
    authorization: dict = field(default_factory=dict)
    sources: list = field(default_factory=list)

    def batch(self, batch_id):
        return self.batches.setdefault(batch_id, {"requests": 0, "members": set()})

    def add(self, line, event):
        self.recovery.add(event)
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
        elif message == "tmdb_scan_authorization_failed":
            if self.authorization:
                self.anomalies["duplicate_tmdb_authorization_failure"] += 1
            else:
                self.authorization = {name: event.get(name) for name in (
                    "time", "operation_id", "endpoint", "http_status", "reason_code",
                    "other_in_flight", "physical_attempts_at_failure",
                )}
        elif message == "scan_source_cleanup":
            self.sources.append({name: event.get(name) for name in (
                "source_id", "source_state", "video_count", "selected_count", "known_count", "protected_count",
                "deleted_count", "cleanup", "reason_code", "poster_cleanup", "scan_outcome",
            )})
        elif message == "start_processing" and unit:
            if unit in self.started_units:
                self.anomalies["duplicate_unit_start"] += 1
            self.started_units.add(unit)
        elif message == "recognition_completed" and unit:
            if unit in self.units:
                self.anomalies["duplicate_unit_end"] += 1
                self.duplicate_units.add(unit)
                self.ambiguous_file_keys.update(catalog_keys(self.units[unit], self.schema))
            self.units[unit] = event
        elif message == "recognition_saved" and self.schema == 1:
            keys = catalog_keys(event, self.schema)
            if len(keys) == 1:
                filename = next(iter(keys))
                if filename in self.units:
                    self.ambiguous_file_keys.add(filename)
                self.units[filename] = {**event, "file_key": filename, "persistence": "committed"}
            else:
                self.ambiguous_file_keys.update(keys)
                self.anomalies["legacy_snapshot_without_unique_key"] += 1
        elif message == "tmdb_search_started":
            search = key(event, "search_attempt_id")
            if not search or search in self.searches:
                self.anomalies["missing_or_duplicate_search_attempt_id"] += 1
            else:
                self.searches.add(search)
                if unit:
                    self.unit_searches[unit] += 1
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
                    "reason_code", "undelivered_count",
                )}
        elif message == "filter_unprocessed_get_movies_failed":
            self.anomalies["storage_filter_errors"] += 1
        elif message == "ai_recognition_contract":
            self.recognition_v2["logical_batches"] += 1
            if number(event.get("prompt_bytes")):
                self.recognition_v2["prompt_bytes"] += event["prompt_bytes"]
        elif message == "ai_recognition_payload":
            if number(event.get("response_bytes")):
                self.recognition_v2["response_bytes"] += event["response_bytes"]
        elif message == "ai_recognition_slot":
            action = key(event, "action")
            if action:
                self.recognition_v2[action] += 1
            validation = key(event, "validation")
            if validation:
                self.recognition_v2["validation." + validation] += 1
        elif message == "ai_missing_slots_fallback":
            self.recognition_v2["missing_subset_fallbacks"] += 1
            if number(event.get("prompt_bytes")):
                self.recognition_v2["prompt_bytes"] += event["prompt_bytes"]
        elif message == "ai_tmdb_search":
            self.recognition_v2["tmdb_search_after_ai"] += 1
            if unit:
                self.unit_ai_searches[unit] += 1
        elif message == "ai_typed_details_reused":
            self.recognition_v2["typed_details_reused"] += 1
        elif message == "ai_verification_result":
            outcome = key(event, "outcome")
            if outcome:
                self.recognition_v2[outcome] += 1
        elif message == "ai_model_fallback" and event.get("ai_operation") == "recognition":
            self.recognition_v2["model_fallbacks"] += 1
        elif message == "ai_fallback":
            if event.get("ai_operation") == "recognition":
                self.recognition_v2["provider_fallbacks"] += 1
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
        if name == "tmdb.details":
            resources = key(event, "append_to_response")
            if resources:
                self.tmdb_combined[resources] += 1
                self.tmdb_appended.update(set(resources.split(",")))
        self.http_outcomes[name + "." + (key(event, "outcome") or "unknown")] += 1
        if event.get("retry") is True:
            self.retries[name] += 1
        if unit:
            if not batch:
                self.unit_http[unit][name] += 1
        if provider in ("gemini", "groq", "mistral") and category == "generation":
            reason = key(event, "reason_code")
            if reason:
                self.ai_request_reasons[reason] += 1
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
        result = dict.fromkeys(self.ambiguous_file_keys)
        for unit_id, unit in self.units.items():
            filename = key(unit, "file_key")
            if HASH.fullmatch(filename):
                result[filename] = unit if filename not in result and unit_id not in self.duplicate_units else None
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
                http = self.unit_http[unit_id]
                non_api = {
                    "tmdb.logical_search": (self.unit_searches[unit_id], "unit_logical_search_count_mismatch"),
                    "tmdb.ai_search": (self.unit_ai_searches[unit_id], "unit_ai_search_count_mismatch"),
                    "recognition.started": (int(unit_id in self.started_units), "unit_lifecycle_count_mismatch"),
                }
                api_names = (reported_unit.keys() | http.keys()) - non_api.keys()
                if any(not number(reported_unit.get(name, 0)) or reported_unit.get(name, 0) != http[name]
                       for name in api_names):
                    issues["unit_request_count_mismatch"] += 1
                for name, (observed, issue) in non_api.items():
                    value = reported_unit.get(name, 0)
                    if not number(value) or value != observed:
                        issues[issue] += 1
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
            for name in ("input_count", "received_count", "valid_count", "undelivered_count"):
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
        if self.recognition_v2["tmdb_search_after_ai"]:
            metrics["tmdb.ai_search"] = self.recognition_v2["tmdb_search_after_ai"]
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
        batch_reasons = Counter()
        undelivered = defaultdict(lambda: {"known_batches": 0, "slots": 0})
        for batch in self.batches.values():
            completed = batch.get("completed", {})
            reason = key(completed, "reason_code")
            if reason:
                batch_reasons[reason] += 1
            slots = completed.get("undelivered_count")
            if number(slots):
                group = undelivered[key(completed, "ai_operation") or "unknown"]
                group["known_batches"] += 1
                group["slots"] += slots
        return {
            "scan_id": self.scan_id, "session_id": self.session_id or None, "build": self.build,
            "schema": self.schema, "start": self.start.get("time"), "end": self.end.get("time"),
            "start_line": self.start.get("line"), "end_line": self.end.get("line"),
            "outcome": self.end.get("outcome") or ("cancelled" if self.end.get("cancelled") is True else "unknown"),
            "duration_ms": duration_ms(self), "stage_durations_ms": dict(self.stages), "finalization": self.end.get("finalization"),
            "disk_total": self.end.get("disk_total"), "planned_total": self.end.get("planned_total"),
            "reliability": ({
                "authorization_failure": self.authorization or None,
                "tmdb_api": self.end.get("tmdb_api"),
                "sources": self.sources,
                "cleanup": self.end.get("cleanup"), "poster_cleanup": self.end.get("poster_cleanup"),
                "files": {
                    "completed": outcomes["tmdb_accepted"] + outcomes["ai_accepted"] + outcomes["unresolved"],
                    "committed": persistence["committed"],
                    "failed": outcomes["api_error"] + outcomes["storage_error"],
                    "cancelled": outcomes["cancelled"],
                    "incomplete": outcomes["incomplete"],
                    "not_started": self.end.get("recognition_not_started"),
                },
            } if self.authorization or self.sources or "tmdb_api" in self.end else None),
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
            "tmdb_combined_details": dict(self.tmdb_combined) or None,
            "tmdb_appended_resources": dict(self.tmdb_appended) or None,
            "http_retries": dict(self.retries), "ai_requests": ai, "ai_batches": dict(batch_groups),
            "ai_provider_fallbacks": dict(self.fallback),
            "recognition_recovery": self.recovery.report(),
            "recognition_v2": ({
                **self.recognition_v2,
                "physical_inferences": batch_groups["recognition"]["observed_api_calls"],
                "provider_fallbacks": self.recognition_v2["provider_fallbacks"],
                "model_fallbacks": self.recognition_v2["model_fallbacks"],
                "undelivered": batch_groups["recognition"]["undelivered_count"],
            } if self.recognition_v2["logical_batches"] else None),
            "ai_request_reasons": dict(self.ai_request_reasons),
            "ai_batch_reasons": dict(batch_reasons), "ai_undelivered": dict(undelivered),
            "legacy_counters": {name: self.end.get(name) for name in LEGACY_HTTP} if legacy else {},
            "most_expensive_units": costly, "counter_differences": differences, "anomalies": dict(issues),
        }


@dataclass(frozen=True)
class EventScope:
    session: str
    scan_id: str
    schema: int


def scoped_records(path, errors=None):
    active_legacy = set()
    legacy_session = ""
    for line, event in records(path, errors):
        session, scan_id, trace = (key(event, name) for name in ("session_id", "scan_id", "trace_id"))
        schema = event.get("log_schema_version") if number(event.get("log_schema_version")) else 1
        message = event["msg"]
        if schema == 1:
            if message == "app_started":
                legacy_session = f"legacy@{line}"
                active_legacy.clear()
            session = legacy_session
            if not scan_id and trace and trace != "unknown":
                if message == "scan_session_start":
                    active_legacy.add(trace)
                    scan_id = trace
                elif message == "scan_completed":
                    active_legacy.discard(trace)
                    scan_id = trace
                elif trace in active_legacy and message not in MANUAL:
                    scan_id = trace
        yield line, event, EventScope(session, scan_id, schema)


def manual_result(event):
    if event["msg"] in ("movie_review_confirmed", "manual_type_confirmed"):
        return "confirmed_identity"
    if event["msg"] != "manual_correction_completed":
        return "unknown"
    if event.get("outcome") in ("error", "cancelled", "no_write") or event.get("persistence") in ("failed", "cancelled"):
        return "failed"
    old, new = typed_identity(event, "old_"), typed_identity(event, "new_")
    if event.get("persistence") != "committed" or old is None or new is None or new[1] == 0:
        return "unknown"
    if old[1] == 0:
        return "assigned_identity"
    if old != new:
        return "replaced_identity"
    if event.get("correction_kind") == "confirm_identity":
        return "confirmed_identity"
    return "unknown"


def event_time(event):
    try:
        return datetime.fromisoformat(key(event, "time").replace("Z", "+00:00"))
    except ValueError:
        return None


def prior_recognition(snapshot, manual):
    if not snapshot:
        return None
    line, scope, event = snapshot
    prefix = saved_prefix(scope.schema)
    old = typed_identity(manual, "old_")
    prior_time, manual_time = event_time(event), event_time(manual)
    if old is None or old != typed_identity(event, prefix) or prior_time is None or manual_time is None:
        return None
    if (prior_time.utcoffset() is None) != (manual_time.utcoffset() is None) or prior_time > manual_time:
        return None
    old_review, saved_review = manual.get("old_needs_review"), event.get(prefix + "needs_review")
    if type(old_review) is bool and type(saved_review) is bool and old_review != saved_review:
        return None
    return {"session_id": scope.session, "scan_id": scope.scan_id, "line": line, "time": event["time"]}


def manual_report(manual, selected, scans):
    groups = {}
    selected_key = (selected.session_id, selected.scan_id) if selected else None
    for entry in manual:
        session, scan_id = entry["session_id"], entry["scan_id"]
        scan_key = (session or "", scan_id)
        if scan_id and scan_key == selected_key:
            name = "selected_scan"
        elif scan_id and scan_key in scans:
            name = "other_scan"
        elif scan_id:
            name = "unknown_scan"
        else:
            name = "outside_scan" if session else "unknown_session"
        entry["scope"] = name
        group = groups.setdefault((name, *scan_key), {
            "scope": name, "session_id": entry["session_id"], "scan_id": entry["scan_id"],
            "first_line": entry["line"], "first_event_time": entry["time"], "count": 0, "results": Counter(),
        })
        group["last_line"] = entry["line"]
        group["last_event_time"] = entry["time"]
        group["count"] += 1
        group["results"][entry["result"]] += 1
    return list(groups.values())


def count_localization(counts, event):
    counts["observed"] += 1
    title, plot = event.get("title_outcome"), event.get("plot_outcome")
    persisted = event.get("persistence") in ("committed", "unchanged")
    counts["titles_requested"] += event.get("need_title") is True
    counts["titles_localized"] += persisted and title == "applied"
    counts["trusted_titles_preserved"] += persisted and title == "trusted_title_preserved"
    counts["original_titles_intentionally_preserved"] += persisted and title == "original_preserved"
    counts["untranslated_titles"] += title in ("untranslated", "subtitle_untranslated")
    counts["rejected_titles"] += title in ("reasoning_rejected", "non_ukrainian_rejected")
    counts["plots_requested"] += event.get("need_plot") is True
    counts["plots_localized"] += persisted and plot == "applied"
    counts["incomplete_localization"] += event["localization_complete"] is False


def analyze(path, selected_id=None, selected_file=None):
    scans = {}
    session_versions = {}
    errors = Counter()
    manual = []
    snapshots = {}
    operations = defaultdict(Counter)
    scan_localization = defaultdict(Counter)
    operation_localization = defaultdict(Counter)
    matched_traces, matched_units, matched_batches = set(), set(), set()
    matched_operations = set()
    matched_slots = set()
    recovery_operations = RecoveryDiagnostics()
    wanted = selected_file.lower() if selected_file and re.fullmatch(r"[a-fA-F0-9]{64}", selected_file) else (
        file_key(selected_file) if selected_file else None)
    for line, event, scope in scoped_records(path, errors):
        message = event["msg"]
        session, scan_id, schema = scope.session, scope.scan_id, scope.schema
        trace = key(event, "trace_id")
        operation = key(event, "operation_id")
        if (message == "localization_result" and isinstance(event.get("localization_complete"), bool)
                and (wanted is None or wanted in catalog_keys(event, schema))):
            if scan_id:
                count_localization(scan_localization[(session, scan_id)], event)
            else:
                count_localization(operation_localization[(session, operation, key(event, "operation"))], event)
        is_manual = message == "manual_correction_completed" or (message in MANUAL and schema == 1)
        if message == "app_started" and session:
            session_versions[session] = event.get("version")
        if scan_id and not is_manual:
            build = {name: event.get(name) for name in BUILD} if schema >= 2 else {}
            if build.get("version") is None:
                build["version"] = session_versions.get(session)
            scan = scans.setdefault((session, scan_id), Scan(scan_id, session, schema, build))
            scan.add(line, event)
        if scan_id and session and ((schema == 1 and message == "recognition_saved") or (
                schema >= 2 and message == "recognition_completed" and event.get("persistence") == "committed")):
            keys = catalog_keys(event, schema)
            for filename in keys:
                snapshots[(session, filename)] = (line, scope, event) if len(keys) == 1 else None
        if is_manual:
            keys = catalog_keys(event, schema)
            filename = next(iter(keys)) if len(keys) == 1 else None
            result = manual_result(event)
            if wanted is None or wanted == filename or wanted in file_keys(event, schema):
                prior = prior_recognition(snapshots.get((session, filename)), event)
                entry = {name: event[name] for name in (
                    "msg", "operation", "operation_id", "correction_kind", "persistence", "outcome",
                    "old_tmdb_id", "old_media_type", "old_needs_review", "new_tmdb_id", "new_media_type",
                    "new_needs_review", "tmdb_id", "media_type",
                ) if name in event}
                manual.append({**entry, "line": line, "time": event.get("time"), "session_id": session or None,
                               "scan_id": scan_id or None, "file_key": filename, "result": result,
                               "prior_recognition": prior})
            if result != "failed" or event.get("persistence") == "committed":
                for file in keys:
                    snapshots.pop((session, file), None)
        if operation and not scan_id:
            recovery_operations.add(event)
        if operation and not scan_id and message == "api_request_completed":
            operations[(session, operation, key(event, "operation"))][
                key(event, "provider") + "." + key(event, "category")] += 1
        if wanted is not None and wanted in file_keys(event, schema):
            if trace and schema == 1 and trace != "unknown":
                matched_traces.add((session, trace))
            if operation and not scan_id:
                matched_operations.add((session, operation))
            if unit := key(event, "recognition_id"):
                matched_units.add((scope, unit))
            if batch := key(event, "batch_id"):
                matched_batches.add((scope, batch))
                if request := key(event, "request_id"):
                    matched_slots.add((scope, batch, request))
    candidates = [scan for scan in scans.values() if selected_id is None or scan.scan_id == selected_id]
    if selected_id and len(candidates) != 1:
        raise ValueError("scan_id absent or ambiguous")
    selected = max(candidates, key=lambda scan: scan.end.get("line", 0), default=None)
    if selected and not selected.end and selected_id is None:
        selected = None
    file_sets = {}
    for entry in manual:
        if prior := entry["prior_recognition"]:
            scan_key = (prior["session_id"], prior["scan_id"])
            if scan_key not in file_sets:
                file_sets[scan_key] = scans[scan_key].selected_files()
            if not file_sets[scan_key].get(entry["file_key"]):
                entry["prior_recognition"] = None
    timeline = []
    if wanted is not None:
        def in_selection(scope):
            return not selected_id or (scope.session, scope.scan_id) == (selected.session_id, selected.scan_id)

        for line, event, scope in scoped_records(path):
            if event["msg"] not in FILE_EVENTS or (scope.scan_id and not in_selection(scope)):
                continue
            if event["msg"] == "localization_result" and wanted not in catalog_keys(event, scope.schema):
                continue
            batch = key(event, "batch_id")
            request = key(event, "request_id")
            if batch and request and (scope, batch, request) not in matched_slots:
                continue
            if wanted in file_keys(event, scope.schema) or (
                (scope, key(event, "recognition_id")) in matched_units
                or (scope, key(event, "batch_id")) in matched_batches
                or (scope.session, key(event, "trace_id")) in matched_traces
            ):
                timeline.append({"line": line, "session_id": scope.session or None, "scan_id": scope.scan_id or None,
                                 **{name: event[name] for name in TIMELINE_FIELDS if name in event}})
        matched_batches = {(scope, batch) for scope, batch in matched_batches if not scope.scan_id or in_selection(scope)}
    return {
        "scan": selected.report() if selected else None,
        "scans": [{"scan_id": scan.scan_id, "session_id": scan.session_id or None,
                   "started": bool(scan.start), "end_event_seen": bool(scan.end)} for scan in scans.values()],
        "log_anomalies": dict(errors), "manual_corrections": manual,
        "localization": {
            "selected_scan": dict(scan_localization[(selected.session_id, selected.scan_id)]) or None if selected else None,
            "other_operations": [
                {"session_id": session, "operation_id": operation, "operation": kind, **counts}
                for (session, operation, kind), counts in operation_localization.items()
            ],
        },
        "recognition_recovery_other_operations": recovery_operations.report(),
        "manual_correction_scopes": manual_report(manual, selected, scans),
        "other_operations": [{"session_id": session, "operation_id": operation, "operation": kind, "http": dict(counts)}
                             for (session, operation, kind), counts in operations.items()
                             if wanted is None or (session, operation) in matched_operations],
        "file": {"file_key": wanted, "timeline": timeline, "shared_ai_batches": len(matched_batches)} if wanted else None,
    }, selected


def committed_snapshot(row, schema, output_prefix):
    if row.get("persistence") != "committed":
        return {}
    prefix = saved_prefix(schema)
    identity = typed_identity(row, prefix)
    if identity is None:
        return {}
    media_type, tmdb_id = identity
    values = {"tmdb_id": tmdb_id, "media_type": media_type}
    for field, expected in (("needs_review", bool), ("review_reason", str)):
        if type(value := row.get(prefix + field)) is expected:
            values[field] = value
    return {output_prefix + field: value for field, value in values.items()}


def metric_pair(left, right, compatible=True):
    if not compatible:
        return {"status": "not_comparable", "before": left, "after": right, "delta": None}
    if left is None or right is None:
        return {"status": "unknown", "before": left, "after": right, "delta": None}
    return {"status": "comparable", "before": left, "after": right, "delta": right - left}


def scoped_http_complete(scan):
    counters = scan.end.get("requests_and_outcomes")
    if (not scan.start or scan.end.get("outcome") != "completed" or not isinstance(counters, dict)
            or scan.anomalies["missing_or_duplicate_api_request_id"] or scan.anomalies["missing_api_category"]):
        return False
    providers = ("tmdb.", "gemini.", "groq.", "mistral.")
    reported = {name: value for name, value in counters.items()
                if name.startswith(providers) and name != "tmdb.logical_search"}
    return all(number(value) for value in reported.values()) and all(
        reported.get(name, 0) == scan.http[name] for name in reported.keys() | scan.http.keys()
    )


def compare(before, after):
    if not before or not after:
        return {"comparable": False, "status": "unknown", "reason": "missing_scan"}
    if {before.schema, after.schema} - {1, 2}:
        return {"comparable": False, "status": "not_comparable", "reason": "unsupported_schema"}
    mixed = before.schema != after.schema
    a, b = before.selected_files(), after.selected_files()
    shared = a.keys() & b.keys()
    pairs = {name for name in shared if a[name] is not None and b[name] is not None}
    ambiguous = {name for name, row in a.items() if row is None} | {name for name, row in b.items() if row is None}
    changes, unknown = [], []
    missing_review = Counter()
    prefix = "" if mixed else saved_prefix(before.schema)
    for name in sorted(pairs):
        left = committed_snapshot(a[name], before.schema, prefix)
        right = committed_snapshot(b[name], after.schema, prefix)
        common = left.keys() & right.keys()
        if not common:
            unknown.append(name)
            continue
        for field in ("needs_review", "review_reason"):
            if prefix + field not in common:
                missing_review[field] += 1
        if any(left[field] != right[field] for field in common):
            changes.append({"file_key": name, "before": {field: left[field] for field in sorted(common)},
                            "after": {field: right[field] for field in sorted(common)}})
    disk = [scan.end.get("disk_total") for scan in (before, after)]
    disk = [value if number(value) else None for value in disk]
    metrics = {
        "disk_total": metric_pair(*disk),
        "duration_ms": metric_pair(duration_ms(before), duration_ms(after), compatible=not mixed),
    }
    if mixed:
        for name in ("processed_total_vs_recognition_completed", "needs_review_counts", "recognition_outcome_counts",
                     "persistence_counts", "request_counters", "ai_usage"):
            metrics[name] = {"status": "not_comparable"}
    http_delta = None
    if (not mixed and before.schema >= 2 and pairs and not ambiguous and a.keys() == b.keys()
            and disk[0] is not None and disk[0] == disk[1] and all(scoped_http_complete(s) for s in (before, after))):
        http_delta = {name: after.http[name] - before.http[name] for name in sorted(before.http.keys() | after.http.keys())}
    comparable = len(pairs) > len(unknown)
    partial = (mixed or ambiguous or a.keys() != b.keys() or unknown or missing_review
               or any(metric["status"] != "comparable" for metric in metrics.values()))
    return {
        "comparable": comparable,
        "status": ("partial" if partial else "comparable") if comparable else (
            "partial" if any(metric["status"] == "comparable" for metric in metrics.values()) else "unknown"
        ),
        "reason": None if comparable else ("unknown_persistence" if pairs else "no_unambiguous_catalog_keys"),
        "schemas": [before.schema, after.schema],
        "matched": len(pairs), "unknown_persistence": len(unknown), "unknown_review_fields": dict(missing_review),
        "ambiguous_keys": len(ambiguous),
        "before_only": len(a.keys() - b.keys()), "after_only": len(b.keys() - a.keys()),
        "file_keys": {"shared": sorted(pairs), "before_only": sorted(a.keys() - b.keys()),
                      "after_only": sorted(b.keys() - a.keys()), "ambiguous": sorted(ambiguous),
                      "unknown_persistence": unknown},
        "same_observed_file_set": set(a) == set(b), "observed_catalog_changes": changes,
        "disk_totals": disk, "metrics": metrics, "http_delta": http_delta,
        "scope": "observed catalog snapshots and reported scan metrics; inventory and accuracy need independent evidence",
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
