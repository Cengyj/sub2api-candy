"""纯内存测试。每次 run 都替换 HTTPConnection，不启动服务器。"""

from io import BytesIO
import json
import socket
import threading
import time
import unittest
from unittest.mock import patch

if __package__:
    from . import traffic
else:
    import traffic


def answer(n=1):
    return dict(id=f"resp_lab_{n}", status="completed", model="gpt-5.4",
                output=[dict(role="assistant", content=[dict(type="output_text", text="LAB_GATEWAY_OK")])],
                usage=dict(input_tokens=23, output_tokens=7, total_tokens=30))


def frames(n=1):
    return [{"type": "response.created", "response": {"id": f"resp_lab_{n}"}},
            {"type": "response.output_text.delta", "delta": ""},
            {"type": "response.output_text.delta", "delta": "LAB_GATE"},
            {"type": "response.output_text.delta", "delta": "WAY_OK"},
            {"type": "response.completed", "response": answer(n)}]


class Reply(BytesIO):
    status = 200
    length = 0

    def __init__(self, data, receipt=None):
        if isinstance(data, list):
            self.mime = "text/event-stream"
            wire = b": ping\n\n" + b"".join(
                b"event: " + obj["type"].encode() + b"\ndata: " + json.dumps(obj).encode() + b"\n\n"
                for obj in data)
        else:
            self.mime = "application/json"
            wire = json.dumps(data).encode()
        super().__init__(wire)
        self.receipt = receipt

    def getheader(self, name, default=None):
        return {"Content-Type": self.mime + "; charset=utf-8",
                "X-Candy-Mock-Receipt": self.receipt}.get(name, default)


class TrafficTest(unittest.TestCase):
    def simulate(self, count, handler, start=None):
        requests = {}
        test = self

        class Connection:
            def __init__(self, host, port, timeout):
                test.assertEqual((host, port), ("127.0.0.1", 19991))
                test.assertGreater(timeout, 0)

            def request(self, method, path, body, headers):
                test.assertEqual((method, path), ("POST", "/v1/responses"))
                test.assertEqual(headers["Authorization"], "Bearer offline-key")
                obj = json.loads(body)
                test.assertEqual(obj["model"], "gpt-5.4")
                marker = obj["input"][0]["content"][0]["text"]
                test.assertRegex(marker, r"^CANDY_LAB_NORMAL_[0-9]+_[0-9A-F]{12}$")
                self.i = int(marker.split("_")[3])
                test.assertEqual(obj["stream"], bool(self.i % 2))
                test.assertNotIn(self.i, requests)
                requests[self.i] = marker

            def getresponse(self):
                return handler(self.i)

            def close(self):
                pass

        with patch.object(traffic.http.client, "HTTPConnection", Connection):
            rows = traffic.run(19991, "offline-key", count, 1, time.monotonic() - 2 if start is None else start)
        self.assertEqual(sorted(requests), list(range(count)))
        self.assertEqual([r["i"] for r in rows], list(range(count)))
        self.assertNotIn("offline-key", json.dumps(rows))
        return rows

    def test_overlap_and_late_requests(self):
        second = threading.Event()

        def handler(i):
            if i:
                second.set()
                return Reply(frames(2), "load-2")
            self.assertTrue(second.wait(1), "不能等待上一请求完成才发下一条")
            return Reply(answer())

        a, b = self.simulate(2, handler)
        self.assertEqual([(r["stream"], r["serial"], r["error"]) for r in (a, b)],
                         [(False, 1, ""), (True, 2, "")])
        self.assertEqual(a["latency_ms"], a["ttft_ms"])
        self.assertGreaterEqual(a["lag_ms"], 2000)
        self.assertGreaterEqual(b["lag_ms"], 1500)
        for r in (a, b):
            self.assertLessEqual(r["lag_ms"], r["ttft_ms"])
            self.assertLessEqual(r["ttft_ms"], r["latency_ms"])

    def test_errors_are_retained_and_sanitized(self):
        def handler(i):
            if i == 0:
                raise socket.timeout("offline-key")
            if i == 1:
                raise ConnectionResetError("offline-key")
            if i == 2:
                reply = Reply({"message": "offline-key"})
                reply.status = 429
                return reply
            if i == 3:
                return Reply(frames()[:-1])
            return Reply(answer(5))

        rows = self.simulate(5, handler)
        self.assertEqual([r["error"] for r in rows], ["timeout", "transport", "http_429", "semantic", ""])
        self.assertEqual([r["serial"] for r in rows], [0, 0, 0, 0, 5])
        self.assertIsNone(rows[0]["ttft_ms"])
        self.assertIsNotNone(rows[3]["ttft_ms"])
        self.assertEqual(traffic.stats(rows)["errors"], 4)
        self.assertEqual(traffic.stats(rows)["lag_ms"]["n"], 5)
        self.assertEqual(traffic.stats(rows)["latency_ms"]["n"], 1)

    def test_duplicate_receipts(self):
        rows = self.simulate(2, lambda i: Reply(frames() if i else answer()))
        self.assertEqual(traffic.stats(rows)["error_counts"], {"duplicate": 2})

    def test_early_wakeup_does_not_send_early(self):
        with patch.object(traffic, "time") as clock:
            clock.monotonic.return_value = 10

            def wake(duration):
                clock.monotonic.return_value += min(0.25, duration)

            clock.sleep.side_effect = wake
            rows = self.simulate(2, lambda i: Reply(frames(2) if i else answer()), start=11)
            self.assertEqual(clock.sleep.call_count, 6)
            self.assertTrue(all(row["lag_ms"] >= 0 for row in rows))

    def test_bad_arguments_never_connect(self):
        args = [19991, "offline-key", 2, 1, 1.5]
        with patch.object(traffic.http.client, "HTTPConnection") as conn:
            for i, bad in [(0, 443), (0, 65536), (0, "19991"), (1, "a\r\nx: y"),
                           (2, True), (2, 0), (3, 0.5), (4, float("inf"))]:
                with self.subTest(index=i), self.assertRaises(ValueError):
                    traffic.run(*(args[:i] + [bad] + args[i + 1:]))
            conn.assert_not_called()

    def test_first_text_not_first_event(self):
        row = dict(stream=True, ttft_ms=None)
        with patch.object(traffic.time, "monotonic", return_value=10.25) as clock:
            self.assertEqual(traffic._receive(Reply(frames()), row, 10), 1)
        clock.assert_called_once()
        self.assertEqual(row["ttft_ms"], 250)

    def test_broken_evidence(self):
        wrong_id, wrong_text = frames(), frames()
        wrong_id[0]["response"]["id"] = "resp_lab_99"
        wrong_text[2]["delta"] = "wrong"
        wrong_usage = answer()
        wrong_usage["usage"]["total_tokens"] = 31
        for data, stream, header in [
                (wrong_id, True, None), (wrong_text, True, None),
                (frames()[1:], True, None), (frames() * 2, True, None),
                (answer(), True, None), (answer(), False, "load-2"),
                (wrong_usage, False, None), (answer(0), False, None)]:
            with self.subTest(stream=stream, header=header), self.assertRaises(ValueError):
                traffic._receive(Reply(data, header), {"stream": stream}, time.monotonic())

    def test_length_and_termination(self):
        partial = Reply(answer())
        partial.length = 1
        with self.assertRaises(ValueError):
            traffic._receive(partial, {"stream": False}, 0)
        with self.assertRaises(ValueError):
            traffic._receive(Reply("x" * 65536), {"stream": False}, 0)
        for count in (1, 2):
            reply = Reply(frames())
            reply.seek(0, 2)
            reply.write(b"data: [DONE]\n\n" * count)
            reply.seek(0)
            if count == 1:
                self.assertEqual(traffic._receive(reply, {"stream": True}, 0), 1)
            else:
                with self.assertRaises(ValueError):
                    traffic._receive(reply, {"stream": True}, 0)

    def test_nearest_rank(self):
        rows = [dict(stream=bool(i % 2), latency_ms=i, ttft_ms=i / 2,
                     lag_ms=i / 4, error="") for i in range(1, 101)]
        stats = traffic.stats(rows)
        self.assertEqual(stats["latency_ms"], dict(n=100, p50=50, p95=95, p99=99))
        self.assertEqual(stats["sse_ttft_ms"], dict(n=50, p50=24.5, p95=47.5, p99=49.5))
        self.assertEqual(stats["lag_ms"]["p95"], 23.75)
        self.assertIsNone(traffic.stats([])["latency_ms"]["p50"])


if __name__ == "__main__":
    unittest.main()
