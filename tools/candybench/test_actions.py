"""Offline incident replay. No connections or database are needed."""
import json
import unittest
from unittest.mock import Mock

if __package__:
    from . import actions
else:
    import actions


def fixture(kind="pause", explicit=False):
    move = kind == "move"
    opts = dict(accounts=1, action=kind, failures=2, passes=2, interval=1, question="fixed", explicit=explicit)
    binding = dict(admin_id=1, account_id=1, policy_id=1, group_id=0 if explicit else 11)
    target = dict(control=kind, target_group_id=12 if move else 0)
    original, removed = [11, 13], [12, 13] if move else [11, 13]
    action = dict(binding, **target, id=8, target_added=move, ids=[1, 2], state="restored", sync="synced",
                  retained_group_ids=removed, removed_at=3200000, restored_at=5200000)
    controls = dict(source=11, destination=12, business=13, actions=[action], changes=[],
                    accounts=[dict(id=1, schedulable=True, group_ids=original),
                              dict(id=2, schedulable=True, group_ids=[13])])
    runs, events = [], []
    for n, due in enumerate((1000000, 3000000, 4000000, 5000000), start=1):
        # First call spans a tick. Its result is valid and must not be dropped.
        answer = due + (1100000 if n == 1 else 100000)
        retest, met = n > 2, n % 2 == 0
        runs.append(dict(binding, id=n, report_id=str(n), version=1, sequence=n,
                         due=due, started=due+1000, answer_at=answer, finished=answer+1000,
                         committed=answer+2000, grade="correct" if retest else "incorrect",
                         origin="retest" if retest else "scheduled", action_id=8 if retest else None,
                         numbers=[7, 9, 8, 7, 6, 4], status="completed", streak=2 if met else 1,
                         reason="threshold_met" if met else "collecting",
                         decision=("suggest_restore" if retest else "suggest_removal") if met else "none"))
        if met:
            state, at = ("restored" if retest else "removed"), answer+101000
            events.append(dict(binding, **target, id=n, kind=state, run_id=n, action_id=8, ids=[n-1, n],
                               version="1", reason="threshold_met", committed=at, xid=str(n)))
            row = dict(account_id=1, action_id=8, revision=n, state=state, schedulable=move or retest,
                       group_ids=original if retest else removed, failure="")
            controls["changes"].extend([
                dict(row, attempts=0, confirmed_at=None, committed=at, xid=str(n)),
                dict(row, attempts=1, confirmed_at=at+12000, committed=at+13000, xid=str(n+1))])
    return dict(options=opts, controls=controls, events=events, runs=runs)


def audit(result):
    return actions.analyze(result, {r["id"] for r in result["runs"] if r["status"] == "completed"})


class ActionTest(unittest.TestCase):
    def test_no_observer_without_controls(self):
        site = Mock()
        for off, mode in [(False, "none"), (True, "move")]:
            site.options.off, site.options.action = off, mode
            actions.setup(site)
            self.assertEqual(actions.capture(site), {})
        site.sql.assert_not_called()
        site.rows.assert_not_called()

    def test_real_changes_and_commit_latencies(self):
        for kind, explicit in [("pause", False), ("pause", True), ("move", False)]:
            out = audit(fixture(kind, explicit))
            self.assertTrue(out["valid"], out["errors"])
            self.assertEqual((out["removed"], out["restored"], out["open"]), (1, 1, 0))
            self.assertEqual(out["incomplete"], {})
            self.assertEqual(out["timings_ms"]["removed_to_restored"]["p95"], 2000)
            self.assertEqual(out["timings_ms"]["threshold_result_to_removed"]["p95"], 99)
            self.assertEqual(out["timings_ms"]["threshold_answer_to_restored"]["p95"], 101)
            self.assertEqual(out["timings_ms"]["removed_to_cache"]["p95"], 13)
            self.assertEqual(out["timings_ms"]["first_due_to_removed"]["p95"], 2201)
            self.assertEqual(out["recovery_progress"]["verified_passes"], 2)
            json.dumps(out)

    def test_incomplete_retest_and_cache(self):
        result = fixture("move")
        result["events"].pop()
        result["runs"].pop()
        c = result["controls"]
        c["changes"] = c["changes"][:1]
        c["actions"][0].update(state="removed", restored_at=None)
        c["accounts"][0]["group_ids"] = [12, 13]
        out = audit(result)
        self.assertTrue(out["valid"], out["errors"])
        self.assertEqual(out["open"], 1)
        self.assertEqual(out["incomplete"], {"cache_pending": 1, "open/collecting": 1})
        self.assertEqual(out["recovery_progress"]["open_last_recorded"], {"1": 1})
        result["runs"][-1].update(status="failed", reason="timeout", grade="failed", streak=0)
        self.assertEqual(audit(result)["incomplete"]["open/timeout"], 1)
        result["runs"].pop()
        self.assertEqual(audit(result)["incomplete"]["open/no_retest"], 1)

    def test_revision_superseded_and_retry(self):
        result = fixture()
        rows = result["controls"]["changes"]
        rows.pop(1)
        rows.insert(-1, dict(rows[-1], failure="replicas_pending", confirmed_at=None, committed=5210000))
        rows[-1]["attempts"] = 2
        out = audit(result)
        self.assertTrue(out["valid"], out["errors"])
        self.assertEqual(out["cache"], {"removed_superseded": 1, "restored_confirmed": 1,
                                        "failed_attempt/replicas_pending": 1})
        self.assertNotIn("removed_to_cache", out["timings_ms"])
        rows[-1]["revision"] = 2
        self.assertFalse(audit(result)["valid"])

    def test_protection_is_not_a_mutation(self):
        result = fixture()
        result["controls"].update(changes=[], actions=[])
        result["runs"] = result["runs"][:2]
        result["events"] = []
        self.assertEqual(audit(result)["incomplete"], {"threshold_without_disposition": 1})
        result["events"] = [dict(kind="protected", reason="guard_unavailable", action_id=None,
                                 admin_id=1, account_id=1, policy_id=1, run_id=2)]
        out = audit(result)
        self.assertTrue(out["valid"], out["errors"])
        self.assertEqual(out["protected"], {"guard_unavailable": 1})
        self.assertEqual(out["removed"], 0)

    def test_false_evidence_is_not_timed(self):
        for reason, mutation in {
            "duplicate": lambda r: r["events"][1].update(ids=[3, 3]),
            "wrong order": lambda r: r["events"][1].update(ids=[4, 3]),
            "another policy": lambda r: r["runs"][2].update(policy_id=2),
            "another action": lambda r: r["runs"][2].update(action_id=9),
            "wrong grade": lambda r: r["runs"][2].update(grade="incorrect"),
            "wrong commit": lambda r: r["events"][1].update(xid="12"),
            "missed tick": lambda r: r["runs"][2].update(due=2000000),
            "missing member": lambda r: r["controls"]["changes"][2].update(group_ids=[11]),
            "repeated table": lambda r: r["options"].update(question="random"),
        }.items():
            with self.subTest(reason=reason):
                result = fixture()
                mutation(result)
                out = audit(result)
                self.assertFalse(out["valid"])
                self.assertNotIn("removed_to_restored", out["timings_ms"])
        self.assertFalse(actions.analyze(fixture(), {1, 2, 4})["valid"])


if __name__ == "__main__":
    unittest.main()
