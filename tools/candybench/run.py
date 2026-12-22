"""One sealed, fresh benchmark cell, followed by offline audit. Run without -O."""
import argparse
import concurrent.futures
from datetime import datetime, timezone
import gzip
import hashlib
import json
from pathlib import Path
import time

import audit
import lab
import proof
import resources
import traffic


def options():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--image", required=True)
    p.add_argument("--out", required=True, type=Path)
    p.add_argument("--mode", choices=("standard", "shared", "isolated"), default="standard")
    p.add_argument("--accounts", type=int, default=16)
    p.add_argument("--interval", type=int, default=10)
    p.add_argument("--cycles", type=int, default=6)
    p.add_argument("--slots", type=int, default=4)
    p.add_argument("--concurrency", type=int, default=2)
    p.add_argument("--rps", type=int, default=8)
    p.add_argument("--check-ms", type=int, default=550)
    p.add_argument("--biz-ms", type=int, default=120)
    p.add_argument("--action", choices=("none", "pause", "move"), default="none")
    p.add_argument("--passes", type=int, default=1)
    p.add_argument("--failures", type=int, default=1)
    p.add_argument("--script", default="correct,incorrect,correct,correct,correct")
    p.add_argument("--script-account", type=int, default=0,
                   help="Apply script only to this account in its own request order. Other accounts answer correctly.")
    p.add_argument("--question", choices=("fixed", "random"), default="random")
    p.add_argument("--explicit", action="store_true")
    p.add_argument("--off", action="store_true")
    p.add_argument("--capture-only", action="store_true", help="Audit separately with audit.py")
    a = p.parse_args()
    if not (1 <= a.accounts <= (100 if a.explicit else 4000)
            and 0 <= a.script_account <= a.accounts
            and 1 <= a.interval <= 3600 and 1 <= a.cycles and 5 <= a.interval*a.cycles <= 7200
            and 1 <= a.concurrency <= 8 and 1 <= a.passes <= 100 and 1 <= a.failures <= 100
            and 2 <= a.slots <= 32 and 1 <= a.rps <= 40 and 0 <= a.biz_ms <= 2000
            and 0 <= a.check_ms <= 100000 and a.accounts*a.cycles <= 50000
            and (a.action != "move" or (a.mode == "standard" and not a.explicit))):
        p.error("invalid workload")
    if a.rps * (a.interval*a.cycles + 5 + (16 if a.action != "none" else 3)) > 50000:
        p.error("exceeds the disposable normal receipt log")
    a.budget = 0 if a.off else a.accounts*a.cycles
    return a


def wait_until(due):
    while (remaining := due - time.monotonic()) > 0:
        time.sleep(remaining)


def enable(site, form):
    start = time.monotonic()
    row = site.monitor("/policies", form)
    lab.check(row["state"] == "enabled" and row["id"] == row["version"] == 1, "unexpected policy")
    activation = (time.monotonic()-start)*1000
    # The first active schedule may await control registration. Never derive
    # the denominator from how many jobs were enqueued or finished.
    for _ in range(60):
        due = site.sql("""SELECT (extract(epoch FROM min(t))*1000000)::bigint FROM
            (SELECT min(scheduled_for) t FROM candy_monitor_runs
             UNION ALL SELECT min(next_due) t FROM candy_monitor_targets) s""")
        if due:
            return int(due), activation
        time.sleep(.25)
    raise RuntimeError("no scheduling anchor")


def harness_hashes():
    sources = [lab.HERE / name for name in ("run.py", "lab.py", "upstream.py", "resources.py",
               "traffic.py", "actions.py", "proof.py")] + [lab.BASE / "mock.py", lab.BASE / "compose.yaml"]
    return {p.name: hashlib.sha256(p.read_bytes()).hexdigest() for p in sources}


def capture(site, a):
    seconds = a.interval*a.cycles
    result = {"options": {k:v for k,v in vars(a).items() if k != "out"},
              "limits": lab.LIMITS, "images": site.images, "utc": datetime.now(timezone.utc).isoformat()}
    if a.action != "none" and not a.off:
        import actions
        actions.setup(site)
    if not a.off:
        site.activate()
    site.mock(*a.script.split(","))
    print("Fixed quotas verified, preparing traffic", flush=True)
    # A fixed number of business requests includes a lead-in and drain on both
    # builds. The measured subset is exactly rps * cycles * interval.
    lead, tail = 5, (16 if a.action != "none" else 3)
    with resources.Sampler(site.ids, lead+seconds+tail+50, env=lab.engine_env()) as sampler, \
            concurrent.futures.ThreadPoolExecutor(max_workers=1) as pool:
        begin = time.monotonic() + .2
        business = pool.submit(traffic.run, site.port, site.key, a.rps, seconds+lead+tail, begin)
        wait_until(begin+2)
        if not a.off:
            before = time.monotonic()
            form = site.prepare()
            result["preview_ms"] = (time.monotonic()-before)*1000
        wait_until(begin+lead-.35)
        result["profile_reset"] = float(site.sql(
            "SELECT extract(epoch from clock_timestamp()) FROM pg_stat_statements_reset()"))
        wait_until(begin+lead)
        wall, mono = time.time_ns()//1000, time.monotonic()
        result["save_at"] = wall
        if a.off:
            result["anchor"] = wall
        else:
            result["anchor"], result["enable_ms"] = enable(site, form)
        start = mono+(result["anchor"]-wall)/1e6
        end = start+seconds
        lab.check(start >= begin+1 and end < begin+seconds+lead+tail-1, "outside business window")
        print(f"Measuring {a.accounts} targets for {seconds}s, activation offset {start-mono:.3f}s", flush=True)
        # Leave a small guard before the next tick, counting all in-flight
        # cancellations as misses. Never send an extra patrol after the budget.
        wait_until(end-.020)
        result["clock_delta_ms"] = ((time.time_ns()//1000-wall)/1e6 - (time.monotonic()-mono))*1e3
        if not a.off:
            stopped = site.monitor("/emergency-stop", {})
            lab.check(not stopped["enabled"], "site stop failed")
        result["sql"] = proof.load_profile(site)
        result["profile_end"] = float(site.sql("SELECT extract(epoch from clock_timestamp())"))
        rows = business.result()
        result["business_begin"] = begin
        result["start"] = start
        result["end"] = end
        result["business"] = rows
    result["samples"] = sampler.rows
    result["resources"] = sampler.summary(start, end)
    for _ in range(25):
        if site.sql("""SELECT count(*) FROM candy_monitor_runs
                        WHERE status IN ('pending','running','cancelling') OR lease_until IS NOT NULL""") == "0":
            break
        time.sleep(.2)
    result["sqlstate"] = lab.database_errors(site.ids["postgres"], result["profile_reset"])
    result["runs"] = site.rows(proof.RUNS)
    result["events"] = site.rows(proof.EVENTS)
    if a.action != "none" and not a.off:
        result["controls"] = actions.capture(site)
    result["ledger"], result["usage"] = proof.ledger(site, rows)
    result["upstream"] = site.mock()
    result["upstream"].pop("accounts", None)
    return result


def main():
    a = options()
    a.out.mkdir(exist_ok=False, mode=0o700, parents=True)
    hashes = harness_hashes()
    with lab.disposable(a) as site:
        result = capture(site, a)
    lab.check(hashes == harness_hashes(), "benchmark sources changed during capture")
    result["harness"] = hashes
    # Publish observations only after the no-restart/OOM checks and teardown.
    with gzip.open(a.out/"observations.json.gz", "xt", encoding="utf8") as output:
        json.dump(result, output, ensure_ascii=False, separators=(",", ":"))
    if a.capture_only:
        return
    summary = audit.audit(a.out, save=True)
    print(json.dumps(summary, ensure_ascii=False))


if __name__ == "__main__":
    main()
