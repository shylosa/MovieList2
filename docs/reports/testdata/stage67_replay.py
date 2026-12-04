"""Replay Stage 6/7 against the control revision without external HTTP."""
import argparse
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
STAGE672_BASELINE = "977fe0ebe2cd23678f8a95b9b1ebff9f585f4782"
STAGE673_BASELINE = "726935791bd890483243401a50bd88c26128cca8"
STAGE674_BASELINE = "5646e717b52278310f74427f21419f6ea07ea90a"
STAGE675_BASELINE = "d9e41e150a2d7fbb84570a74d8c3b08ea6b628af"
HERE = Path(__file__).resolve().parent
REPO = HERE.parents[2]


def baseline_copy(destination, revision):
    changed = set(subprocess.check_output(
        ["git", "diff", "--name-only", revision], cwd=REPO, text=True,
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
            target.write_bytes(subprocess.check_output(["git", "show", f"{revision}:{relative}"], cwd=REPO))
        else:
            shutil.copyfile(REPO / relative, target)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--recovery", action="store_true", help="Compare recovery with the Stage 6/7 control")
    mode.add_argument("--stabilization", action="store_true", help="Compare Stage 6/7.2 with 977fe0e")
    mode.add_argument("--quality", action="store_true", help="Compare Stage 6/7.3 with 7269357")
    mode.add_argument("--finalization", action="store_true", help="Compare Stage 6/7.4 with 5646e71")
    mode.add_argument("--prioritization", action="store_true", help="Compare Stage 6/7.5 with d9e41e1")
    parser.add_argument("--controlled-only", action="store_true", help="Repeat only the AI and manual fixtures")
    parser.add_argument("--recorded-log", type=Path, help="Reconstruct supported AI response shapes from the latest completed scan")
    args = parser.parse_args()
    revision = "3edc89d2de1a2e8c0c5e9462ee5473483e694720" if args.recovery else BASELINE
    if args.stabilization:
        revision = STAGE672_BASELINE
    if args.quality:
        revision = STAGE673_BASELINE
    if args.finalization:
        revision = STAGE674_BASELINE
    if args.prioritization:
        revision = STAGE675_BASELINE
    quality = args.quality or args.finalization or args.prioritization
    source = HERE / "recognition-performance-recovery" / "replay.py"
    spec = importlib.util.spec_from_file_location("stage261", source)
    stage261 = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(stage261)
    replay = stage261.replay
    work = Path(tempfile.mkdtemp(prefix="movielist-stage67-"))
    print(f"Offline replay output: {work}", flush=True)
    baseline = work / "A"
    baseline_copy(baseline, revision)
    env = os.environ | {"GOFLAGS": "", "GOPROXY": "off", "GOSUMDB": "off", "GOTOOLCHAIN": "local", "GOWORK": "off"}
    env.setdefault("GOCACHE", str(work / "go-cache"))
    all_results = {"baseline_revision": revision}
    if args.stabilization or quality:
        tape = HERE / "stage672_ai_shapes.json"
        if args.recorded_log:
            tape = work / tape.name
            replay.write(tape, recorded_shapes(args.recorded_log))
        env["MOVIELIST_STAGE672_AI_SHAPES"] = str(tape)
        env["MOVIELIST_STAGE672_FIXTURES"] = "1"
        all_results["recorded_ai_contract"] = {}
    for dataset in (() if args.controlled_only else ("composite", "synthetic")):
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
        if quality and dataset == "composite":
            result["unpaired"] = [
                {"file": a["Path"].replace("\\", "/").rsplit("/", 1)[-1], "oracle": a["Oracle"],
                 "missing_A": a["Missing"], "missing_B": b["Missing"]}
                for a, b in zip(outcomes["A"], outcomes["B"], strict=True)
                if a["Missing"] or b["Missing"]
            ]
        all_results[dataset] = result
    all_results["controlled_ai_and_manual"] = {}
    for label, source in (("A", baseline), ("B", REPO)):
        overlay = work / f"{label}-ai.json"
        output = work / f"{label}-ai-results.json"
        replay.write(overlay, {"Replace": {
            str(source / "stage67_recorder_test.go"): str(HERE / "stage67_ai_recorder.go.txt"),
        }})
        env["MOVIELIST_STAGE67_RESULT"] = str(output)
        env["MOVIELIST_STAGE671_FIXTURES"] = "1" if args.recovery or args.stabilization or quality else ""
        env["MOVIELIST_STAGE671_TRACE_DIR"] = str(work / f"{label}-traces") if args.recovery or args.stabilization or quality else ""
        env["MOVIELIST_STAGE672_AI_RESULT"] = str(work / f"{label}-recorded-ai.json")
        subprocess.run(["go", "test", "-overlay", str(overlay), ".", "-run", "^TestStage67ReplayRecognition$", "-count=1"],
                       cwd=source, env=env, check=True)
        all_results["controlled_ai_and_manual"][label] = replay.read(output)
        if args.stabilization or quality:
            subprocess.run(["go", "test", "-overlay", str(overlay), ".", "-run", "^TestStage672RecordedAIShapes$", "-count=1"],
                           cwd=source, env=env, check=True)
            all_results["recorded_ai_contract"][label] = replay.read(Path(env["MOVIELIST_STAGE672_AI_RESULT"]))
    if args.recovery or args.stabilization or quality:
        rows = all_results["controlled_ai_and_manual"]
        all_results["controlled_metrics"] = {label: recovery_metrics(items) for label, items in rows.items()}
    if quality:
        all_results["quality_synthetic"] = {}
        env["MOVIELIST_STAGE674_FIXTURES"] = "1" if (args.finalization or args.prioritization) else ""
        env["MOVIELIST_STAGE675_FIXTURES"] = "1" if args.prioritization else ""
        for label, source in (("A", baseline), ("B", REPO)):
            output = work / f"{label}-quality.json"
            env["MOVIELIST_STAGE673_RESULT"] = str(output)
            env["MOVIELIST_STAGE671_TRACE_DIR"] = str(work / f"{label}-quality-traces")
            subprocess.run(["go", "test", "-overlay", str(work / f"{label}-ai.json"), ".",
                            "-run", "^TestStage673QualityRecovery$", "-count=1"],
                           cwd=source, env=env, check=True)
            all_results["quality_synthetic"][label] = replay.read(output)
            if args.prioritization:
                p675 = work / f"{label}-prioritization.json"
                env["MOVIELIST_STAGE675_RESULT"] = str(p675)
                subprocess.run(["go", "test", "-overlay", str(work / f"{label}-ai.json"), ".",
                                "-run", "^TestStage675PrioritizationScenarios$", "-count=1"],
                               cwd=source, env=env, check=True)
                all_results["prioritization_scenarios"] = all_results.get("prioritization_scenarios", {})
                all_results["prioritization_scenarios"][label] = replay.read(p675)
        if args.recorded_log:
            all_results["observed_manual_recovery"] = observed_manual_recovery(args.recorded_log)
    if args.finalization or args.prioritization:
        all_results["finalization_metrics"] = {
            label: finalization_metrics(rows) for label, rows in all_results["quality_synthetic"].items()
        }
    replay.write(work / "comparison.json", all_results)
    print(json.dumps(all_results, indent=2, ensure_ascii=True))


def finalization_metrics(rows):
    from collections import Counter

    totals = Counter({name: 0 for name in (
        "correct_auto", "correct_review", "wrong_auto", "wrong_review", "unresolved", "blocked",
        "correct_b1", "wrong_b1", "manual_actions", "pre_ai_recovery", "post_ai_recovery",
        "vote_tiebreaker", "correct_vote_tiebreaker", "ai_inference", "tmdb_get", "search_get", "details_get", "elapsed_ms",
    )})
    for row in rows:
        correct = row["Identity"] == row["Oracle"]
        blocked = row.get("PolicyResult") == "production_country_ru"
        if row["Identity"]:
            totals[("correct" if correct else "wrong") + ("_review" if row["Review"] else "_auto")] += 1
        elif blocked:
            totals["blocked"] += 1
        else:
            totals["unresolved"] += 1
        if row["B1"]:
            totals["correct_b1" if row["B1"] == row["Oracle"] else "wrong_b1"] += 1
        totals["manual_actions"] += not blocked and (not correct or row["Review"])
        totals["pre_ai_recovery"] += correct and not row["AI"] and row["RecoveryResult"] == "accepted"
        totals["post_ai_recovery"] += correct and row.get("PostAIRecovery", False)
        totals["vote_tiebreaker"] += row.get("Statistical", False)
        totals["correct_vote_tiebreaker"] += correct and row.get("Statistical", False)
        for key, field in (("ai_inference", "AI"), ("tmdb_get", "GET"), ("search_get", "Search"),
                           ("details_get", "Details"), ("elapsed_ms", "ElapsedMS")):
            totals[key] += row[field]
    return dict(totals)


def recorded_shapes(path):
    events = []
    allowed = {"scan_completed", "ai_recognition_input", "ai_recognition_object_fields"}
    for line_number, line in enumerate(path.read_text(encoding="utf-8").splitlines(), 1):
        try:
            event = json.loads(line)
        except ValueError:
            continue
        if isinstance(event, dict) and event.get("msg") in allowed:
            events.append((line_number, event))
    scan = next(event for _, event in reversed(events) if event["msg"] == "scan_completed")["scan_id"]
    batches = {}
    for line_number, event in events:
        if event.get("scan_id") != scan or event["msg"] == "scan_completed":
            continue
        attempts = batches.setdefault(event["batch_id"], {})
        attempt = attempts.setdefault(event["api_request_id"], {"Technical": event["technical_attempt"], "Inputs": [], "Rows": []})
        if event["msg"] == "ai_recognition_input":
            attempt["Inputs"].append({name: event[name] for name in ("request_id", "media_type_hint", "strict_tv", "candidate_ids")})
            continue
        row = {}
        for field in event["field_states"]:
            name, kind, state = field.split(":")
            if name not in {"request_id", "action", "candidate", "search_title", "media_type", "year"}:
                raise ValueError(f"Unsupported field shape on line {line_number}")
            if kind == "absent":
                continue
            value = None if kind == "null" else event[name]
            if isinstance(value, str) and (value == "[redacted]" or "/" in value or "\\" in value):
                raise ValueError(f"Redacted or path-like value on line {line_number}")
            row[name] = value
        attempt["Rows"].append(row)
    return [[attempt for attempt in attempts.values()] for attempts in batches.values()]


def recovery_metrics(items):
    from collections import Counter
    totals = Counter()
    for row in items:
        totals["inference"] += row["AI"]
        totals["search_gets"] += row["Search"] + row["ManualSearch"]
        totals["details_gets"] += row["Details"]
        totals["tmdb_gets"] += row["TMDB"]
        totals["elapsed_ms"] += row["ElapsedMS"]
        totals["validations_rejected"] += row["Rejected"]
        if row["Identity"]:
            totals["ai_accepted"] += row["AI"] > 0
            certainty = "review" if row["Review"] else "confirmed"
            verdict = "unknown" if not row["Oracle"] else "correct" if row["Oracle"] == row["Identity"] else "wrong"
            totals[f"{verdict}_{certainty}"] += 1
        if row["B1"]:
            typed_hint = f'{row.get("B1Type") or "movie"}:{row["B1"]}'
            verdict = "unknown" if not row["Oracle"] else "correct" if row["Oracle"] == typed_hint else "wrong"
            totals[f"{verdict}_b1"] += 1
        if row["ManualRank"]:
            totals["manual_recall_at_5_hits"] += 1
        totals["unresolved"] += not row["Identity"] and not row["Case"].startswith("manual_")
        if row["Oracle"] and not row["Case"].startswith("manual_"):
            known_id = row["Identity"] == row["Oracle"]
            known_hint = row["Oracle"] == f'{row.get("B1Type") or "movie"}:{row["B1"]}'
            if not row["Identity"] and not known_hint and not row["ManualRank"]:
                totals["unresolved_without_useful_candidate"] += 1
            totals["known_cases_needing_manual_action"] += not known_id or row["Review"]
            totals["known_cases_needing_manual_search"] += not known_id and not known_hint and not row["ManualRank"]
    return dict(totals)


def observed_manual_recovery(path):
    from collections import defaultdict

    rows = []
    for n, line in enumerate(path.read_text(encoding="utf-8").splitlines(), 1):
        try:
            row = json.loads(line)
        except ValueError:
            continue
        if isinstance(row, dict):
            rows.append(row | {"line": n})
    end = next(row for row in reversed(rows) if row["msg"] == "scan_completed")
    units, operations = defaultdict(list), defaultdict(list)
    for row in rows:
        if row.get("scan_id") == end["scan_id"] and row.get("recognition_id"):
            units[row["recognition_id"]].append(row)
        if row.get("session_id") == end["session_id"] and row.get("operation_id") and row["line"] > end["line"]:
            operations[row["operation_id"]].append(row)
    units_by_file = {}
    searches_by_file = defaultdict(list)
    for timeline in units.values():
        final = next((row for row in timeline if row["msg"] == "recognition_completed"), {})
        if final.get("saved_tmdb_id") == 0 and final.get("file_key"):
            units_by_file[final["file_key"]] = timeline
    for history in operations.values():
        final = next((row for row in history if row["msg"] == "candidate_search_completed"), {})
        if final.get("file_key"):
            searches_by_file[final["file_key"]].append(history)

    def keys(timeline):
        return [{"line": row["line"], "query": row["query"], "kind": row["endpoint_type"],
                 "locale": row["search_language"], "year": row["query_year"]}
                for row in timeline if row["msg"] == "tmdb_search_started"]

    results = []
    for correction in (row for history in operations.values() for row in history
                       if row["msg"] == "manual_correction_completed" and row.get("old_tmdb_id") == 0):
        filename = correction.get("file_key")
        auto = units_by_file.get(filename)
        if not auto:
            continue
        kind, identity = correction.get("new_media_type"), correction.get("new_tmdb_id")
        typed = f"{kind}:{identity}"
        manual = []
        for history in searches_by_file[filename]:
            if history[-1]["line"] > correction["line"]:
                continue
            final = next(row for row in history if row["msg"] == "candidate_search_completed")
            relevant = [row for row in history if row.get("tmdb_id") == identity and row.get("media_type") == kind]
            matching_attempts = {row.get("search_attempt_id") for row in relevant if row["msg"] == "candidate_search_row"}
            query_rows = [row for row in history if row["msg"] == "tmdb_search_started"]
            manual.append({"line": final["line"], "rank": next((row["rank"] for row in relevant
                                                                 if row["msg"] == "candidate_search_rank"), None),
                           "queries": keys(history),
                           "matching_search_lines": [row["line"] for row in query_rows
                                                     if row.get("search_attempt_id") in matching_attempts]})
        parse = next(row for row in auto if row["msg"] == "filename_parsed")
        results.append({"title": parse["clean_title"], "year": parse["year"], "oracle": typed,
                        "confirmation_line": correction["line"], "manual_attempts": manual,
                        "auto_queries": keys(auto),
                        "auto_seen_lines": [row["line"] for row in auto if typed in (row.get("candidate_ids") or [])
                                            or row.get("tmdb_id") == identity and row.get("media_type") == kind],
                        "auto_decision": [{k: row[k] for k in ("line", "msg", "reason_code", "outcome", "score", "title_evidence") if k in row}
                                          for row in auto if row["msg"] in ("recognition_policy_unresolved", "ai_verification_result")
                                          or row["msg"] == "recognition_candidate_evaluated" and row.get("tmdb_id") == identity
                                          and row.get("media_type") == kind]})
    return {"scan_line": end["line"], "scan_id": end["scan_id"], "cases": results}


if __name__ == "__main__":
    main()
