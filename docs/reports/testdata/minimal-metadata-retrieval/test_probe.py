"""Offline checks for the Stage 2.4.3 attempt budget and response handling."""

from io import BytesIO
import json
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch
from urllib.error import URLError

import probe


SECRET = "0123456789abcdef" * 2


class OfflineOpener:
    def __init__(self, responses):
        self.responses = iter(responses)
        self.calls = 0

    def open(self, request, timeout):
        self.calls += 1
        item = next(self.responses)
        if isinstance(item, Exception):
            raise item
        status, body = item
        response = BytesIO(json.dumps(body).encode())
        response.code = status
        response.headers = {}
        return response


class ProbeTest(unittest.TestCase):
    def setUp(self):
        self.manifest = probe.read(probe.MANIFEST)
        self.plan = list(probe.jobs(self.manifest))
        directory = self.enterContext(TemporaryDirectory())
        self.path = Path(directory) / "attempts.json"
        self.enterContext(patch.object(probe, "JOURNAL", self.path))
        self.enterContext(patch.object(probe.time, "sleep"))
        self.data = probe.journal()

    def test_fixed_plan_and_existing_archive(self):
        self.assertEqual(len(self.plan), 21)
        self.assertEqual(len({row["key"] for row in self.plan}), 21)
        self.assertEqual(len({row["identity"] for row in self.plan}), 9)
        result = probe.analyze(self.manifest, self.data)
        self.assertEqual(len(result["archive"]), 10)
        self.assertEqual(result["search_hits"]["H1"]["tv:60625"], 12)
        self.assertFalse(result["manual"])

    def test_retry_consumes_last_attempt(self):
        self.data["attempts"] = [dict(key=f"used-{i}", status=404, error="http") for i in range(28)]
        opener = OfflineOpener([(503, {}), (200, {"id": 1561726, "title": "Masterplan"})])
        probe.collect(self.plan, self.data, opener, SECRET)
        saved = probe.journal()
        self.assertEqual(opener.calls, 2)
        self.assertEqual(len(saved["attempts"]), 30)
        self.assertEqual(saved["stop"], "budget_exhausted")
        self.assertIsNone(saved["attempts"][-1]["error"])

    def test_stop_conditions(self):
        for expected, responses in (
            ("authorization_failure", [(401, {})]),
            ("persistent_429", [(429, {}), (429, {})]),
            ("three_consecutive_transport_failures", [URLError("test")] * 3),
            ("sensitive_response", [(200, {"key": SECRET.upper()})]),
        ):
            with self.subTest(expected=expected):
                opener = OfflineOpener(responses)
                data = dict(self.data, attempts=[], stop=None)
                probe.collect(self.plan, data, opener, SECRET)
                self.assertEqual(opener.calls, len(responses))
                self.assertEqual(probe.journal()["stop"], expected)
                self.assertNotIn(SECRET, self.path.read_text(encoding="utf-8").lower())

    def test_missing_and_empty_typed_subresources(self):
        body = {"id": 60625, "name": "Rick and Morty", "episode_run_time": [],
                "alternative_titles": {"results": []}, "translations": {"id": 5, "translations": []}}
        result = probe.summarize("tv", body)
        self.assertEqual(result["episode_run_time"], [])
        self.assertEqual(result["aliases"], [])
        self.assertIsNone(result["translations"])
        self.assertIsNone(result["production_countries"])
        self.assertEqual(probe.payload_error(body, "movie", 60625, "combined"), "invalid_details_type")

    def test_paired_sizes_keep_missing_baseline_unknown(self):
        samples = {"plain": (80, {"id": 1561726, "title": "Masterplan"}),
                   "combined": (180, {"id": 1561726, "title": "Masterplan",
                                      "alternative_titles": {"titles": []}}),
                   "alternative_titles": (30, {"id": 1561726, "titles": []})}
        for job in self.plan:
            if job["identity"] == "movie:1561726" and job["variant"] in samples:
                size, response = samples[job["variant"]]
                self.data["attempts"].append(dict(job, status=200, error=None, body_bytes=size, response=response))
        paired = probe.analyze(self.manifest, self.data)["paired"]["movie:1561726"]
        self.assertEqual(paired["combined_bytes"], 180)
        self.assertIsNone(paired["separate_bytes"])
        self.assertTrue(paired["matching_root_evidence"])
        self.assertTrue(paired["matching_aliases"])
        self.assertIsNone(paired["matching_translation_titles_and_plot_presence"])


if __name__ == "__main__":
    unittest.main()
