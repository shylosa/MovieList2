"""Read-only archive audit and opt-in collection for Stage 2.4.3."""

import argparse
from base64 import b64decode
from collections import Counter
import gzip
from hashlib import sha256
import http.client
import json
from pathlib import Path
import sys
import time
from urllib.error import HTTPError, URLError
from urllib.parse import urlencode, urlsplit
from urllib.request import Request, build_opener

HERE = Path(__file__).resolve().parent
ARCHIVES = HERE.parent
sys.dont_write_bytecode = True
sys.path.insert(0, str(ARCHIVES / "tmdb-language-impact"))
from collect import HOST, NoRedirect, collector_lock, key_from_config, now, read, write

MANIFEST = HERE / "manifest.json"
JOURNAL = HERE / "attempts.json"
LIMIT = 30
APPENDS = {
    "combined": "alternative_titles,translations",
    "combined_credits": "alternative_titles,translations,credits",
    "details_credits": "credits",
}
PAIRED = ("plain", "alternative_titles", "translations", "details_credits",
          "credits", "combined_credits")


def jobs(manifest):
    cases = manifest["cases"]
    assert manifest["physical_attempt_limit"] == LIMIT
    assert len(cases) <= 10 and len({(c["type"], c["id"]) for c in cases}) == len(cases)
    for case in cases:
        kind, ident = case["type"], case["id"]
        assert kind in ("movie", "tv") and type(ident) is int and ident > 0
        base = f"/3/{kind}/{ident}"
        for variant in ("combined", *PAIRED) if case.get("paired") else ("combined",):
            params = {}
            if variant in ("alternative_titles", "translations", "credits"):
                path = f"{base}/{variant}"
                if variant == "credits":
                    params["language"] = manifest["locale"]
            else:
                path = base
                params["language"] = manifest["locale"]
                if variant in APPENDS:
                    params["append_to_response"] = APPENDS[variant]
            query = urlencode(sorted(params.items()))
            yield {"identity": f"{kind}:{ident}", "variant": variant,
                   "key": f"{path}?{query}" if query else path}


def journal():
    digest = sha256(MANIFEST.read_bytes()).hexdigest()
    data = read(JOURNAL) if JOURNAL.exists() else {
        "manifest_sha256": digest, "attempts": [], "stop": None,
    }
    if data["manifest_sha256"] != digest or len(data["attempts"]) > LIMIT:
        raise SystemExit("Invalid attempt journal or changed manifest.")
    return data


def request_once(opener, row, secret):
    started = time.monotonic()
    try:
        separator = "&" if "?" in row["key"] else "?"
        request = Request(HOST + row["key"] + separator + "api_key=" + secret,
                          headers={"Accept": "application/json", "Accept-Encoding": "identity",
                                   "Connection": "close"})
        try:
            response = opener.open(request, timeout=12)
        except HTTPError as error:
            response = error
        with response:
            row["status"] = response.code
            retry_after = response.headers.get("Retry-After") or ""
            if response.code == 429:
                # An unrecognized date or a long delay ends the run.
                row["wait"] = 31 if retry_after else 10
                if retry_after.isdecimal() and len(retry_after) <= 3:
                    row["wait"] = max(10, int(retry_after))
            raw = response.read(8 * 1024 * 1024 + 1)
            row["body_bytes"] = len(raw)
            row["error"] = "http" if response.code != 200 else "invalid_json"
            if secret.lower().encode() in raw.lower():
                row["error"] = "sensitive_response"
            elif len(raw) > 8 * 1024 * 1024:
                row["error"] = "body_limit"
            else:
                try:
                    body = json.loads(raw)
                    encoded = json.dumps(body, allow_nan=False, ensure_ascii=True)
                except (ValueError, UnicodeError, RecursionError):
                    return
                if secret.lower() in encoded.lower():
                    row["error"] = "sensitive_response"
                else:
                    row["response"] = body
                    kind, ident = row["identity"].split(":")
                    if response.code == 200:
                        row["error"] = payload_error(body, kind, int(ident), row["variant"])
    except (OSError, URLError, http.client.HTTPException):
        row["error"] = "transport"
    finally:
        row["finished"] = now()
        row["duration_ms"] = round((time.monotonic() - started) * 1000)


def payload_error(body, kind, ident, variant):
    if not isinstance(body, dict) or type(body.get("id")) is not int or body["id"] != ident:
        return "invalid_identity"
    if variant in ("alternative_titles", "translations", "credits"):
        return None
    movie_names = any(key in body for key in ("title", "original_title"))
    tv_names = any(key in body for key in ("name", "original_name"))
    if movie_names == tv_names or movie_names != (kind == "movie") or body.get("media_type", kind) != kind:
        return "invalid_details_type"
    return None


def collect(plan, data, opener, secret):
    rows = data["attempts"]
    if data["stop"]:
        raise SystemExit(f'Collection closed: {data["stop"]}')
    for job in plan:
        previous = [row for row in rows if row["key"] == job["key"]]
        if previous and previous[-1]["error"] not in ("http", "transport", "pending"):
            continue
        while len(previous) < 2 and (not previous or retryable(previous[-1])):
            if len(rows) >= LIMIT:
                data["stop"] = "budget_exhausted"
                write(JOURNAL, data)
                return
            time.sleep(previous[-1].get("wait", 1) if previous else 1)
            row = dict(job, attempt=len(rows) + 1, started=now(), status=None, error="pending")
            rows.append(row)
            previous.append(row)
            write(JOURNAL, data)
            request_once(opener, row, secret)
            if row["status"] in (401, 403):
                data["stop"] = "authorization_failure"
            elif row["error"] == "sensitive_response":
                data["stop"] = "sensitive_response"
            elif row["status"] == 429 and (row["wait"] > 30 or
                    (len(rows) > 1 and rows[-2]["status"] == 429)):
                data["stop"] = "persistent_429"
            elif len(rows) >= 3 and all(r["error"] == "transport" for r in rows[-3:]):
                data["stop"] = "three_consecutive_transport_failures"
            write(JOURNAL, data)
            if data["stop"]:
                return
    data["stop"] = "plan_finished"
    write(JOURNAL, data)


def retryable(row):
    return row["error"] in ("transport", "pending") or row["status"] in (429, 500, 502, 503, 504)


def section(body, name, standalone):
    value = body if standalone == name else body.get(name)
    return value if isinstance(value, dict) and value.get("id", body.get("id")) == body.get("id") else {}


def summarize(kind, body, standalone=""):
    title_key = "title" if kind == "movie" else "name"
    alias_key = "titles" if kind == "movie" else "results"
    alias = section(body, "alternative_titles", standalone)
    translations = section(body, "translations", standalone)
    credits = section(body, "credits", standalone)
    countries = body.get("production_countries")
    items = translations.get("translations")
    translation_rows = None
    if isinstance(items, list) and all(isinstance(item, dict) and isinstance(item.get("data"), dict) for item in items):
        translation_rows = [[item.get("iso_639_1"), item.get("iso_3166_1"), item["data"].get(title_key),
                             bool(item["data"].get("overview"))] for item in items]
    country_codes = None
    if isinstance(countries, list) and all(isinstance(item, dict) for item in countries):
        country_codes = [item.get("iso_3166_1") for item in countries]
    return {
        **{key: body[key] for key in (title_key, "original_" + title_key, "runtime", "episode_run_time",
                                     "release_date", "first_air_date", "origin_country") if key in body},
        "production_countries": country_codes,
        "aliases": alias[alias_key] if isinstance(alias.get(alias_key), list) else None,
        "translations": translation_rows,
        "credits": {field: len(credits[field]) for field in ("cast", "crew") if isinstance(credits.get(field), list)}
        or None,
    }


def analyze(manifest, data):
    identities = {f'{c["type"]}:{c["id"]}' for c in manifest["cases"]}
    result = {"archive": {}, "search_hits": {}, "manual": {}, "paired": {}, "manual_stop": data["stop"]}
    historical = ARCHIVES / "reverse-transliteration-live-ab" / "responses.json.gz"
    with gzip.open(historical, "rt", encoding="utf-8") as archive:
        records = json.load(archive)
    for key, row in records.items():
        path = urlsplit(key).path.split("/")
        if row["Status"] != 200 or len(path) < 4 or f"{path[2]}:{path[3]}" not in identities:
            continue
        raw = b64decode(row["Body"])
        result["archive"][key] = {"body_bytes": len(raw), **summarize(path[2], json.loads(raw), path[4] if len(path) > 4 else "")}
    h1 = read(ARCHIVES / "tmdb-language-impact" / "attempts.json")
    for source, search in (
        ("H1", ((row["key"], row["response"]) for row in h1["attempts"] if row["status"] == 200 and "response" in row)),
        ("historical", ((key, json.loads(b64decode(row["Body"]))) for key, row in records.items()
                        if key.startswith("/3/search/") and row["Status"] == 200)),
    ):
        counts = Counter()
        for key, page in search:
            kind = urlsplit(key).path.split("/")[-1]
            found = {f'{kind}:{item["id"]}' for item in page.get("results", [])}
            counts.update(found & identities)
        result["search_hits"][source] = {ident: counts[ident] for ident in sorted(identities)}
    for row in data["attempts"]:
        summary = {key: row[key] for key in ("variant", "status", "error", "body_bytes") if key in row}
        if row["error"] is None:
            summary.update(summarize(row["identity"].split(":")[0], row["response"], row["variant"]))
        result["manual"].setdefault(row["identity"], []).append(summary)
    for case in manifest["cases"]:
        if not case.get("paired"):
            continue
        identity = f'{case["type"]}:{case["id"]}'
        successful = {row["variant"]: row for row in result["manual"].get(identity, []) if row["error"] is None}
        combined = successful.get("combined", {})
        with_credits = successful.get("combined_credits", {})
        separate = [successful.get(v, {}) for v in ("plain", "alternative_titles", "translations")]
        sizes = [row.get("body_bytes") for row in separate]
        root_fields = ("title", "original_title", "name", "original_name", "runtime",
                       "episode_run_time", "release_date", "first_air_date",
                       "production_countries", "origin_country")
        result["paired"][identity] = {
            "separate_bytes": sum(sizes) if all(size is not None for size in sizes) else None,
            "combined_bytes": combined.get("body_bytes"),
            "details_credits_bytes": successful.get("details_credits", {}).get("body_bytes"),
            "credits_bytes": successful.get("credits", {}).get("body_bytes"),
            "combined_credits_bytes": with_credits.get("body_bytes"),
            "matching_root_evidence": (
                all((key in combined, combined.get(key)) == (key in separate[0], separate[0].get(key))
                    for key in root_fields) if combined and separate[0] else None
            ),
            "matching_aliases": same_present(combined, separate[1], "aliases"),
            "matching_translation_titles_and_plot_presence": same_present(combined, separate[2], "translations"),
            "matching_credits_counts": same_present(with_credits, successful.get("credits", {}), "credits"),
        }
    return result


def same_present(left, right, key):
    if left.get(key) is None or right.get(key) is None:
        return None
    return left[key] == right[key]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("mode", choices=("plan", "analyze", "collect"))
    parser.add_argument("--approve-new-budget", action="store_true")
    args = parser.parse_args()
    manifest = read(MANIFEST)
    plan = list(jobs(manifest))
    if args.mode == "collect":
        if not args.approve_new_budget:
            parser.error("Collection requires separate owner approval and --approve-new-budget.")
        with collector_lock():
            data = journal()
            collect(plan, data, build_opener(NoRedirect), key_from_config())
            print(f'{len(data["attempts"])}/{LIMIT} attempts. Stop: {data["stop"]}.')
    else:
        output = plan if args.mode == "plan" else analyze(manifest, journal())
        print(json.dumps(output, ensure_ascii=True, indent=2))


if __name__ == "__main__":
    main()
