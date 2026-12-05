import contextlib
import io
import json
from pathlib import Path
import tempfile
import unittest

from analyze_logs import analyze, compare, file_key, main


def schema2(scan="scan", file="source:one/Example.mkv", identity=42):
    common = {"log_schema_version": 2, "session_id": "session", "scan_id": scan,
              "time": "2026-12-02T10:08:00Z", "build_mode": "production", "git_commit": "unknown"}
    unit = {"recognition_id": scan + "-unit", "file_key": file_key(file)}
    batch = {"batch_id": scan + "-batch", "ai_operation": "recognition"}

    def event(message, **fields):
        return {"msg": message, **common, **fields}

    return [
        {"msg": "app_started", "session_id": "session", "log_schema_version": 2, "version": "3.0.3"},
        event("scan_session_start"),
        event("start_processing", **unit),
        event("tmdb_search_started", **unit, search_attempt_id="search"),
        event("api_request_completed", **unit, search_attempt_id="search", provider="tmdb", category="search",
              api_request_id=scan + "-tmdb-primary", outcome="error", http_status=502, retry=False),
        event("api_request_completed", **unit, search_attempt_id="search", provider="tmdb", category="search",
              api_request_id=scan + "-tmdb-retry", outcome="success", http_status=200, retry=True),
        event("ai_batch_started", **batch, input_count=1),
        event("ai_batch_member", **batch, member_file_key=unit["file_key"], request_id="recognition-0"),
        event("api_request_completed", **batch, provider="groq", model="model", category="generation",
              api_request_id=scan + "-ai", outcome="success", usage={"input_tokens": 10, "cached_input_tokens": 0}),
        event("ai_batch_completed", **batch, input_count=1, api_calls=1, received_count=1, valid_count=1),
        event("recognition_completed", **unit, saved_tmdb_id=identity, saved_media_type="movie",
              saved_needs_review=False, saved_review_reason="", outcome="ai_accepted", persistence="committed",
              ai_queued=True, ai_reason="tmdb_no_match", duration_ms=240,
              requests={"recognition.started": 1, "tmdb.logical_search": 1, "tmdb.search": 2}),
        event("scan_completed", outcome="completed", planned_total=1, disk_total=10, duration_ms=700,
              tmdb_accepted=0, ai_accepted=1, unresolved=0, needs_review=0, requests_and_outcomes={
                  "tmdb.logical_search": 1, "tmdb.search": 2, "groq.generation": 1,
                  "recognition.started": 1, "recognition.completed": 1, "recognition.ai_accepted": 1,
                  "recognition.ai_queued": 1, "persistence.committed": 1, "ai.batch.recognition": 1,
              }),
    ]


def legacy_scan(scan="legacy", snapshots=(), **summary):
    return [
        {"msg": "app_started", "version": "3.0.3"},
        {"msg": "scan_session_start", "trace_id": scan},
        *({"msg": "recognition_saved", "trace_id": scan, **row} for row in snapshots),
        {"msg": "scan_completed", "trace_id": scan, "duration": 125_000_000, **summary},
    ]


class AnalyzeLogsTest(unittest.TestCase):
    def test_scan_reliability_separates_skipped_from_physical_requests(self):
        events = schema2()
        scope = {name: events[1][name] for name in ("scan_id", "session_id", "log_schema_version", "time")}
        events[-1:-1] = [
            {**scope, "msg": "tmdb_scan_authorization_failed", "operation_id": "scan",
             "endpoint": "/3/movie/42/credits", "http_status": 403, "reason_code": "tmdb_access_forbidden",
             "other_in_flight": 1, "physical_attempts_at_failure": 2},
            {**scope, "msg": "scan_source_cleanup", "source_id": "hashed", "source_state": "complete_empty",
             "video_count": 0, "known_count": 2, "protected_count": 2, "deleted_count": 0, "cleanup": "skipped"},
        ]
        events[-1].update(outcome="tmdb_authorization_error", planned_total=4, recognition_not_started=3,
                          tmdb_api={"logical": 3, "physical_attempts": 2, "skipped_logical": 1})
        scan = analyze(self.write(events))[0]["scan"]
        reliability = scan["reliability"]
        self.assertEqual(scan["http"]["tmdb.search"], 2)
        self.assertEqual(reliability["tmdb_api"]["skipped_logical"], 1)
        self.assertEqual(reliability["authorization_failure"]["http_status"], 403)
        self.assertEqual(reliability["sources"][0]["protected_count"], 2)
        self.assertEqual(reliability["files"]["not_started"], 3)
        self.assertEqual(reliability["files"]["committed"], 1)

    def test_localization_counts_use_field_outcomes_and_persistence(self):
        events = schema2()
        shared = {"msg": "localization_result", "log_schema_version": 2, "session_id": "session",
                  "scan_id": "scan", "batch_id": "batch", "need_title": True, "need_plot": True,
                  "title_outcome": "untranslated", "plot_outcome": "applied",
                  "persistence": "committed", "localization_complete": False}
        file = file_key("source:one/Example.mkv")
        events[-1:-1] = [
            {**shared, "file_key": file, "saved_title": "Coven Academy"},
            {**shared, "file_key": file_key("other"), "title_outcome": "applied", "persistence": "stale_snapshot"},
            {**shared, "file_key": file_key("trusted"), "need_title": False, "title_outcome": "trusted_title_preserved",
             "localization_complete": True},
        ]
        events.append({**shared, "scan_id": "", "operation_id": "repair", "operation": "metadata_repair",
                       "file_key": file, "need_plot": False, "title_outcome": "original_preserved",
                       "plot_outcome": "not_requested", "localization_complete": True})
        path = self.write(events)
        report = analyze(path)[0]["localization"]
        counts = report["selected_scan"]
        self.assertEqual(counts, {"observed": 3, "titles_requested": 2, "titles_localized": 0,
                                  "trusted_titles_preserved": 1, "original_titles_intentionally_preserved": 0,
                                  "untranslated_titles": 1, "rejected_titles": 0, "plots_requested": 3,
                                  "plots_localized": 2, "incomplete_localization": 2})
        self.assertEqual(report["other_operations"][0]["original_titles_intentionally_preserved"], 1)
        report = analyze(path, selected_file=file)[0]
        self.assertEqual(report["localization"]["selected_scan"]["observed"], 1)
        rows = [row for row in report["file"]["timeline"] if row["msg"] == "localization_result"]
        self.assertEqual(len(rows), 2)
        self.assertEqual(rows[0]["saved_title"], "Coven Academy")
        legacy = [{k: v for k, v in row.items() if k != "localization_complete"} for row in events]
        self.assertIsNone(analyze(self.write(legacy))[0]["localization"]["selected_scan"])

    def test_finalization_vote_states_and_logical_ai_search_are_reported(self):
        events = schema2()
        unit = events[-2]
        scope = {k: unit[k] for k in ("scan_id", "session_id", "log_schema_version", "recognition_id", "file_key")}
        votes = [{"identity": "movie:42", "vote_count": 1000, "vote_count_state": "known"},
                 {"identity": "movie:43", "vote_count": 0, "vote_count_state": "known"},
                 {"identity": "movie:44", "vote_count": None, "vote_count_state": "null"}]
        events[-2:-2] = [
            {"msg": "ai_tmdb_search", **scope},
            {"msg": "recognition_recovery_search", **scope, "source": "ai_hypothesis", "search_reused": True},
            {"msg": "recognition_recovery_search", **scope, "source": "ai_hypothesis", "search_reused": False,
             "reason_code": "search_budget_exhausted"},
            {"msg": "recognition_statistical_tiebreaker", **scope, "reason_code": "unknown_vote_count",
             "criterion": "vote_count", "candidates": votes},
        ]
        events[-2]["requests"]["tmdb.ai_search"] = 1
        events[-1]["requests_and_outcomes"]["tmdb.ai_search"] = 1
        report = analyze(self.write(events), selected_file=scope["file_key"])[0]
        scan = report["scan"]
        self.assertNotIn("unit_request_count_mismatch", scan["anomalies"])
        self.assertNotIn("unit_ai_search_count_mismatch", scan["anomalies"])
        self.assertEqual(scan["recognition_recovery"]["recognition_recovery_search"],
                         {"ai_hypothesis.reused": 1, "ai_hypothesis.search_budget_exhausted": 1})
        self.assertEqual(scan["recognition_recovery"]["recognition_statistical_tiebreaker"], {"unknown_vote_count": 1})
        timeline = report["file"]["timeline"]
        self.assertEqual(next(row["candidates"] for row in timeline
                              if row["msg"] == "recognition_statistical_tiebreaker"), votes)

    def test_prioritization_candidate_pool_and_vote_events_are_reported(self):
        events = schema2()
        unit = events[-2]
        scope = {k: unit[k] for k in ("scan_id", "session_id", "log_schema_version", "recognition_id", "file_key")}
        events[-1:-1] = [
            {"msg": "recognition_search_candidate", **scope, "tmdb_id": 524251, "media_type": "movie",
             "original_title": "Original Title", "vote_count": 1761, "vote_count_state": "known",
             "vote_source": "search", "row_vote_count": 1761},
            {"msg": "recognition_search_candidate", **scope, "tmdb_id": 881118, "media_type": "movie",
             "vote_count": None, "vote_count_state": "null", "vote_source": "search"},
            {"msg": "recognition_candidate_priority", **scope, "pool_size": 2, "details_limit": 3,
             "candidates": [
                 {"identity": "movie:524251", "vote_count": 1761, "vote_count_state": "known",
                  "details_slot": True, "details_order": 1, "priority_reason": "first_in_order"},
                 {"identity": "movie:881118", "vote_count": None, "vote_count_state": "null",
                  "details_slot": False, "priority_reason": "vote_count_priority"},
             ]},
            {"msg": "ai_verification_details_started", **scope, "candidate": "movie:207686", "details_order": 1},
            {"msg": "recognition_recovery_evidence", **scope, "source": "ocr_cleaned_basename", "transformed": True},
            {"msg": "recognition_candidate_unverified", **scope, "tmdb_id": 881118, "media_type": "movie",
             "reason_code": "unverified_competitor_dominated", "vote_count_state": "known",
             "vote_source": "search", "winner_tmdb_id": 524251, "winner_vote_count": 1761},
            {"msg": "recognition_statistical_tiebreaker", **scope, "reason_code": "dominant_vote_count",
             "criterion": "vote_count",
             "candidates": [{"identity": "movie:524251", "vote_count": 1761, "vote_count_state": "known"}],
             "unverified_candidates": [{"identity": "movie:881118", "vote_count": 5,
                                        "vote_count_state": "known", "vote_source": "search"}]},
            {"msg": "recognition_vote_count_conflict", **scope, "tmdb_id": 524251, "media_type": "movie",
             "first_source": "search", "first_vote_count": 1761, "second_source": "details", "second_vote_count": 1800},
            {"msg": "ai_hypothesis_title_mismatch", **scope, "candidate": "movie:207686",
             "reason_code": "hypothesis_title_partial_independent_evidence", "hypothesis_title": "The End of Time"},
        ]
        report = analyze(self.write(events), selected_file="source:one/Example.mkv")[0]
        diagnostics = report["scan"]["recognition_recovery"]
        self.assertEqual(diagnostics["search_candidate_votes"], {"known": 1, "null": 1})
        self.assertEqual(diagnostics["candidate_priority"],
                         {"first_in_order": 1, "vote_count_priority": 1, "details_slot": 1, "ai_details_started": 1})
        self.assertEqual(diagnostics["recovery_evidence"], {"ocr_cleaned_basename": 1})
        self.assertEqual(diagnostics["candidate_unverified"], {"unverified_competitor_dominated": 1})
        self.assertEqual(diagnostics["recognition_statistical_tiebreaker"], {"dominant_vote_count": 1})
        self.assertEqual(diagnostics["statistical_tiebreaker_unverified"], {"known": 1})
        self.assertEqual(diagnostics["vote_count_conflicts"], {"search->details": 1})
        self.assertEqual(diagnostics["hypothesis_title_mismatch"],
                         {"hypothesis_title_partial_independent_evidence": 1})
        timeline = report["file"]["timeline"]
        priority = next(row for row in timeline if row["msg"] == "recognition_candidate_priority")
        self.assertEqual(priority["pool_size"], 2)
        search = next(row for row in timeline if row["msg"] == "recognition_search_candidate")
        self.assertEqual((search["original_title"], search["row_vote_count"]), ("Original Title", 1761))
        attempt = next(row for row in timeline if row["msg"] == "ai_verification_details_started")
        self.assertEqual(attempt["details_order"], 1)

    def test_stabilization_decisions_and_normalization(self):
        events = schema2()
        scope = {k: events[6][k] for k in ("scan_id", "session_id", "log_schema_version")}
        events[-1:-1] = [
            {"msg": "ai_recognition_object", **scope, "validation": "valid",
             "normalization": ["ignored_media_type", "discarded_invalid_year"]},
            {"msg": "recognition_media_type", **scope, "media_type": "tv", "type_reliability": "strict",
             "reason_code": "episode_or_season_marker"},
            {"msg": "ai_tmdb_propose_route", **scope, "media_type": "movie", "year_source": "parsed_release"},
            {"msg": "recognition_recovery_started", **scope, "reason_code": "clean_miss"},
            {"msg": "recognition_recovery_search", **scope, "source": "reverse_transliteration", "search_reused": False},
            {"msg": "recognition_recovery_search", **scope, "source": "reverse_transliteration", "search_reused": True},
            {"msg": "recognition_recovery_completed", **scope, "reason_code": "accepted", "search_used": 1},
            {"msg": "ai_tmdb_year_decision", **scope, "reason_code": "verified_with_year"},
            {"msg": "ai_hypothesis_ranked", **scope, "unique_candidates": 20, "compatible_candidates": 2},
            {"msg": "candidate_search_b1_rank", **scope, "rank": 2, "reason_code": "ranked"},
            {"msg": "manual_exact_candidate_evaluated", **scope, "reason_code": "filename_year_mismatch"},
        ]
        diagnostics = analyze(self.write(events))[0]["scan"]["recognition_recovery"]
        self.assertEqual(diagnostics["objects"], {"received": 1, "valid": 1})
        self.assertEqual(diagnostics["normalization"], {"ignored_media_type": 1, "discarded_invalid_year": 1})
        self.assertEqual(diagnostics["media_type_decisions"], {"tv.strict.episode_or_season_marker": 1})
        self.assertEqual(diagnostics["propose_routes"], {"movie.parsed_release": 1})
        self.assertEqual(diagnostics["recognition_recovery_started"], {"clean_miss": 1})
        self.assertEqual(diagnostics["recognition_recovery_search"], {
            "reverse_transliteration.executed": 1, "reverse_transliteration.reused": 1})
        self.assertEqual(diagnostics["recognition_recovery_completed"], {"accepted": 1})
        self.assertEqual(diagnostics["ai_tmdb_year_decision"], {"verified_with_year": 1})
        self.assertEqual(diagnostics["ai_hypothesis_ranked"], {"unique_candidates": 20, "compatible_candidates": 2})
        self.assertEqual(diagnostics["candidate_search_b1_rank"], {"ranked": 1})
        self.assertEqual(diagnostics["manual_exact_candidate_rejected"], {"filename_year_mismatch": 1})

    def test_recognition_v2_keeps_contract_actions_and_http_separate(self):
        events = schema2()
        scope = {k: events[6][k] for k in ("scan_id", "session_id", "log_schema_version", "batch_id", "ai_operation")}
        extra = [
            {"msg": "ai_recognition_contract", **scope, "contract": "recognition-v2", "prompt_bytes": 72},
            {"msg": "ai_recognition_payload", **scope, "response_bytes": 19},
            {"msg": "ai_recognition_slot", **scope, "action": "select", "validation": "valid"},
            {"msg": "ai_typed_details_reused", **scope},
            {"msg": "ai_verification_result", **scope, "outcome": "accepted_with_review"},
        ]
        events[-1:-1] = extra
        scan = analyze(self.write(events))[0]["scan"]
        self.assertEqual(scan["recognition_v2"]["logical_batches"], 1)
        self.assertEqual(scan["recognition_v2"]["physical_inferences"], 1)
        self.assertEqual(scan["recognition_v2"]["prompt_bytes"], 72)
        self.assertEqual(scan["recognition_v2"]["response_bytes"], 19)
        self.assertEqual(scan["recognition_v2"]["select"], 1)
        self.assertEqual(scan["recognition_v2"]["typed_details_reused"], 1)
        self.assertEqual(scan["recognition_v2"]["accepted_with_review"], 1)
        self.assertEqual(scan["ai_requests"][0]["usage"]["total_tokens"],
                         {"sum": None, "known": 0, "unknown": 1})

    def test_recovery_counts_slots_once_and_links_file_timeline(self):
        events = schema2()
        scope = {k: events[6][k] for k in ("scan_id", "session_id", "log_schema_version", "batch_id", "ai_operation")}
        events[6]["input_count"] = 4
        events[9].update(input_count=4, valid_count=1, received_count=3, invalid_terminal_count=1,
                         missing_terminal_count=1, undelivered_terminal_count=1, recovered_count=1, api_calls=2)

        def event(msg, **extra):
            return {"msg": msg, **scope, **extra}

        events[9:9] = [
            event("ai_batch_member", member_file_key=file_key("other.mkv"), request_id="recognition-1"),
            event("ai_recognition_object", request_id="recognition-0", validation="invalid",
                  reason_codes=["invalid_field_type", "contradictory_action_fields"]),
            event("ai_recognition_object", request_id="recognition-0", validation="valid"),
            event("ai_recognition_object", request_id="recognition-1", validation="invalid",
                  reason_codes=["invalid_action"]),
            event("ai_missing_slots_fallback", undelivered_count=3),
            event("api_request_completed", provider="groq", model="model", category="generation",
                  api_request_id="second", outcome="success"),
            event("ai_recognition_slot_completed", request_id="recognition-0", validation="valid"),
            event("ai_recognition_slot_completed", request_id="recognition-1", validation="invalid"),
            event("ai_recognition_slot_completed", request_id="recognition-2", validation="missing"),
            event("ai_recognition_slot_completed", request_id="recognition-3", validation="undelivered",
                  reason_code="batch_deadline"),
        ]
        events += [
            {**event("candidate_search_completed", count=0, reason_code="tmdb_zero_results"),
             "scan_id": None, "operation_id": "variants", "file_key": file_key("source:one/Example.mkv")},
            {**event("review_candidate_displayed"),
             "scan_id": None, "operation_id": "variants", "file_key": file_key("source:one/Example.mkv")},
        ]
        report, _ = analyze(self.write(events), selected_file="source:one/Example.mkv")
        recovery = report["scan"]["recognition_recovery"]
        self.assertEqual(recovery["logical_slots"], {"requested": 4, "received_count": 3, "recovered_count": 1,
                                                     "valid": 1, "invalid": 1, "missing": 1, "undelivered": 1})
        self.assertEqual(recovery["physical_inference"], 2)
        self.assertEqual(recovery["logical_batches"], 1)
        self.assertEqual(recovery["validation_reasons"], {"invalid_field_type": 1, "contradictory_action_fields": 1,
                                                           "invalid_action": 1})
        self.assertEqual(recovery["objects"], {"received": 3, "invalid": 2, "valid": 1})
        self.assertEqual(recovery["slot_coverage"]["terminal_batches"], 1)
        self.assertNotIn("reconciliation_failures", recovery["slot_coverage"])
        other = report["recognition_recovery_other_operations"]
        self.assertEqual(other["empty_variants"], {"tmdb_zero_results": 1})
        self.assertEqual(other["b1"], {"displayed": 1})
        self.assertEqual({row["request_id"] for row in report["file"]["timeline"] if "request_id" in row},
                         {"recognition-0"})

    def test_ai_attempt_timeout_and_batch_deadline_stay_separate(self):
        events = schema2()
        events[8].update(outcome="timeout", reason_code="provider_timeout", usage=None,
                         model_timeout_ms=30_000, stage_remaining_ms=140_000)
        events[9].update(outcome="timeout", reason_code="batch_deadline", undelivered_count=1)
        report, _ = analyze(self.write(events), selected_file="source:one/Example.mkv")
        scan = report["scan"]
        self.assertEqual(scan["ai_request_reasons"], {"provider_timeout": 1})
        self.assertEqual(scan["ai_batch_reasons"], {"batch_deadline": 1})
        self.assertEqual(scan["ai_undelivered"], {"recognition": {"known_batches": 1, "slots": 1}})
        self.assertEqual(scan["ai_requests"][0]["usage"]["total_tokens"],
                         {"sum": None, "known": 0, "unknown": 1})
        attempt = next(e for e in report["file"]["timeline"] if e.get("reason_code") == "provider_timeout")
        self.assertEqual(attempt["model_timeout_ms"], 30_000)

    def test_combined_details_counts_one_physical_request(self):
        events = schema2()
        details = {**events[4], "category": "details", "api_request_id": "combined",
                   "outcome": "success", "http_status": 200, "append_to_response": "alternative_titles,translations"}
        events.insert(6, details)
        events[-2]["requests"]["tmdb.details"] = 1
        events[-1]["requests_and_outcomes"]["tmdb.details"] = 1
        report, _ = analyze(self.write(events))
        scan = report["scan"]
        self.assertEqual(scan["http"]["tmdb.details"], 1)
        self.assertEqual(scan["tmdb_combined_details"], {"alternative_titles,translations": 1})
        self.assertEqual(scan["tmdb_appended_resources"], {"alternative_titles": 1, "translations": 1})
        self.assertNotIn("tmdb.translations", scan["http"])
        self.assertEqual(scan["counter_differences"], {})

    def write(self, events, malformed=b""):
        work = tempfile.TemporaryDirectory()
        self.addCleanup(work.cleanup)
        file = Path(work.name) / "app.jsonl"
        file.write_bytes(b"".join((json.dumps(event) + "\n").encode("utf-8") for event in events) + malformed)
        return file

    def test_schema2_request_dedup_and_file_join(self):
        events = schema2()
        events.insert(9, events[8])  # A duplicated request must not duplicate known tokens.
        events.append({"msg": "manual_correction_completed", "log_schema_version": 2,
                       "file_key": file_key("source:one/Example.mkv"), "correction_kind": "confirm_identity"})
        file = self.write(events, b'{"msg":"truncated')
        report, _ = analyze(file, selected_file="source:one\\Example.mkv")
        scan = report["scan"]
        self.assertEqual(scan["build"]["version"], "3.0.3")
        self.assertEqual(scan["http_retries"], {"tmdb.search": 1})
        self.assertEqual(scan["http"], {"tmdb.search": 2, "groq.generation": 1})
        self.assertEqual(scan["recognition"]["ai_fallback_rate"], 1)
        tokens = scan["ai_requests"][0]["usage"]
        self.assertEqual(tokens["input_tokens"], {"sum": 10, "known": 1, "unknown": 0})
        self.assertEqual(tokens["cached_input_tokens"], {"sum": 0, "known": 1, "unknown": 0})
        self.assertEqual(tokens["total_tokens"], {"sum": None, "known": 0, "unknown": 1})
        self.assertEqual(scan["anomalies"], {"missing_or_duplicate_api_request_id": 1})
        self.assertEqual(scan["most_expensive_units"][0]["request_count"], 2)
        self.assertEqual(report["log_anomalies"], {"malformed_lines": 1, "truncated_tail": 1})
        self.assertEqual(len(report["manual_corrections"]), 1)
        self.assertEqual(report["file"]["shared_ai_batches"], 1)

    def test_scan_selection_and_comparison(self):
        events = schema2("a") + schema2("b", identity=43) + schema2("incomplete")[:-1]
        new_session = [{**row, "session_id": "session2"} for row in schema2("c", "Different.mkv")]
        file = self.write(events + new_session)
        report, latest = analyze(file)
        self.assertEqual(report["scan"]["scan_id"], "c")
        self.assertEqual(len(report["scans"]), 4)
        _, first = analyze(file, "a")
        _, second = analyze(file, "b")
        delta = compare(first, second)
        self.assertTrue(delta["comparable"])
        self.assertEqual(delta["observed_catalog_changes"][0]["after"]["saved_tmdb_id"], 43)
        self.assertEqual(delta["http_delta"], {"groq.generation": 0, "tmdb.search": 0})
        delta = compare(first, latest)
        self.assertFalse(delta["comparable"])
        self.assertEqual((delta["before_only"], delta["after_only"]), (1, 1))
        partial, _ = analyze(file, "incomplete")
        self.assertEqual(partial["scan"]["anomalies"]["missing_scan_end"], 1)
        with self.assertRaises(ValueError):
            analyze(file, "absent")
        with contextlib.redirect_stdout(io.StringIO()) as output:
            main([str(file), "--scan-id", "a", "--compare-scan-id", "b", "--format", "json"])
        self.assertEqual(json.loads(output.getvalue())["comparison"]["matched"], 1)

    def test_unit_counter_categories_match_independently(self):
        for name, value, issue in (
            ("tmdb.search", 1, "unit_request_count_mismatch"),
            ("groq.generation", 1, "unit_request_count_mismatch"),
            ("tmdb.logical_search", 2, "unit_logical_search_count_mismatch"),
            ("recognition.started", 0, "unit_lifecycle_count_mismatch"),
            ("recognition.started", True, "unit_lifecycle_count_mismatch"),
        ):
            with self.subTest(name=name, value=value):
                events = schema2()
                events[-2]["requests"][name] = value
                report, _ = analyze(self.write(events))
                self.assertEqual(report["scan"]["anomalies"], {issue: 1})
                self.assertEqual(report["scan"]["counter_differences"], {})

    def test_legacy_and_counter_mismatch(self):
        file = self.write([
            {"msg": "app_started", "version": "3.0.3"},
            {"msg": "scan_session_start", "trace_id": "legacy"},
            {"msg": "recognition_saved", "trace_id": "legacy", "file": "Film.mkv",
             "tmdb_id": 7, "media_type": "tv", "needs_review": True},
            {"msg": "scan_completed", "trace_id": "legacy", "duration": 125_000_000,
             "processed_total": 15, "tmdb_accepted": 1, "ai_accepted": 1, "unresolved": 0,
             "resolved": 2, "tmdb_details_calls": 4},
        ])
        report, _ = analyze(file, "legacy", "Film.mkv")
        scan = report["scan"]
        self.assertEqual(scan["duration_ms"], 125)
        self.assertIsNone(scan["http"])
        self.assertEqual(scan["legacy_counters"]["tmdb_details_calls"], 4)
        self.assertIsNone(scan["legacy_counters"]["groq_calls"])
        self.assertIn("legacy_processed_total_mismatch", scan["anomalies"])
        self.assertEqual(len(report["file"]["timeline"]), 1)
        events = schema2()
        events[-1]["requests_and_outcomes"]["tmdb.search"] = 3
        bad, _ = analyze(self.write(events))
        self.assertEqual(bad["scan"]["counter_differences"]["tmdb.search"], {"reported": 3, "events": 2})

    def test_cross_schema_partial_metrics_and_typed_identity(self):
        row = {"file": "source:one\\Example.mkv", "tmdb_id": 42, "media_type": "tv", "needs_review": True}
        legacy = self.write(legacy_scan(snapshots=[row, {**row, "file": "Old.mkv"}],
                                        disk_total=9, processed_total=1, needs_review=1, tmdb_search_calls=2))
        modern = self.write(schema2() + schema2("other"))
        _, before = analyze(legacy)
        _, after = analyze(modern, "scan")
        result = compare(before, after)
        self.assertEqual((result["comparable"], result["status"], result["schemas"]), (True, "partial", [1, 2]))
        self.assertEqual(result["file_keys"]["shared"], [file_key(row["file"])])
        self.assertEqual(result["file_keys"]["before_only"], [file_key("Old.mkv")])
        self.assertFalse(result["same_observed_file_set"])
        change, = result["observed_catalog_changes"]
        self.assertEqual(change["before"], {"tmdb_id": 42, "media_type": "tv", "needs_review": True})
        self.assertEqual(change["after"], {"tmdb_id": 42, "media_type": "movie", "needs_review": False})
        self.assertEqual(result["unknown_review_fields"], {"review_reason": 1})
        metrics = result["metrics"]
        self.assertEqual(metrics["disk_total"], {"status": "comparable", "before": 9, "after": 10, "delta": 1})
        self.assertEqual(metrics["duration_ms"], {"status": "not_comparable", "before": 125, "after": 700, "delta": None})
        for field in ("processed_total_vs_recognition_completed", "needs_review_counts", "recognition_outcome_counts",
                      "persistence_counts", "request_counters", "ai_usage"):
            self.assertEqual(metrics[field]["status"], "not_comparable")
        self.assertIsNone(result["http_delta"])
        with contextlib.redirect_stdout(io.StringIO()) as output:
            main([str(modern), str(legacy), "--scan-id", "scan", "--compare-scan-id", "legacy",
                  "--file", file_key(row["file"]), "--format", "json"])
        reverse = json.loads(output.getvalue())
        self.assertEqual(reverse["comparison"]["metrics"]["disk_total"]["delta"], -1)
        self.assertEqual(reverse["comparison"]["file_keys"]["after_only"], [file_key("Old.mkv")])
        self.assertEqual(reverse["before"]["file"]["shared_ai_batches"], 1)

    def test_legacy_pair_ambiguity_and_unknown_not_zero(self):
        row = {"file": "Film.mkv", "tmdb_id": 7, "media_type": "tv", "needs_review": True, "review_reason": "year"}
        _, before = analyze(self.write(legacy_scan(snapshots=[row])))
        _, after = analyze(self.write(legacy_scan(snapshots=[{**row, "tmdb_id": 8}], disk_total=0)))
        comparison = compare(before, after)
        self.assertEqual(comparison["observed_catalog_changes"][0]["after"]["tmdb_id"], 8)
        self.assertEqual(comparison["metrics"]["disk_total"],
                         {"status": "unknown", "before": None, "after": 0, "delta": None})
        _, repeated = analyze(self.write(legacy_scan(snapshots=[row, {**row, "tmdb_id": 8}])))
        self.assertEqual(compare(before, repeated)["file_keys"]["ambiguous"], [file_key(row["file"])])
        _, conflicting = analyze(self.write(legacy_scan(snapshots=[{**row, "filename": "Different.mkv"}])))
        self.assertEqual(compare(before, conflicting)["ambiguous_keys"], 2)

    def test_modern_duplicate_units_and_unverified_persistence(self):
        events = schema2()
        snapshot = events[-2]
        filename = snapshot["file_key"]
        _, before = analyze(self.write(events))
        for duplicate in (dict(snapshot), {**snapshot, "recognition_id": "duplicate-key"}):
            _, after = analyze(self.write(events[:-1] + [duplicate, events[-1]]))
            delta = compare(before, after)
            self.assertEqual(delta["file_keys"]["ambiguous"], [filename])
            self.assertFalse(delta["comparable"])
        for persistence in ("committed", "failed"):
            without_snapshot = {name: value for name, value in snapshot.items() if not name.startswith("saved_")}
            without_snapshot.update(persistence=persistence, tmdb_id=99, media_type="tv")
            _, after = analyze(self.write(events[:-2] + [without_snapshot, events[-1]]))
            delta = compare(before, after)
            self.assertEqual(delta["file_keys"]["unknown_persistence"], [filename])
            self.assertEqual(delta["observed_catalog_changes"], [])
        bad = schema2("bad")
        bad[-1]["requests_and_outcomes"]["tmdb.search"] = 3
        _, after = analyze(self.write(bad))
        self.assertIsNone(compare(before, after)["http_delta"])

    def test_manual_scope_and_prior_snapshot_are_independent(self):
        filename = file_key("source:one/Example.mkv")

        def correction(identity=42, old=42, *, session="session", scan=None, **fields):
            return {"msg": "manual_correction_completed", "log_schema_version": 2, "session_id": session,
                    "time": "2026-12-02T10:09:00Z", "file_key": filename, "scan_id": scan,
                    "old_tmdb_id": old, "old_media_type": "movie", "old_needs_review": False,
                    "new_tmdb_id": identity, "new_media_type": "movie", "new_needs_review": False,
                    "correction_kind": "confirm_identity", "persistence": "committed", "outcome": "success", **fields}

        first = schema2("a")
        second = schema2("b", identity=50)
        second[-2]["time"] = "2026-12-02T10:10:00Z"
        other_session = [{**row, "session_id": "new-session"} for row in schema2("c", identity=0)]
        events = [correction(), *first, correction(50), correction(50, old=42),
                  *second[:-1], correction(50, old=50, scan="b") | {"time": "2026-12-02T10:11:00Z"},
                  second[-1], correction(60, old=50) | {"persistence": "failed", "outcome": "error"},
                  correction(70, old=0, session="new-session"), *other_session,
                  correction(70, old=0, session="new-session"),
                  correction(70, old=0, session="new-session") | {"file_key": file_key("Other.mkv")}]
        path = self.write(events)
        report, _ = analyze(path, "a", filename)
        manual = report["manual_corrections"]
        self.assertEqual([row["result"] for row in manual], [
            "confirmed_identity", "replaced_identity", "replaced_identity", "confirmed_identity",
            "failed", "assigned_identity", "assigned_identity",
        ])
        self.assertEqual([row["scope"] for row in manual], ["outside_scan"] * 3 + ["other_scan"] + ["outside_scan"] * 3)
        self.assertEqual([row["prior_recognition"]["scan_id"] if row["prior_recognition"] else None for row in manual],
                         [None, "a", None, "b", None, None, "c"])
        self.assertEqual(report["scan"]["recognition"]["completed"], 1)
        self.assertTrue(all(row["scan_id"] in (None, "a") for row in report["file"]["timeline"]))
        self.assertEqual(report["file"]["shared_ai_batches"], 1)
        self.assertEqual(report["manual_correction_scopes"][0]["first_event_time"], "2026-12-02T10:09:00Z")
        self.assertEqual(report["manual_correction_scopes"][0]["results"]["replaced_identity"], 2)
        with contextlib.redirect_stdout(io.StringIO()) as output:
            main([str(path), "--scan-id", "a", "--compare-scan-id", "b", "--file", filename, "--format", "json"])
        after = json.loads(output.getvalue())["after"]
        self.assertEqual(after["manual_corrections"][3]["scope"], "selected_scan")
        self.assertEqual(after["manual_correction_scopes"][1]["session_id"], "session")
        self.assertTrue(all(row["scan_id"] in (None, "b") for row in after["file"]["timeline"]))

    def test_legacy_timeline_resolves_scan_boundaries_across_startups(self):
        row = {"file": "Film.mkv", "tmdb_id": 7, "media_type": "tv", "needs_review": True}
        first = legacy_scan("first", [row])
        second = legacy_scan("second", [row])
        same_trace_manual = {"msg": "movie_review_confirmed", "trace_id": "first", **row}
        events = [*first[:-1], same_trace_manual, first[-1], *second, *legacy_scan("third", [row])]
        path = self.write(events)
        report, _ = analyze(path, "first", "Film.mkv")
        self.assertEqual([row["scan_id"] for row in report["file"]["timeline"]], ["first"])
        self.assertEqual(report["manual_corrections"][0]["scope"], "outside_scan")
        self.assertEqual(report["manual_corrections"][0]["result"], "confirmed_identity")
        self.assertEqual(report["manual_corrections"][0]["session_id"], "legacy@1")
        with self.assertRaisesRegex(ValueError, "ambiguous"):
            analyze(self.write(first + first), "first")


if __name__ == "__main__":
    unittest.main()
