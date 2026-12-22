"""Recompute comparable cells from raw files. No engine, service, or network access."""
import argparse
import csv
import gzip
import hashlib
import json
from pathlib import Path
import sys

from lab import check
import proof
import resources


def load(path):
    source = path / "observations.json.gz"
    with gzip.open(source, "rt", encoding="utf8") as f:
        data = json.load(f)
    for name, samples in data["samples"].items():
        actual = resources._summary([r for r in samples if data["start"] <= r["at"] <= data["end"]])
        check(actual == data["resources"][name], f"{path.name}: inconsistent {name} counters")
    row = proof.analyze(data)
    row.update(name=path.name, limits=data["limits"], images=data["images"], utc=data["utc"],
               harness=data.get("harness"),
               sha256=hashlib.sha256(source.read_bytes()).hexdigest())
    return row


def comparable(before, after):
    def config(row):
        return {k: v for k, v in row["options"].items() if k not in ("image", "capture_only")}

    check(before["sha256"] != after["sha256"], "same observation twice")
    check(config(before) == config(after), "workloads differ")
    check(before["limits"] == after["limits"], "resource limits differ")
    check(before["harness"] and before["harness"] == after["harness"], "missing or inconsistent benchmark sources")
    for name in ("mock", "postgres", "redis"):
        check(before["images"][name] == after["images"][name], name+" image differs")
    for key in ("expected", "seconds", "token_budget"):
        check(before[key] == after[key], f"{key} differs")
    for key in ("planned", "all_requests"):
        check(before["business"][key] == after["business"][key], "offered normal load differs")
    # Equal caps do not imply identical consumption. In particular, never
    # describe an unsent or timed-out call as a saving at full coverage.
    return all(before[k] == after[k] for k in ("calls", "reported_tokens"))


def record(row, same_actual):
    b, db, a = row["business"], row["db"], row["options"]
    power = {k: v for k, v in row["resources"].items() if k != "mock"}
    result = dict(name=row["name"], utc=row["utc"], image=a["image"], mode=a["mode"],
                  interval_s=a["interval"], cycles=a["cycles"], accounts=a["accounts"],
                  site_slots=a["concurrency"], account_slots=a["slots"], check_ms=a["check_ms"],
                  rps=a["rps"], business_ms=a["biz_ms"], action=a["action"],
                  scope="explicit" if a["explicit"] else "group", question=a["question"],
                  same_calls_and_reported_tokens=same_actual)
    for key in ("seconds", "expected", "verified", "on_time", "per_min", "covered", "full_coverage",
                "calls", "token_budget", "reserved_tokens", "reported_tokens", "unsettled", "uncertain",
                "clean", "anchor_offset_ms", "preview_ms", "enable_ms"):
        result[key] = row[key]
    result.update(correct=row["grade"].get("correct", 0), incorrect=row["grade"].get("incorrect", 0),
                  late=row["missed"].get("late", 0), misses=json.dumps(row["missed"], sort_keys=True),
                  peak_checks=row["flight"].get("peak"), cpu_cores=row["cpu_cores"],
                  peak_sum_mib=row["total_peak_sum_mib"], query_count=db["calls"],
                  planning_ms=db["plan_ms"], execution_ms=db["exec_ms"], wal_bytes=db["wal_bytes"],
                  read_bytes=sum(v["read_bytes"] for v in power.values()),
                  write_bytes=sum(v["write_bytes"] for v in power.values()),
                  sqlstate=json.dumps(db.get("sqlstate"), sort_keys=True), profile_s=db.get("profile_seconds"),
                  normal_requests=b["planned"], errors=b["errors"], all_errors=b["all_errors"],
                  usage_ok=b["ledger_ok"], same_account=b.get("routes", {}).get("same_account"),
                  normal_during_checks=b.get("routes", {}).get("overlap"))
    for label, values in (("patrol", row["latency_ms"].get("total", {})),
                          ("ordinary", b["latency_ms"]), ("sse_first", b["sse_ttft_ms"]),
                          ("issue_lag", b["lag_ms"])):
        for p in ("p50", "p95", "p99"):
            result[f"{label}_{p}_ms"] = values.get(p)
    result["faults"] = json.dumps(row["faults"], sort_keys=True)
    result["sha256"] = row["sha256"]
    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("dirs", nargs="+", type=Path, help="old new [old new ...]")
    args = parser.parse_args()
    if len(args.dirs) % 2:
        parser.error("provide pairs of directories")
    writer = None
    for old, new in zip(args.dirs[::2], args.dirs[1::2]):
        before, after = load(old), load(new)
        equal = comparable(before, after)
        for row in (before, after):
            fields = record(row, equal)
            if writer is None:
                writer = csv.DictWriter(sys.stdout, fieldnames=list(fields))
                writer.writeheader()
            writer.writerow(fields)


if __name__ == "__main__":
    main()
