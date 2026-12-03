"""Offline tests using copies of the frozen manifest and stopped journal."""

from contextlib import redirect_stdout
from datetime import datetime, timedelta, timezone
from io import BytesIO, StringIO
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch
from urllib.error import URLError
from urllib.parse import parse_qs, urlsplit

import analyze
import collect


class CollectionRecoveryTests(unittest.TestCase):
    def setUp(self):
        original = collect.HERE
        self.work = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.manifest_bytes = (original / "manifest.json").read_bytes()
        journal = collect.read(original / "attempts.json")
        # Keep the original stopped fixture usable after the owner appends live rows.
        self.historical = journal["attempts"][:3]
        journal.update(attempts=self.historical, stop=collect.TRANSPORT_STOP)
        journal.pop("transport_resumes", None)
        self.manifest_path = self.work / "manifest.json"
        self.journal_path = self.work / "attempts.json"
        self.manifest_path.write_bytes(self.manifest_bytes)
        collect.write(self.journal_path, journal)
        self.journal_bytes = self.journal_path.read_bytes()
        self.enterContext(patch.object(collect, "HERE", self.work))
        self.enterContext(patch.object(collect, "MANIFEST", self.manifest_path))
        self.enterContext(patch.object(collect.tempfile, "gettempdir", return_value=str(self.work)))
        self.key = self.enterContext(patch.object(collect, "key_from_config", return_value="a" * 32))
        self.sleep = self.enterContext(patch.object(collect.time, "sleep"))
        self.opener = self.enterContext(patch.object(collect, "build_opener")).return_value
        self.opener.open.side_effect = self.respond
        self.output = self.enterContext(redirect_stdout(StringIO()))
        self.outcomes = iter(())

    def respond(self, request, *, timeout):
        self.assertEqual(timeout, 12)
        self.assertEqual(request.get_method(), "GET")
        self.assertEqual(urlsplit(request.full_url).hostname, "api.themoviedb.org")
        self.assertEqual(len(parse_qs(urlsplit(request.full_url).query)["language"]), 1)
        outcome = next(self.outcomes, 200)
        if isinstance(outcome, BaseException):
            raise outcome
        response = BytesIO(b'{"page":1,"total_results":1,"results":[{"id":157547,"title":"Oculus"}]}')
        response.code, response.headers = outcome if isinstance(outcome, tuple) else (outcome, {})
        return response

    def check_pilot(self):
        self.output.seek(0)
        self.output.truncate()
        code = collect.main(["--check-pilot"])
        return code, json.loads(self.output.getvalue())

    def test_terminal_stop_blocks_default_and_keeps_budget(self):
        for mode in ("--pilot", "--collect"):
            with self.subTest(mode=mode), self.assertRaisesRegex(SystemExit, collect.TRANSPORT_STOP):
                collect.main([mode])
        code, status = self.check_pilot()
        self.assertEqual(code, 1)
        self.assertFalse(status["pilot_ready"])
        self.assertEqual(status["budget"]["main"]["remaining"], 147)
        self.assertEqual(status["budget"]["reserve"]["remaining"], 30)
        self.assertEqual(status["budget"]["total"], {"used": 3, "remaining": 177, "limit": 180})
        self.key.assert_not_called()
        self.opener.open.assert_not_called()
        self.assertEqual(self.journal_path.read_bytes(), self.journal_bytes)

    def test_resume_keeps_history_and_forms_new_triplet(self):
        collect.main(["--pilot", "--resume-transport"])
        manifest, journal = collect.load()
        self.assertEqual(self.manifest_path.read_bytes(), self.manifest_bytes)
        self.assertEqual(journal["manifest_sha256"], json.loads(self.journal_bytes)["manifest_sha256"])
        self.assertEqual(journal["attempts"][:3], self.historical)
        event, = journal["transport_resumes"]
        self.assertIsNotNone(datetime.fromisoformat(event["at"]).utcoffset())
        self.assertEqual(event["after_attempt"], 3)
        self.assertEqual(event["previous_stop"], collect.TRANSPORT_STOP)
        self.assertEqual(event["pilot_generation"], 2)
        new_rows = journal["attempts"][3:]
        self.assertEqual([row["locale"] for row in new_rows], manifest["locales"])
        self.assertEqual({(row["lane"], row["generation"]) for row in new_rows}, {("reserve", 2)})
        self.assertEqual(self.opener.open.call_count, 3)
        code, status = self.check_pilot()
        self.assertEqual(code, 0)
        self.assertTrue(status["pilot_ready"])
        self.assertEqual(status["budget"]["total"]["remaining"], 174)
        self.assertEqual(status["successful_locales"], manifest["locales"])
        groups = analyze.live_groups(manifest, journal)
        self.assertEqual(sum(group["complete"] for group in groups), 1)
        self.assertEqual(groups[0]["generation"], 2)
        self.assertEqual(groups[0]["attempts"], list(range(1, 7)))
        self.assertEqual(analyze.ids(groups[0], groups[0]["pages"][manifest["locales"][0]]),
                         ["movie:157547"])

        collect.main(["--collect"])
        manifest, journal = collect.load()
        groups = analyze.live_groups(manifest, journal)
        self.assertEqual(sum(group["kind"] == "primary" and group["complete"] for group in groups), 50)
        self.assertEqual(sum(group["kind"] == "repeat" and group["complete"] for group in groups), 6)
        self.assertEqual(journal["attempts"][6]["case"], 2)
        self.assertEqual(self.opener.open.call_count, 168)

    def test_three_new_transport_failures_stop_again(self):
        self.outcomes = iter([URLError(PermissionError(10013, "synthetic")) for _ in range(3)])
        with self.assertRaisesRegex(SystemExit, collect.TRANSPORT_STOP):
            collect.main(["--pilot", "--resume-transport"])
        journal = collect.read(self.journal_path)
        self.assertEqual(journal["attempts"][:3], self.historical)
        self.assertEqual([row["error"] for row in journal["attempts"][3:]], ["transport"] * 3)
        self.assertEqual(self.opener.open.call_count, 3)
        self.assertEqual(journal["stop"], collect.TRANSPORT_STOP)

    def test_authorization_failures_are_terminal(self):
        for status in (401, 403):
            with self.subTest(status=status):
                self.journal_path.write_bytes(self.journal_bytes)
                self.opener.open.reset_mock()
                self.outcomes = iter([status])
                with self.assertRaisesRegex(SystemExit, "authorization_failure"):
                    collect.main(["--pilot", "--resume-transport"])
                with self.assertRaisesRegex(SystemExit, "authorization_failure"):
                    collect.main(["--pilot", "--resume-transport"])
                self.assertEqual(self.opener.open.call_count, 1)

    def test_resume_rejects_other_stops(self):
        for stop in (None, "persistent_429_or_retry_after_exceeds_window", "request_budget_exhausted",
                     "pilot_incomplete", "sensitive_response", "unexpected_redirect", "unknown"):
            with self.subTest(stop=stop):
                journal = json.loads(self.journal_bytes)
                journal["stop"] = stop
                collect.write(self.journal_path, journal)
                before = self.journal_path.read_bytes()
                with self.assertRaisesRegex(SystemExit, "--resume-transport requires --pilot"):
                    collect.main(["--pilot", "--resume-transport"])
                self.assertEqual(self.journal_path.read_bytes(), before)
        self.key.assert_not_called()
        self.opener.open.assert_not_called()

    def test_persistent_429_and_pacing(self):
        self.outcomes = iter([(429, {"Retry-After": "12"}), 429])
        with self.assertRaisesRegex(SystemExit, "persistent_429"):
            collect.main(["--pilot", "--resume-transport"])
        self.assertEqual(self.opener.open.call_count, 2)
        self.assertEqual([args[0] for args, _ in self.sleep.call_args_list], [1, 12, 1])

    def test_incomplete_pilot_blocks_collect(self):
        self.outcomes = iter([200, 404, 200])
        with self.assertRaisesRegex(SystemExit, "pilot_incomplete"):
            collect.main(["--pilot", "--resume-transport"])
        with self.assertRaisesRegex(SystemExit, "pilot_incomplete"):
            collect.main(["--collect"])
        self.assertEqual(self.opener.open.call_count, 3)
        self.assertEqual(self.check_pilot()[0], 1)

    def test_interrupted_pilot_continues_without_repeating_success(self):
        self.outcomes = iter([200, KeyboardInterrupt()])
        with self.assertRaises(KeyboardInterrupt):
            collect.main(["--pilot", "--resume-transport"])
        journal = collect.read(self.journal_path)
        success, pending = journal["attempts"][3:]
        self.assertTrue(collect.successful(success))
        self.assertEqual(pending["error"], "interrupted_or_pending")
        self.assertIsNone(journal["stop"])
        with self.assertRaisesRegex(SystemExit, "Run and verify the pilot first"):
            collect.main(["--collect"])
        self.assertEqual(self.check_pilot()[0], 1)
        self.assertEqual(self.opener.open.call_count, 2)

        collect.main(["--pilot"])
        resumed = collect.read(self.journal_path)
        self.assertEqual(resumed["attempts"][:5], journal["attempts"])
        self.assertEqual(resumed["transport_resumes"], journal["transport_resumes"])
        self.assertEqual([row["locale"] for row in resumed["attempts"][5:]], ["ru-RU", "en-US"])
        self.assertEqual({row["generation"] for row in resumed["attempts"][3:]}, {2})
        self.assertEqual(self.check_pilot()[0], 0)

    def test_interrupted_recovery_does_not_reuse_an_older_complete_pilot(self):
        collect.main(["--pilot", "--resume-transport"])
        self.outcomes = iter([URLError(PermissionError(10013, "synthetic")) for _ in range(3)])
        with self.assertRaisesRegex(SystemExit, collect.TRANSPORT_STOP):
            collect.main(["--collect"])
        journal = collect.read(self.journal_path)
        self.sleep.side_effect = KeyboardInterrupt()
        with self.assertRaises(KeyboardInterrupt):
            collect.main(["--pilot", "--resume-transport"])
        self.assertEqual(self.check_pilot()[1]["successful_locales"], [])
        with self.assertRaisesRegex(SystemExit, "Run and verify the pilot first"):
            collect.main(["--collect"])
        self.sleep.side_effect = None
        collect.main(["--pilot"])
        updated = collect.read(self.journal_path)
        self.assertEqual(updated["attempts"][:9], journal["attempts"])
        self.assertEqual({row["generation"] for row in updated["attempts"][9:]}, {3})
        self.assertEqual(self.opener.open.call_count, 9)

    def test_expired_partial_pilot_stays_incomplete(self):
        self.outcomes = iter([200, KeyboardInterrupt()])
        with self.assertRaises(KeyboardInterrupt):
            collect.main(["--pilot", "--resume-transport"])
        journal = collect.read(self.journal_path)
        past = (datetime.now(timezone.utc) - timedelta(minutes=10)).isoformat()
        journal["attempts"][3].update(started=past, finished=past)
        collect.write(self.journal_path, journal)
        with self.assertRaisesRegex(SystemExit, "pilot_incomplete"):
            collect.main(["--pilot"])
        self.assertEqual(self.opener.open.call_count, 2)
        self.assertEqual(self.check_pilot()[0], 1)

    def test_maximum_physical_budget(self):
        collect.main(["--pilot", "--resume-transport"])
        self.outcomes = iter([500, 200] * 10)
        with self.assertRaisesRegex(SystemExit, "request_budget_exhausted"):
            collect.main(["--collect"])
        code, status = self.check_pilot()
        self.assertEqual(code, 1)
        self.assertEqual(status["budget"]["main"]["used"], 150)
        self.assertEqual(status["budget"]["reserve"]["used"], 30)
        self.assertEqual(status["budget"]["total"], {"used": 180, "remaining": 0, "limit": 180})
        self.assertEqual(self.opener.open.call_count, 177)
        with self.assertRaisesRegex(SystemExit, "request_budget_exhausted"):
            collect.main(["--pilot", "--resume-transport"])
        self.assertEqual(self.opener.open.call_count, 177)


if __name__ == "__main__":
    unittest.main()
