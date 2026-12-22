"""Audit periodic deadlines against committed rows and independent upstream receipts."""
from bisect import bisect_left, bisect_right
from collections import Counter, defaultdict
import math
import re
import time

from decimal import Decimal
import importlib.util

import lab
from lab import check
import traffic


_spec = importlib.util.spec_from_file_location("fixture", lab.BASE / "mock.py")
fixture = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(fixture)


def quantiles(values):
    v = sorted(values)
    return {f"p{x}": round(v[math.ceil(len(v)*x/100)-1], 3) if v else None for x in (50, 95, 99)}


RUNS = """
SELECT r.id, r.admin_id, r.account_id, r.policy_id, r.version, r.group_id, r.action_id, r.origin, r.sequence,
  r.status, r.reason, r.decision, r.streak, r.lease_until IS NOT NULL leased,
  (extract(epoch FROM r.scheduled_for)*1000000)::bigint due,
  (extract(epoch FROM r.started_at)*1000000)::bigint started,
  (extract(epoch FROM r.latest_start)*1000000)::bigint latest,
  (extract(epoch FROM pg_xact_commit_timestamp(r.xmin))*1000000)::bigint committed,
  (extract(epoch FROM pg_xact_commit_timestamp(er.xmin))*1000000)::bigint answer_at,
  (extract(epoch FROM r.finished_at)*1000000)::bigint finished,
  r.result, er.id report_id, q.numbers, q.status grade, q.called, q.dispatch_uncertain,
  q.error_code, q.expected, q.circles, q.stars, q.answer, q.input_tokens, q.output_tokens,
  q.output, q.prompt, b.state reservation,
  (er.status='completed' AND er.planned=1 AND er.mode=v.config->>'mode' AND q.kind=er.mode
    AND er.model=v.config->>'model' AND er.upstream_model=er.model AND q.model=er.upstream_model
    AND er.effort='medium' AND q.effort=er.effort AND q.version='candy-v1'
    AND er.created_at>=r.scheduled_for AND r.started_at<=r.latest_start
    AND r.finished_at>=er.updated_at AND r.finished_at<r.window_end
    AND er.admin_id=r.admin_id AND er.account_id=r.account_id
    AND NOT EXISTS(SELECT 1 FROM candy_evaluation_rounds x WHERE x.report_id=er.id AND x.number<>1)
  ) linked
FROM candy_monitor_runs r
JOIN candy_monitor_revisions v ON v.policy_id=r.policy_id AND v.version=r.version
LEFT JOIN candy_evaluation_reports er ON er.id=r.report_id AND er.monitor_run_id=r.id
LEFT JOIN candy_evaluation_rounds q ON q.report_id=er.id AND q.number=1
LEFT JOIN candy_monitor_reservations b ON b.run_id=r.id AND b.number=1 AND b.account_id=r.account_id
 AND b.policy_id=r.policy_id AND b.continuous
ORDER BY r.id"""

EVENTS = """
SELECT e.id,e.kind,e.reason,e.policy_id,e.account_id,e.action_id,e.run_id,
       e.xmin::text AS xid,e.admin_id,e.detail->'group_id' AS group_id,
       e.detail->'target_group_id' AS target_group_id,
       (extract(epoch FROM pg_xact_commit_timestamp(e.xmin))*1000000)::bigint committed,
       e.detail->'evidence_run_ids' ids,e.detail->>'revision' version,e.detail->>'control_kind' control
FROM candy_monitor_events e WHERE kind IN ('removed','restored','protected','taken_over') ORDER BY e.id"""


def load_profile(lab):
    # Only query shapes and aggregate times; never store SQL with literals.
    rows = lab.rows("""
        SELECT queryid::text id, left(regexp_replace(query,'[[:space:]]+', ' ', 'g'),205) q,
          calls,plans,round(total_plan_time::numeric,3) plan_ms,
          round(total_exec_time::numeric,3) exec_ms,rows affected,shared_blks_read reads,
          temp_blks_written spills,wal_bytes
        FROM pg_stat_statements WHERE dbid=(SELECT oid FROM pg_database WHERE datname=current_database())
          AND query NOT LIKE '%pg_stat_statements%' ORDER BY total_exec_time+total_plan_time DESC""")
    for r in rows:
        r["q"] = re.sub(r"'[^']*'|[A-Za-z0-9_-]{40,}", "?", r["q"])
    return rows


def ledger(lab, business):
    # Verify actual receipt identities and billing, including completions during drain.
    ok = {r["serial"]: r for r in business if not r["error"]}
    for _ in range(25):
        if int(lab.sql("SELECT count(*) FROM usage_logs")) >= len(ok):
            break
        time.sleep(.3)
    n = lab.options.accounts + (lab.options.action != "none")
    summary = lab.rows(f"""
        SELECT count(*) rows, count(DISTINCT request_id) request_ids,
          sum(input_tokens) input_tokens,sum(output_tokens) output_tokens,
          sum(actual_cost)::text billed,
          (SELECT ({lab.start_balance}::numeric-balance)::text FROM users WHERE id={lab.uid}) debited,
          (SELECT count(*) FROM usage_billing_dedup) dedup,
          count(*) FILTER(WHERE model='gpt-5.4' AND coalesce(nullif(upstream_model,''),model)='gpt-5.4'
              AND user_id={lab.uid} AND group_id={lab.biz_group} AND api_key_id={lab.key_id}
              AND account_id BETWEEN 1 AND {n} AND input_tokens=23 AND output_tokens=7) valid
        FROM usage_logs""")[0]
    records = lab.rows("""SELECT substring(upstream_request_id from '^load-([1-9][0-9]{0,8})$')::bigint serial,
                                  stream,account_id,actual_cost::text cost FROM usage_logs ORDER BY id""")
    summary["matched"] = (summary["request_ids"] == summary["rows"] == summary["valid"] == len(ok)
                          and {x["serial"]: x["stream"] for x in records} ==
                              {k: v["stream"] for k,v in ok.items()})
    return summary, records



def proves(run, receipt, question):
    """Cross-check durable evidence, the independently solved question and the actual dispatch."""
    score = run["result"] or {}
    if not (run["status"] == "completed" and run["linked"] and run["called"]
            and not run["dispatch_uncertain"] and not run["error_code"]
            and run["reservation"] == "confirmed" and run["report_id"]
            and run["answer_at"] and run["committed"] and receipt and receipt["end_us"]
            and receipt["kind"] == "calls" and receipt["profile"] == "apikey"
            and run["started"] <= run["latest"] and receipt["end_us"] <= run["finished"]
            and run["due"] <= run["started"] <= receipt["begin_us"] <= receipt["end_us"]
            <= run["answer_at"] <= run["committed"]
            and run["finished"] <= run["committed"] and run["policy_id"] == run["version"] == 1):
        return False
    match = fixture.QUESTION.fullmatch(run["prompt"] or "")
    if not match:
        return False
    numbers = list(map(int, match.groups()))
    circles, stars = fixture.solve(numbers)
    total = circles + stars
    if not (numbers == run["numbers"] == receipt["numbers"]
            and (question != "fixed" or numbers == [7, 9, 8, 7, 6, 4])
            and str(run["account_id"]) == receipt["account"]
            and run["expected"] == receipt["expected"] == total
            and run["circles"] == receipt["circles"] == circles
            and run["stars"] == receipt["stars"] == stars
            and run["input_tokens"] == 160 and run["output_tokens"] == 107
            and receipt["model"] == "gpt-6.1-sol" and receipt["effort"] == "medium"
            and not receipt["tools"] and not receipt["context"] and not receipt.get("cancelled")):
        return False
    output = run["output"] or ""
    answer = re.search(r"(?:^|\n)FINAL_ANSWER: ([0-9]+)\Z", output)
    if not (answer and output.count("FINAL_ANSWER") == 1 and answer[1] == run["answer"]
            and receipt["mode"] in ("correct", "incorrect", "slow", "late", "json")
            and output == fixture.answer(receipt)):
        return False
    correct = int(answer[1]) == total
    expected = dict(run_id=run["id"], report_id=run["report_id"], planned=1, calls=1,
                    model=receipt["model"], upstream_model=receipt["model"], effort=receipt["effort"],
                    mode=question, status="completed", scored=1, correct=int(correct),
                    incorrect=int(not correct), ungradable=0, failed=0, dispatch_uncertain=0,
                    cancelled=0, reason="")
    return (run["grade"] == ("correct" if correct else "incorrect")
            and all(score.get(k) == v for k, v in expected.items()))


def business_stats(result):
    a, start, end = result["options"], result["start"], result["end"]
    rows, ledger, upstream = result["business"], result["ledger"], result["upstream"]
    timed = [r for r in rows if start <= result["business_begin"] + r["i"]/a["rps"] < end]
    check(len(timed) == a["rps"]*a["cycles"]*a["interval"], "incomplete offered business load")
    ok = traffic.stats(timed)
    ok["all_errors"] = len([r for r in rows if r["error"]])
    ok["all_requests"] = len(rows)
    ok["overlap"] = upstream["normal_overlap"]
    ok["all_upstream"] = upstream["normal_count"]
    debit = Decimal(ledger["debited"] or 0)
    paid = Decimal(ledger["billed"] or 0)
    if a["mode"] == "standard":
        # Embedded gpt-5.4 price at this revision, $2.50/$15 per million,
        # 23 uncached input and 7 output tokens, multiplier one.
        price = Decimal("0.0001625")
        billing = (debit == paid == price*ledger["rows"] and debit > 0
                   and all(Decimal(r.get("cost", str(price))) == price for r in result["usage"])
                   and ledger["dedup"] == ledger["rows"])
    else:
        billing = debit == ledger["dedup"] == 0
    n, usage = ledger["rows"], result["usage"]
    if "harness" in result:
        billing = billing and "normal_receipts" in upstream and all("cost" in r for r in usage)
    accounts = a["accounts"] + (a["action"] != "none")
    sequence = {r["serial"]: r["stream"] for r in rows if not r["error"]}
    receipts = {r["serial"]: r["stream"] for r in usage}
    ok["ledger_ok"] = bool(
        ledger["matched"] and billing and n == upstream["normal_count"] == ledger["request_ids"]
        == ledger["valid"] == len(sequence) == len(usage) and n + ok["all_errors"] == len(rows)
        and ledger["input_tokens"] == 23*n and ledger["output_tokens"] == 7*n
        and all(1 <= r["account_id"] <= accounts for r in usage)
        and sorted(r["i"] for r in rows) == list(range(len(rows)))
        and all(r["stream"] == bool(r["i"] % 2) for r in rows)
        and set(sequence) == set(range(1, n+1)) and sequence == receipts)
    if "normal_receipts" in upstream:
        ok["routes"] = audit_routes(result, timed)
        ok["ledger_ok"] &= ok["routes"]["matched"]
    return ok


def audit_routes(result, timed):
    """Count real upstream interval intersections. In-flight ordinary traffic
    that began before a pause is not a new routing decision after the pause."""
    upstream = result["upstream"]
    receipts = upstream["normal_receipts"]
    by_id = {r["sequence"]: r for r in receipts}
    usage = result["usage"]
    matched = (len(by_id) == len(receipts) == len(usage) and not upstream.get("normal_overflow")
               and all(x["end_us"] and x["end_us"] >= x["begin_us"] and not x.get("cancelled")
                       for x in receipts)
               and all(r["serial"] in by_id and str(r["account_id"]) == by_id[r["serial"]]["account"]
                       and r["stream"] == by_id[r["serial"]]["stream"] for r in usage))
    if "harness" in result or any("index" in r for r in receipts):
        matched = matched and all(by_id.get(x["serial"], {}).get("index") == x["i"]
                                  for x in result["business"] if not x["error"])
    if not matched:
        return dict(matched=False)
    checks = defaultdict(list)
    for req in upstream["requests"]:
        if req["end_us"]:
            checks[req["account"]].append(req)
    starts = {k: sorted(v["begin_us"] for v in group) for k, group in checks.items()}
    ends = {k: sorted(v["end_us"] for v in group) for k, group in checks.items()}
    both, simultaneous = set(), set()
    all_starts = sorted(x for group in starts.values() for x in group)
    all_ends = sorted(x for group in ends.values() for x in group)
    active = {r["serial"]: r for r in timed if not r["error"]}
    for serial in active:
        r = by_id[serial]
        who = r["account"]
        if bisect_left(all_starts, r["end_us"]) > bisect_right(all_ends, r["begin_us"]):
            simultaneous.add(serial)
        if bisect_left(starts.get(who, []), r["end_us"]) > bisect_right(ends.get(who, []), r["begin_us"]):
            both.add(serial)
    # Report both observed arrivals and requests whose planned issue time
    # itself fell strictly inside the committed global pause.
    paused_arrivals = paused_issued = backup = 0
    restored = {v["action_id"]: v["committed"] for v in result["events"] if v["kind"] == "restored"}
    for event in result["events"]:
        if event["kind"] != "removed" or event["control"] != "pause":
            continue
        first, last = event["committed"], restored.get(event["action_id"], float("inf"))
        for serial, client in active.items():
            r = by_id[serial]
            if first < r["begin_us"] < last:
                if r["account"] != str(event["account_id"]):
                    backup += 1
                    continue
                paused_arrivals += 1
                offset = result["business_begin"] + client["i"]/result["options"]["rps"] - result["start"]
                if result["anchor"] + offset*1e6 > first:
                    paused_issued += 1
    return dict(matched=not paused_issued, overlap=len(simultaneous), same_account=len(both),
                same_account_ms=quantiles(active[s]["latency_ms"] for s in both),
                paused_arrivals=paused_arrivals, paused_issued=paused_issued, backup=backup)


def seen_receipts(rows, receipts):
    # This fixture uses one policy and at most one in-flight check per account.
    # Associate by exact account, dispatch interval and question. Ambiguity
    # never counts as evidence. Control actions use DB run IDs only.
    by_account = defaultdict(list)
    for receipt in receipts:
        by_account[receipt["account"]].append(receipt)
    matched = {}
    used = Counter()
    for row in rows:
        if not (row["started"] and row["finished"]):
            continue
        same = [x for x in by_account[str(row["account_id"])]
                if row["started"] <= x["begin_us"] <= row["finished"] and x["numbers"] == row["numbers"]]
        if len(same) == 1:
            matched[row["id"]] = same[0]
            used[same[0]["sequence"]] += 1
    return {k: v for k, v in matched.items() if used[v["sequence"]] == 1}


def in_flight(receipts):
    # Verify concurrency from real transport intervals, independently of
    # database leases. Endpoint ties are releases before new admissions.
    events = []
    for req in receipts:
        start, end = req.get("begin_us"), req.get("end_us")
        if not start or not end or end < start:
            return dict(complete=False)
        if start == end:
            continue
        events.extend(((start, 1, req["account"]), (end, -1, req["account"])))
    active = Counter()
    total = peak = repeat = 0
    for _, delta, who in sorted(events):
        total += delta
        active[who] += delta
        repeat += int(delta > 0 and active[who] > 1)
        peak = max(total, peak)
    return dict(complete=not total, peak=peak, overlapping_checks_for_same_account=repeat)


def audit_faults(result, dispatches):
    """A fault must not contribute a grade, a streak or an action, even if
    it is already excluded from the throughput numerator."""
    contract = {"timeout": "timeout", "rate_limited": "rate_limited",
                "server_error": "upstream_error", "ungradable": "ungradable"}
    contract.update(dict.fromkeys(fixture.LIMITS, "rate_limited"))
    seen, violations = Counter(), Counter()
    used = {v for e in result["events"] for v in [e.get("run_id"), *(e.get("ids") or [])]}
    for row in result["runs"]:
        cause = dispatches.get(row["id"], {}).get("mode")
        if cause not in contract:
            continue
        seen[cause] += 1
        ungraded = cause == "ungradable"
        reason = contract[cause]
        score = row["result"] or {}
        if not (row["grade"] == ("ungradable" if ungraded else "failed")
                and row["status"] == ("completed" if ungraded else "failed")
                and row["reason"] == reason and row["error_code"] == ("" if ungraded else reason)
                and score.get("scored") == score.get("correct") == score.get("incorrect") == 0
                and score.get("failed") == int(not ungraded) and score.get("ungradable") == int(ungraded)
                and row["decision"] == "none" and row["streak"] == 0 and row["id"] not in used):
            violations[cause] += 1
    return dict(checked=dict(seen), violations=dict(violations))


def analyze(result):
    a, anchor = result["options"], result["anchor"]
    up, runs = result["upstream"], result["runs"]
    expected = a["budget"]
    step = a["interval"] * 1_000_000
    seconds = a["cycles"] * a["interval"]
    check(expected == (0 if a["off"] else a["accounts"] * a["cycles"]), "wrong denominator")
    check(len(up["requests"]) == up["calls"] and up["calls"] <= expected == up["call_budget"],
          "missing receipts or changed budget")
    check(up["script"] == a["script"].split(","), "wrong upstream script")
    target = a.get("script_account", 0)
    check(up.get("script_account", 0) == target, "wrong scripted account")
    ordinal = 0
    for i, receipt in enumerate(up["requests"]):
        mode = "correct"
        if not target or receipt["account"] == str(target):
            mode = up["script"][ordinal % len(up["script"])]
            ordinal += 1
        check(receipt["sequence"] == i + 1 and receipt["mode"] == mode, "unexpected receipt order")
    slots = defaultdict(list)
    for run in runs:
        slots[run["account_id"], run["due"]].append(run)
    reports = Counter(x["report_id"] for x in runs)
    ids = Counter(x["id"] for x in runs)
    dispatches = seen_receipts(runs, up["requests"])
    cycle = [0] * a["cycles"]
    per_account, misses, grades, valid = Counter(), Counter(), Counter(), set()
    delay = defaultdict(list)
    for i in range(0 if a["off"] else a["cycles"]):
        due = anchor + i * step
        for account in range(1, a["accounts"] + 1):
            slot = slots.pop((account, due), [])
            if len(slot) != 1:
                misses["duplicate" if slot else "absent"] += 1
                continue
            row = slot[0]
            receipt = dispatches.get(row["id"])
            if ids[row["id"]] != 1 or not proves(row, receipt, a["question"]) or reports[row["report_id"]] != 1:
                misses[row["status"] + "/" + (row["error_code"] or row["reason"] or row["grade"] or "?")] += 1
                continue
            valid.add(row["id"])
            spans = (("queue", due, row["started"]), ("dispatch", row["started"], receipt["begin_us"]),
                     ("upstream", receipt["begin_us"], receipt["end_us"]),
                     ("commit", receipt["end_us"], row["committed"]), ("total", due, row["committed"]))
            for name, first, last in spans:
                delay[name].append((last-first)/1000)
            if row["committed"] >= due + step:
                misses["late"] += 1
                continue
            grades[row["grade"]] += 1
            cycle[i] += 1
            per_account[account] += 1
    # A scan can win the row lock against the stop at the *next* boundary.
    # Record such rows separately only when there was no claim, authorization
    # or dispatch. They cannot contribute any result to the measured window.
    boundary = 0
    if not a["off"]:
        for account in range(1, a["accounts"]+1):
            key = (account, anchor+step*a["cycles"])
            extra = slots.get(key, [])
            if len(extra) == 1:
                row = extra[0]
                if (row["status"] == "cancelled" and row["reason"] == "emergency_stop"
                        and row["started"] is None and row["report_id"] is None
                        and row["reservation"] is None and not row["called"]):
                    del slots[key]
                    boundary += 1
    total = sum(cycle)
    unsettled = sum(bool(x.get("leased") or x["status"] in ("pending", "running", "cancelling")) for x in runs)
    uncertain = sum(x["reservation"] == "uncertain" for x in runs)
    check(total + sum(misses.values()) == expected, "unaccounted slots")
    sql = result["sql"]
    db = {k: round(sum(x[k] for x in sql), 3) for k in ("calls", "plans", "plan_ms", "exec_ms", "wal_bytes")}
    if "sqlstate" in result:
        db["sqlstate"] = result["sqlstate"]
    calls = up["calls"]
    flight = in_flight(up["requests"])
    total_cpu = sum(x["cpu_cores"] for k, x in result["resources"].items() if k != "mock")
    business = business_stats(result)
    out = dict(options=a, anchor_offset_ms=(anchor-result["save_at"])/1000, preview_ms=result.get("preview_ms"),
               enable_ms=result.get("enable_ms"), seconds=seconds, expected=expected, verified=len(valid),
               on_time=total, per_min=round(total*60/seconds, 3), by_cycle=cycle,
               covered=sum(n == a["cycles"] for n in per_account.values()), grade=dict(grades),
               missed=dict(misses), off_grid=sum(map(len, slots.values())), boundary_cancelled=boundary,
               calls=calls, cancelled=up["cancelled"], unsettled=unsettled, uncertain=uncertain, flight=flight,
               rejected=up["rejected"], overflow=up["overflow"], calls_without_match=calls-len(dispatches),
               token_budget=267*expected, reserved_tokens=267*calls,
               reported_tokens=sum((x["input_tokens"] or 0)+(x["output_tokens"] or 0) for x in runs),
               latency_ms={k: quantiles(v) for k,v in delay.items()}, business=business, db=db,
               cpu_cores=round(total_cpu, 6), resources=result["resources"],
               total_peak_sum_mib=round(sum(x["peak_working_set_mib"] for k,x in
                                            result["resources"].items() if k != "mock"), 2))
    out["clean"] = (not slots and not unsettled and not uncertain and calls == len(dispatches)
                    and flight["complete"] and flight["peak"] <= a["concurrency"]
                    and not flight["overlapping_checks_for_same_account"]
                    and not up["rejected"] and not up["overflow"] and business["ledger_ok"]
                    and not business["all_errors"] and up["received"] == calls + up["normal_count"]
                    and 0 <= up["normal_overlap"] <= (up["normal_count"] if calls else 0)
                    and not up["active_checks"] and not up["active_normal"]
                    and abs(result["clock_delta_ms"]) < 50)
    out["faults"] = audit_faults(result, dispatches)
    if out["faults"]["violations"]:
        out["clean"] = False
    if "profile_end" in result:
        out["db"]["profile_seconds"] = round(result["profile_end"]-result["profile_reset"], 3)
    if "controls" in result:
        import actions
        out["actions"] = actions.analyze(result, valid)
        out["clean"] = out["clean"] and out["actions"]["valid"]
    elif a["action"] == "none" and result.get("events"):
        out["clean"] = False
    out["full_coverage"] = bool(not a["off"] and out["clean"] and expected == total == calls
                                and not out["calls_without_match"] and not out["cancelled"]
                                and not out.get("actions", {}).get("incomplete"))
    return out
