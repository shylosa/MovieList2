"""Offline variants experiment with the production Go entry points."""

import importlib.util
import json
import os
from pathlib import Path
import subprocess
import tempfile


HERE = Path(__file__).resolve().parent
ARCHIVE = HERE.parent / "reverse-transliteration-live-ab"
BASELINE = "29793ef74e758f6b5b0b28dee4f11cd106a9209a"
PREVIOUS = "b43a60e27e7dc1bf46274733397ba682ee2cb826"


def main():
    spec = importlib.util.spec_from_file_location("automatic_replay", ARCHIVE / "replay.py")
    historical = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(historical)
    work = Path(tempfile.mkdtemp(prefix="movielist-manual-recovery-"))
    print(f"Replay outputs: {work}", flush=True)
    env = dict(os.environ, GOPROXY="off", GOSUMDB="off", GOTOOLCHAIN="local", GOFLAGS="", GOWORK="off")
    env.setdefault("GOCACHE", str(work / "go-cache"))
    env["MOVIELIST_RECOVERY_FIXTURES"] = str(HERE)

    archive = (ARCHIVE / "reverse_search.go.txt").read_text(encoding="utf-8")
    generator = archive[archive.index("var weakReverseMarker"):archive.index("// Search only")]
    spelling = work / "spellings.go"
    spelling.write_text(
        'package tmdb\n\nimport ("regexp"; "slices"; "strings")\n\n' + generator
        + (HERE / "spellings.go.txt").read_text(encoding="utf-8"), encoding="utf-8",
    )

    results = {}
    for label, revision in (("A", BASELINE), ("previous", PREVIOUS)):
        checkout = work / label
        historical.extract_revision(revision, checkout)
        source = checkout / "recognition_coordinator.go"
        coordinator = source.read_text(encoding="utf-8")
        rejection = 'return storage.Movie{Filename: fname}, "filename_title_unverified", nil'
        if coordinator.count(rejection) != 1:
            raise RuntimeError("Expected one R10-A rejection boundary")
        observed = work / f"coordinator-{label}.go"
        observed.write_text(coordinator.replace(rejection, "observeRejected(ctx, fname, tmdbInfo)\n\t\t\t" + rejection),
                            encoding="utf-8")
        overlay = work / f"{label}.json"
        overlay.write_text(json.dumps({"Replace": {
            str(source): str(observed),
            str(checkout / "manual_recovery_test.go"): str(HERE / "manual_recovery_test.go.txt"),
            str(checkout / "internal/tmdb/manual_recovery_spellings.go"): str(spelling),
        }}), encoding="utf-8")
        output = work / f"results-{label}.json"
        env.update(MOVIELIST_RECOVERY_RESULTS=str(output), MOVIELIST_RECOVERY_REVISION=label)
        subprocess.run(["go", "test", "-overlay", str(overlay), ".", "-run", "^TestManualRecovery", "-count=1"],
                       cwd=checkout, env=env, check=True)
        results[label] = json.loads(output.read_text(encoding="utf-8"))
    if results["A"]["A"] != results["previous"]["A"]:
        raise SystemExit("Historical baseline differs on ordered variants or HTTP")
    print("Historical baseline matches A on all cases and HTTP sequences.")
    for variant, rows in results["A"].items():
        ranks = [row["Rank"] for row in rows]
        print(variant, {
            "n": len(rows),
            **{f"Recall@{k}": sum(0 < rank <= k for rank in ranks) for k in (1, 3, 5)},
            "empty": sum(not row["IDs"] for row in rows),
            "wrong_only": sum(bool(row["IDs"]) and not row["Rank"] for row in rows),
            "TMDB": sum(len(row["HTTP"]) for row in rows),
            "AI": 0,
            "recorded": sum(row["Recorded"] for row in rows),
            "log-derived": sum(row["LogDerived"] for row in rows),
            "synthetic_empty": sum(row["DefaultEmpty"] for row in rows),
        })


if __name__ == "__main__":
    main()
