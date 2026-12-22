"""Isolated benchmark fixture. Mount next to deploy/candy/mock.py and run python3 -B upstream.py."""

from collections import deque
import hmac
import os
import re
import select
import sys
from threading import Lock, Thread
import time

import mock


TAG = re.compile(r"CANDY_LAB_NORMAL_([0-9]{1,5})_[A-Za-z0-9]{1,64}")
NORMAL_LIMIT = 50000
OK = "LAB_GATEWAY_OK"
USAGE = {"input_tokens": 23, "output_tokens": 7, "total_tokens": 30,
         "input_tokens_details": {"cached_tokens": 0},
         "output_tokens_details": {"reasoning_tokens": 0}}


def events(frames):
    data = []
    for number, frame in enumerate(frames):
        if "type" in frame:
            data.append(b"event: " + frame["type"].encode() + b"\n")
            frame = dict(frame, sequence_number=number)
        data.append(b"data: " + mock.encode(frame) + b"\n\n")
    data.append(b"data: [DONE]\n\n")
    return b"".join(data)


def responses(model, stream, effort, n):
    rid, mid = f"resp_lab_{n}", f"msg_lab_{n}"
    part = dict(type="output_text", text=OK, annotations=[])
    message = dict(id=mid, type="message", role="assistant", status="completed", content=[part])
    obj = dict(id=rid, object="response", model=model, created_at=int(time.time()), status="completed",
               output=[message], usage=USAGE, error=None, incomplete_details=None)
    if effort:
        obj["reasoning"] = {"effort": effort}
    if not stream:
        return "application/json", mock.encode(obj)
    loc = dict(item_id=mid, output_index=0, content_index=0)
    return "text/event-stream", events([
        dict(type="response.created", response=dict(obj, status="in_progress", output=[], usage=None)),
        dict(type="response.output_item.added", output_index=0, item=dict(message, status="in_progress", content=[])),
        dict(loc, type="response.content_part.added", part=dict(part, text="")),
        dict(loc, type="response.output_text.delta", delta=OK),
        dict(loc, type="response.output_text.done", text=OK),
        dict(loc, type="response.content_part.done", part=part),
        dict(type="response.output_item.done", output_index=0, item=message),
        dict(type="response.completed", response=obj),
    ])


def normal(body):
    if (not isinstance(body, dict) or body.get("model") != "gpt-5.4"
            or type(body.get("stream")) is not bool or body.get("store", False) is not False
            or body.keys() - {"input", "model", "stream", "store", "reasoning"}):
        return None
    reasoning = body.get("reasoning", {})
    if (not isinstance(reasoning, dict) or reasoning.keys() - {"effort"}
            or reasoning.get("effort") not in (*mock.EFFORTS, "minimal", "none", None)):
        return None
    try:
        text = body["input"][0]["content"][0]["text"]
    except (KeyError, TypeError, IndexError):
        return None
    tag = TAG.fullmatch(text) if isinstance(text, str) else None
    if tag and body["input"] == [
        {"role": "user", "content": [{"type": "input_text", "text": text}]}
    ]:
        return dict(kind="normal_count", model=body["model"], stream=body["stream"],
                    effort=reasoning.get("effort"), index=int(tag[1]))


class State(mock.Scenario):
    def __init__(self, primary, secondary, *, biz_ms=120, check_ms=550, budget=50000, script_account=0):
        self.guard = Lock()
        self.biz_delay = biz_ms / 1000
        self.budget = budget
        self.script_account = script_account
        super().__init__(primary, secondary, delay=check_ms / 1000)
        if self.numbered(self.credentials["secondary"]):
            raise ValueError("ambiguous secondary key")

    def numbered(self, value):
        prefix, _, suffix = value.rpartition("-")
        if (value.isascii() and hmac.compare_digest(prefix, self.credentials["primary"])
                and re.fullmatch("[1-9][0-9]{0,3}", suffix) and int(suffix) <= 5000):
            return suffix

    def account(self, headers):
        values = headers.get_all("Authorization", [])
        if len(values) == 1:
            return self.numbered(values[0]) or super().account(headers)
        return "unknown"

    def reset(self, modes):
        with self.guard:
            if not super().reset(modes):
                return False
            self.requests = deque(maxlen=50000)
            self.normal_receipts = []
            self.totals.update(normal_count=0, normal_overlap=0, normal_overflow=0,
                               active_checks=0, active_normal=0, overflow=0, call_budget=self.budget,
                               script_account=self.script_account)
            self.waiting = set()
            return True

    def inspect(self):
        with self.guard:
            result = super().inspect()
            result["normal_receipts"] = [row.copy() for row in self.normal_receipts]
            return result

    def record(self, account, fields, *, tools=False, context=False):
        with self.guard:
            total = self.totals
            counts = total, self.accounts.setdefault(account, mock.counters())
            kind = fields["kind"]
            if ((kind == "calls" and total["calls"] >= self.budget)
                    or (kind == "normal_count" and total["normal_count"] >= NORMAL_LIMIT)):
                total["overflow" if kind == "calls" else "normal_overflow"] += 1
                fields = dict(kind="rejected", overflow=True)
                kind = "rejected"
            for group in counts:
                group["received"] += 1
                group[kind] = group.get(kind, 0) + 1
            item = dict(fields, account=account, sequence=total[kind])
            if kind == "calls":
                item.pop("prompt", None)
                begin = time.time_ns() // 1000
                ordinal = counts[1]["calls"] if self.script_account else total["calls"]
                mode = self.script[(ordinal - 1) % len(self.script)]
                if self.script_account and account != str(self.script_account):
                    mode = "correct"
                item.update(mode=mode, tools=tools,
                            context=context, received_ms=begin // 1000, begin_us=begin,
                            end_us=None, elapsed_us=None)
                self.requests.append(item)
                total["active_checks"] += 1
                # Count each ordinary request once, whichever kind started first.
                total["normal_overlap"] += len(self.waiting)
                self.waiting.clear()
            elif kind == "normal_count":
                # Whitelist metadata only. Never evict or reuse a serial within a run.
                self.normal_receipts.append(dict(sequence=item["sequence"], account=account, index=item["index"],
                                                 stream=item["stream"], begin_us=time.time_ns() // 1000,
                                                 end_us=None))
                total["active_normal"] += 1
                if total["active_checks"]:
                    total["normal_overlap"] += 1
                else:
                    self.waiting.add(item["sequence"])
            return item, counts

    def finish(self, item, counts, start_ns):
        with self.guard:
            if counts[0] is not self.totals:
                return  # A connection from before reset cannot change the new run.
            if item["kind"] == "calls":
                item.update(end_us=time.time_ns() // 1000, elapsed_us=(time.monotonic_ns() - start_ns) // 1000)
                self.totals["active_checks"] -= 1
            elif item["kind"] == "normal_count":
                row = self.normal_receipts[item["sequence"] - 1]
                row["end_us"] = time.time_ns() // 1000
                if item.get("cancelled"):
                    row["cancelled"] = True
                self.waiting.discard(item["sequence"])
                self.totals["active_normal"] -= 1


class Gateway(mock.Upstream):
    def end_headers(self):
        if hasattr(self, "receipt"):
            self.send_header("X-Candy-Mock-Receipt", self.receipt)
        super().end_headers()

    def do_POST(self):
        if self.path not in ("/v1/responses", "/backend-api/codex/responses"):
            return self.send_error(404)
        state = self.server.state
        account = state.account(self.headers)
        fields = None
        try:
            body = self.body()
            if account != "unknown":
                fields = mock.classify(body)
                if not fields and self.path == "/v1/responses":
                    fields = normal(body)
        except (ValueError, RecursionError, OSError):
            pass
        # The strict candy classifier forbids tools and context on all accepted checks.
        item, counts = state.record(account, fields or {"kind": "rejected"})
        if not fields:
            return self.send_error(401 if account == "unknown" else 400)
        if item.get("overflow"):
            return self.send_error(429)
        start = time.monotonic_ns()
        mode = item.get("mode")
        ordinary = item["kind"] == "normal_count"
        wait = state.biz_delay if ordinary else mock.DELAYS.get(mode, state.delay if mode else 0)
        try:
            if wait:
                deadline = time.monotonic() + wait
                if select.select([self.connection], [], [], wait)[0]:
                    state.mark(item, counts, "cancelled")
                    if mode != "late":
                        return
                    time.sleep(max(0, deadline - time.monotonic()))
                    state.mark(item, counts, "late_attempts")
            if ordinary:
                self.receipt = f"load-{item['sequence']}"
                return self.reply(200, *responses(item["model"], item["stream"], item["effort"], item["sequence"]))
            self.send_scripted(item)
        except OSError:
            state.mark(item, counts, "cancelled")
        finally:
            state.finish(item, counts, start)


def number(name, default):
    value = os.environ.get(name, str(default))
    if not re.fullmatch("[0-9]{1,9}", value):
        raise ValueError(name)
    return int(value)


def main(args):
    if args not in ([], ["serve"]):
        return mock.main(args)
    try:
        state = State(os.environ.get("CANDY_PRIMARY_KEY", ""), os.environ.get("CANDY_SECONDARY_KEY", ""),
                      biz_ms=number("BIZ_MS", 120), check_ms=number("CHECK_MS", 550),
                      budget=number("CALL_BUDGET", 50000), script_account=number("SCRIPT_ACCOUNT", 0))
    except ValueError:
        raise SystemExit('{"error":"invalid_fixture_configuration"}')
    with mock.Server(("0.0.0.0", 8081), Gateway, state) as api, mock.Server(mock.CONTROL, mock.Control, state) as ctrl:
        worker = Thread(target=ctrl.serve_forever, daemon=True)
        worker.start()
        try:
            api.serve_forever()
        finally:
            ctrl.shutdown()
            worker.join()


if __name__ == "__main__":
    main(sys.argv[1:])
