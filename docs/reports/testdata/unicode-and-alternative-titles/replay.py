"""Stage 2.4.2 offline replay on the H1 overlay and the automatic recorder."""

import argparse
from collections import Counter, defaultdict
from hashlib import sha256
import gzip
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
from urllib.parse import urlencode, urlsplit

HERE = Path(__file__).resolve().parent
H1 = HERE.parent / "tmdb-language-impact"
REVERSE = HERE.parent / "reverse-transliteration-live-ab"
REPO = HERE.parents[3]
sys.path.insert(0, str(H1))
import analyze as h1


def read(path):
    return json.loads(path.read_text(encoding="utf-8"))


def write(path, value):
    path.write_text(json.dumps(value, ensure_ascii=False, indent=2) + "\n", encoding="utf-8", newline="\n")


def substitute(source, old, new, count=1):
    if source.count(old) != count:
        raise ValueError(f"Overlay anchor changed: {old}")
    return source.replace(old, new)


def fixture(body, status=200):
    return {"Status": status, "Body": body}


def synthetic(trial):
    group = {"Group": "synthetic:" + trial["id"], "Source": "synthetic",
             "Locale": "en-US", "Type": trial["type"], "Query": trial["query"],
             "Year": trial["year"], "TargetYear": trial["year"], "Exact": trial.get("exact", False),
             "Oracle": f'{trial["type"]}:{trial["oracle"]}', "Responses": {}}
    page = []
    tv = trial["type"] == "tv"
    title, original, date, summary = (("name", "original_name", "first_air_date", "name") if tv else
                                      ("title", "original_title", "release_date", "title"))
    for item in trial["candidates"]:
        identity, candidate_title = item["id"], item["title"]
        endpoint = f'/3/{group["Type"]}/{identity}'
        candidate_year = item.get("year", trial["year"] or 2024)
        result = {"id": identity, title: candidate_title, original: item.get("original", candidate_title),
                  date: f"{candidate_year}-01-01", "original_language": item.get("original_language", "en")}
        page.append(result)
        group["Responses"][endpoint + "?append_to_response=credits&language=uk-UA"] = fixture(
            dict(result, **{title: "Умовний твір", "overview": "Це вигаданий опис українською мовою для перевірки контрольного сценарію."}))
        if "aliases" in item:
            group["Responses"][endpoint + "/alternative_titles"] = fixture(
                {"id": identity, ("results" if tv else "titles"): [{"title": alias} for alias in item["aliases"]]})
        if "status" in item:
            group["Responses"][endpoint + "/alternative_titles"] = fixture({"success": False}, item["status"])
        if "translations" in item:
            group["Responses"][endpoint + "/translations"] = fixture(
                {"id": identity, "translations": [{"data": {summary: name}} for name in item["translations"]]})
    group["Body"] = {"page": 1, "total_pages": 1, "total_results": len(page), "results": page}
    return group


def add_recorded(pairs, trials, groups, source, archive):
    for group in groups:
        oracle = group["oracle"] or ""
        for locale, body in group["pages"].items():
            endpoint = f'/3/search/{group["type"]}'
            params = dict(group.get("params", {"query": group["query"]}), language=locale)
            key = endpoint + "?" + urlencode(sorted(params.items()))
            for row in body["results"]:
                identity = f'{group["type"]}:{row["id"]}'
                expected = identity == oracle if oracle else None
                titles = {"display": row.get("title", row.get("name", "")),
                          "original": row.get("original_title", row.get("original_name", ""))}
                # Only aliases from the same cassette, never the live H1 pages.
                alias = archive.get(f'/3/{group["type"]}/{row["id"]}/alternative_titles', {})
                if alias.get("Status") == 200:
                    for i, entry in enumerate(alias["Body"].get("results" if group["type"] == "tv" else "titles", [])):
                        titles[f"alias:{i}"] = entry["title"]
                for field, title in titles.items():
                    if title:
                        pairs.append(dict(Kind=source, Label=f'{group["group"]}/{locale}/{identity}/{field}',
                                          Left=group["query"], Right=title, Expected=expected))
            trials.append(dict(Group=group["group"], Source=source, Locale=locale, Oracle=oracle,
                               Type=group["type"], Query=group["query"], Year=group["year"] or 0,
                               SearchKey=key, TargetYear=group["year"] or 0, Body=body))


def prepare():
    manifest, journal = h1.load()
    live = h1.live_groups(manifest, journal)
    primary = [group for group in live if group["kind"] == "primary"]
    recorded = read(H1 / "results.json")
    budget = h1.budget(manifest, journal)
    classes = Counter(h1.compare(group, manifest["locales"]) for group in primary)
    metrics = h1.metrics(primary, manifest["locales"])
    assert len(primary) == 50 and all(group["complete"] for group in live) and len(live) == 56
    assert classes == recorded["live_classes"] and metrics == recorded["live_metrics"]
    assert budget == read(H1 / "budget.json") == recorded["budget"]
    assert all(set(h1.ids(group, group["pages"]["uk-UA"])) == set(h1.ids(group, group["pages"]["ru-RU"]))
               for group in primary)
    h1_summary = dict(classes=classes, metrics=metrics, budget=budget,
                      attempt_status=Counter(row["status"] for row in journal["attempts"]),
                      successful=sum(h1.successful(row) for row in journal["attempts"]),
                      primary=50, repeat=6, source_sha256={name: sha256((H1 / name).read_bytes()).hexdigest()
                      for name in ("manifest.json", "attempts.json", "budget.json", "results.json")})
    controls = read(HERE / "fixtures.json")
    pairs = [dict(Kind="synthetic", Label=label, Left=a, Right=b, Expected=expected)
             for label, a, b, expected in controls["pairs"]]
    trials = [synthetic(row) for row in controls["trials"]]
    add_recorded(pairs, trials, primary, "h1", {})
    archives, provenance = {}, {}
    for source, path in h1.STAGES.items():
        groups, archives[source], provenance[source] = h1.archive_groups(manifest, path, source)
        if source == "historical":
            # Case 24's independently assigned oracle applies to the exact
            # year/route/query recorded for that file in the automatic trace.
            cases = read(REVERSE / "cases.json")["Cases"]
            assert cases[23]["Path"] == "Chernaya babochka 2017 HDRip.avi"
            for group in groups:
                if (group["type"], group["query"], group["year"]) == ("movie", "Черная бабочка", 2017):
                    group["oracle"] = cases[23]["Oracle"]
        add_recorded(pairs, trials, groups, source, archives[source])
    return dict(Trials=trials, Pairs=pairs, Archives=archives), h1_summary, provenance


def overlays(work, metric, policy):
    search = (REPO / "internal/tmdb/search.go").read_text(encoding="utf-8")
    if metric == "rune":
        search = substitute(search, '\n\t"github.com/xrash/smetrics"\n', "\n")
        search = substitute(search, "smetrics.JaroWinkler(", "stage242RuneJW(", 2)
    if policy == "B":
        search = substitute(search, "if !exact && index < 3 {", "if false && !exact && index < 3 {")
        search = substitute(search, "alts, err := c.getAlternativeTitles(ctx, res.ID, mediaType)",
                            "var alts []string\n\t\tvar err error // alias lookup disabled; exact translations stay eligible")
    if policy == "C":
        search = substitute(search, "if titleScore < 100 && index < 3 {",
                            "if titleScore == 0 && index < 3 {")
    search_path = work / f"search-{metric}-{policy}.go"
    search_path.write_text(search, encoding="utf-8")
    return {str(REPO / "internal/tmdb/search.go"): str(search_path),
            str(REPO / "internal/tmdb/stage242_rune.go"): str(HERE / "rune.go.txt")}


def go_test(work, label, overlays, package, pattern, env):
    overlay = work / f"overlay-{label}.json"
    write(overlay, {"Replace": overlays})
    subprocess.run(["go", "test", "-overlay", str(overlay), package, "-run", pattern, "-count=1"],
                   cwd=REPO, env=env, check=True)


def automatic_recorder(work):
    source = (REVERSE / "live_reverse_ab_test.go.txt").read_text(encoding="utf-8")
    source = substitute(source, "HTTP                            []liveReverseRequest",
                         "HTTP                            []liveReverseRequest\n\tMissing                        []string")
    source = substitute(source, "tr.missing++", "tr.missing++\n\t\t\ttr.current.Missing = append(tr.current.Missing, key)")
    source = substitute(source, 't.Fatalf("%d requests missing from the shared fixture", tr.missing)',
                         't.Logf("%d requests missing from the shared fixture", tr.missing)')
    source = substitute(source, 'if os.Getenv("MOVIELIST_REVERSE_AB_MODE") == "record" {',
                         'if false { // this overlay is replay-only')
    overlay = work / "automatic_test.go"
    overlay.write_text(source, encoding="utf-8")
    (work / "cases.json").write_bytes((REVERSE / "cases.json").read_bytes())
    (work / "responses.json").write_bytes(gzip.decompress((REVERSE / "responses.json.gz").read_bytes()))
    return {str(REPO / "live_reverse_ab_test.go"): str(overlay)}


def pair_results(byte, rune):
    results = []
    for a, b in zip(byte, rune, strict=True):
        assert a["Label"] == b["Label"] and a["NormalizedLeft"] == b["NormalizedLeft"] and a["NormalizedRight"] == b["NormalizedRight"]
        a["RuneJW"], a["RuneReverseJW"] = b["JW"], b["ReverseJW"]
        a["RuneTitleScore"], a["RuneFuzzyScore"] = b["TitleScore"], b["FuzzyScore"]
        a["Delta"] = b["JW"] - a["JW"]
        a["Crossings"] = {str(threshold): [a["JW"] > threshold, b["JW"] > threshold]
                          for threshold in (0.85, 0.90, 0.95) if (a["JW"] > threshold) != (b["JW"] > threshold)}
        a["InclusiveCrossings"] = {str(threshold): [a["JW"] >= threshold, b["JW"] >= threshold]
                                   for threshold in (0.72, 0.85, 0.99) if (a["JW"] >= threshold) != (b["JW"] >= threshold)}
        results.append(a)
    return results


def category(identity, expected, review):
    if not identity:
        return "unresolved"
    if not expected:
        return "unknown_oracle"
    return ("correct" if identity == expected else "wrong") + ("_review" if review else "_automatic")


def request_category(key):
    path = urlsplit(key).path
    if "/search/" in path:
        return "search"
    if path.endswith("/alternative_titles"):
        return "alternative_titles"
    if path.endswith("/translations"):
        return "translations"
    if len(path.split("/")) == 4 and path.split("/")[2] in ("movie", "tv"):
        return "details"
    return "other"


def compare(results, modes, automatic=False):
    summary = {mode: {"decisions": Counter(), "http": Counter(), "ai_queue": 0}
               for mode in modes}
    changes = {}
    rank_changes = {}
    common_rank = 0
    common = 0
    for rows in zip(*(results[mode] for mode in modes), strict=True):
        if automatic:
            keys = {row["Path"] for row in rows}
            if any(row.get("Missing") for row in rows):
                continue
        else:
            keys = {(row["Group"], row["Locale"]) for row in rows}
            assert len(keys) == 1
            if all(row["RankComplete"] for row in rows):
                common_rank += 1
                ranking = [(row["Winner"], row["WinnerScore"]) for row in rows]
                if len(set(ranking)) > 1:
                    rank_changes[str(next(iter(keys)))] = dict(zip(modes, ranking))
            if any(not row["AttemptCovered"] for row in rows):
                continue
        assert len(keys) == 1
        common += 1
        states = []
        for mode, row in zip(modes, rows, strict=True):
            counts = summary[mode]
            if automatic:
                identity = f'{row["Type"]}:{row["ID"]}' if row["ID"] else ""
                review = row["Review"]
                requests = [request["Key"] for request in row["HTTP"] or []]
                counts["ai_queue"] += row["AI"]
            else:
                identity, review = row["Decision"], row["NeedsReview"]
                requests = row["AttemptRequests"] or []
            status = category(identity, row["Oracle"], review)
            if not automatic and row["AttemptError"] and not identity:
                status = "error_no_identity"
            counts["decisions"][status] += 1
            counts["http"].update(map(request_category, requests))
            states.append([identity, review, status])
        if len({tuple(state) for state in states}) > 1:
            changes[str(next(iter(keys)))] = dict(zip(modes, states))
    if not automatic:
        for counts in summary.values():
            counts["ai_queue"] = None  # only the coordinator can decide
    for counts in summary.values():
        counts["logical_http"] = sum(counts["http"].values())
    return dict(common=common, variants=summary, changes=changes,
                common_rank=common_rank if not automatic else None, rank_changes=rank_changes)


def classify(rows):
    categories = []
    for a in rows:
        for lookup in a["Lookups"] or []:
            if request_category(lookup["Requests"][0]) != "alternative_titles":
                continue
            alias_key = lookup["Requests"][0]
            if alias_key in (lookup["Missing"] or []):
                label = 7
            elif len(lookup["Requests"]) == 1 and lookup["Error"]:
                label = 6
            elif lookup["Final"] <= lookup["Direct"] or lookup["Requests"][-1].endswith("/translations"):
                label = 4
            elif not a["Oracle"]:
                label = None
            else:
                candidate = lookup["Requests"][0].split("/")[2] + ":" + str(lookup["ID"])
                if candidate != a["Oracle"]:
                    label = 5
                elif lookup["Direct"] == 0:
                    label = 1
                else:
                    b = lookup["WithoutAlias"]
                    if a["AttemptCovered"] and b["AttemptCovered"]:
                        left = (a["Decision"], a["NeedsReview"])
                        right = (b["Decision"], b["NeedsReview"])
                        label = 2 if left != right else 3
                    elif a["RankComplete"] and b["RankComplete"]:
                        left, right = a["Winner"], b["Winner"]
                        label = 2 if left != right else 7
                    else:
                        label = 7
            categories.append(dict(Group=a["Group"], Locale=a["Locale"], Source=a["Source"],
                                   Mode=a["Mode"], category=label, **lookup))
    return categories


def missing_requests(typed, automatic):
    inventory = defaultdict(set)
    for variant, rows in typed.items():
        for row in rows:
            keys = set(row["AttemptMissing"] or []) | set(row["RankingMissing"] or [])
            for lookup in row["Lookups"] or []:
                keys.update(lookup["Missing"] or [])
                if without := lookup.get("WithoutAlias"):
                    keys.update(without["AttemptMissing"] or [])
                    keys.update(without["RankingMissing"] or [])
            for key in keys:
                inventory[row["Source"], key].add(f'{variant}/{row["Group"]}/{row["Locale"]}')
    for variant, rows in automatic.items():
        for i, row in enumerate(rows, 1):
            for key in row["Missing"] or []:
                inventory["automatic", key].add(f"{variant}/file:{i:02}")
    return [{"source": source, "GET": key, "cases": sorted(cases)}
            for (source, key), cases in sorted(inventory.items())]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--output", type=Path, default=HERE / "results.json")
    args = parser.parse_args()
    inputs, h1_summary, provenance = prepare()
    with tempfile.TemporaryDirectory(prefix="movielist-stage242-") as name:
        work = Path(name)
        input_path = work / "input.json"
        write(input_path, inputs)
        env = dict(os.environ, GOPROXY="off", GOSUMDB="off", GOTOOLCHAIN="local", GOWORK="off", GOFLAGS="",
                   STAGE242_INPUT=str(input_path), MOVIELIST_REVERSE_AB_DIR=str(work),
                   MOVIELIST_REVERSE_AB_MODE="replay", MOVIELIST_REVERSE_AB_VOLUME="0")
        env.setdefault("GOCACHE", str(Path(tempfile.gettempdir()) / "movielist-stage241-go-cache"))
        typed, automatic, pairs = {}, {}, {}
        recorder = automatic_recorder(work)
        # H3 first, then H2 under byte and subsequently under rune.
        for metric, policy in (("byte", "A"), ("rune", "A"), ("byte", "B"), ("byte", "C"), ("rune", "B"), ("rune", "C")):
            variant = f"{metric}-{policy}"
            patch = overlays(work, metric, policy)
            print(variant, flush=True)
            output = work / f"typed-{variant}.json"
            go_test(work, variant, dict(patch, **{
                str(REPO / "internal/tmdb/stage242_research_test.go"): str(HERE / "research_test.go.txt"),
                str(REPO / "internal/tmdb/stage241_scoring_test.go"): str(H1 / "scoring_test.go.txt"),
            }), "./internal/tmdb", "^TestStage242Research$", dict(env, STAGE242_OUTPUT=str(output)))
            data = read(output)
            typed[variant] = data["Trials"]
            if policy == "A":
                pairs[metric] = data["Pairs"]
            go_test(work, variant + "-scan", dict(patch, **recorder), ".", "^TestReverseLiveABRecorder$",
                    dict(env, MOVIELIST_REVERSE_AB_LABEL=variant))
            automatic[variant] = read(work / f"results-{variant}.json")
            for row in automatic[variant]:
                del row["Events"]
                row["Path"] = Path(row["Path"]).as_posix()
        assert len(automatic["byte-A"]) == 26 and all(not row["Missing"] for row in automatic["byte-A"])
        assert sum(len(row["HTTP"] or []) for row in automatic["byte-A"]) == 191
    results = dict(h1=h1_summary, provenance=provenance, pairs=pair_results(pairs["byte"], pairs["rune"]),
                   typed=typed, automatic=automatic, comparisons={}, alias_contribution={},
                   missing=missing_requests(typed, automatic))
    for hypothesis, modes in {"H3": ["byte-A", "rune-A"], "H2_byte": ["byte-A", "byte-B", "byte-C"],
                              "H2_rune": ["rune-A", "rune-B", "rune-C"]}.items():
        results["comparisons"][hypothesis] = {"automatic": compare(automatic, modes, True)}
        for source in ("h1", "historical", "stage21", "synthetic"):
            selected = {mode: [row for row in typed[mode] if row["Source"] == source] for mode in modes}
            results["comparisons"][hypothesis][source] = compare(selected, modes)
    for metric in ("byte", "rune"):
        results["alias_contribution"][metric] = classify(typed[f"{metric}-A"])
    write(args.output, results)


if __name__ == "__main__":
    main()
