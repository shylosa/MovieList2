"""Record or replay Stage 2.1 manual search on the existing 33-case harness."""

import argparse
import importlib.util
import json
import os
from pathlib import Path
import subprocess
import tempfile

from replay import ARCHIVE, HERE


BASELINE = "b90f48c97a2b49f79d79417c381c5e4b49fe514a"
REPO = HERE.parents[3]
CASSETTE = HERE / "stage21-responses.json.gz"


def run(work, checkout, spelling, label, record=False, previous_attempts=0):
    overlay = work / f"{label}.json"
    overlay.write_text(json.dumps({"Replace": {
        str(checkout / "manual_recovery_test.go"): str(HERE / "manual_recovery_test.go.txt"),
        str(checkout / "stage21_manual_test.go"): str(HERE / "stage21_test.go.txt"),
        str(checkout / "internal/tmdb/manual_recovery_spellings.go"): str(spelling),
    }}), encoding="utf-8")
    output = work / f"results-{label}.json"
    env = dict(os.environ, GOPROXY="off", GOSUMDB="off", GOTOOLCHAIN="local", GOFLAGS="", GOWORK="off",
               MOVIELIST_RECOVERY_FIXTURES=str(HERE), MOVIELIST_RECOVERY_CASSETTE=str(CASSETTE),
               MOVIELIST_RECOVERY_RESULTS=str(output), MOVIELIST_RECOVERY_MODE="record" if record else "replay",
               MOVIELIST_RECOVERY_BUDGET=str(500 - previous_attempts),
               MOVIELIST_RECOVERY_BASELINE="1" if label == "baseline" else "0")
    env.setdefault("GOCACHE", str(work / "go-cache"))
    cases = "^TestStage21(ManualAB|LegacyWrite)$" if label == "baseline" else "^TestStage21ManualAB$"
    subprocess.run(["go", "test", "-overlay", str(overlay), ".", "-run", cases,
                    "-count=1", "-v", "-timeout=14m"], cwd=checkout, env=env, check=True)
    return json.loads(output.read_text(encoding="utf-8"))


def summarize(data):
    print(f'External attempts {data["External"]}. Stop {data["Stop"] or "none"}.')
    for group in ("Real", "Synthetic"):
        rows = data[group]
        shared = set.intersection(*(set(r["Path"] for r in variant if r["Complete"]) for variant in rows.values()))
        baseline = {r["Path"]: r for r in rows["A"]}
        print(group, f"{len(shared)} complete for all variants")
        for variant in ("A", "B1", "B2", "B3"):
            current = [row for row in rows[variant] if row["Path"] in shared]
            print(variant, {
                "complete": sum(row["Complete"] for row in rows[variant]),
                **{f"Recall@{k}": sum(0 < row["Rank"] <= k for row in current) for k in (1, 3, 5)},
                "empty": sum(not row["IDs"] for row in current),
                "wrong_only": sum(bool(row["IDs"]) and not row["Rank"] for row in current),
                "lost_A": sum(bool(baseline[row["Path"]]["Rank"]) and not row["Rank"] for row in current),
                "logical_HTTP": sum(len(row["HTTP"] or []) for row in current),
                "deterministic": sum(row["Deterministic"] for row in current),
            })


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--record", action="store_true", help="allow up to 500 new typed TMDB search attempts")
    parser.add_argument("--previous-attempts", type=int, default=0, help="deduct attempts already made in this experiment")
    args = parser.parse_args()
    if not 0 <= args.previous_attempts <= 500:
        parser.error("--previous-attempts must be between 0 and 500")
    spec = importlib.util.spec_from_file_location("automatic_replay", ARCHIVE / "replay.py")
    historical = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(historical)
    work = Path(tempfile.mkdtemp(prefix="movielist-stage21-"))
    print(f"Stage 2.1 experiment outputs: {work}", flush=True)
    archive = (ARCHIVE / "reverse_search.go.txt").read_text(encoding="utf-8")
    spelling = work / "spellings.go"
    spelling.write_text('package tmdb\n\nimport ("regexp"; "slices"; "strings")\n\n'
                        + archive[archive.index("var weakReverseMarker"):archive.index("// Search only")]
                        + (HERE / "spellings.go.txt").read_text(encoding="utf-8"), encoding="utf-8")
    current = run(work, REPO, spelling, "current", record=args.record, previous_attempts=args.previous_attempts)
    summarize(current)
    if args.record:
        offline = run(work, REPO, spelling, "offline")
        for group in ("Real", "Synthetic"):
            for variant, rows in current[group].items():
                for row, replay in zip(rows, offline[group][variant], strict=True):
                    if row["Complete"] and row != replay:
                        raise SystemExit(f'Record / replay mismatch for {variant}: {row["Path"]}')
    else:
        offline = current
    checkout = work / "baseline"
    historical.extract_revision(BASELINE, checkout)
    baseline = run(work, checkout, spelling, "baseline")
    for group in ("Real", "Synthetic"):
        for variant in ("A", "B2"):
            if baseline[group][variant] != offline[group][variant]:
                raise SystemExit(f"{group} {variant}: differs from clean 3.0.4 on ordered candidates, coverage or HTTP")
    print("A and B2 match the clean 3.0.4 revision in offline replay. Legacy storage read/write passed.")


if __name__ == "__main__":
    main()
