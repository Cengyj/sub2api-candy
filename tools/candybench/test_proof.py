"""只用合成的请求、收包与账本复核统计。无需实例或历史采样文件。"""

from copy import deepcopy
import json
import unittest
from unittest.mock import patch

if __package__:
    from . import lab, traffic
    with patch.dict("sys.modules", lab=lab, traffic=traffic):
        from . import proof
else:
    import proof


def fixture(mode="standard", question="fixed"):
    # 两个 3 秒周期，窗口前 5 秒、窗口后 3 秒各自计费。金额纯为虚构。
    opts = dict(accounts=1, action="none", failures=3, passes=3, slots=4, concurrency=2,
                interval=3, cycles=2, budget=2, mode=mode, off=False, explicit=False,
                question=question, rps=2, check_ms=550, biz_ms=120, script="correct,incorrect")
    business = [dict(i=i, serial=i+1, stream=bool(i % 2), latency_ms=125.0,
                     ttft_ms=122.0 if i % 2 else 125.0, lag_ms=1.0, error="") for i in range(28)]
    usage = [dict(account_id=1, serial=r["serial"], stream=r["stream"]) for r in business]
    standard = mode == "standard"
    ledger = dict(rows=28, matched=True, request_ids=28, valid=28, input_tokens=644, output_tokens=196,
                  billed="0.00455", debited="0.00455" if standard else "0", dedup=28 if standard else 0)
    up = dict(received=30, normal_count=28, normal_overlap=2, calls=2, requests=[],
              script=opts["script"].split(","), call_budget=2, rejected=0, overflow=0, cancelled=0,
              active_normal=0, active_checks=0, probes=0, models=0, connectivity=0, late_attempts=0)
    result = dict(options=opts, runs=[], events=[], upstream=up, sql=[], save_at=11990000,
                  anchor=12000000, start=15.0, end=21.0, business_begin=10.0, clock_delta_ms=0,
                  business=business, usage=usage, ledger=ledger,
                  resources={k: dict(cpu_cores=.25, peak_working_set_mib=10)
                             for k in ("app", "postgres", "redis", "mock")})
    for i, grade in enumerate(up["script"]):
        due = result["anchor"] + i * 3000000
        numbers, circles, stars = [7, 9, 8, 7, 6, 4], 9, 12
        if question == "random" and i:
            numbers, circles, stars = [3, 5, 4, 8, 9, 7], 10, 8
        first, second = ("、".join(map(str, shape)) for shape in (numbers[:3], numbers[3:]))
        prompt = (f"袋中有苹果、桃子、西瓜三种口味的糖果。按这一口味顺序，圆形分别有 {first} 颗，五角星形分别有 {second} 颗。"
                  "你能凭触感选择形状，取出前无法辨认口味。取后不放回，必须事先确定两种形状各取多少颗。"
                  "最少共取多少颗，才能保证有两颗形状不同的糖果，其中一颗是苹果味，另一颗是桃子味？"
                  "请说明取法及为什么不能更少。最后一行仅写 FINAL_ANSWER: 后接一个十进制整数，全文只出现一次该标记。")
        receipt = dict(kind="calls", profile="apikey", model="gpt-6.1-sol", effort="medium",
                       sequence=i+1, mode=grade, account="1", numbers=numbers.copy(),
                       circles=circles, stars=stars, expected=circles+stars, tools=False, context=False,
                       begin_us=due+30000, end_us=due+580000, received_ms=due//1000+30, elapsed_us=550000)
        up["requests"].append(receipt)
        rid = f"synthetic-{i+1}"
        score = dict(run_id=i+1, report_id=rid, status="completed", model="gpt-6.1-sol",
                     upstream_model="gpt-6.1-sol", effort="medium", mode=question, reason="",
                     planned=1, calls=1, scored=1, correct=1-i, incorrect=i, ungradable=0,
                     failed=0, dispatch_uncertain=0, cancelled=0)
        result["runs"].append(dict(
            id=i+1, admin_id=1, account_id=1, policy_id=1, group_id=1, action_id=None,
            version=1, sequence=i+1, origin="scheduled", status="completed", reason="",
            decision="none", streak=0, due=due, started=due+10000, latest=due+2999999,
            answer_at=due+590000, finished=due+600000, committed=due+610000, result=score,
            report_id=rid, linked=True, reservation="confirmed", called=True,
            grade=grade, error_code="", dispatch_uncertain=False, numbers=numbers, prompt=prompt,
            circles=circles, stars=stars, expected=circles+stars, answer=str(circles+stars+i),
            output=proof.fixture.answer(receipt), input_tokens=160, output_tokens=107))
    return result


class ProofTest(unittest.TestCase):
    def test_correct_and_incorrect_are_both_scored(self):
        for question in ("fixed", "random"):
            with self.subTest(question=question):
                out = proof.analyze(fixture(question=question))
                self.assertTrue(out["clean"])
                self.assertEqual((out["expected"], out["verified"], out["on_time"]), (2, 2, 2))
                self.assertEqual((out["by_cycle"], out["covered"], out["missed"]), ([1, 1], 1, {}))
                self.assertEqual(out["grade"], {"correct": 1, "incorrect": 1})
                self.assertEqual((out["reserved_tokens"], out["reported_tokens"]), (534, 534))
                self.assertEqual({k: v["p95"] for k, v in out["latency_ms"].items()},
                                 dict(queue=10, dispatch=20, upstream=550, commit=30, total=610))
                self.assertEqual((out["cpu_cores"], out["total_peak_sum_mib"]), (.75, 30))
                json.dumps(out, allow_nan=False)

    def test_end_of_cycle_is_exclusive(self):
        for offset, timely in [(-1, 2), (0, 1), (1, 1)]:
            with self.subTest(offset=offset):
                data = fixture()
                data["runs"][0]["committed"] = data["runs"][1]["due"] + offset
                out = proof.analyze(data)
                self.assertEqual(out["verified"], 2)
                self.assertEqual(out["on_time"], timely)
                self.assertEqual(out["missed"].get("late", 0), 2 - timely)
                self.assertEqual(out["covered"], int(timely == 2))

    def test_unsettled_or_unauditable_work_is_never_clean(self):
        for row in ({"leased": True}, {"status": "cancelling"}, {"reservation": "uncertain"},
                    {"started": None}, {"numbers": []}):
            with self.subTest(row=row):
                data = fixture()
                data["runs"][0].update(row)
                out = proof.analyze(data)
                self.assertFalse(out["clean"])
                self.assertFalse(out["full_coverage"])
                self.assertEqual(out["unsettled"], int("leased" in row or "status" in row))
                self.assertEqual(out["uncertain"], int("reservation" in row))

    def test_observed_lease_ceiling_and_account_exclusion(self):
        data = fixture()
        first, second = data["upstream"]["requests"]
        second["begin_us"] = first["end_us"]
        self.assertEqual(proof.in_flight([first, second])["peak"], 1)
        second["begin_us"] -= 1
        stats = proof.in_flight([first, second])
        self.assertEqual(stats["peak"], 2)
        self.assertEqual(stats["overlapping_checks_for_same_account"], 1)
        self.assertFalse(proof.analyze(data)["clean"])
        second["account"] = "2"
        self.assertEqual(proof.in_flight([first, second])["overlapping_checks_for_same_account"], 0)
        second["end_us"] = None
        self.assertFalse(proof.in_flight([first, second])["complete"])

    def test_site_off_has_no_patrol_budget_or_coverage(self):
        data = fixture()
        data["options"].update(budget=0, off=True)
        data["upstream"].update(call_budget=0, calls=0, requests=[], normal_overlap=0, received=28)
        data["runs"] = []
        out = proof.analyze(data)
        self.assertTrue(out["clean"])
        self.assertEqual(out["by_cycle"], [0, 0])
        self.assertEqual((out["expected"], out["verified"], out["covered"], out["calls"]), (0, 0, 0, 0))
        self.assertEqual(out["latency_ms"], {})
        self.assertEqual(out["business"]["all_requests"], 28)
        data["upstream"]["normal_overlap"] = 1
        self.assertFalse(proof.analyze(data)["clean"])

    def test_sampling_integrity(self):
        for change in [lambda r: r.update(clock_delta_ms=50),
                       lambda r: r.update(clock_delta_ms=-50),
                       lambda r: r["upstream"].update(overflow=1),
                       lambda r: r["upstream"].update(rejected=1),
                       lambda r: r["upstream"].update(normal_overlap=-1),
                       lambda r: r["upstream"].update(normal_overlap=29),
                       lambda r: r["upstream"].update(received=31)]:
            data = fixture()
            change(data)
            self.assertFalse(proof.analyze(data)["clean"])
        data = fixture()
        data["clock_delta_ms"] = 49.999
        self.assertTrue(proof.analyze(data)["clean"])

    def test_deadlines_survive_missing_duplicate_and_off_grid_runs(self):
        for reason, change in {
            "absent": lambda rows: rows.pop(),
            "duplicate": lambda rows: rows.append(deepcopy(rows[1])),
        }.items():
            with self.subTest(reason=reason):
                data = fixture()
                change(data["runs"])
                out = proof.analyze(data)
                self.assertEqual(out["expected"], 2)
                self.assertEqual(out["missed"], {reason: 1})
                self.assertEqual(out["by_cycle"], [1, 0])
        data = fixture()
        data["runs"][1]["due"] += 1
        out = proof.analyze(data)
        self.assertFalse(out["clean"])
        self.assertEqual((out["off_grid"], out["missed"]), (1, {"absent": 1}))

    def test_boundary_is_not_an_extra_budget(self):
        data = fixture()
        extra = dict(deepcopy(data["runs"][-1]), due=18000000, id=3, started=None, status="cancelled",
                     reason="emergency_stop", report_id=None, called=None, reservation=None)
        data["runs"].append(extra)
        out = proof.analyze(data)
        self.assertTrue(out["clean"])
        self.assertEqual((out["boundary_cancelled"], out["on_time"], out["expected"]), (1, 2, 2))
        for field, value in (("due", 18000001), ("started", 18000001), ("reservation", "reserved"),
                             ("called", True), ("report_id", "other")):
            bad = deepcopy(data)
            bad["runs"][-1][field] = value
            self.assertFalse(proof.analyze(bad)["clean"])

    def test_repeated_run_or_report_is_not_evidence(self):
        for field, key in (("id", "run_id"), ("report_id", "report_id")):
            with self.subTest(field=field):
                data = fixture()
                first, second = data["runs"]
                second[field] = second["result"][key] = first[field]
                out = proof.analyze(data)
                self.assertEqual(out["verified"], 0)
                self.assertEqual(out["on_time"], 0)

    def test_ambiguous_receipt_cannot_be_reused(self):
        data = fixture()
        first = data["runs"][0]
        receipt = data["upstream"]["requests"][0]
        self.assertEqual(proof.seen_receipts([first], []), {})
        self.assertEqual(proof.seen_receipts([first], [receipt, dict(receipt, sequence=3)]), {})
        self.assertEqual(proof.seen_receipts([first, dict(first, id=3)], [receipt]), {})
        for invalid in (dict(receipt, account="2"), dict(receipt, numbers=[3]*6),
                        dict(receipt, begin_us=first["finished"]+1)):
            self.assertEqual(proof.seen_receipts([first], [invalid]), {})

    def test_denominator_and_script_checks(self):
        for change in [lambda r: r["options"].update(budget=1),
                       lambda r: r["options"].update(script="correct,correct"),
                       lambda r: r["upstream"].update(call_budget=3),
                       lambda r: r["upstream"]["requests"].pop(),
                       lambda r: r["upstream"]["requests"][1].update(sequence=1),
                       lambda r: r["upstream"]["requests"][1].update(mode="correct")]:
            data = fixture()
            change(data)
            with self.assertRaises(RuntimeError):
                proof.analyze(data)

    def test_tampered_links_answers_and_ordering(self):
        data = fixture()
        run = data["runs"][0]
        receipt = data["upstream"]["requests"][0]
        for field, value in {
            "linked": False, "called": False, "dispatch_uncertain": True, "grade": "incorrect",
            "reservation": "reserved", "report_id": "", "policy_id": 2, "version": 2,
            "input_tokens": 159, "output_tokens": 0, "expected": 22, "answer": "22",
            "output": "FINAL_ANSWER: 21", "prompt": run["prompt"].replace("7、9", "7、8"),
            "started": run["due"]-1, "latest": run["started"]-1, "finished": receipt["end_us"]-1,
            "answer_at": receipt["end_us"]-1, "committed": run["finished"]-1,
        }.items():
            with self.subTest(field=field):
                self.assertFalse(proof.proves(dict(run, **{field: value}), receipt, "fixed"))
        for field, value in {
            "kind": "probes", "profile": "oauth", "account": "2", "tools": True,
            "context": True, "model": "gpt-5.4", "effort": "high", "cancelled": True,
            "mode": "rate_limited", "begin_us": run["started"]-1, "end_us": None,
        }.items():
            with self.subTest(receipt=field):
                self.assertFalse(proof.proves(run, dict(receipt, **{field: value}), "fixed"))
        for field, value in {"run_id": 2, "report_id": "other", "calls": 2, "scored": 0, "mode": "random",
                             "correct": 0, "failed": 1, "dispatch_uncertain": 1}.items():
            with self.subTest(score=field):
                altered = dict(run, result=dict(run["result"], **{field: value}))
                self.assertFalse(proof.proves(altered, receipt, "fixed"))

    def test_random_table_cannot_masquerade_as_fixed(self):
        data = fixture(question="random")
        run, receipt = data["runs"][1], data["upstream"]["requests"][1]
        run["result"]["mode"] = "fixed"
        self.assertFalse(proof.proves(run, receipt, "fixed"))

    def test_technical_failures_are_not_wrong_answers(self):
        for reason in ("timeout", "rate_limited", "ungradable"):
            with self.subTest(reason=reason):
                data = fixture()
                run = data["runs"][1]
                data["upstream"]["script"][1] = reason
                data["options"]["script"] = ",".join(data["upstream"]["script"])
                data["upstream"]["requests"][1]["mode"] = reason
                if reason == "ungradable":
                    run.update(grade=reason, answer="", output="FINAL_ANSWER: 21 颗")
                else:
                    run.update(status="failed", grade="failed", error_code=reason)
                out = proof.analyze(data)
                self.assertEqual(out["grade"], {"correct": 1})
                self.assertEqual(out["on_time"], 1)
                self.assertEqual(out["missed"], {run["status"] + "/" + reason: 1})
                self.assertFalse(out["clean"], "report incorrectly retained a scored wrong answer")
                self.assertEqual(out["faults"]["violations"], {reason: 1})
                run["reason"] = reason
                run["result"].update(scored=0, incorrect=0, failed=int(reason != "ungradable"),
                                     ungradable=int(reason == "ungradable"))
                self.assertTrue(proof.analyze(data)["clean"])
                run["streak"] = 1
                self.assertFalse(proof.analyze(data)["clean"])
                run["streak"] = 0
                run["decision"] = "suggest_removal"
                self.assertFalse(proof.analyze(data)["clean"])

    def test_all_structured_limits_are_audited_separately_from_grades(self):
        for mode in proof.fixture.LIMITS:
            with self.subTest(mode=mode):
                data = fixture()
                run = data["runs"][1]
                data["upstream"]["script"][1] = mode
                data["options"]["script"] = ",".join(data["upstream"]["script"])
                data["upstream"]["requests"][1]["mode"] = mode
                self.assertEqual(proof.analyze(data)["faults"]["violations"], {mode: 1})
                run.update(status="failed", grade="failed", error_code="rate_limited", reason="rate_limited")
                run["result"].update(scored=0, incorrect=0, failed=1)
                result = proof.analyze(data)
                self.assertEqual(result["faults"], {"checked": {mode: 1}, "violations": {}})
                self.assertEqual(result["grade"], {"correct": 1})
                self.assertEqual(result["on_time"], 1)
                self.assertFalse(result["full_coverage"])
                run["streak"] = 1
                self.assertFalse(proof.analyze(data)["clean"])

    def test_business_window_and_billing(self):
        for mode in ("standard", "isolated", "shared"):
            with self.subTest(mode=mode):
                data = fixture(mode)
                # 计量下界上的请求计入，结束时刻上的请求仅纳入全量对账。
                data["business"][10]["latency_ms"] = 200
                data["business"][22]["latency_ms"] = 300
                out = proof.business_stats(data)
                self.assertTrue(out["ledger_ok"])
                self.assertEqual((out["planned"], out["all_requests"], out["all_upstream"]), (12, 28, 28))
                self.assertEqual(out["latency_ms"]["p99"], 200)
                self.assertEqual(out["sse_ttft_ms"]["n"], 6)
                data["ledger"]["debited"] = "0.001"
                self.assertFalse(proof.business_stats(data)["ledger_ok"])

    def test_upstream_account_overlap_and_pause(self):
        data = fixture()
        receipts = [dict(sequence=x["serial"], account="1", stream=x["stream"], index=x["i"],
                         begin_us=7000000+x["i"]*500000, end_us=7100000+x["i"]*500000)
                    for x in data["business"]]
        data["upstream"]["normal_receipts"] = receipts
        out = proof.business_stats(data)
        self.assertTrue(out["ledger_ok"])
        self.assertEqual(out["routes"]["same_account"], 4)
        self.assertEqual(out["routes"]["overlap"], 4)
        receipts[0]["index"] = 2
        self.assertFalse(proof.business_stats(data)["ledger_ok"], "wrong request on the same protocol")
        receipts[0]["index"] = 0
        data["events"] = [dict(action_id=1, account_id=1, kind="removed", control="pause", committed=13000000),
                          dict(action_id=1, account_id=1, kind="restored", control="pause", committed=15000000)]
        out = proof.business_stats(data)
        self.assertFalse(out["ledger_ok"])
        self.assertEqual(out["routes"]["paused_issued"], 3)
        data["options"]["action"] = "pause"
        for i in (13, 14, 15):
            receipts[i]["account"] = "2"
            data["usage"][i]["account_id"] = 2
        out = proof.business_stats(data)
        self.assertTrue(out["ledger_ok"])
        self.assertEqual(out["routes"]["backup"], 3)
        receipts[4]["account"] = "2"
        self.assertFalse(proof.business_stats(data)["ledger_ok"])

    def test_bad_request_during_drain_cannot_disappear(self):
        data = fixture()
        data["business"][-1].update(serial=0, error="timeout", ttft_ms=None)
        data["usage"].pop()
        data["ledger"].update(rows=27, valid=27, request_ids=27, dedup=27,
                              input_tokens=621, output_tokens=189, billed="0.0043875", debited="0.0043875")
        data["upstream"].update(received=29, normal_count=27)
        out = proof.analyze(data)
        self.assertTrue(out["business"]["ledger_ok"])
        self.assertEqual(out["business"]["errors"], 0)
        self.assertEqual(out["business"]["all_errors"], 1)
        self.assertFalse(out["clean"])

    def test_ledger_must_match_raw_records(self):
        for name, change in {
            "duplicate index": lambda r: r["business"][10].update(i=11),
            "duplicate serial": lambda r: r["business"][0].update(serial=2),
            "duplicate charge": lambda r: r["usage"][0].update(serial=2),
            "missing usage": lambda r: r["usage"].pop(),
            "wrong protocol": lambda r: r["usage"][0].update(stream=True),
            "wrong account": lambda r: r["usage"][0].update(account_id=2),
            "input": lambda r: r["ledger"].update(input_tokens=643),
            "output": lambda r: r["ledger"].update(output_tokens=195),
            "duplicate request": lambda r: r["ledger"].update(request_ids=27),
            "invalid usage": lambda r: r["ledger"].update(valid=27),
            "dedup": lambda r: r["ledger"].update(dedup=27),
            "double": lambda r: r["ledger"].update(billed="0.0091", debited="0.0091"),
            "price": lambda r: r["usage"][1].update(cost="0.0002"),
            "unmatched": lambda r: r["ledger"].update(matched=False),
            "missing receipt": lambda r: r["upstream"].update(normal_count=27),
        }.items():
            with self.subTest(name=name):
                data = fixture()
                change(data)
                self.assertFalse(proof.business_stats(data)["ledger_ok"])

    def test_protocol_must_match_original_plan(self):
        data = fixture()
        for field in ("business", "usage"):
            data[field][0]["stream"] = True
            data[field][1]["stream"] = False
        self.assertFalse(proof.business_stats(data)["ledger_ok"])


if __name__ == "__main__":
    unittest.main()
