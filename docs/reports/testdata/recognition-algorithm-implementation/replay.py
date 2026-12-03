"""Offline Stage 2.6 A/B using the existing scan/SQLite recorder."""
import argparse
import base64
from collections import Counter
import gzip
import importlib.util
import json
import os
from pathlib import Path
import re
import subprocess
import tempfile
from urllib.parse import parse_qsl, urlencode, urlsplit

BASE = "2c7dd57c820e7c2a15568e35f28e5376b60846c6"
FIXTURES = Path(__file__).resolve().parents[1]
REVERSE = FIXTURES / "reverse-transliteration-live-ab"


def read(path):
    if path.suffix == ".gz":
        with gzip.open(path, "rt", encoding="utf-8") as stream:
            return json.load(stream)
    return json.loads(path.read_text(encoding="utf-8"))


def write(path, data):
    path.write_text(json.dumps(data, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")


def key_for(key):
    parts = urlsplit(key)
    params = [(k, v) for k, v in parse_qsl(parts.query) if
              (k, v) not in (("page", "1"), ("include_adult", "false"))]
    return parts.path + ("?" + urlencode(sorted(params)) if params else "")


def fixtures(dataset):
    if dataset == "synthetic":
        return synthetic_fixtures()
    cases = read(REVERSE / "cases.json")
    responses = read(REVERSE / "responses.json.gz")
    for value in responses.values():
        value["Size"] = len(base64.b64decode(value["Body"]))
    original = len(responses)
    if dataset == "archive":
        return cases, responses, {"archive": original}
    sources = {"archive": original}

    def register(source, key, status, body, size=0):
        key = key_for(key)
        if not status or body is None or key in responses:
            return
        encoded = json.dumps(body, ensure_ascii=False, separators=(",", ":")).encode()
        responses[key] = {"Status": status, "Body": base64.b64encode(encoded).decode(), "Size": size}
        sources[source] = sources.get(source, 0) + 1

    manual_keys = read(FIXTURES / "manual-candidate-recovery" / "stage21-responses.json.gz")
    sources["manual-live"] = len(manual_keys)
    for key, event in manual_keys.items():
        if "Response" in event:
            register("manual-live", key, event["Status"], event["Response"])

    for source in ("tmdb-language-impact", "minimal-metadata-retrieval"):
        for event in read(FIXTURES / source / "attempts.json")["attempts"]:
            register(source, event["key"], event["status"], event.get("response"), event.get("body_bytes", 0))

    # The legacy archive takes priority. Supplemental keys come from separate
    # collection dates, so this experiment is a composite, not a live snapshot.
    paths = {case["Path"].casefold() for case in cases["Cases"]}
    for case in read(FIXTURES / "tmdb-language-impact" / "manifest.json")["cases"]:
        oracle = case.get("oracle")
        if not isinstance(oracle, str) or ":" not in oracle:
            continue
        title = case["query"]
        title = title.translate(str.maketrans({char: " " for char in '/\\:<>"|?*'}))
        title = " ".join(title.split())
        year = f' ({case["year"]})' if case.get("year") else ""
        marker = " S01" if case["type"] == "tv" else ""
        if re.search(r"\bS\d{1,3}(?:E\d+)?\b", title, re.I):
            marker = ""
        if title == "Rick and Morty" and case.get("year") == 2023:
            marker = " S07E05"
        path = f"{title}{marker}{year}.mkv"
        if path.casefold() not in paths:
            paths.add(path.casefold())
            cases["Cases"].append({"Group": "language-probe-filename", "Path": path, "Oracle": oracle})
    return cases, responses, sources


def synthetic_fixtures():
    responses, cases = {}, []

    def add(path, params, body, status=200):
        key = path + ("?" + urlencode(sorted(params.items())) if params else "")
        encoded = json.dumps(body, ensure_ascii=False, separators=(",", ":")).encode()
        responses[key] = {"Status": status, "Body": base64.b64encode(encoded).decode(), "Size": len(encoded)}

    def work(kind, ident, name, year, runtime, country="US"):
        title, original, date = ("title", "original_title", "release_date") if kind == "movie" else (
            "name", "original_name", "first_air_date")
        root = {"id": ident, title: "Українська назва", original: name, date: f"{year}-01-01",
                "runtime": runtime, "overview": "Розповідь про українські міста",
                "production_countries": [{"iso_3166_1": country}]}
        rootpath = f"/3/{kind}/{ident}"
        aliases = {"titles" if kind == "movie" else "results": []}
        translations = {"translations": []}
        cast = {"cast": [{"name": "Fixture Actor"}]}
        for language in ("uk-UA", "ru-RU", "en-US"):
            add(rootpath, {"language": language}, root)
            add(rootpath, {"language": language, "append_to_response": "credits"}, root | {"credits": cast})
        add(rootpath, {"language": "uk-UA", "append_to_response": "alternative_titles,translations"},
            root | {"alternative_titles": aliases, "translations": translations})
        add(rootpath + "/credits", {"language": "uk-UA"}, cast | {"id": ident})
        add(rootpath + "/alternative_titles", {}, aliases | {"id": ident})
        add(rootpath + "/translations", {}, translations | {"id": ident})
        return {"id": ident, title: name, original: name, date: f"{year}-01-01"}

    def search(kind, title, rows, year=0, locale="en-US"):
        params = {"query": title, "language": locale}
        if year:
            params["year" if kind == "movie" else "first_air_date_year"] = year
        add(f"/3/search/{kind}", params, {"results": rows})

    def case(path, oracle):
        cases.append({"Group": "synthetic", "Path": path, "Oracle": oracle})

    feature = work("movie", 157547, "Oculus", 2014, 105)
    short = work("movie", 385938, "Oculus", 2013, 14)
    search("movie", "Oculus", [feature, short], 2013)
    search("movie", "Oculus", [feature, short])
    case("Oculus.2013.mkv", "movie:157547")
    main = work("tv", 60625, "Rick and Morty", 2013, 0)
    anime = work("tv", 202282, "Rick and Morty: The Anime", 2023, 0)
    search("tv", "Rick and Morty", [anime, main])
    search("tv", "Rick and Morty", [anime], 2023)
    case("Rick and Morty S07E05 (2023).mkv", "tv:60625")
    search("tv", "Futurama", [work("tv", 615, "Futurama", 1999, 0)])
    case("Futurama S8.mkv", "tv:615")
    russian = work("movie", 9102, "Red Gate", 2014, 110, "RU")
    search("movie", "Red Gate", [russian], 2014)
    search("movie", "Red Gate", [russian])
    case("Red Gate.2014.mkv", "movie:9102")
    search("movie", "1917", [work("movie", 530915, "1917", 2019, 119)])
    case("1917.mkv", "movie:530915")
    search("movie", "Signal", [work("movie", 42, "Signal", 2024, 90)], 2024)
    case("Signal.2024.mkv", "movie:42")
    return {"Root": "fixture", "Cases": cases}, responses, {"synthetic": len(responses)}


def recorder(synthetic):
    source = (REVERSE / "live_reverse_ab_test.go.txt").read_text(encoding="utf-8")
    source = source.replace('\n\t"github.com/joho/godotenv"', "")
    start = source.index('\n\tif os.Getenv("MOVIELIST_REVERSE_AB_MODE")')
    end = source.index("\n\ta, home", start)
    source = source[:start] + source[end:]
    start = source.index("\n\tif len(detectGroupedTV")
    end = source.index("\n\tvar logs", start)
    source = source[:start] + source[end:]
    source = source.replace("Body   []byte", "Body   []byte\n\tSize int")
    source = source.replace("Key    string", "Key    string\n\tSize int\n\tAttempt int")
    source = source.replace("HTTP                            []liveReverseRequest",
                            "HTTP []liveReverseRequest\n\tMissing []string")
    start = source.index("\n\tif !exists {")
    end = source.index("\n\ttr.current.HTTP", start)
    source = source[:start] + """
	if !exists {
		tr.missing++
		tr.current.Missing = append(tr.current.Missing, key)
		tr.current.HTTP = append(tr.current.HTTP, liveReverseRequest{Key: key})
		return nil, tmdb.ErrNotFound
	}
""" + source[end:]
    if synthetic:
        source = source.replace("if !exists {", """if !exists && strings.HasPrefix(req.URL.Path, "/3/search/") {
		body := []byte(`{"results":[]}`)
		entry, exists = liveReverseResponse{Status: 200, Body: body, Size: len(body)}, true
	}
	if !exists {""", 1)
    source = source.replace("Key: key, Status: entry.Status", "Key: key, Status: entry.Status, Size: entry.Size")
    source = source.replace("scan := bufio.NewScanner", "requestIndex := 0\n\t\tscan := bufio.NewScanner")
    source = source.replace('case "tmdb_request_attempt_failed":', """
			case "api_request_completed":
				if event["provider"] == "tmdb" && event["category"] != "posters" && requestIndex < len(obs.HTTP) {
					attempt, _ := event["attempt"].(float64)
					obs.HTTP[requestIndex].Attempt = int(attempt)
					requestIndex++
				}
			case "tmdb_request_attempt_failed":""")
    source = source.replace('"year_rejection", "grouped_tv_applied", "transliteration_detected":',
                            '"year_rejection", "recognition_candidate_selected", "recognition_policy_unresolved":')
    start = source.index("\n\tif tr.missing != 0")
    end = source.index("\n\tliveReverseWrite", start)
    return source[:start] + source[end:] + "\n"


def metrics(rows):
    counts = Counter()
    for row in rows:
        actual = f'{row["Type"]}:{row["ID"]}'
        if row["ID"]:
            label = "correct" if actual == row["Oracle"] else "wrong"
            counts[label + ("_review" if row["Review"] else "_auto")] += 1
        else:
            counts["unresolved"] += 1
        counts["ai_queue"] += row["AI"]
        counts["poster_cdn"] += row["Poster"]
        for req in row["HTTP"] or ():
            path = urlsplit(req["Key"])
            append = dict(parse_qsl(path.query)).get("append_to_response", "")
            parts = path.path.split("/")
            category = ("search" if parts[2] == "search" else "find" if parts[2] == "find" else
                        "details" if len(parts) == 4 else parts[-1])
            counts[category] += 1
            counts["physical"] += 1
            counts["logical"] += req["Attempt"] <= 1
            counts["retries"] += req["Attempt"] > 1
            counts["combined"] += bool(append)
            for resource in filter(None, append.split(",")):
                counts["appended_" + resource] += 1
            counts["body_bytes_known"] += req["Size"]
            counts["responses_with_unknown_size"] += req["Size"] == 0
    return dict(counts)


def unicode_overlay(baseline, current, work):
    """Only replace parser, Unicode comparison and related parser helpers on A."""
    base = baseline / "internal/tmdb"
    source = current / "internal/tmdb"
    search = (base / "search.go").read_text(encoding="utf-8")
    changed = (source / "search.go").read_text(encoding="utf-8")

    def block(text, start, end):
        a = text.index(start)
        return text[a:text.index(end, a)]

    for start, end in (("// matchScore", "// --- helpers ---"),
                       ("func trimTechnicalReleaseTail", "// cleanString")):
        search = search.replace(block(search, start, end), block(changed, start, end), 1)
    search = search.replace(block(search, "// normalizeForCompare", "// coalesce"), "", 1)
    search = search.replace('\n\t"unicode"', "").replace('\n\t"github.com/xrash/smetrics"\n', "", 1)
    replacement = work / "unicode-search.go"
    replacement.write_text(search, encoding="utf-8")
    return {str(base / "search.go"): str(replacement)} | {
        str(base / name): str(source / name) for name in ("parser.go", "title_similarity.go", "models.go")
    }


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--dataset", choices=("archive", "composite", "synthetic"), default="composite")
    parser.add_argument("--unicode-only", action="store_true")
    args = parser.parse_args()
    spec = importlib.util.spec_from_file_location("legacy_replay", REVERSE / "replay.py")
    legacy = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(legacy)
    work = Path(tempfile.mkdtemp(prefix="movielist-stage26-"))
    print(f"Replay outputs: {work}", flush=True)
    cases, responses, sources = fixtures(args.dataset)
    write(work / "cases.json", cases)
    write(work / "responses.json", responses)
    harness = work / "stage26_recorder.go"
    harness.write_text(recorder(args.dataset == "synthetic"), encoding="utf-8")
    baseline = work / "baseline"
    legacy.extract_revision(BASE, baseline)
    env = os.environ | {"MOVIELIST_REVERSE_AB_DIR": str(work), "GOFLAGS": "", "GOPROXY": "off",
                        "GOSUMDB": "off", "GOTOOLCHAIN": "local", "GOWORK": "off"}
    env.setdefault("GOCACHE", str(work / "go-cache"))
    results = []
    candidate = baseline if args.unicode_only else legacy.REPO
    for label, checkout in (("A", baseline), ("B", candidate)):
        overlay = work / f"{label}.json"
        replacements = {str(checkout / "stage26_recorder_test.go"): str(harness)}
        if args.unicode_only and label == "B":
            replacements.update(unicode_overlay(baseline, legacy.REPO, work))
        write(overlay, {"Replace": replacements})
        env["MOVIELIST_REVERSE_AB_LABEL"] = label
        subprocess.run(["go", "test", "-overlay", str(overlay), ".", "-run", "^TestReverseLiveABRecorder$",
                        "-count=1"], cwd=checkout, env=env, check=True)
        results.append(read(work / f"results-{label}.json"))
    paired = [(a, b) for a, b in zip(*results, strict=True) if not a["Missing"] and not b["Missing"]]
    missing = [{"path": a["Path"], "A": a["Missing"], "B": b["Missing"]}
               for a, b in zip(*results, strict=True) if a["Missing"] or b["Missing"]]
    changes = []
    fields = ("Type", "ID", "Review", "Reason", "AI")
    for a, b in paired:
        if a["Path"] != b["Path"] or a["Oracle"] != b["Oracle"]:
            raise ValueError("misaligned oracle")
        left, right = ({k: row[k] for k in fields} for row in (a, b))
        if left != right:
            changes.append({"path": a["Path"], "oracle": a["Oracle"], "A": left, "B": right})
    report = {"dataset": args.dataset, "unicode_only": args.unicode_only,
              "keys_by_source": sources, "cases": len(cases["Cases"]),
              "paired": len(paired), "A": metrics([a for a, _ in paired]),
              "B": metrics([b for _, b in paired]), "changes": changes, "missing": missing}
    write(work / "comparison.json", report)
    print(json.dumps({k: v for k, v in report.items() if k != "missing"}, ensure_ascii=True, indent=2))


if __name__ == "__main__":
    main()
