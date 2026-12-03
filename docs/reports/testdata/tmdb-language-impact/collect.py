"""Opt-in TMDB recorder for the frozen Stage 2.4.1 manifest."""

import argparse
from contextlib import contextmanager
from datetime import datetime, timezone
from hashlib import sha256
from itertools import permutations
import json
import os
from pathlib import Path
import re
import tempfile
import time
from urllib.error import HTTPError, URLError
from urllib.parse import urlencode
from urllib.request import HTTPRedirectHandler, Request, build_opener
import http.client


HERE = Path(__file__).resolve().parent
MANIFEST = HERE / "manifest.json"
HOST = "https://api.themoviedb.org"
TRANSPORT_STOP = "three_consecutive_transport_failures"


def now():
    return datetime.now(timezone.utc).isoformat(timespec="milliseconds")


def read(path):
    return json.loads(path.read_text(encoding="utf-8"))


def write(path, value):
    temporary = path.with_suffix(".tmp")
    with temporary.open("w", encoding="utf-8", newline="\n") as output:
        json.dump(value, output, ensure_ascii=False, indent=2, allow_nan=False)
        output.write("\n")
        output.flush()
        os.fsync(output.fileno())
    os.replace(temporary, path)


def load():
    manifest = read(MANIFEST)
    digest = sha256(MANIFEST.read_bytes()).hexdigest()
    path = HERE / "attempts.json"
    journal = read(path) if path.exists() else {
        "manifest_sha256": digest, "source": "stage-2.4.1-live", "attempts": [], "stop": None,
    }
    if journal["manifest_sha256"] != digest:
        raise SystemExit("Frozen manifest digest differs from the journal.")
    return manifest, journal


def normalized_key(manifest, case, locale):
    params = {
        "query": case["query"], "language": locale, "page": manifest["page"],
        "include_adult": str(manifest["include_adult"]).lower(),
    }
    if case["year"]:
        params["year" if case["type"] == "movie" else "first_air_date_year"] = case["year"]
    return f'/3/search/{case["type"]}?' + urlencode(sorted(params.items()))


def budget(manifest, journal):
    used = {lane: sum(row["lane"] == lane for row in journal["attempts"])
            for lane in ("main", "reserve")}
    return {lane: {"limit": manifest[f"{lane}_budget"], "used": count,
                   "remaining": manifest[f"{lane}_budget"] - count}
            for lane, count in used.items()}


def save(manifest, journal):
    write(HERE / "attempts.json", journal)
    write(HERE / "budget.json", budget(manifest, journal))


@contextmanager
def collector_lock():
    digest = sha256(str(HERE).encode()).hexdigest()[:20]
    with (Path(tempfile.gettempdir()) / f"movielist-stage241-{digest}.lock").open("a+b") as lock:
        lock.seek(0)
        if os.name == "nt":
            import msvcrt
            msvcrt.locking(lock.fileno(), msvcrt.LK_NBLCK, 1)
        else:
            import fcntl
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        yield


def key_from_config():
    key = os.environ.get("TMDB_API_KEY", "")
    if not key:
        # Read only the TMDB_API_KEY assignment from the repository dev config.
        path = HERE.parents[3] / ".env"
        try:
            with path.open(encoding="utf-8-sig") as config:
                for line in config:
                    match = re.fullmatch(
                        r'''\s*(?:export\s+)?TMDB_API_KEY\s*=\s*(?:"([a-fA-F0-9]{32})"|'([a-fA-F0-9]{32})'|([a-fA-F0-9]{32}))(?:\s*#.*)?\s*''',
                        line,
                    )
                    if match:
                        key = next(value for value in match.groups() if value)
        except (OSError, UnicodeError):
            pass
    if not re.fullmatch(r"[a-fA-F0-9]{32}", key):
        raise SystemExit("TMDB v3 key unavailable in dev config or environment.")
    return key


class NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


def is_search_page(payload, page):
    return (isinstance(payload, dict) and payload.get("page") == page
            and type(payload.get("total_results")) is int and payload["total_results"] >= 0
            and isinstance(payload.get("results"), list)
            and all(isinstance(result, dict) and type(result.get("id")) is int
                    and result["id"] > 0 for result in payload["results"]))


def request_once(opener, row, secret, page):
    row.update(status=None, duration_ms=None, error=None)
    started = time.monotonic()
    wait = 0
    try:
        request = Request(HOST + row["key"] + "&api_key=" + secret,
                          headers={"Accept": "application/json", "Connection": "close"})
        try:
            response = opener.open(request, timeout=12)
        except HTTPError as error:
            response = error
        with response:
            row["status"] = response.code
            if response.code == 429:
                retry_after = response.headers.get("Retry-After", "")
                if retry_after.isdecimal():
                    wait = max(10, int(retry_after))
                elif retry_after:
                    from email.utils import parsedate_to_datetime
                    try:
                        wait = max(10, int((parsedate_to_datetime(retry_after)
                                           - datetime.now(timezone.utc)).total_seconds()) + 1)
                    except (TypeError, ValueError, OverflowError):
                        wait = 301
                else:
                    wait = 10
            raw = response.read(8 * 1024 * 1024 + 1)
            if secret.lower().encode() in raw.lower():
                row["error"] = "sensitive_response"
                return wait
            try:
                body = json.loads(raw) if len(raw) <= 8 * 1024 * 1024 else None
            except (ValueError, UnicodeError):
                body = None
            if body is not None and secret.lower() not in json.dumps(body).lower():
                row["response"] = body
            elif body is not None:
                row["error"] = "sensitive_response"
                return wait
            if response.code != 200:
                row["error"] = "http"
            elif not is_search_page(body, page):
                row["error"] = "invalid_search_page"
    except (OSError, URLError, http.client.HTTPException) as exc:
        reason = exc.reason if isinstance(exc, URLError) else exc
        row["error"] = "transport"
        row["transport_error"] = type(reason).__name__
        errno = getattr(reason, "winerror", None) or getattr(reason, "errno", None)
        if type(errno) is int:
            row["transport_errno"] = errno
    finally:
        row["duration_ms"] = round((time.monotonic() - started) * 1000)
        row["finished"] = now()
    return wait


def successful(row):
    return row.get("status") == 200 and row.get("error") is None and "response" in row


def batch(manifest, rows, minimum_generation=1):
    """Select a temporally coherent round, or start a new one after expiry."""
    generation = max(minimum_generation, max((row["generation"] for row in rows), default=1))
    active = [row for row in rows if row["generation"] == generation]
    recorded = [row for row in active if successful(row)]
    successes = {row["locale"] for row in recorded}
    if len(successes) == 3:
        elapsed = (datetime.fromisoformat(recorded[-1]["finished"])
                   - datetime.fromisoformat(recorded[0]["started"])).total_seconds()
        return generation, successes if 0 <= elapsed <= manifest["max_triplet_seconds"] else set()
    if active and not successes and (
        datetime.now(timezone.utc) - datetime.fromisoformat(active[0]["started"])
    ).total_seconds() > manifest["max_triplet_seconds"] - 55:
        return generation + 1, set()
    return generation, successes


def pilot_rows(manifest, journal):
    case_number = manifest["cases"][0]["case"]
    return [row for row in journal["attempts"]
            if row["case"] == case_number and row["kind"] == "primary"]


def pilot_progress(manifest, journal):
    last_resume = (journal.get("transport_resumes") or [{}])[-1]
    return batch(manifest, pilot_rows(manifest, journal), last_resume.get("pilot_generation", 1))


def collect(manifest, journal, pilot, resume_transport=False):
    if resume_transport and (not pilot or journal["stop"] != TRANSPORT_STOP):
        raise SystemExit(f'--resume-transport requires --pilot and stop={TRANSPORT_STOP}. '
                         f'Current stop: {journal["stop"]}')
    if journal["stop"] and not resume_transport:
        raise SystemExit(f'Collection closed: {journal["stop"]}')
    if not pilot and pilot_progress(manifest, journal)[1] != set(manifest["locales"]):
        raise SystemExit("Run and verify the pilot first.")
    secret = key_from_config()
    if resume_transport:
        previous = pilot_rows(manifest, journal)
        generation = max((row["generation"] for row in previous), default=0) + 1
        journal.setdefault("transport_resumes", []).append({
            "at": now(), "previous_stop": journal["stop"],
            "after_attempt": len(journal["attempts"]), "pilot_generation": generation,
        })
        journal["stop"] = None
    save(manifest, journal)
    last_resume = (journal.get("transport_resumes") or [{}])[-1]
    resumed_after = last_resume.get("after_attempt", 0)
    pilot_generation = last_resume.get("pilot_generation", 1)
    opener = build_opener(NoRedirect)
    orders = list(permutations(manifest["locales"]))
    journal_rows = journal["attempts"]
    jobs = [(case, "primary") for case in (manifest["cases"][:1] if pilot else manifest["cases"])]
    if not pilot:
        jobs += [(case, "repeat") for case in manifest["cases"] if case["repeat"]]
    for case, kind in jobs:
        rows = [row for row in journal_rows if row["case"] == case["case"] and row["kind"] == kind]
        if kind == "repeat":
            original = [row for row in journal_rows if row["case"] == case["case"] and row["kind"] == "primary"]
            if len(batch(manifest, original)[1]) < 3:
                continue
        minimum_generation = pilot_generation if case == manifest["cases"][0] and kind == "primary" else 1
        generation, successes = batch(manifest, rows, minimum_generation)
        active = [row for row in rows if row["generation"] == generation]
        first = datetime.fromisoformat(active[0]["started"]) if active else None
        order = orders[(case["case"] - 1 + (3 if kind == "repeat" else 0)) % len(orders)]
        for locale in order:
            if locale in successes:
                continue
            lane = ("main" if kind == "primary" and not any(row["locale"] == locale for row in rows)
                    else "reserve")
            retried = False
            while True:
                if first and (datetime.now(timezone.utc) - first).total_seconds() > manifest["max_triplet_seconds"] - 15:
                    break
                remaining = budget(manifest, journal)
                if remaining[lane]["remaining"] <= 0:
                    if lane == "main" or remaining["main"]["remaining"] <= 0:
                        journal["stop"] = "request_budget_exhausted"
                    break
                time.sleep(1)
                row = dict(attempt=len(journal_rows) + 1, case=case["case"], kind=kind,
                           generation=generation, lane=lane, locale=locale,
                           key=normalized_key(manifest, case, locale), started=now(),
                           finished=None, status=None, duration_ms=None, error="interrupted_or_pending")
                if first is None:
                    first = datetime.fromisoformat(row["started"])
                journal_rows.append(row)
                rows.append(row)
                save(manifest, journal)
                wait = request_once(opener, row, secret, manifest["page"])
                trailing = journal_rows[-3:]
                if row["status"] in (401, 403):
                    journal["stop"] = "authorization_failure"
                elif len(journal_rows) - resumed_after >= 3 and all(
                    item["error"] == "transport" for item in trailing
                ):
                    journal["stop"] = TRANSPORT_STOP
                elif row["status"] == 429 and (wait > 30 or (len(trailing) >= 2
                        and trailing[-2]["status"] == 429)):
                    journal["stop"] = "persistent_429_or_retry_after_exceeds_window"
                elif row["error"] == "sensitive_response":
                    journal["stop"] = "sensitive_response"
                elif row["status"] is not None and 300 <= row["status"] < 400:
                    journal["stop"] = "unexpected_redirect"
                save(manifest, journal)
                print(f'#{row["attempt"]} case {case["case"]:02} {kind} {locale} '
                      f'{row["status"] or row["error"]} {row.get("transport_errno", "")}', flush=True)
                recoverable = row["error"] == "transport" or row["status"] in (429, 500, 502, 503, 504)
                if journal["stop"] or not recoverable or retried:
                    break
                time.sleep(max(1, wait))
                lane = "reserve"
                retried = True
            if journal["stop"]:
                save(manifest, journal)
                return
        if pilot and pilot_progress(manifest, journal)[1] != set(manifest["locales"]):
            journal["stop"] = "pilot_incomplete"
            save(manifest, journal)
            return


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--pilot", action="store_true", help="explicit live opt-in, case 01 only")
    mode.add_argument("--collect", action="store_true", help="explicit live opt-in, rest of manifest")
    mode.add_argument("--check-pilot", action="store_true", help="offline pilot and budget check")
    parser.add_argument("--resume-transport", action="store_true",
                        help="allow a new pilot after three consecutive transport failures")
    args = parser.parse_args(argv)
    if args.resume_transport and not args.pilot:
        parser.error("--resume-transport requires --pilot")
    if args.check_pilot:
        manifest, journal = load()
        generation, successes = pilot_progress(manifest, journal)
        ready = not journal["stop"] and successes == set(manifest["locales"])
        lanes = budget(manifest, journal)
        total = {field: sum(lane[field] for lane in lanes.values())
                 for field in ("used", "remaining", "limit")}
        print(json.dumps({
            "pilot_ready": ready, "generation": generation,
            "successful_locales": [locale for locale in manifest["locales"] if locale in successes],
            "stop": journal["stop"], "budget": dict(lanes, total=total),
        }, indent=2))
        return 0 if ready else 1
    with collector_lock():
        manifest, journal = load()
        collect(manifest, journal, args.pilot, args.resume_transport)
        if journal["stop"]:
            raise SystemExit(f'Collection closed: {journal["stop"]}')


if __name__ == "__main__":
    raise SystemExit(main())
