"""Replay the captured TMDB responses using the existing MovieList Go test harness."""

import gzip
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile

A = "b43a60e27e7dc1bf46274733397ba682ee2cb826"
B = "d298c01b12d194c18fb4b29a64a384f3f3304f21"
HERE = Path(__file__).resolve().parent
REPO = HERE.parents[3]


def git(*args):
    return subprocess.check_output(["git", "-C", str(REPO), *args])


def main():
    if git("rev-parse", "HEAD").decode().strip() != B:
        raise SystemExit(f"Run from revision {B}.")
    subprocess.run(["git", "diff", "--quiet", B, "--", "*.go", "go.mod", "go.sum"],
                   cwd=REPO, check=True)
    work = Path(tempfile.mkdtemp(prefix="movielist-reverse-live-replay-"))
    print(f"Replay outputs: {work}", flush=True)
    shutil.copyfile(HERE / "cases.json", work / "cases.json")
    with gzip.open(HERE / "responses.json.gz", "rb") as source:
        with (work / "responses.json").open("wb") as dest:
            shutil.copyfileobj(source, dest)
    (work / "client_A.go").write_bytes(git("show", f"{A}:internal/tmdb/client.go"))
    env = os.environ.copy()
    env["MOVIELIST_REVERSE_AB_DIR"] = str(work)
    env["MOVIELIST_REVERSE_AB_MODE"] = "replay"
    env.setdefault("GOCACHE", str(work / "go-cache"))

    def run(label, substitutions, package, test_name):
        overlay = work / f"{label}.json"
        overlay.write_text(json.dumps({"Replace": substitutions}), encoding="utf-8")
        env["MOVIELIST_REVERSE_AB_LABEL"] = label
        subprocess.run(
            ["go", "test", "-overlay", str(overlay), package, "-run", f"^{test_name}$", "-v", "-count=1"],
            cwd=REPO, env=env, check=True,
        )

    recorder = {str(REPO / "live_reverse_ab_test.go"): str(HERE / "live_reverse_ab_test.go.txt")}
    run("A", {
        **recorder,
        str(REPO / "internal/tmdb/client.go"): str(work / "client_A.go"),
        str(REPO / "internal/tmdb/reverse_search.go"): "",
    }, ".", "TestReverseLiveABRecorder")
    run("B", recorder, ".", "TestReverseLiveABRecorder")
    run("diag", {
        str(REPO / "internal/tmdb/live_reverse_diag_test.go"): str(HERE / "live_reverse_diag_test.go.txt"),
    }, "./internal/tmdb", "TestReverseLiveABSpellings")


if __name__ == "__main__":
    main()
