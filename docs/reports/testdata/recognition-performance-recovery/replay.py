"""Stage 2.6.1 A/B. Run with --dataset composite or --dataset synthetic."""
import importlib.util
from pathlib import Path
from urllib.parse import urlencode

SOURCE = Path(__file__).resolve().parents[1] / "recognition-algorithm-implementation" / "replay.py"
spec = importlib.util.spec_from_file_location("stage26", SOURCE)
replay = importlib.util.module_from_spec(spec)
spec.loader.exec_module(replay)
replay.BASE = "b48ae6e4ad4abd5f9b760c2956c4cc48c872f975"
original_fixtures = replay.synthetic_fixtures


def synthetic_fixtures():
    import base64
    import json

    cases, responses, _ = original_fixtures()

    def add(path, params, body):
        key = path + "?" + urlencode(sorted(params.items()))
        raw = json.dumps(body, ensure_ascii=False, separators=(",", ":")).encode()
        responses[key] = {"Status": 200, "Body": base64.b64encode(raw).decode(), "Size": len(raw)}

    def search(kind, title, rows, year=0, locale="en-US"):
        params = {"query": title, "language": locale}
        if year:
            params["year"] = year
        add(f"/3/search/{kind}", params, {"results": rows})

    # Factual vote_count values come from the recorded scan log for the verified
    # leader and competitor; unverified competitors keep the field absent rather
    # than being substituted with zero.
    factual_votes = {524251: 1761, 583584: 17, 1377237: 917, 1477049: 2,
                     636706: 1150, 1323140: 0, 241848: 2263, 314305: 6}

    def movie(id_, title, year, runtime):
        root = {"id": id_, "title": title, "original_title": title, "runtime": runtime,
                "release_date": f"{year}-01-01" if year else "", "overview": "Оповідь про мандрівку.",
                "alternative_titles": {"titles": []}, "translations": {"translations": []},
                "credits": {"cast": []}}
        if id_ in factual_votes:
            root["vote_count"] = factual_votes[id_]
        return root

    def tv(id_, title, year, translated=None):
        return {"id": id_, "name": translated or title, "original_name": title,
                "first_air_date": f"{year}-01-01", "overview": "Оповідь про мандрівку.",
                "alternative_titles": {"results": []}, "translations": {"translations": []},
                "credits": {"cast": []}}

    def details(kind, root):
        for resources in ("credits", "alternative_titles,translations", ""):
            params = {"language": "uk-UA"}
            if resources:
                params["append_to_response"] = resources
            body = {k: v for k, v in root.items()
                    if k not in {"credits", "alternative_titles", "translations"} or k in resources.split(",")}
            add(f'/3/{kind}/{root["id"]}', params, body)
        for locale in ("ru-RU", "en-US"):
            add(f'/3/{kind}/{root["id"]}', {"language": locale}, body)
        add(f'/3/{kind}/{root["id"]}/credits', {"language": "uk-UA"},
            {"id": root["id"], "cast": []})

    def case(path, oracle):
        cases["Cases"].append({"Group": "stage261-synthetic", "Path": path, "Oracle": oracle})

    # Search dates and rows below are controlled fixtures, including where
    # the log supplies typed IDs/runtimes. It does not record Search bodies.
    movie_cases = [
        ("I See You", 2019, 524251, [(524251, 2019, 96), (583584, 2019, 78), (849284, 2019, 9), (881118, 2019, 7)]),
        ("Relay", 2024, 1088166, [(1088166, 2025, 112), (1575009, 2025, 15), (582366, 0, 20), (360263, 2014, 76)]),
        ("Spaceman", 2024, 636706, [(636706, 2024, 108), (1323140, 2024, 0), (1606486, 0, 12), (375082, 2016, 91)]),
        ("Oculus", 2013, 157547, [(385938, 2013, 14), (157547, 2014, 105), (1313748, 2024, 112), (1205342, 2023, 30)]),
        ("The Guest", 2014, 241848, [(241848, 2014, 101), (314305, 2014, 82), (376978, 2015, 11), (942908, 2022, 20)]),
        ("The Shack", 2016, 345938, [(345938, 2017, 132), (744542, 2019, 13), (1051802, 0, 15), (1053106, 2006, 80)]),
        ("Runner", 2026, 1377237, [(1377237, 2026, 98), (1477049, 2026, 96), (1712475, 2026, 9), (1760216, 2026, 45)]),
        ("mother!", 2017, 381283, [(381283, 2017, 121), (466874, 2017, 18), (438463, 2018, 97), (377250, 0, 80)]),
    ]
    # Replace the shorter Oculus control with the cap-starvation scenario.
    cases["Cases"] = [c for c in cases["Cases"] if "Oculus" not in c["Path"]]
    for title, year, oracle, rows in movie_cases:
        roots = [movie(id_, title, release, runtime) for id_, release, runtime in rows]
        query = title.rstrip("!")
        filtered = [root for root in roots if root["release_date"].startswith(str(year))]
        if title in ("Oculus", "mother!"):
            # The production logs show a returned exact contender skipped
            # on the filtered page and later verified with an adjacent year.
            filtered = [root for root in roots if root["id"] != rows[-1][0]][:2 if title == "Oculus" else 3]
        search("movie", query, filtered, year)
        search("movie", query, roots)
        for root in roots:
            details("movie", root)
        case(f"{query}.{year}.BDRip.mkv", f"movie:{oracle}")

    bird = movie(405774, "Bird Box", 2018, 124)
    bird["title"] = "Птичий короб"
    search("movie", "Птичий короб", [bird], 2018, "uk-UA")
    search("movie", "Bird Box", [bird], 2018)
    search("movie", "Птичий короб Bird Box", [bird], 2018)
    search("movie", "Птичий короб Bird Box", [bird])
    details("movie", bird)
    case("Птичий.короб.-.Bird.Box.2018.BDRip.mkv", "movie:405774")

    jackie = tv(284558, "Kill Jackie", 2026, "Убить Джеки")
    search("tv", "Kill Jackie", [jackie])
    search("tv", "Убить Джеки", [jackie], locale="uk-UA")
    details("tv", jackie)
    case("Убить Джеки/Kill.Jackie.S01.E02.RG.Anonymous.mkv", "tv:284558")

    for title, id_, year in [("Landman", 157741, 2024), ("Coven Academy", 298505, 2026),
                             ("Popoz", 62237, 2013), ("Outlander", 56570, 2014),
                             ("Scrubs", 295778, 2026)]:
        roots = [tv(id_, title, year)]
        if title == "Scrubs":
            roots.append(tv(4556, title, 2001))
        search("tv", title, roots)
        for root in roots:
            details("tv", root)
        case(f"{title}.S08E01.2026.WEB-DL.mkv", f"tv:{id_}")

    return cases, responses, {"synthetic": len(responses)}


replay.synthetic_fixtures = synthetic_fixtures
if __name__ == "__main__":
    replay.main()
