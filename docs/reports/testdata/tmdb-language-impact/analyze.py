"""Compare saved search pages and run production scoring through an offline Go overlay."""

import base64
from collections import Counter, defaultdict
from datetime import datetime
import gzip
from hashlib import sha256
from itertools import combinations
import json
import os
from pathlib import Path
import subprocess
import tempfile
from urllib.parse import parse_qsl, urlsplit

from collect import HERE, budget, is_search_page, load, normalized_key, successful, write


REPO = HERE.parents[3]
ARCHIVE = HERE.parent / "reverse-transliteration-live-ab"
STAGES = {"historical": ARCHIVE / "responses.json.gz",
          "stage21": HERE.parent / "manual-candidate-recovery" / "stage21-responses.json.gz"}
TOP = (1, 3, 5, 10)
CLASSES = ("all_empty", "same_ids_and_order", "same_set_different_order", "different_sets")


def oracle_for_archive(manifest, media_type, query, year):
    if (media_type, query, year) == ("movie", "40 свиданий, 40 ночей", 2026):
        return "movie:1431804"  # Case 23 in the archived identity oracle.
    matches = [case["oracle"] for case in manifest["cases"]
               if (case["type"], case["query"]) == (media_type, query)]
    return matches[0] if matches and matches[0] and len(set(matches)) == 1 else None


def archive_groups(manifest, path, source):
    with gzip.open(path, "rt", encoding="utf-8") as stream:
        entries = json.load(stream)
    groups = {}
    decoded = {}
    for key, entry in sorted(entries.items()):
        try:
            body = json.loads(base64.b64decode(entry["Body"]))
        except (ValueError, TypeError):
            continue
        decoded[key] = {"Status": entry["Status"], "Body": body}
        url = urlsplit(key)
        if url.path not in ("/3/search/movie", "/3/search/tv"):
            continue
        params = dict(parse_qsl(url.query))
        locale = params.pop("language", None)
        page = int(params.get("page", 1))
        if (locale not in manifest["locales"] or entry["Status"] != 200
                or not is_search_page(body, page)):
            continue
        group_key = (url.path, tuple(sorted(params.items())))
        if group_key not in groups:
            query, media_type = params["query"], url.path.rsplit("/", 1)[-1]
            year = int(params.get("year", params.get("first_air_date_year", 0)))
            groups[group_key] = dict(group=f"{source}:{len(groups) + 1:03}", source=source,
                                     query=query, type=media_type, year=year, params=params,
                                     oracle=oracle_for_archive(manifest, media_type, query, year),
                                     pages={})
        groups[group_key]["pages"][locale] = body
    provenance = {"sha256": sha256(path.read_bytes()).hexdigest(), "recorded_keys": len(entries),
                  "decoded_keys": len(decoded), "per_request_times_available": False}
    return list(groups.values()), decoded, provenance


def live_groups(manifest, journal):
    cases = {case["case"]: case for case in manifest["cases"]}
    batches = defaultdict(list)
    used = budget(manifest, journal)
    assert all(0 <= lane["used"] <= lane["limit"] for lane in used.values())
    for number, row in enumerate(journal["attempts"], 1):
        assert row["attempt"] == number
        assert row["locale"] in manifest["locales"]
        assert row["key"] == normalized_key(manifest, cases[row["case"]], row["locale"])
        batches[row["case"], row["kind"]].append(row)
    groups = []
    for case in cases.values():
        for kind in ("primary", "repeat") if case["repeat"] else ("primary",):
            rows = batches[case["case"], kind]
            generations = defaultdict(list)
            for row in rows:
                generations[row["generation"]].append(row)
            eligible = []
            for generation, entries in sorted(generations.items()):
                successes = [row for row in entries if successful(row)]
                pages = {row["locale"]: row["response"] for row in successes}
                elapsed = ((datetime.fromisoformat(successes[-1]["finished"])
                            - datetime.fromisoformat(successes[0]["started"])).total_seconds()
                           if successes else None)
                coherent = elapsed is not None and 0 <= elapsed <= manifest["max_triplet_seconds"]
                eligible.append((len(pages) == 3 and coherent, generation, pages, elapsed))
            complete, generation, pages, elapsed = max(eligible, default=(False, None, {}, None))
            groups.append(dict(case, group=f'{kind}:{case["case"]:02}', source="live", kind=kind,
                               pages=pages, generation=generation, elapsed_seconds=elapsed,
                               attempts=[row["attempt"] for row in rows], complete=complete))
    return groups


def ids(group, page):
    return [f'{group["type"]}:{row["id"]}' for row in page["results"]]


def pair(group, left, right):
    a, b = [group["pages"][locale] for locale in (left, right)]
    ordered_a, ordered_b = ids(group, a), ids(group, b)
    set_a, set_b = set(ordered_a), set(ordered_b)
    positions = {identity: [ordered_a.index(identity) + 1, ordered_b.index(identity) + 1]
                 for identity in sorted(set_a & set_b)}
    by_id_a = dict(zip(ordered_a, a["results"], strict=True))
    by_id_b = dict(zip(ordered_b, b["results"], strict=True))
    changes, equal_fields = {}, Counter()
    for identity in positions:
        first, second = by_id_a[identity], by_id_b[identity]
        for field in sorted(first.keys() | second.keys()):
            if field in first and field in second and first[field] == second[field]:
                equal_fields[field] += 1
            else:
                changes.setdefault(identity, {})[field] = [
                    {"value": row[field]} if field in row else {"missing": True}
                    for row in (first, second)]
    return dict(locales=[left, right], same_order=ordered_a == ordered_b,
                jaccard=len(positions) / len(set_a | set_b) if set_a | set_b else 1,
                common_positions=positions, only_left=sorted(set_a - set_b),
                only_right=sorted(set_b - set_a),
                top_sets_equal={k: set(ordered_a[:k]) == set(ordered_b[:k]) for k in TOP},
                changed_fields=changes, equal_fields=dict(equal_fields))


def compare(group, locales):
    orders = [ids(group, group["pages"][locale]) for locale in locales]
    sets = list(map(set, orders))
    if not any(orders):
        return CLASSES[0]
    if orders[0] == orders[1] == orders[2]:
        return CLASSES[1]
    return CLASSES[2] if sets[0] == sets[1] == sets[2] else CLASSES[3]


def ratio(count, total):
    return {"count": count, "n": total, "rate": count / total if total else None}


def metrics(groups, locales):
    known = [group for group in groups if group["oracle"]]
    ranks = {locale: [] for locale in locales}
    orders = {locale: [ids(group, group["pages"][locale]) for group in known] for locale in locales}
    for locale, rows in orders.items():
        ranks[locale] = [order.index(group["oracle"]) + 1 if group["oracle"] in order else None
                         for group, order in zip(known, rows, strict=True)]
    singles = {locale: {
        **{f"recall_at_{k}": ratio(sum(rank is not None and rank <= k for rank in values), len(known))
           for k in TOP},
        "recall_page": ratio(sum(rank is not None for rank in values), len(known)),
        "empty_known": ratio(sum(not row for row in orders[locale]), len(known)),
        "empty_all": ratio(sum(not group["pages"][locale]["results"] for group in groups), len(groups)),
        "nonempty_without_oracle": ratio(sum(bool(row) and rank is None
                                            for row, rank in zip(orders[locale], values, strict=True)), len(known)),
    } for locale, values in ranks.items()}
    unions, marginal = {}, {}
    for size in range(1, 4):
        for selected in combinations(locales, size):
            unions[" + ".join(selected)] = {
                "recall_page": ratio(sum(any(ranks[locale][i] is not None for locale in selected)
                                         for i in range(len(known))), len(known)),
                "http_per_case": size,
            }
            for extra in (locale for locale in locales if locale not in selected):
                counts = Counter()
                for group in groups:
                    before = set().union(*(ids(group, group["pages"][locale]) for locale in selected))
                    added = set(ids(group, group["pages"][extra])) - before
                    if group["oracle"]:
                        counts["correct"] += group["oracle"] in added
                        counts["other_known"] += len(added - {group["oracle"]})
                    else:
                        counts["added_unknown_relevance"] += len(added)
                marginal[" + ".join(selected) + " -> " + extra] = dict(
                    new_correct=counts["correct"], other_candidates=counts["other_known"],
                    unknown_relevance=counts["added_unknown_relevance"],
                    additional_http=len(groups), known_oracle_n=len(known))
    return dict(n=len(groups), known_oracle_n=len(known), by_locale=singles, unions=unions,
                marginal=marginal)


def describe(group, locales):
    row = {key: value for key, value in group.items() if key != "pages"}
    row["complete"] = group.get("complete", len(group["pages"]) == 3)
    row["class"] = compare(group, locales) if row["complete"] else None
    row["pages"] = {}
    for locale, page in group["pages"].items():
        order = ids(group, page)
        row["pages"][locale] = dict(count=len(order), total_results=page["total_results"], ids=order,
                                    top={k: order[:k] for k in TOP},
                                    oracle_rank=order.index(group["oracle"]) + 1
                                    if group["oracle"] in order else None)
    row["pairs"] = [pair(group, a, b) for a, b in combinations(locales, 2)
                    if a in group["pages"] and b in group["pages"]]
    if row["complete"]:
        sets = [set(page["ids"]) for page in row["pages"].values()]
        row["common_all"] = sorted(set.intersection(*sets))
        row["unique_to_locale"] = {locale: sorted(set(row["pages"][locale]["ids"])
                                                  - set().union(*(sets[j] for j in range(3) if j != i)))
                                   for i, locale in enumerate(row["pages"])}
    return row


def replay(groups, archive):
    trials = [dict(Group=group["group"], Source=group["source"], Locale=locale,
                   Query=group["query"], Type=group["type"], Year=group["year"] or 0, Body=body)
              for group in groups for locale, body in group["pages"].items()]
    with tempfile.TemporaryDirectory(prefix="movielist-stage241-") as directory:
        work = Path(directory)
        source, output, overlay = (work / name for name in ("input.json", "output.json", "overlay.json"))
        write(source, {"Trials": trials, "Archive": archive})
        write(overlay, {"Replace": {str(REPO / "internal/tmdb/stage241_locale_test.go"):
                                    str(HERE / "scoring_test.go.txt")}})
        env = dict(os.environ, MOVIELIST_STAGE241_INPUT=str(source), MOVIELIST_STAGE241_OUTPUT=str(output),
                   GOPROXY="off", GOSUMDB="off", GOTOOLCHAIN="local", GOFLAGS="", GOWORK="off")
        env.setdefault("GOCACHE", str(Path(tempfile.gettempdir()) / "movielist-stage241-go-cache"))
        subprocess.run(["go", "test", "-overlay", str(overlay), "./internal/tmdb",
                        "-run", "^TestStage241LocaleReplay$", "-count=1"], cwd=REPO, env=env, check=True)
        return json.loads(output.read_text(encoding="utf-8"))


def scoring_deltas(rows):
    by_group = defaultdict(list)
    for row in rows:
        by_group[row["Group"]].append(row)
    comparisons = []
    for group, entries in by_group.items():
        for left, right in combinations(entries, 2):
            left_titles = {row["ID"]: row for row in left["Titles"]}
            right_titles = {row["ID"]: row for row in right["Titles"]}
            changes = {identity: [left_titles[identity], right_titles[identity]]
                       for identity in sorted(left_titles.keys() & right_titles.keys())
                       if left_titles[identity] != right_titles[identity]}
            comparisons.append(dict(group=group, locales=[left["Locale"], right["Locale"]],
                                    title_changes=changes,
                                    **{field: [left[field], right[field]] if left[guard] and right[guard]
                                       else None for field, guard in (
                                           ("Winner", "RankComplete"), ("WinnerScore", "RankComplete"),
                                           ("ThresholdPassed", "RankComplete"),
                                           ("Decision", "AttemptComplete"), ("NeedsReview", "AttemptComplete"),
                                           ("ReviewReason", "AttemptComplete"))}))
    return comparisons


def main():
    manifest, journal = load()
    locales = manifest["locales"]
    live = live_groups(manifest, journal)
    primary = [group for group in live if group["kind"] == "primary"]
    complete = [group for group in primary if group["complete"]]
    planned_strata = {field: sorted({str(group[field]) for group in primary})
                      for field in ("language", "alphabet", "type", "source")}
    strata = {field: {value: metrics([group for group in complete if str(group[field]) == value], locales)
                      for value in values} for field, values in planned_strata.items()}
    strata["year"] = {label: metrics([group for group in complete if bool(group["year"]) == present], locales)
                      for label, present in (("with_year", True), ("no_year", False))}
    historical, archived, provenance = [], {}, {}
    for source, path in STAGES.items():
        groups, entries, provenance[source] = archive_groups(manifest, path, source)
        historical += groups
        if source == "historical":
            archived = entries
    rows = replay(live + historical, archived)
    historical_complete = [group for group in historical if len(group["pages"]) == 3]
    repeats = []
    for repeat in (group for group in live if group["kind"] == "repeat" and group["complete"]):
        original = next(group for group in primary if group["case"] == repeat["case"])
        if original["complete"]:
            for locale in locales:
                group = dict(repeat, pages={"primary": original["pages"][locale],
                                            "repeat": repeat["pages"][locale]})
                repeats.append(dict(case=repeat["case"], locale=locale, comparison=pair(group, "primary", "repeat")))
    result = dict(
        baseline=manifest["baseline"], manifest_sha256=journal["manifest_sha256"],
        budget=budget(manifest, journal), stop=journal["stop"], planned_primary=len(primary),
        complete_primary=len(complete), live_classes={name: sum(compare(group, locales) == name
                       for group in complete) for name in CLASSES},
        live_metrics=metrics(complete, locales), live_strata=strata, repeat_comparisons=repeats,
        live=[describe(group, locales) for group in live], archive_provenance=provenance,
        historical=[describe(group, locales) for group in historical],
        historical_locale_count=dict(Counter(len(group["pages"]) for group in historical)),
        historical_triplet_metrics=metrics(historical_complete, locales),
        scoring=rows, scoring_comparisons=scoring_deltas(rows),
    )
    write(HERE / "results.json", result)
    print(f'{len(complete)}/{len(primary)} live triplets, {len(historical)} historical groups, '
          f'{len(rows)} offline scoring trials')


if __name__ == "__main__":
    main()
