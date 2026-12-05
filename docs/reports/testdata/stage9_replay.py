"""Run the same public RunScan fixtures on the Stage 9 control and working tree."""
import argparse
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
from concurrent.futures import ThreadPoolExecutor

from stage67_replay import HERE, REPO, baseline_copy

BASELINE = "3bf4b1b35ae56bc2518cb94275e70b40d909ce20"
SCENARIOS = ("search401", "search403", "late_details", "ai_verification", "restored", "partial_empty", "healthy")


def unique_fields(pairs):
    event = dict(pairs)
    if len(event) != len(pairs):
        raise ValueError("duplicate JSON field")
    return event


def run(work, label):
    source = work / label
    baseline_copy(source, BASELINE)
    if label == "B":
        changed = subprocess.check_output(
            ["git", "diff", "--name-only", "--no-renames", "-z", BASELINE], cwd=REPO,
        ).decode("utf-8").split("\0")
        status = subprocess.check_output(
            ["git", "status", "--porcelain=v1", "--untracked-files=all", "-z"], cwd=REPO,
        ).decode("utf-8").split("\0")
        names = set(changed) | {row[3:] for row in status if row.startswith("?? ")}
        for name in sorted(names):
            if name.endswith(".go"):
                target = source / name
                local = REPO / name
                if local.is_file():
                    target.parent.mkdir(parents=True, exist_ok=True)
                    shutil.copyfile(local, target)
    output = work / f"{label}-output"
    overlay = work / f"{label}.json"
    overlay.write_text(json.dumps({"Replace": {
        str(source / "stage9_fixture_test.go"): str(HERE / "stage9_fixture.go.txt"),
    }}))
    env = {name: value for name, value in os.environ.items() if not name.startswith("MOVIELIST_")}
    env.update(GOFLAGS="", GOPROXY="off", GOSUMDB="off", GOTOOLCHAIN="local", GOWORK="off",
               GOTELEMETRY="off", STAGE9_OUTPUT=str(output), STAGE9_REVISION=BASELINE)
    env.setdefault("GOCACHE", str(work / "go-cache"))
    with (work / f"{label}-go-test.log").open("wb") as log:
        subprocess.run(["go", "test", "-mod=readonly", "-overlay", str(overlay), "-run",
                        "^TestStage9ReliabilityAB$", "-count=1", "."], cwd=source, env=env,
                       stdout=log, stderr=subprocess.STDOUT, check=True)
    return collect(output, label)


def collect(output, label):
    result, evidence = {}, []
    for scenario in SCENARIOS:
        folder = output / scenario
        rows = json.loads((folder / "metrics.json").read_text(encoding="utf-8"))
        timeline = (folder / "app.jsonl").read_text(encoding="utf-8")
        if "stage9-fake-tmdb-secret" in timeline or "stage9-fake-ai-secret" in timeline:
            raise ValueError("fixture credential found in logs")
        events = [json.loads(line, object_pairs_hook=unique_fields) for line in timeline.splitlines()]
        endings = [row for row in events if row["msg"] == "scan_completed"]
        if len(endings) != len(rows):
            raise ValueError("scan finalization count mismatch")
        for raw, ending in zip(rows, endings, strict=True):
            scan_id = ending["scan_id"]
            scan = [row for row in events if row.get("scan_id") == scan_id]
            http = [row for row in scan if row["msg"] == "api_request_completed" and row.get("provider") == "tmdb"]
            if len(http) != raw["physical"] or sum(row.get("http_status") in (401, 403) for row in http) != raw["auth"]:
                raise ValueError("TMDB wire/production log mismatch")
            auth = next((row for row in scan if row["msg"] == "tmdb_scan_authorization_failed"), None)
            if auth and (not auth["endpoint"].startswith("3/") or "?" in auth["endpoint"]):
                raise ValueError(f"missing or unsafe endpoint after production redaction: {auth['endpoint']}")
            counts = ending["requests_and_outcomes"]
            completed = sum(counts.get("recognition." + outcome, 0)
                            for outcome in ("tmdb_accepted", "ai_accepted", "unresolved"))
            raw.update(outcome=ending["outcome"], disk_total=ending["disk_total"], planned=ending["planned_total"],
                       incomplete=ending["planned_total"] - completed,
                       retries=sum(row.get("retry") is True for row in http),
                       terminal_events=ending["recognition_completed"],
                       completed=completed,
                       not_started=ending["planned_total"] - ending["recognition_started"],
                       api=ending.get("tmdb_api"), after_fail_fast=(raw["physical"] - auth["physical_attempts_at_failure"]
                                                                  if auth else None))
            if label == "B" and scenario in ("search401", "search403", "ai_verification", "partial_empty"):
                evidence.extend(row for row in scan if row["msg"] in (
                    "tmdb_scan_authorization_failed", "scan_source_cleanup", "scan_completed",
                ))
        result[scenario] = rows
    return result, evidence


def movie_metadata(trial):
    return {row["filename"]: {name: value for name, value in row.items() if name != "id"}
            for row in trial["new_movies"]}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--resume", type=Path, help="Reprocess previously collected Go outputs")
    args = parser.parse_args()
    work = args.resume or Path(tempfile.mkdtemp(prefix="movielist-stage9-ab-"))
    print(work, flush=True)
    if args.resume:
        observed = {label: collect(work / f"{label}-output", label) for label in ("A", "B")}
    else:
        with ThreadPoolExecutor(2) as pool:
            futures = {label: pool.submit(run, work, label) for label in ("A", "B")}
            observed = {label: future.result() for label, future in futures.items()}
    results = {label: answer[0] for label, answer in observed.items()}
    (work / "results.json").write_text(
        json.dumps(results, indent=2, ensure_ascii=False) + "\n", encoding="utf-8", newline="\n",
    )
    (work / "reliability.jsonl").write_text(
        "".join(json.dumps(row, ensure_ascii=False) + "\n" for row in observed["B"][1]), encoding="utf-8", newline="\n",
    )
    for scenario in SCENARIOS:
        print(scenario, [{label: (row["physical"], row["auth"], row["retries"], row["new_identities"], row["outcome"])
                          for label, row in zip(("A", "B"), pair, strict=True)}
                         for pair in zip(results["A"][scenario], results["B"][scenario], strict=True)])
    for scenario in ("search401", "search403", "late_details", "ai_verification", "restored"):
        trial = results["B"][scenario][0]
        assert trial["outcome"] == "tmdb_authorization_error", (scenario, trial)
        assert trial["auth"] and trial["retries"] == trial["after_fail_fast"] == trial["lost_identities"] == 0
        assert trial["manual_unchanged"] and trial["b1_unchanged"] and trial["posters_preserved"] == 2
        assert not trial["last_scan_changed"] and trial["finish_events"] == 1
    partial = results["B"]["partial_empty"][0]
    assert partial["manual_unchanged"] and partial["b1_unchanged"] and partial["posters_preserved"] == 2
    assert partial["showcase_manual"] and partial["showcase_b1"] and partial["deleted"] == 1
    assert not partial["last_scan_changed"] and partial["outcome"] == "cleanup_blocked"
    assert results["B"]["restored"][1]["outcome"] == "completed"
    healthy_a, healthy_b = (results[label]["healthy"][0] for label in ("A", "B"))
    assert healthy_a["physical"] == healthy_b["physical"]
    assert movie_metadata(healthy_a) == movie_metadata(healthy_b)
    assert healthy_a["deleted"] == healthy_b["deleted"]


if __name__ == "__main__":
    main()
