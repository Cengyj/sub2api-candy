"""Independently re-audit one or more run directories. Never connects to a service."""
import argparse
import gzip
import hashlib
import json
from pathlib import Path

import proof


def audit(directory, save=False):
    source = directory / "observations.json.gz"
    with gzip.open(source, "rt", encoding="utf8") as f:
        summary = proof.analyze(json.load(f))
    summary["sha256"] = hashlib.sha256(source.read_bytes()).hexdigest()
    if save:
        path = directory / "summary.json"
        with path.open("x", encoding="utf8") as report:
            json.dump(summary, report, indent=2, ensure_ascii=False)
            report.write("\n")
    return summary


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--save", action="store_true", help="Write new summary.json without overwriting")
    parser.add_argument("dirs", nargs="+", type=Path)
    args = parser.parse_args()
    print("name slots verified on_time per_min full calls SQL cpu p95_biz p99_biz errors ok misses")
    for directory in args.dirs:
        row = audit(directory, args.save)
        biz = row["business"]
        print(directory.name, row["expected"], row["verified"], row["on_time"], row["per_min"],
              row["covered"], row["calls"], row["db"]["calls"], round(row["cpu_cores"], 3),
              *(round(biz["latency_ms"][k] or 0, 2) for k in ("p95", "p99")),
              biz["errors"], row["clean"], row["missed"])


if __name__ == "__main__":
    main()
