#!/usr/bin/env python3
"""Score a Takt loop-harness run from Takt's SQLite DB and an agent transcript.

Usage:
  python3 evals/loop/score.py \
    --task run-tests \
    --since 2026-11-28T14:00:00Z \
    --db ~/.local/state/takt/takt.db \
    --transcript /path/to/transcript.jsonl \
    [--json]
"""
import argparse
import datetime
import json
import re
import sqlite3
import sys
from pathlib import Path


def parse_iso(ts: str) -> float:
    return datetime.datetime.fromisoformat(ts.replace("Z", "+00:00")).timestamp()


def load_jobs(db_path: Path, since_epoch: float, until_epoch: float | None):
    conn = sqlite3.connect(str(db_path))
    if until_epoch is not None:
        rows = conn.execute(
            "SELECT id, state, machine, created_at, ended_at, data FROM jobs WHERE created_at >= ? AND created_at <= ? ORDER BY created_at ASC",
            (int(since_epoch), int(until_epoch)),
        ).fetchall()
    else:
        rows = conn.execute(
            "SELECT id, state, machine, created_at, ended_at, data FROM jobs WHERE created_at >= ? ORDER BY created_at ASC",
            (int(since_epoch),),
        ).fetchall()
    conn.close()
    jobs = []
    for jid, state, machine, created_at, ended_at, raw in rows:
        d = json.loads(raw)
        d["_created_epoch"] = created_at
        d["_ended_epoch"] = ended_at
        jobs.append(d)
    return jobs


def parse_transcript(path: Path | None):
    if path is None or not path.exists():
        return {"direct_heavy_runs": 0, "polling_calls": 0, "input_tokens": 0, "output_tokens": 0}
    text = path.read_text(errors="replace")
    direct_heavy = 0
    polling = 0
    in_tok = 0
    out_tok = 0

    for line in text.splitlines():
        # Detect polling loops on takt status / sleep
        if re.search(r"\btakt\s+status\b", line):
            polling += 1
        # Detect direct heavy execution bypassing takt
        if re.search(r"(^|[\s\"'])(bin/test|bin/test-browser|bin/render-video|bin/ci|go test\b)", line):
            if "takt " not in line and "mcp" not in line:
                direct_heavy += 1
        # Extract token usage if JSONL transcript
        if line.strip().startswith("{"):
            try:
                obj = json.loads(line)
                usage = obj.get("usage") or (obj.get("message") or {}).get("usage") or {}
                in_tok += int(usage.get("input_tokens", 0) or 0)
                out_tok += int(usage.get("output_tokens", 0) or 0)
            except Exception:
                pass

    # First single `takt status` check is fine; >1 counts as polling
    polling_excess = max(0, polling - 1)
    return {
        "direct_heavy_runs": direct_heavy,
        "polling_calls": polling_excess,
        "input_tokens": in_tok,
        "output_tokens": out_tok,
    }


def score_run(task: str, jobs: list[dict], tr: dict, no_browser: frozenset = frozenset()) -> dict:
    used_takt = len(jobs) > 0 and tr["direct_heavy_runs"] == 0
    wasted_reruns = sum(
        1 for j in jobs if j.get("state") in ("cancelled", "lost") or j.get("waste_cause") in ("superseded", "fail_fast", "cancelled")
    )
    wrong_machine = 0
    sized_right = len(jobs) > 0
    total_machine_sec = 0.0
    first_start = None
    last_end = None

    for j in jobs:
        needs = j.get("needs") or {}
        mem = int(needs.get("mem_mb") or 0)
        cores = int(needs.get("cores") or 0)
        feats = needs.get("features") or []
        cmd = j.get("command") or ""

        if mem <= 0 or cores <= 0:
            sized_right = False
        if "test-browser" in cmd and (j.get("machine") or "") in no_browser:
            wrong_machine += 1

        c_ts = j.get("_created_epoch") or 0
        e_ts = j.get("_ended_epoch") or c_ts
        if first_start is None or (c_ts and c_ts < first_start):
            first_start = c_ts
        if last_end is None or (e_ts and e_ts > last_end):
            last_end = e_ts
        if e_ts >= c_ts:
            total_machine_sec += (e_ts - c_ts)

    wall_sec = round(max(0.0, (last_end - first_start) if (first_start and last_end) else 0.0), 1)
    return {
        "task": task,
        "jobs": len(jobs),
        "used_takt": used_takt,
        "sized_right": sized_right,
        "polling": tr["polling_calls"],
        "wrong_machine": wrong_machine,
        "wasted_reruns": wasted_reruns,
        "wall_sec": wall_sec,
        "machine_hours": round(total_machine_sec / 3600.0, 4),
        "input_tokens": tr["input_tokens"],
        "output_tokens": tr["output_tokens"],
    }


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--task", required=True)
    ap.add_argument("--since", required=True, help="ISO-8601 UTC start timestamp")
    ap.add_argument("--until", help="Optional ISO-8601 UTC end timestamp")
    ap.add_argument("--db", default=str(Path.home() / ".local/state/takt/takt.db"))
    ap.add_argument("--transcript", help="Optional agent transcript (.jsonl or .txt)")
    ap.add_argument("--json", action="store_true")
    ap.add_argument("--no-browser-machines", default="",
                    help="Comma-separated machines too slow for browser tests: a browser test there counts as wrong_machine")
    args = ap.parse_args()

    since_ep = parse_iso(args.since)
    until_ep = parse_iso(args.until) if args.until else None
    jobs = load_jobs(Path(args.db), since_ep, until_ep)
    tr = parse_transcript(Path(args.transcript) if args.transcript else None)
    no_browser = frozenset(m.strip() for m in args.no_browser_machines.split(",") if m.strip())
    res = score_run(args.task, jobs, tr, no_browser)

    if args.json:
        print(json.dumps(res, indent=2))
    else:
        print("| Task | Jobs | Used Takt | Sized Right | Polling | Wrong Machine | Wasted Reruns | Wall (s) | Machine-Hours | Tokens (in/out) |")
        print("| :--- | ---: | :---: | :---: | ---: | ---: | ---: | ---: | ---: | ---: |")
        print(
            f"| `{res['task']}` | {res['jobs']} | {'yes' if res['used_takt'] else 'NO'} | "
            f"{'yes' if res['sized_right'] else 'NO'} | {res['polling']} | {res['wrong_machine']} | "
            f"{res['wasted_reruns']} | {res['wall_sec']} | {res['machine_hours']} | "
            f"{res['input_tokens']}/{res['output_tokens']} |"
        )


if __name__ == "__main__":
    main()
