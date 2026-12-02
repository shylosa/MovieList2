"""Replay the captured TMDB responses using the existing MovieList Go test harness."""

import argparse
from collections import Counter
import gzip
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import zipfile

A = "b43a60e27e7dc1bf46274733397ba682ee2cb826"
B = "d298c01b12d194c18fb4b29a64a384f3f3304f21"
OBSERVABILITY_BASELINE = "6736d741db4b2a3a31016d7eed11b67561932d6e"
HERE = Path(__file__).resolve().parent
REPO = HERE.parents[3]


def git(*args):
    return subprocess.check_output(["git", "-C", str(REPO), *args])


def extract_revision(revision, checkout):
    archive = checkout.with_suffix(".zip")
    git("archive", "--format=zip", f"--output={archive}", revision)
    with zipfile.ZipFile(archive) as source:
        source.extractall(checkout)
    archive.unlink()
    # The Wails assets are gitignored. The Go harness never serves them.
    dist = checkout / "frontend" / "dist"
    dist.mkdir(parents=True, exist_ok=True)
    (dist / "index.html").write_text("<!doctype html>\n", encoding="utf-8")


def summarize(results):
    counts = Counter()
    for row in results:
        if row["ID"]:
            correct = f'{row["Type"]}:{row["ID"]}' == row["Oracle"]
            counts["correct" if correct else "wrong", row["Review"]] += 1
        else:
            counts["unresolved"] += 1
        counts["ai"] += row["AI"]
        counts["http"] += len(row["HTTP"] or [])
    return tuple(counts[key] for key in (
        ("correct", False), ("wrong", False), ("correct", True), ("wrong", True),
        "unresolved", "ai", "http",
    ))


def verify(work, label, expected_http, cases):
    results = json.loads((work / f"results-{label}.json").read_text(encoding="utf-8"))
    if [(r["Path"], r["Oracle"]) for r in results] != [(c["Path"], c["Oracle"]) for c in cases]:
        raise SystemExit(f"{label}: results do not match the ordered fixture cases and oracle")
    observed = summarize(results)
    expected = (4, 0, 1, 1, 20, 20, expected_http)
    if observed != expected:
        raise SystemExit(f"{label}: expected {expected}, got {observed}")
    print(f"{label}: 26 files, 4 correct automatic, 0 wrong automatic, "
          f"1 correct and 1 wrong with review, 20 unresolved, 20 AI, {expected_http} HTTP", flush=True)
    return results


def verify_same(baseline, current):
    fields = ("Type", "ID", "Review", "Reason", "AI", "HTTP")
    for a, row in zip(baseline, current, strict=True):
        different = [field for field in fields if a[field] != row[field]]
        if different:
            raise SystemExit(f'{row["Path"]}: current differs from A in {", ".join(different)}')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--compare-current", action="store_true",
                        help="also replay the current working tree and compare it with A")
    parser.add_argument("--log-volume", action="store_true",
                        help="compare stage baseline and working-tree JSONL byte/line counts")
    args = parser.parse_args()
    work = Path(tempfile.mkdtemp(prefix="movielist-reverse-live-replay-"))
    print(f"Replay outputs: {work}", flush=True)
    shutil.copyfile(HERE / "cases.json", work / "cases.json")
    with gzip.open(HERE / "responses.json.gz", "rb") as source:
        with (work / "responses.json").open("wb") as dest:
            shutil.copyfileobj(source, dest)
    cases = json.loads((work / "cases.json").read_text(encoding="utf-8"))["Cases"]
    responses = json.loads((work / "responses.json").read_text(encoding="utf-8"))
    if len(cases) != 26 or len(responses) != 218:
        raise SystemExit("Expected 26 cases and 218 recorded responses")

    env = os.environ.copy()
    env.pop("MOVIELIST_REVERSE_BASELINE", None)
    env.update(MOVIELIST_REVERSE_AB_DIR=str(work), MOVIELIST_REVERSE_AB_MODE="replay",
               GOFLAGS="", GOPROXY="off", GOSUMDB="off", GOTOOLCHAIN="local", GOWORK="off")
    env.setdefault("GOCACHE", str(work / "go-cache"))

    def run(checkout, label, package, test_pattern, harness=None):
        command = ["go", "test"]
        overlay = work / f"{label}.json"
        if harness:
            substitutions = {str(checkout / harness.removesuffix(".txt")): str(HERE / Path(harness).name)}
            overlay.write_text(json.dumps({"Replace": substitutions}), encoding="utf-8")
            command.extend(["-overlay", str(overlay)])
        env["MOVIELIST_REVERSE_AB_LABEL"] = label
        subprocess.run(
            [*command, package, "-run", test_pattern, "-v", "-count=1"],
            cwd=checkout, env=env, check=True,
        )

    recorder = "live_reverse_ab_test.go.txt"
    if args.log_volume:
        checkout = work / "stage-baseline"
        extract_revision(OBSERVABILITY_BASELINE, checkout)
        env["MOVIELIST_REVERSE_AB_VOLUME"] = "1"
        results = []
        for name, source in (("stage-baseline", checkout), ("stage-current", REPO)):
            run(source, name, ".", "^TestReverseLiveABRecorder$", recorder)
            results.append(verify(work, name, 191, cases))
            print(name, (work / f"volume-{name}.json").read_text(encoding="utf-8").strip(), flush=True)
        verify_same(*results)
        return

    checkout_a, checkout_b = work / "A", work / "B"
    extract_revision(A, checkout_a)
    extract_revision(B, checkout_b)
    run(checkout_a, "A", ".", "^TestReverseLiveABRecorder$", recorder)
    baseline = verify(work, "A", 191, cases)
    run(checkout_b, "B", ".", "^TestReverseLiveABRecorder$", recorder)
    verify(work, "B", 223, cases)
    run(checkout_b, "diag", "./internal/tmdb", "^TestReverseLiveABSpellings$",
        "internal/tmdb/live_reverse_diag_test.go.txt")

    if args.compare_current:
        run(REPO, "current", ".", "^TestReverseLiveABRecorder$", recorder)
        current = verify(work, "current", 191, cases)
        verify_same(baseline, current)
        print("Current matches A on typed ID, review, reason, AI queue and HTTP for all 26 files.",
              flush=True)

    run(checkout_b, "golden-and-synthetic", "./internal/tmdb",
        "^TestReverse(SpellingsGolden|Recognition|SearchBudget|SearchAfterLegacyOptionalFailure)$")
    run(checkout_b, "synthetic-scan", ".", "^TestReverseScanAIQueue$")


if __name__ == "__main__":
    main()
