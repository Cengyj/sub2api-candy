"""只在一次性压测库中记录账号处置。统计使用 PostgreSQL 提交时钟。"""
from collections import Counter, defaultdict
from math import ceil


def setup(site):
    if site.options.off or site.options.action == "none":
        return
    # Account sync is overwritten on restore, even when the old cache repair
    # hasn't finished. Observe every revision in that same transaction. DDL
    # stays local to this disposable database and never runs in a baseline cell.
    site.sql(r"""
BEGIN;
DO $$
BEGIN
 IF current_database()<>'candy' OR current_user<>'candy'
    OR current_setting('track_commit_timestamp')<>'on'
    OR NOT EXISTS (SELECT 1 FROM users WHERE id=1 AND role='admin'
                   AND email ~ '^candyperf-[0-9a-f]{20}@candy[.]example[.]test$')
    OR NOT EXISTS (SELECT 1 FROM candy_monitor_settings WHERE singleton AND NOT enabled AND version=1)
    OR EXISTS (SELECT 1 FROM candy_monitor_policies)
    OR EXISTS (SELECT 1 FROM candy_monitor_actions)
    OR EXISTS (SELECT 1 FROM candy_monitor_control_sync)
 THEN RAISE EXCEPTION 'expected fresh disposable candybench database'; END IF;
END $$;
CREATE TABLE candybench_changes (
 id bigserial PRIMARY KEY, account_id bigint, action_id bigint, revision bigint,
 state text, schedulable boolean, group_ids bigint[], confirmed_at timestamptz,
 attempts integer, failure text
);
CREATE FUNCTION candybench_observe() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 INSERT INTO candybench_changes(account_id,action_id,revision,state,schedulable,group_ids,
                                confirmed_at,attempts,failure)
 SELECT NEW.account_id,NEW.action_id,NEW.revision,x.state,a.schedulable,
   ARRAY(SELECT group_id FROM account_groups WHERE account_id=NEW.account_id ORDER BY group_id),
   NEW.confirmed_at,NEW.attempts,NEW.last_failure
 FROM candy_monitor_actions x JOIN accounts a ON a.id=x.account_id
 WHERE x.id=NEW.action_id AND x.account_id=NEW.account_id;
 RETURN NULL;
END $$;
CREATE TRIGGER candybench_record AFTER INSERT OR UPDATE OF revision,confirmed_at
 ON candy_monitor_control_sync FOR EACH ROW EXECUTE FUNCTION candybench_observe();
COMMIT;""")


def capture(site):
    if site.options.off or site.options.action == "none":
        return {}
    return dict(source=site.group, destination=site.dest, business=site.biz_group,
                changes=site.rows("""
 SELECT id,account_id,action_id,revision,state,schedulable,group_ids,attempts,failure,
        xmin::text xid,(extract(epoch FROM pg_xact_commit_timestamp(xmin))*1000000)::bigint committed,
        (extract(epoch FROM confirmed_at)*1000000)::bigint confirmed_at
 FROM candybench_changes ORDER BY id"""),
                actions=site.rows("""
 SELECT id,admin_id,policy_id,account_id,group_id,target_group_id,target_added,
        control_kind AS control,state,sync,evidence_run_ids AS ids,retained_group_ids,
        (extract(epoch FROM removed_at)*1000000)::bigint removed_at,
        (extract(epoch FROM restored_at)*1000000)::bigint restored_at
 FROM candy_monitor_actions ORDER BY id"""),
                accounts=site.rows("""
 SELECT a.id,a.schedulable,
        ARRAY(SELECT group_id FROM account_groups WHERE account_id=a.id ORDER BY group_id) group_ids
 FROM accounts a WHERE a.deleted_at IS NULL ORDER BY a.id"""))


def _roster(controls, action, state):
    # The independent traffic group must survive both directions of a move.
    paused = state == "removed" and action == "pause"
    moved = state == "removed" and action == "move"
    groups = [controls["business"], controls["destination" if moved else "source"]]
    return not paused, sorted(groups)


def _proof(event, action, runs, verified, opts):
    """Replay the ordered IDs in this exact event, including valid late calls."""
    restoring = event["kind"] == "restored"
    threshold = opts["passes" if restoring else "failures"]
    step = opts["interval"] * 1_000_000
    ids = event["ids"]
    if (not isinstance(ids, list) or len(ids) != threshold
            or any(type(i) is not int or i not in verified or i not in runs for i in ids)
            or ids != sorted(set(ids)) or ids[-1] != event["run_id"]
            or (not restoring and ids != action["ids"])):
        return []
    chain = [runs[i] for i in ids]
    written = action["restored_at" if restoring else "removed_at"]
    if (not written or not event["committed"] or not chain[-1]["committed"] <= written <= event["committed"]
            or len({r["report_id"] for r in chain}) != threshold):
        return []
    if opts["question"] == "random" and len({tuple(r["numbers"]) for r in chain}) != threshold:
        return []
    for i, row in enumerate(chain):
        # A delayed first decision can yield a rolling window ending 2,3,3.
        met = row["streak"] == threshold
        decision = "suggest_restore" if restoring else "suggest_removal"
        if (any(row[k] != event[k] for k in ("admin_id", "account_id", "policy_id", "group_id"))
                or row["version"] != 1 or str(row["version"]) != event["version"]
                or row["origin"] != ("retest" if restoring else "scheduled")
                or row["action_id"] != (action["id"] if restoring else None)
                or (restoring and row["due"] <= action["removed_at"])
                or row["grade"] != ("correct" if restoring else "incorrect")
                or row["status"] != "completed" or not i + 1 <= row["streak"] <= threshold
                or row["decision"] != (decision if met else "none")
                or row["reason"] != ("threshold_met" if met else "collecting")
                or not row["answer_at"] <= row["committed"] <= event["committed"]):
            return []
        if i:
            prev = chain[i-1]
            next_due = prev["due"] + ((prev["finished"] - prev["due"]) // step + 1) * step
            if (row["sequence"] != prev["sequence"] + 1 or row["due"] != next_due
                    or row["streak"] != min(threshold, prev["streak"]+1)):
                return []
    return chain


def _cache(changes, errors, incomplete, elapsed):
    # Sync has one mutable row per account. An acknowledgement for the
    # restored state must never count towards the preceding pause or move.
    revisions, latest = {}, {}
    cache = Counter()
    for row in changes:
        account, revision = row["account_id"], row["revision"]
        key = (account, row["action_id"], revision)
        if not row["attempts"]:
            if revision <= latest.get(account, 0) or row["confirmed_at"] is not None:
                errors["invalid_revision"] += 1
            latest[account] = revision
            revisions[key] = row
        elif (key not in revisions or latest.get(account) != revision
              or any(row[k] != revisions[key][k] for k in ("state", "group_ids", "schedulable"))):
            errors["unmatched_cache_write"] += 1
        elif row["confirmed_at"] is not None:
            initial = revisions.pop(key)
            if (row["failure"] or not initial["committed"] <= row["confirmed_at"] <= row["committed"]):
                errors["invalid_confirmation"] += 1
                continue
            cache[row["state"] + "_confirmed"] += 1
            elapsed(row["state"] + "_to_cache", initial["committed"], row["committed"])
        elif row["failure"]:
            cache["failed_attempt/" + row["failure"]] += 1
    for (account, _, revision), row in revisions.items():
        reason = "superseded" if latest[account] > revision else "pending"
        cache[row["state"] + "_" + reason] += 1
        incomplete["cache_" + reason] += 1
    return dict(cache)


def analyze(result, verified_ids):
    """Integrity failures are distinct from a clean window ending mid-incident."""
    opts, controls = result["options"], result["controls"]
    if not controls:
        return {}
    kind = opts["action"]
    source = 0 if opts["explicit"] else controls["source"]
    destination = controls["destination"] if kind == "move" else 0
    runs = {r["id"]: r for r in result["runs"]}
    actions = {a["id"]: a for a in controls["actions"]}
    errors, incomplete, protected, thresholds = Counter(), Counter(), Counter(), Counter()
    times = defaultdict(list)

    def elapsed(name, start, end):
        if start is None or end is None or end < start:
            errors["clock/" + name] += 1
        else:
            times[name].append((end-start)/1000)

    if len(actions) != len(controls["actions"]) or len(runs) != len(result["runs"]):
        errors["duplicate_id"] += 1
    snapshots = {}
    for row in controls["changes"]:
        if not row["attempts"]:
            key = row["xid"], row["action_id"], row["state"]
            if key in snapshots:
                errors["duplicate_snapshot"] += 1
            snapshots[key] = row
    consumed, opened, restored, active = set(), {}, set(), {}
    for e in result["events"]:
        state, rid, aid, account = e["kind"], e["run_id"], e["action_id"], e["account_id"]
        if state == "protected":
            r = runs.get(rid)
            if (rid in consumed or not r or r["reason"] != "threshold_met"
                    or any(r[k] != e[k] for k in ("admin_id", "policy_id", "account_id", "action_id"))):
                errors["unmatched_protection"] += 1
            consumed.add(rid)
            protected[e["reason"]] += 1
            incomplete["protected/" + e["reason"]] += 1
            continue
        a = actions.get(aid)
        change = snapshots.pop((e["xid"], aid, state), None)
        if (state not in ("removed", "restored") or not a or not change or rid in consumed
                or e["reason"] != "threshold_met" or e["admin_id"] != 1 or e["policy_id"] != 1
                or e["control"] != kind or e["group_id"] != source or e["target_group_id"] != destination
                or any(a[k] != e[k] for k in ("admin_id", "account_id", "policy_id", "control",
                                               "group_id", "target_group_id"))
                or a["target_added"] != (kind == "move") or a["sync"] != "synced"
                or a["retained_group_ids"] != _roster(controls, kind, "removed")[1]
                or change["account_id"] != account or change["committed"] != e["committed"]
                or (change["schedulable"], change["group_ids"]) != _roster(controls, kind, state)):
            errors["control_mismatch"] += 1
            continue
        chain = _proof(e, a, runs, verified_ids, opts)
        if not chain:
            errors["invalid_evidence"] += 1
            continue
        first, last, at = chain[0], chain[-1], e["committed"]
        if state == "removed":
            if aid in opened or account in active:
                errors["duplicate_removal"] += 1
                continue
            opened[aid], active[account] = at, aid
        else:
            if active.get(account) != aid or first["started"] < opened[aid]:
                errors["foreign_recovery"] += 1
                continue
            del active[account]
            restored.add(aid)
            elapsed("removed_to_restored", opened[aid], at)
        consumed.add(rid)
        elapsed("first_due_to_" + state, first["due"], at)
        elapsed("first_result_to_" + state, first["committed"], at)
        elapsed("threshold_answer_to_" + state, last["answer_at"], at)
        elapsed("threshold_result_to_" + state, last["committed"], at)

    if snapshots or set(actions) != set(opened):
        errors["unmatched_mutation"] += 1
    cache = _cache(controls["changes"], errors, incomplete, elapsed)
    retests, failures, triggered = defaultdict(list), set(), set()
    for r in runs.values():
        if r["reason"] == "threshold_met":
            thresholds[r["decision"]] += 1
            if r["origin"] == "scheduled":
                triggered.add(r["account_id"])
            if r["id"] not in consumed:
                incomplete["threshold_without_disposition"] += 1
        if r["origin"] == "retest":
            aid = r["action_id"]
            if (aid not in opened or r["version"] != 1
                    or any(r[k] != actions[aid][k] for k in ("account_id", "admin_id", "policy_id", "group_id"))
                    or (r["started"] and r["started"] < opened[aid])
                    or (aid in restored and r["committed"] > actions[aid]["restored_at"])):
                errors["unmatched_retest"] += 1
            else:
                retests[aid].append(r)
        elif r["id"] in verified_ids and r["grade"] == "incorrect":
            failures.add(r["account_id"])
            elapsed("wrong_due_to_result", r["due"], r["committed"])
    if not failures:
        incomplete["no_verified_failure"] += 1
    if failures - triggered:
        incomplete["below_failure_threshold"] += len(failures - triggered)
    progress = Counter()
    for aid, at in opened.items():
        rows = retests[aid]
        started = [r["started"] for r in rows if r["started"]]
        if started:
            elapsed("removed_to_first_retest", at, min(started))
        if actions[aid]["state"] != ("restored" if aid in restored else "removed"):
            errors["final_action"] += 1
        if aid not in restored:
            # Stop clears live streaks. Report the last recorded run, never
            # imply that a paused policy can restore the account now.
            last = max(rows, key=lambda r: r["sequence"]) if rows else None
            count = last["streak"] if last and last["id"] in verified_ids else 0
            progress[str(count)] += 1
            reason = (last["reason"] or last["grade"] or last["status"]) if last else "no_retest"
            incomplete["open/" + reason] += 1
    roster = {a["id"]: (a["schedulable"], a["group_ids"]) for a in controls["accounts"]}
    expected = {i: _roster(controls, kind, "removed" if i in active else "restored")
                for i in range(1, opts["accounts"]+1)}
    expected[opts["accounts"]+1] = (True, [controls["business"]])
    if roster != expected:
        errors["final_roster"] += 1
    timings = {}
    for name, samples in times.items():
        samples.sort()
        timings[name] = dict(n=len(samples), **{f"p{p}": round(samples[ceil(p*len(samples)/100)-1], 3)
                                             for p in (50, 95, 99)})
    return dict(valid=not errors, errors=dict(errors), incomplete=dict(incomplete),
                thresholds=dict(thresholds), removed=len(opened), restored=len(restored), open=len(active),
                protected=dict(protected), cache=cache, timings_ms=timings,
                recovery_progress=dict(required=opts["passes"], open_last_recorded=dict(progress),
                                       retests=sum(map(len, retests.values())),
                                       verified_passes=sum(r["id"] in verified_ids and r["grade"] == "correct"
                                                           for rows in retests.values() for r in rows)))
