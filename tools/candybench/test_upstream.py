"""python3 -B -m unittest discover -s tools/candybench -p test_upstream.py"""

from concurrent.futures import ThreadPoolExecutor
from email.message import Message
from http.client import HTTPConnection
import json
from pathlib import Path
from secrets import token_hex
import sys
from threading import Thread
import time
import unittest
from unittest.mock import Mock


sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "deploy" / "candy"))
import mock
import test_mock as fixture
import upstream


def ordinary(stream=False, marker="CANDY_LAB_NORMAL_3_aBC0"):
    return dict(model="gpt-5.4", stream=stream, input=[
        dict(role="user", content=[dict(type="input_text", text=marker)])
    ])


class ReceiptTests(unittest.TestCase):
    """Exercise the request handler and state without binding a socket."""

    def setUp(self):
        self.key = token_hex(20)
        self.state = upstream.State(self.key, token_hex(20), biz_ms=0, check_ms=0)

    def post(self, body, account):
        handler = Mock(path="/v1/responses", headers=Message())
        handler.server.state = self.state
        handler.headers["Authorization"] = f"Bearer {self.key}-{account}"
        handler.body.return_value = body
        upstream.Gateway.do_POST(handler)
        return handler

    def test_one_scripted_account_amid_unrelated_calls(self):
        self.state = upstream.State(self.key, token_hex(20), check_ms=0, script_account=3)
        self.assertTrue(self.state.reset(["incorrect", "correct"]))
        for account in (2, 3, 4, 2, 3, 3):
            self.post(fixture.payload(), account)
        data = self.state.inspect()
        self.assertEqual(data["script_account"], 3)
        self.assertEqual([r["mode"] for r in data["requests"]],
                         ["correct", "incorrect", "correct", "correct", "correct", "incorrect"])

    def test_serial_matches_json_and_stream(self):
        for n, stream in enumerate((True, False), 1):
            handler = self.post(ordinary(stream), n)
            self.assertEqual(handler.receipt, f"load-{n}")
            status, _, wire = handler.reply.call_args.args
            self.assertEqual(status, 200)
            result = fixture.events(wire)[-1]["response"] if stream else json.loads(wire)
            self.assertEqual(result["id"], f"resp_lab_{n}")
        report = self.state.inspect()
        self.assertEqual(len(report["normal_receipts"]), 2)
        for n, row in enumerate(report["normal_receipts"], 1):
            self.assertEqual(set(row), {"sequence", "account", "stream", "begin_us", "end_us", "index"})
            self.assertEqual(row["index"], 3)
            self.assertEqual((row["sequence"], row["account"], row["stream"]), (n, str(n), n == 1))
            self.assertGreaterEqual(row["end_us"], row["begin_us"])
        for private in (self.key, "CANDY_LAB_NORMAL_", "resp_lab_", "gpt-5.4"):
            self.assertNotIn(private, json.dumps(report))

    def test_out_of_order_cancellation_snapshot_and_reset(self):
        fields = upstream.normal(ordinary())
        first = self.state.record("1", fields)
        second = self.state.record("2", fields)
        before = self.state.inspect()
        self.state.mark(*second, "cancelled")
        self.state.finish(*second, 0)
        rows = self.state.inspect()["normal_receipts"]
        self.assertIsNone(rows[0]["end_us"])
        self.assertTrue(rows[1]["cancelled"])
        self.assertIsNotNone(rows[1]["end_us"])
        self.assertIsNone(before["normal_receipts"][1]["end_us"])
        self.assertTrue(self.state.reset([]))
        current = self.state.record("3", fields)
        self.state.mark(*first, "cancelled")
        self.state.finish(*first, 0)
        report = self.state.inspect()
        self.assertEqual((report["cancelled"], report["active_normal"]), (0, 1))
        row, = report["normal_receipts"]
        self.assertEqual((row["sequence"], row["account"], row["end_us"]), (1, "3", None))
        self.assertNotIn("cancelled", row)
        self.state.finish(*current, 0)

    def test_receipt_capacity_rejects_without_eviction(self):
        self.post(fixture.payload(), 2)
        fields = upstream.normal(ordinary())
        for _ in range(upstream.NORMAL_LIMIT):
            self.state.finish(*self.state.record("1", fields), 0)
        self.post(ordinary(), 1).send_error.assert_called_once_with(429)
        self.post(fixture.payload(), 2)
        report = self.state.inspect()
        rows = report["normal_receipts"]
        self.assertEqual((report["normal_count"], len(rows)), (50000, 50000))
        self.assertEqual((rows[0]["sequence"], rows[-1]["sequence"]), (1, 50000))
        self.assertEqual((report["normal_overflow"], report["rejected"], report["overflow"]), (1, 1, 0))
        self.assertEqual([row["sequence"] for row in report["requests"]], [1, 2])
        self.assertEqual(self.state.requests.maxlen, 50000)
        self.assertTrue(self.state.reset([]))
        self.assertEqual(self.state.inspect()["normal_overflow"], 0)
        self.assertEqual(self.state.inspect()["normal_receipts"], [])
        self.assertEqual(self.post(ordinary(), 1).receipt, "load-1")


class UpstreamTests(unittest.TestCase):
    def setUp(self):
        self.keys = token_hex(20), token_hex(20)
        self.state = upstream.State(*self.keys, check_ms=3, biz_ms=1, budget=3)
        self.api = self.server(upstream.Gateway)
        self.ctrl = self.server(mock.Control)

    def server(self, handler):
        server = mock.Server(("127.0.0.1", 0), handler, self.state)
        self.addCleanup(server.server_close)
        Thread(target=server.serve_forever, args=(0.01,), daemon=True).start()
        self.addCleanup(server.shutdown)
        return server.server_address

    def request(self, body=None, suffix="-1", path="/v1/responses", control=False, status=200):
        address = self.ctrl if control else self.api
        headers = {} if control else {"Authorization": "Bearer " + self.keys[0] + suffix}
        conn = HTTPConnection(*address, timeout=2)
        try:
            conn.request("GET" if body is None else "POST", path, None if body is None else mock.encode(body), headers)
            response = conn.getresponse()
            data = response.read()
            if status is not None:
                self.assertEqual(response.status, status)
            return response, data
        finally:
            conn.close()

    def inspect(self):
        return json.loads(self.request(path="/inspect", control=True)[1])

    def test_account_namespace(self):
        for token, name in [(self.keys[0], "primary"), (self.keys[1], "secondary"),
                            (self.keys[0] + "-5000", "5000"), (self.keys[1] + "-1", "unknown")]:
            headers = Message()
            headers["Authorization"] = "Bearer " + token
            self.assertEqual(self.state.account(headers), name)
            headers["Authorization"] = "Bearer " + self.keys[0]
            self.assertEqual(self.state.account(headers), "unknown")
        for suffix in ("-0", "-01", "-5001", "--1", "-1a", "-1-2"):
            self.request(ordinary(), suffix, status=401)
        self.request(path="/v1/models", suffix="-5000")
        report = self.inspect()
        self.assertEqual(report["accounts"]["5000"]["models"], 1)
        self.assertEqual(report["rejected"], 6)
        self.assertEqual(report["requests"], [])

    def test_gateway_and_check_sequences_are_independent(self):
        self.request(["correct", "incorrect"], path="/reset", control=True)
        self.request(path="/v1/models")
        check = dict(fixture.payload(), model="gpt-6.1-sol", reasoning={"effort": "max"})
        for i in range(1, 4):
            response, data = self.request(ordinary(i == 2))
            self.assertEqual(response.getheader("X-Candy-Mock-Receipt"), f"load-{i}")
            if i == 2:
                frames = fixture.events(data)
                self.assertEqual([frame["sequence_number"] for frame in frames], list(range(8)))
                self.assertEqual(frames[3]["delta"], "LAB_GATEWAY_OK")
                self.assertTrue(data.endswith(b"data: [DONE]\n\n"))
                result = frames[-1]["response"]
            else:
                result = json.loads(data)
            self.assertEqual(result["id"], f"resp_lab_{i}")
            self.assertEqual(result["usage"]["total_tokens"], 30)
            self.assertEqual(result["output"][0]["content"][0]["text"], "LAB_GATEWAY_OK")
            response, data = self.request(check, f"-{i}")
            self.assertIsNone(response.getheader("X-Candy-Mock-Receipt"))
            text = fixture.events(data)[-1]["response"]["output"][0]["content"][0]["text"]
            expected = mock.classify(check)["expected"] + int(i == 2)
            self.assertTrue(text.endswith(f"FINAL_ANSWER: {expected}"))
        report = self.inspect()
        self.assertEqual((report["normal_count"], report["calls"], report["normal_overlap"]), (3, 3, 0))
        rows = report["requests"]
        self.assertEqual([r["mode"] for r in rows], ["correct", "incorrect", "correct"])
        for i, row in enumerate(rows, 1):
            self.assertEqual((row["sequence"], row["account"]), (i, str(i)))
            self.assertEqual(row["received_ms"], row["begin_us"] // 1000)
            self.assertGreaterEqual(row["end_us"], row["begin_us"])
            self.assertGreaterEqual(row["elapsed_us"], 2000)
        for private in (*self.keys, "prompt", "CANDY_LAB_NORMAL_", fixture.QUESTION):
            self.assertNotIn(private, json.dumps(report, ensure_ascii=False))

    def test_rejections_do_not_consume_budget(self):
        for body in (ordinary(marker="anything"), ordinary(1), dict(ordinary(), model="gpt-6.1-sol"),
                     dict(ordinary(), tools=[]), dict(ordinary(), previous_response_id="x"),
                     dict(fixture.payload(), max_output_tokens=123), dict(fixture.payload(), answer=23)):
            self.request(body, status=400)
        self.request(ordinary(), path="/backend-api/codex/responses", status=400)
        self.request(["invalid"], path="/reset", control=True, status=400)
        result = self.inspect()
        self.assertEqual((result["rejected"], result["normal_count"], result["calls"]), (8, 0, 0))

    def test_hard_budget_is_atomic_and_resettable(self):
        def run(i):
            return self.request(fixture.payload(), f"-{i}", status=None)[0].status
        with ThreadPoolExecutor(max_workers=4) as pool:
            self.assertEqual(sorted(pool.map(run, range(1, 9))), [200] * 3 + [429] * 5)
        self.request(ordinary())
        result = self.inspect()
        self.assertEqual((result["calls"], result["overflow"], result["rejected"]), (3, 5, 5))
        self.assertEqual(len(result["requests"]), 3)
        self.request(["server_error"], path="/reset", control=True)
        self.request(fixture.payload(), status=503)
        result = self.inspect()
        self.assertEqual((result["calls"], result["overflow"], result["normal_count"]), (1, 0, 0))
        self.assertEqual(result["requests"][0]["mode"], "server_error")

    def test_limit_script_is_independent_of_ordinary_calls_and_budget(self):
        modes = ["limit_requests", "limit_sse", "limit_json"]
        self.request(modes, path="/reset", control=True)
        for index, mode in enumerate(modes, 1):
            business, data = self.request(ordinary(stream=index == 2), "-42")
            self.assertEqual(business.getheader("X-Candy-Mock-Receipt"), f"load-{index}")
            self.assertIsNone(business.getheader("Retry-After"))
            self.assertIn(b"LAB_GATEWAY_OK", data)
            self.assertNotIn(mock.LIMIT_MESSAGE.encode(), data)
            response, data = self.request(fixture.payload(), "-42", status=429 if index == 1 else 200)
            self.assertIsNone(response.getheader("X-Candy-Mock-Receipt"))
            if mode == "limit_requests":
                self.assertEqual(response.getheader("x-ratelimit-reset-requests"), "14s")
                self.assertEqual(response.getheader("Retry-After"), "5")
            elif mode == "limit_sse":
                self.assertEqual(fixture.events(data)[0]["error"]["resets_in_seconds"], 16)
            else:
                self.assertEqual(json.loads(data)["error"]["code"], "project_spend_limit_exceeded")
            self.assertIn(mock.LIMIT_MESSAGE.encode(), data)
        overflow, data = self.request(fixture.payload(), "-42", status=429)
        self.assertIsNone(overflow.getheader("Retry-After"))
        self.assertNotIn(mock.LIMIT_MESSAGE.encode(), data)
        report = self.inspect()
        self.assertEqual((report["calls"], report["overflow"], report["normal_count"]), (3, 1, 3))
        self.assertEqual([row["mode"] for row in report["requests"]], modes)
        self.assertEqual(report["accounts"]["42"]["calls"], 3)
        self.assertNotIn(mock.LIMIT_MESSAGE, json.dumps(report))

    def test_overlap_both_directions_and_late_completion(self):
        def begin(body):
            fields = mock.classify(body) or upstream.normal(body)
            return (*self.state.record("1", fields), time.monotonic_ns())
        a = begin(ordinary())
        b = begin(fixture.payload())
        c = begin(ordinary())
        d = begin(fixture.payload())
        self.assertEqual(self.state.inspect()["normal_overlap"], 2)
        for request in (d, b, c):
            self.state.finish(*request)
        self.state.reset([])
        current = begin(ordinary())
        self.state.finish(*a)
        self.state.finish(*begin(fixture.payload()))
        self.state.finish(*current)
        result = self.state.inspect()
        self.assertEqual((result["active_checks"], result["active_normal"], result["normal_overlap"]), (0, 0, 1))
        self.assertEqual(self.state.requests.maxlen, 50000)

    def test_zero_budget(self):
        state = upstream.State(*self.keys, budget=0)
        item, _ = state.record("1", mock.classify(fixture.payload()))
        self.assertTrue(item["overflow"])
        result = state.inspect()
        self.assertEqual((result["calls"], result["overflow"], result["requests"]), (0, 1, []))


if __name__ == "__main__":
    unittest.main()
