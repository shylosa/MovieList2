"""Replay Stage 6/7 against the control revision without external HTTP."""
import importlib.util
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile

sys.dont_write_bytecode = True

BASELINE = "739e2a98c2b8a8c00be0cbe743558fb158de2707"
HERE = Path(__file__).resolve().parent
REPO = HERE.parents[2]


def baseline_copy(destination):
    changed = set(subprocess.check_output(
        ["git", "diff", "--name-only", BASELINE], cwd=REPO, text=True,
    ).splitlines())
    untracked = {line[3:] for line in subprocess.check_output(
        ["git", "status", "--porcelain=v1", "--untracked-files=all"], cwd=REPO, text=True,
    ).splitlines() if line.startswith("?? ")}
    # The Go replay needs only Go sources and their static embeds. It never
    # opens the owner's configuration, catalogue, posters, or logs.
    paths = {path.relative_to(REPO).as_posix() for path in REPO.glob("*.go")}
    for folder in ("internal", "build", "testdata"):
        paths.update(path.relative_to(REPO).as_posix() for path in (REPO / folder).rglob("*")
                     if path.is_file() and "bin" not in path.relative_to(REPO).parts)
    paths.update(("go.mod", "go.sum", "frontend/dist/index.html", "wails.json"))
    paths.update(path for path in changed if path.endswith(".go"))
    for relative in sorted(paths - untracked):
        target = destination / relative
        target.parent.mkdir(parents=True, exist_ok=True)
        if relative == "frontend/dist/index.html":
            target.write_text("<!doctype html>", encoding="utf-8")
        elif relative in changed:
            target.write_bytes(subprocess.check_output(["git", "show", f"{BASELINE}:{relative}"], cwd=REPO))
        else:
            shutil.copyfile(REPO / relative, target)


def main():
    source = HERE / "recognition-performance-recovery" / "replay.py"
    spec = importlib.util.spec_from_file_location("stage261", source)
    stage261 = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(stage261)
    replay = stage261.replay
    work = Path(tempfile.mkdtemp(prefix="movielist-stage67-"))
    print(f"Offline replay output: {work}", flush=True)
    baseline = work / "A"
    baseline_copy(baseline)
    env = os.environ | {"GOFLAGS": "", "GOPROXY": "off", "GOSUMDB": "off", "GOTOOLCHAIN": "local", "GOWORK": "off"}
    env.setdefault("GOCACHE", str(work / "go-cache"))
    all_results = {}
    for dataset in ("composite", "synthetic"):
        folder = work / dataset
        folder.mkdir()
        cases, responses, source_counts = replay.fixtures(dataset)
        replay.write(folder / "cases.json", cases)
        replay.write(folder / "responses.json", responses)
        recorder = folder / "recorder.go"
        recorder.write_text(replay.recorder(dataset == "synthetic"), encoding="utf-8")
        outcomes = {}
        for label, source in (("A", baseline), ("B", REPO)):
            overlay = folder / f"{label}.json"
            replay.write(overlay, {"Replace": {str(source / "stage67_recorder_test.go"): str(recorder)}})
            env.update(MOVIELIST_REVERSE_AB_DIR=str(folder), MOVIELIST_REVERSE_AB_LABEL=label)
            subprocess.run(["go", "test", "-overlay", str(overlay), ".", "-run", "^TestReverseLiveABRecorder$", "-count=1"],
                           cwd=source, env=env, check=True)
            outcomes[label] = replay.read(folder / f"results-{label}.json")
        pairs = [(a, b) for a, b in zip(outcomes["A"], outcomes["B"], strict=True)
                 if not a["Missing"] and not b["Missing"]]
        for a, b in pairs:
            assert (a["Path"], a["Oracle"]) == (b["Path"], b["Oracle"])
        fields = ("Type", "ID", "Review", "Reason", "AI")
        result = {"cases": len(cases["Cases"]), "paired": len(pairs), "sources": source_counts,
                  "A": replay.metrics([a for a, _ in pairs]), "B": replay.metrics([b for _, b in pairs]),
                  "changes": [{"file": a["Path"], "oracle": a["Oracle"],
                               "A": {key: a[key] for key in fields}, "B": {key: b[key] for key in fields}}
                              for a, b in pairs if any(a[key] != b[key] for key in fields)]}
        all_results[dataset] = result
    all_results["controlled_ai_and_manual"] = {}
    for label, source in (("A", baseline), ("B", REPO)):
        overlay = work / f"{label}-ai.json"
        output = work / f"{label}-ai-results.json"
        replay.write(overlay, {"Replace": {
            str(source / "stage67_recorder_test.go"): str(HERE / "stage67_ai_recorder.go.txt"),
        }})
        env["MOVIELIST_STAGE67_RESULT"] = str(output)
        subprocess.run(["go", "test", "-overlay", str(overlay), ".", "-run", "^TestStage67ReplayRecognition$", "-count=1"],
                       cwd=source, env=env, check=True)
        all_results["controlled_ai_and_manual"][label] = replay.read(output)
    replay.write(work / "comparison.json", all_results)
    print(json.dumps(all_results, indent=2, ensure_ascii=True))


if __name__ == "__main__":
    main()
