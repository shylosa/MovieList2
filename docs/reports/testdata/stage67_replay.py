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
STAGE675_REVIEWED = "cf230bb0bf377dc4c3d26e7584e08d570bc5331d"
HERE = Path(__file__).resolve().parent
REPO = HERE.parents[2]


def baseline_copy(destination, revision):
    changes = dict(line.split("\t", 1)[::-1] for line in subprocess.check_output(
        ["git", "diff", "--name-status", "--no-renames", revision], cwd=REPO, text=True,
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
    paths.update(path for path in changes if path.endswith(".go"))
    for relative in sorted(paths - untracked):
        if changes.get(relative) == "A":
            continue
        target = destination / relative
        target.parent.mkdir(parents=True, exist_ok=True)
        if relative == "frontend/dist/index.html":
            target.write_text("<!doctype html>", encoding="utf-8")
        elif relative in changes:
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
    mode.add_argument("--regression-fix", action="store_true", help="Compare Stage 6/7.4, reviewed 6/7.5 and working tree")
    parser.add_argument("--controlled-only", action="store_true", help="Repeat only the AI and manual fixtures")
    parser.add_argument("--recorded-log", type=Path, help="Reconstruct supported AI response shapes from the latest completed scan")
    parser.add_argument("--resume-regression", type=Path, help="Aggregate completed raw outputs from a regression-fix run")
    args = parser.parse_args()
    if args.resume_regression and not args.regression_fix:
        parser.error("--resume-regression requires --regression-fix")
    args.prioritization |= args.regression_fix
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
    work = args.resume_regression or Path(tempfile.mkdtemp(prefix="movielist-stage67-"))
    print(f"Offline replay output: {work}", flush=True)
    baseline = work / "A"
    if not args.resume_regression:
        baseline_copy(baseline, revision)
    sources = {"A": baseline, "B": REPO}
    if args.regression_fix:
        reviewed = work / "B"
        if not args.resume_regression:
            baseline_copy(reviewed, STAGE675_REVIEWED)
        sources.update(B=reviewed, C=REPO)
    env = os.environ | {"GOFLAGS": "", "GOPROXY": "off", "GOSUMDB": "off", "GOTOOLCHAIN": "local", "GOWORK": "off"}
    env.setdefault("GOCACHE", str(work / "go-cache"))
    all_results = {"baseline_revision": revision}
    if args.regression_fix:
        all_results["reviewed_revision"] = STAGE675_REVIEWED
        all_results["review_regressions"] = review_regressions(work, sources, env, replay, args.resume_regression)

    def run(command, source):
        if not args.resume_regression:
            subprocess.run(command, cwd=source, env=env, check=True)

    def save_fixture(path, data):
        if args.resume_regression:
            if replay.read(path) != data:
                raise ValueError(f"replay fixture changed: {path.name}")
        else:
            replay.write(path, data)

    if args.stabilization or quality:
        tape = HERE / "stage672_ai_shapes.json"
        if args.recorded_log:
            tape = work / tape.name
            save_fixture(tape, recorded_shapes(args.recorded_log))
        env["MOVIELIST_STAGE672_AI_SHAPES"] = str(tape)
        env["MOVIELIST_STAGE672_FIXTURES"] = "1"
        all_results["recorded_ai_contract"] = {}
    for dataset in (() if args.controlled_only else ("composite", "synthetic")):
        folder = work / dataset
        folder.mkdir(exist_ok=bool(args.resume_regression))
        cases, responses, source_counts = replay.fixtures(dataset)
        save_fixture(folder / "cases.json", cases)
        save_fixture(folder / "responses.json", responses)
        recorder = folder / "recorder.go"
        recorder_source = replay.recorder(dataset == "synthetic")
        if args.regression_fix:
            recorder_source = recorder_source.replace("Missing []string", "Missing []string\n\tB1 string")
            recorder_source = recorder_source.replace("m, err := a.db.GetMovieByFilename",
                                                      "m, hint, err := a.db.GetMovieAndReviewCandidate")
            recorder_source = recorder_source.replace("obs.ID, obs.Type, obs.Review, obs.Reason =",
                'if hint.TMDBID > 0 { obs.B1 = fmt.Sprintf("%s:%d", hint.MediaType, hint.TMDBID) }\n\t\t'
                "obs.ID, obs.Type, obs.Review, obs.Reason =")
            recorder_source = recorder_source.replace('"errors"', '"errors"\n\t"fmt"', 1)
        recorder.write_text(recorder_source, encoding="utf-8")
        outcomes = {}
        for label, source in sources.items():
            overlay = folder / f"{label}.json"
            replay.write(overlay, {"Replace": {str(source / "stage67_recorder_test.go"): str(recorder)}})
            env.update(MOVIELIST_REVERSE_AB_DIR=str(folder), MOVIELIST_REVERSE_AB_LABEL=label)
            run(["go", "test", "-overlay", str(overlay), ".", "-run", "^TestReverseLiveABRecorder$", "-count=1"], source)
            outcomes[label] = replay.read(folder / f"results-{label}.json")
        labels = tuple(sources)
        groups = [dict(zip(labels, group, strict=True)) for group in zip(*outcomes.values(), strict=True)]
        pairs = [group for group in groups if not any(row["Missing"] for row in group.values())]
        for group in pairs:
            assert len({(row["Path"], row["Oracle"]) for row in group.values()}) == 1
        fields = ("Type", "ID", "Review", "Reason", "AI")
        metrics = (lambda rows: deterministic_metrics(rows, replay)) if args.regression_fix else replay.metrics
        result = {"cases": len(cases["Cases"]), "paired": len(pairs), "sources": source_counts,
                  **{label: metrics([group[label] for group in pairs]) for label in labels},
                  "changes": [{"file": case_name(group["A"]["Path"]) if args.regression_fix else group["A"]["Path"],
                               "oracle": group["A"]["Oracle"],
                               **{label: {key: row[key] for key in fields} for label, row in group.items()}}
                              for group in pairs if any(len({row[key] for row in group.values()}) > 1 for key in fields)]}
        if quality and dataset == "composite":
            result["unpaired"] = [
                {"file": case_name(group["A"]["Path"]), "oracle": group["A"]["Oracle"],
                 **{f"missing_{label}": row["Missing"] for label, row in group.items()}}
                for group in groups if any(row["Missing"] for row in group.values())
            ]
        all_results[dataset] = result
    all_results["controlled_ai_and_manual"] = {}
    for label, source in sources.items():
        overlay = work / f"{label}-ai.json"
        output = work / f"{label}-ai-results.json"
        replay.write(overlay, {"Replace": {
            str(source / "stage67_recorder_test.go"): str(HERE / "stage67_ai_recorder.go.txt"),
        }})
        env["MOVIELIST_STAGE67_RESULT"] = str(output)
        env["MOVIELIST_STAGE671_FIXTURES"] = "1" if args.recovery or args.stabilization or quality else ""
        env["MOVIELIST_STAGE671_TRACE_DIR"] = str(work / f"{label}-traces") if args.recovery or args.stabilization or quality else ""
        env["MOVIELIST_STAGE672_AI_RESULT"] = str(work / f"{label}-recorded-ai.json")
        run(["go", "test", "-overlay", str(overlay), ".", "-run", "^TestStage67ReplayRecognition$", "-count=1"], source)
        all_results["controlled_ai_and_manual"][label] = replay.read(output)
        if args.stabilization or quality:
            run(["go", "test", "-overlay", str(overlay), ".", "-run", "^TestStage672RecordedAIShapes$", "-count=1"], source)
            all_results["recorded_ai_contract"][label] = replay.read(Path(env["MOVIELIST_STAGE672_AI_RESULT"]))
    if args.recovery or args.stabilization or quality:
        rows = all_results["controlled_ai_and_manual"]
        all_results["controlled_metrics"] = {label: recovery_metrics(items) for label, items in rows.items()}
    if quality:
        all_results["quality_synthetic"] = {}
        env["MOVIELIST_STAGE674_FIXTURES"] = "1" if (args.finalization or args.prioritization) else ""
        env["MOVIELIST_STAGE675_FIXTURES"] = "1" if args.prioritization else ""
        env["MOVIELIST_STAGE675_REGRESSION_FIXTURES"] = "1" if args.regression_fix else ""
        for label, source in sources.items():
            output = work / f"{label}-quality.json"
            env["MOVIELIST_STAGE673_RESULT"] = str(output)
            env["MOVIELIST_STAGE671_TRACE_DIR"] = str(work / f"{label}-quality-traces")
            run(["go", "test", "-overlay", str(work / f"{label}-ai.json"), ".",
                 "-run", "^TestStage673QualityRecovery$", "-count=1"], source)
            all_results["quality_synthetic"][label] = replay.read(output)
            if args.prioritization:
                p675 = work / f"{label}-prioritization.json"
                env["MOVIELIST_STAGE675_RESULT"] = str(p675)
                run(["go", "test", "-overlay", str(work / f"{label}-ai.json"), ".",
                     "-run", "^TestStage675PrioritizationScenarios$", "-count=1"], source)
                all_results["prioritization_scenarios"] = all_results.get("prioritization_scenarios", {})
                all_results["prioritization_scenarios"][label] = replay.read(p675)
        if args.recorded_log:
            all_results["observed_manual_recovery"] = observed_manual_recovery(args.recorded_log)
    if args.finalization or args.prioritization:
        all_results["finalization_metrics"] = {
            label: finalization_metrics(rows) for label, rows in all_results["quality_synthetic"].items()
        }
    if args.regression_fix:
        finalize_regression_artifacts(work, all_results)
    replay.write(work / "comparison.json", all_results)
    if args.regression_fix:
        print(f"Comparison JSON: {work / 'comparison.json'}")
    else:
        print(json.dumps(all_results, indent=2, ensure_ascii=True))


def case_name(path):
    return path.replace("\\", "/").rsplit("/", 1)[-1]


def finalize_regression_artifacts(work, results):
    from collections import Counter

    def unique_object(pairs):
        obj = dict(pairs)
        if len(obj) != len(pairs):
            raise ValueError("duplicate JSON key in replay trace")
        return obj

    diagnostics = {
        "recognition_search_candidate", "recognition_candidate_priority", "recognition_candidate_budget",
        "recognition_candidate_unverified", "recognition_statistical_tiebreaker",
        "recognition_recovery_evidence", "recognition_candidate_evaluated", "recognition_candidate_selected",
        "recognition_vote_count_conflict", "ai_verification_details_started", "ai_hypothesis_ranked",
    }
    sample_cases = {
        "Iz-Tmy-OCR", "Latest-votes-I-See-You", "I-See-You-unverified-missing-votes",
        "Latest-votes-Dom-konca-vremjon-B1",
    }
    counts, sample = Counter(), []
    for label in results["prioritization_scenarios"]:
        for suffix, key in (("traces", "controlled_ai_and_manual"), ("quality-traces", "prioritization_scenarios")):
            folder = work / f"{label}-{suffix}"
            selections = {}
            for path in sorted(folder.glob("*/app.jsonl")):
                lines = path.read_text(encoding="utf-8").splitlines()
                events = [json.loads(line, object_pairs_hook=unique_object) for line in lines]
                counts[label] += len(events)
                selections[path.parent.name] = any(event["msg"] == "recognition_candidate_selected" and
                                                   event.get("statistical_tiebreaker") is True for event in events)
                if label == "C" and suffix == "quality-traces" and path.parent.name in sample_cases:
                    sample.extend(line for line, event in zip(lines, events, strict=True)
                                  if event["msg"] in diagnostics and
                                  (event["msg"] != "recognition_candidate_priority" or event["pool_size"] > 0))
            for row in results[key][label]:
                name = row["Case"] if suffix == "traces" else row["Case"].replace(" ", "-")
                row["Statistical"] = selections[name]
    results["controlled_metrics"] = {
        label: recovery_metrics(rows) for label, rows in results["controlled_ai_and_manual"].items()
    }
    for key, latest in (("prioritization_metrics", False), ("latest_vote_metrics", True)):
        results[key] = {
            label: finalization_metrics([row for row in rows if row["Case"].startswith("Latest votes ") == latest])
            for label, rows in results["prioritization_scenarios"].items()
        }
    (work / "diagnostics.jsonl").write_text("\n".join(sample) + "\n", encoding="utf-8", newline="\n")
    results["diagnostic_events"] = {"full_traces": dict(counts), "saved_sample": len(sample)}


def deterministic_metrics(rows, replay):
    metrics = replay.metrics(rows)
    metrics |= dict.fromkeys(("correct_b1", "wrong_b1", "manual_actions", "statistical_selections", "ai_inference"), 0)
    for row in rows:
        actual = f'{row["Type"]}:{row["ID"]}' if row["ID"] else ""
        if row["B1"]:
            metrics["correct_b1" if row["B1"] == row["Oracle"] else "wrong_b1"] += 1
        events = row["Events"] or []
        blocked = any(event.get("reason_code") == "production_country_ru"
                      and event.get("msg") == "recognition_policy_unresolved" for event in events)
        metrics["manual_actions"] += not blocked and (actual != row["Oracle"] or row["Review"])
        metrics["statistical_selections"] += any(event.get("statistical_tiebreaker") is True
                                                for event in events if event["msg"] == "recognition_candidate_selected")
    return metrics


def review_regressions(work, sources, env, replay, resume):
    historical = (HERE / "stage675_review_test.go.txt").read_text(encoding="utf-8")
    helpers = (REPO / "internal/tmdb/recognition_prioritization_test.go").read_text(encoding="utf-8")
    helpers = helpers[helpers.index("// searchRow"):helpers.index("// TestPrioritizationUnverifiedCompetitorPolicy")]
    results = {}
    for label, source in sources.items():
        fixture = historical
        if label == "A":
            # A has no candidate-pool vote state. Share the fixture builders
            # and omit the assertion that reads the field introduced in B.
            start = fixture.index("func TestReviewStage675InitialUnknownStates")
            end = fixture.index("func TestReviewStage675OCRYearTypedOriginal", start)
            fixture = (fixture[:start] + fixture[end:]).replace('\t"slices"\n', "") + helpers
        test_file = work / f"{label}-review.go"
        test_file.write_text(fixture, encoding="utf-8")
        overlay = work / f"{label}-review.json"
        replay.write(overlay, {"Replace": {str(source / "internal/tmdb/stage675_audit_test.go"): str(test_file)}})
        log = work / f"{label}-review.jsonl"
        stderr = ""
        if not resume:
            run = subprocess.run(["go", "test", "-json", "-overlay", str(overlay), "./internal/tmdb",
                                  "-run", "^TestReviewStage675", "-count=1"], cwd=source, env=env,
                                 check=False, capture_output=True, text=True, encoding="utf-8")
            log.write_text(run.stdout, encoding="utf-8")
            stderr = run.stderr
        events = [json.loads(line) for line in log.read_text(encoding="utf-8").splitlines()]
        tests = {row["Test"]: row["Action"] for row in events if row.get("Test") and row["Action"] in ("pass", "fail")}
        if len([test for test in tests if "/" not in test]) != (4 if label == "A" else 5):
            raise RuntimeError(f"{label} review overlay did not run every test: {stderr}")
        results[label] = tests
    return results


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
        totals["pre_ai_recovery"] += correct and not row["AI"] and row.get("RecoveryResult") == "accepted"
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
        totals["automatic_search_gets"] += row["Search"]
        totals["search_gets"] += row["Search"] + row["ManualSearch"]
        totals["details_gets"] += row["Details"]
        totals["tmdb_gets"] += row["TMDB"]
        totals["elapsed_ms"] += row["ElapsedMS"]
        totals["validations_rejected"] += row["Rejected"]
        totals["statistical_selections"] += row.get("Statistical", False)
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
