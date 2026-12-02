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
              ai_queued=True, ai_reason="tmdb_no_match", duration_ms=240),
        event("scan_completed", outcome="completed", planned_total=1, disk_total=10, duration_ms=700,
              tmdb_accepted=0, ai_accepted=1, unresolved=0, needs_review=0, requests_and_outcomes={
                  "tmdb.logical_search": 1, "tmdb.search": 2, "groq.generation": 1,
                  "recognition.started": 1, "recognition.completed": 1, "recognition.ai_accepted": 1,
                  "recognition.ai_queued": 1, "persistence.committed": 1, "ai.batch.recognition": 1,
              }),
    ]


class AnalyzeLogsTest(unittest.TestCase):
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


if __name__ == "__main__":
    unittest.main()
