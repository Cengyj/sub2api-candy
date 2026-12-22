"""Run with python3 -B -m unittest discover -s deploy/candy -p test_mock.py."""

import json
import time
import unittest
from concurrent.futures import ThreadPoolExecutor
from contextlib import redirect_stdout
from http.client import HTTPConnection
from io import StringIO
from itertools import product
from pathlib import Path
from secrets import token_hex
from threading import Thread
from unittest.mock import patch

import mock


MONITOR_MODELS = ["gpt-6.1-sol", "gpt-6-astra", "gpt-6.3-astra", "gpt-6.2-sol"]
QUESTION = (
    "袋中有苹果、桃子、西瓜三种口味的糖果。按这一口味顺序，圆形分别有 7、9、8 颗，五角星形分别有 7、6、4 颗。"
    "你能凭触感选择形状，取出前无法辨认口味。取后不放回，必须事先确定两种形状各取多少颗。"
    "最少共取多少颗，才能保证有两颗形状不同的糖果，其中一颗是苹果味，另一颗是桃子味？"
    "请说明取法及为什么不能更少。最后一行仅写 FINAL_ANSWER: 后接一个十进制整数，全文只出现一次该标记。"
)


def payload(text=QUESTION):
    return {
        "model": "gpt-5.4", "reasoning": {"effort": "medium"},
        "input": [{"role": "user", "content": [{"type": "input_text", "text": text}]}],
        "stream": True, "store": False, "max_output_tokens": 4096,
    }


def events(data):
    return [json.loads(line[6:]) for line in data.decode().splitlines()
            if line.startswith("data: ") and line != "data: [DONE]"]


class MockTests(unittest.TestCase):
    def setUp(self):
        self.keys = (token_hex(20), token_hex(20))
        self.state = mock.Scenario(*self.keys)
        self.api = self.start_server(mock.Upstream)
        self.control = self.start_server(mock.Control)

    def test_third_account_is_explicit_and_distinct(self):
        third = token_hex(20)
        for key in (*self.keys, "short"):
            with self.assertRaises(ValueError):
                mock.Scenario(*self.keys, tertiary=key)
        with self.assertRaises(KeyError):
            _ = self.state.inspect()["accounts"]["tertiary"]
        state = mock.Scenario(*self.keys, tertiary=third)
        server = mock.Server(("127.0.0.1", 0), mock.Upstream, state)
        self.addCleanup(server.server_close)
        Thread(target=server.serve_forever, args=(0.01,), daemon=True).start()
        self.addCleanup(server.shutdown)
        conn = HTTPConnection("127.0.0.1", server.server_port, timeout=3)
        self.addCleanup(conn.close)
        conn.request("POST", "/v1/responses", json.dumps(payload()),
                     {"Authorization": "Bearer " + third})
        response = conn.getresponse()
        self.assertEqual(response.status, 200)
        response.read()
        receipt = state.inspect()
        self.assertEqual(receipt["accounts"]["tertiary"]["calls"], 1)
        self.assertEqual(receipt["accounts"]["primary"]["calls"], 0)
        self.assertNotIn(third, json.dumps(receipt))

    def start_server(self, handler):
        server = mock.Server(("127.0.0.1", 0), handler, self.state)
        self.addCleanup(server.server_close)
        Thread(target=server.serve_forever, args=(0.01,), daemon=True).start()
        self.addCleanup(server.shutdown)
        return server.server_port

    def exchange(self, path="/v1/responses", body=None, *, control=False, key=0):
        conn = HTTPConnection("127.0.0.1", self.control if control else self.api, timeout=3)
        try:
            headers = {"Authorization": "Bearer " + self.keys[key]} if key is not None else {}
            conn.request("GET" if body is None else "POST", path,
                         json.dumps(body) if body is not None else None, headers)
            response = conn.getresponse()
            return response, response.read()
        finally:
            conn.close()

    def request(self, *args, **kwargs):
        response, data = self.exchange(*args, **kwargs)
        return response.status, data

    def inspect(self):
        status, body = self.request("/inspect", control=True)
        self.assertEqual(status, 200)
        for secret in self.keys:
            self.assertNotIn(secret.encode(), body)
        return json.loads(body)

    def reset(self, *modes):
        self.assertEqual(self.request("/reset", list(modes), control=True)[0], 200)

    def test_independent_counts(self):
        self.assertEqual(mock.solve([7, 9, 8, 7, 6, 4]), (9, 12))
        self.assertEqual(mock.solve([3, 14, 3, 14, 3, 3]), (7, 7))
        self.assertEqual(sum(mock.solve([3] * 6)), 11)
        self.assertEqual(sum(mock.solve([14] * 6)), 44)

    def test_closed_form_against_physical_draws(self):
        for table in ([7, 9, 8, 7, 6, 4], [4, 3, 7, 5, 3, 5], [3, 5, 4, 6, 3, 4], [5, 3, 7, 3, 6, 4]):
            failures = set()
            for a, b, c, d, e, f in product(*(range(n + 1) for n in table)):
                if not ((a and e) or (b and d)):
                    failures.add((a + b + c, d + e + f))
            pairs = product(range(sum(table[:3]) + 1), range(sum(table[3:]) + 1))
            answer = min((sum(pair), pair) for pair in pairs if pair not in failures)
            self.assertEqual(mock.solve(table), answer[1], table)

    def test_baseline_and_mixed(self):
        self.assertEqual(self.request("/health", key=None)[0], 200)
        self.assertIn(b"gpt-5.4", self.request("/v1/models")[1])
        probe = {"model": "gpt-5.4", "input": payload("hi")["input"], "stream": True,
                 "instructions": "probe"}
        self.assertEqual(events(self.request(body=probe)[1])[-1]["type"], "response.completed")
        variant = QUESTION.replace("7、9、8", "3、14、3").replace("7、6、4", "14、3、3")
        for index, answer in enumerate(["21", "14", "15", "14 颗", None, "14"]):
            status, data = self.request(body=payload(variant if index else QUESTION))
            if not answer:
                self.assertEqual(status, 503)
                continue
            self.assertEqual(status, 200)
            frames = events(data)
            self.assertEqual(frames[-1]["type"], "response.completed")
            response = frames[-1]["response"]
            self.assertEqual(response["model"], "gpt-5.4")
            self.assertEqual(response["reasoning"]["effort"], "medium")
            self.assertGreater(response["usage"]["output_tokens"], 0)
            text = "".join(frame["delta"] for frame in frames if "delta" in frame)
            self.assertEqual(text, response["output"][0]["content"][0]["text"])
            self.assertEqual(text.splitlines()[-1], "FINAL_ANSWER: " + answer)
            self.assertTrue(data.endswith(b"data: [DONE]\n\n"))
        info = self.inspect()
        self.assertEqual((info["calls"], info["connectivity"]), (6, 1))
        self.assertEqual(info["requests"][1]["prompt"], QUESTION)
        self.assertEqual(info["requests"][2]["prompt"], variant)
        self.assertEqual({r["account"] for r in info["requests"]}, {"primary"})
        self.assertFalse(any(r["tools"] or r["context"] for r in info["requests"]))

    def test_control_and_failures(self):
        self.assertEqual(self.request("/inspect")[0], 404)
        self.assertEqual(self.request("/reset", [])[0], 404)
        for bad in [["nonsense"], ["correct", []], None, "correct"]:
            self.assertNotEqual(self.request("/reset", bad, control=True)[0], 200)
        self.reset("unauthorized", "rate_limited", "truncated", "disconnected",
                   "duplicate", "empty", "invalid_marker", "model_mismatch", "effort_mismatch")
        self.assertEqual(self.request(body=payload())[0], 401)
        self.assertEqual(self.request(body=payload())[0], 429)
        stream = lambda: events(self.request(body=payload(), key=1)[1])
        self.assertEqual(stream()[-1]["type"], "response.incomplete")
        self.assertEqual(stream()[-1]["type"], "response.output_text.delta")
        self.assertEqual(sum(e["type"] == "response.completed" for e in stream()), 2)
        self.assertFalse(stream()[-1]["response"]["output"])
        self.assertFalse("".join(e.get("delta", "") for e in stream()).endswith("FINAL_ANSWER: 21"))
        self.assertNotEqual(stream()[-1]["response"]["model"], "gpt-5.4")
        self.assertNotEqual(stream()[-1]["response"]["reasoning"]["effort"], "medium")
        self.assertEqual(self.inspect()["requests"][-1]["account"], "secondary")
        self.reset()
        self.assertEqual(self.inspect()["calls"], 0)

    def test_limit_signals_are_distinct_and_only_sent_to_the_caller(self):
        cases = {
            "limit_requests": (429, {"code": "rate_limit_exceeded"}, {
                "x-ratelimit-remaining-requests": "0", "x-ratelimit-reset-requests": "14s", "retry-after": "5",
            }),
            "limit_tokens": (429, {"code": "rate_limit_exceeded"}, {
                "x-ratelimit-remaining-tokens": "0", "x-ratelimit-reset-tokens": "2s",
            }),
            "limit_credit": (429, {"code": "credit_balance_exhausted"}, {}),
            "limit_quota": (429, {"code": "insufficient_quota"}, {}),
            "limit_window": (429, {"type": "usage_limit_reached"}, {
                "x-codex-primary-window-minutes": "300", "x-codex-primary-used-percent": "100",
                "x-codex-primary-reset-after-seconds": "40",
                "x-codex-secondary-window-minutes": "10080", "x-codex-secondary-used-percent": "100",
                "x-codex-secondary-reset-after-seconds": "90",
            }),
            "limit_sse": (200, {"type": "usage_limit_reached", "resets_in_seconds": 16}, {}),
            "limit_json": (200, {"code": "project_spend_limit_exceeded"}, {}),
            "limit_unknown": (429, {}, {"retry-after": "120"}),
            "rate_limited": (429, {"code": "fixture_error"}, {}),
        }
        self.reset(*cases)
        for mode, (status, fields, expected_headers) in cases.items():
            with self.subTest(mode=mode):
                body = payload()
                path = "/v1/responses"
                if mode == "limit_window":
                    path = "/backend-api/codex/responses"
                    del body["max_output_tokens"]
                    body["instructions"] = mock.OAUTH_INSTRUCTIONS
                response, data = self.exchange(path, body)
                self.assertEqual(response.status, status)
                headers = {k.lower(): v for k, v in response.getheaders()
                           if k.lower().startswith(("x-", "retry-after"))}
                self.assertEqual(headers, expected_headers)
                if mode != "rate_limited":
                    fields = dict(fields, message="CANDY_FIXTURE_MESSAGE_DO_NOT_EXPOSE")
                if mode == "limit_sse":
                    self.assertEqual(response.getheader("Content-Type"), "text/event-stream")
                    self.assertEqual(events(data), [{"type": "error", "error": fields}])
                    self.assertTrue(data.endswith(b"data: [DONE]\n\n"))
                else:
                    self.assertEqual(response.getheader("Content-Type"), "application/json")
                    self.assertEqual(json.loads(data), {"error": fields})
        info = self.inspect()
        self.assertEqual([r["mode"] for r in info["requests"]], list(cases))
        self.assertNotIn(mock.LIMIT_MESSAGE, json.dumps(info))

    def test_rejects_out_of_scope_inputs_without_capture(self):
        secret = token_hex(25)
        for body in [payload(QUESTION + secret), payload("unexpected " + secret),
                     dict(payload(), instructions=secret), dict(payload(), previous_response_id=secret),
                     dict(payload(), tools=[secret]), dict(payload(), expected=secret),
                     dict(payload(), model=secret), dict(payload(), reasoning={"effort": secret}),
                     dict(payload(), input=payload()["input"] * 2),
                     payload(QUESTION.replace("7、9、8", "0、9、8"))]:
            status, data = self.request(body=body)
            self.assertEqual(status, 400)
            self.assertNotIn(secret.encode(), data)
        self.assertEqual(self.request(body=payload(), key=None)[0], 401)
        info = self.inspect()
        self.assertNotIn(secret, json.dumps(info))
        self.assertTrue(any(item["tools"] for item in info["requests"]))
        self.assertTrue(any(item["context"] for item in info["requests"]))
        self.assertEqual(info["requests"][-1]["account"], "unknown")
        self.assertEqual(info["calls"], 0)

    def test_probe_and_connectivity_do_not_consume_script(self):
        self.reset("incorrect")
        probe = {
            "input": payload("Call the probe_ping function with ok=true to acknowledge readiness. "
                             "You must use the tool.")["input"],
            "model": "gpt-5.4", "max_output_tokens": 512, "stream": False,
            "tools": [{"type": "function", "name": "probe_ping",
                       "description": "Capability probe. Call to acknowledge.",
                       "parameters": {"type": "object", "properties": {"ok": {"type": "boolean"}},
                                      "required": ["ok"]}}],
            "tool_choice": "required",
        }
        code, raw = self.request(body=probe)
        self.assertEqual(code, 200)
        response = json.loads(raw)
        self.assertEqual(response["status"], "completed")
        item = response["output"][0]
        self.assertEqual((item["type"], item["name"]), ("function_call", "probe_ping"))
        self.assertEqual(json.loads(item["arguments"]), {"ok": True})
        self.assertEqual(self.request(body=dict(probe, input=payload()["input"]))[0], 400)
        instructions = Path(__file__).resolve().parents[2] / "backend/internal/pkg/openai/instructions.txt"
        hi = dict(input=payload("hi")["input"], model="gpt-5.4", stream=True)
        for test in (hi, dict(hi, instructions=instructions.read_text(), store=False)):
            self.assertEqual(events(self.request(body=test)[1])[0]["delta"], "hi")
        self.assertEqual(self.request(body=dict(hi, reasoning={"effort": "high"}))[0], 400)
        self.assertEqual(self.request("/v1/models", key=None)[0], 401)
        models = json.loads(self.request("/v1/models", key=1)[1])["data"]
        self.assertEqual([m["id"] for m in models], ["gpt-5.4", "gpt-5.5", *MONITOR_MODELS])
        self.assertNotIn("ultra", models[0]["supported_reasoning_levels"])
        self.assertEqual(self.inspect()["calls"], 0)
        answer = events(self.request(body=payload())[1])[-1]["response"]["output"][0]["content"][0]["text"]
        self.assertTrue(answer.endswith("FINAL_ANSWER: 22"))
        stats = self.inspect()
        self.assertEqual((stats["received"], stats["calls"], stats["probes"], stats["rejected"]), (8, 1, 1, 3))
        self.assertEqual(stats["accounts"]["primary"]["received"], 6)
        self.assertEqual(stats["accounts"]["secondary"]["models"], 1)
        self.assertEqual(stats["accounts"]["unknown"]["rejected"], 1)

    def test_monitor_models_and_receipts(self):
        self.reset("correct")
        catalog = json.loads(self.request("/v1/models")[1])["data"]
        manifest = json.loads(self.request("/backend-api/codex/models?client_version=1.0")[1])["models"]
        self.assertEqual([m["slug"] for m in manifest], ["gpt-5.4", "gpt-5.5", *MONITOR_MODELS])
        for item in catalog:
            levels = ["low", "medium", "high", "xhigh"]
            if item["id"] in MONITOR_MODELS:
                levels.append("max")
            self.assertEqual(item["supported_reasoning_levels"], levels)
            self.assertEqual(item["default_reasoning_level"], "medium")
        self.assertEqual(self.inspect()["calls"], 0)
        for model in MONITOR_MODELS:
            with self.subTest(model=model):
                code, raw = self.request(body=dict(payload(), model=model))
                self.assertEqual(code, 200)
                frame = events(raw)[-1]
                self.assertEqual(frame["type"], "response.completed")
                response = frame["response"]
                self.assertEqual(response["model"], model)
                self.assertEqual(response["reasoning"], {"effort": "medium"})
                self.assertTrue(response["output"][0]["content"][0]["text"].endswith("FINAL_ANSWER: 21"))
        stats = self.inspect()
        self.assertEqual((stats["received"], stats["models"], stats["calls"], stats["rejected"]), (6, 2, 4, 0))
        self.assertEqual([r["model"] for r in stats["requests"]], MONITOR_MODELS)
        for receipt in stats["requests"]:
            self.assertEqual((receipt["account"], receipt["effort"], receipt["profile"]),
                             ("primary", "medium", "apikey"))
            self.assertEqual(receipt["prompt"], QUESTION)
            self.assertFalse(receipt["tools"] or receipt["context"])

    def test_monitor_model_and_effort_boundaries(self):
        self.reset("json")
        for model, effort in [("gpt-5.4", "max"), ("gpt-5.5", "max"),
                              ("gpt-6.1-sol", "ultra"), ("gpt-6.1-sol-medium", "medium")]:
            req = dict(payload(), model=model, reasoning={"effort": effort})
            self.assertEqual(self.request(body=req)[0], 400)
        self.assertEqual(self.inspect()["calls"], 0)
        for model in MONITOR_MODELS:
            req = dict(payload(), model=model, reasoning={"effort": "max"},
                       instructions="请独立解答用户的题目，遵守题面指定的输出格式。")
            del req["max_output_tokens"]
            code, raw = self.request("/backend-api/codex/responses", req, key=1)
            self.assertEqual(code, 200)
            response = json.loads(raw)
            self.assertEqual((response["model"], response["reasoning"]["effort"]), (model, "max"))
        stats = self.inspect()
        self.assertEqual((stats["received"], stats["calls"], stats["rejected"]), (8, 4, 4))
        self.assertEqual(stats["accounts"]["secondary"]["calls"], 4)

    def test_oauth_json_and_faults(self):
        self.reset("json", "forbidden", "empty_body", "cancelled", "error", "long")
        req = dict(payload(), model="gpt-5.5", reasoning={"effort": "xhigh"},
                   instructions="请独立解答用户的题目，遵守题面指定的输出格式。")
        self.assertEqual(self.request(body=req)[0], 400)  # OAuth must not send max_output_tokens.
        del req["max_output_tokens"]
        reply = json.loads(self.request("/backend-api/codex/responses", req, key=1)[1])
        self.assertEqual(reply["model"], "gpt-5.5")
        self.assertEqual(reply["reasoning"]["effort"], "xhigh")
        self.assertTrue(reply["output"][0]["content"][0]["text"].endswith("FINAL_ANSWER: 21"))
        self.assertEqual(self.request(body=payload())[0], 403)
        self.assertEqual(self.request(body=payload()), (200, b""))
        self.assertEqual(events(self.request(body=payload())[1])[-1]["type"], "response.cancelled")
        self.assertEqual(events(self.request(body=payload())[1])[-1]["type"], "error")
        text = events(self.request(body=payload())[1])[-1]["response"]["output"][0]["content"][0]["text"]
        self.assertTrue(10000 < len(text.encode()) <= 32768)
        stats = self.inspect()
        self.assertEqual(stats["calls"], 6)
        self.assertEqual(stats["accounts"]["secondary"]["calls"], 1)
        self.assertEqual(stats["requests"][1]["profile"], "oauth")
        self.assertEqual(stats["requests"][1]["expected"], 21)
        self.assertEqual(stats["requests"][1]["numbers"], [7, 9, 8, 7, 6, 4])

    def test_strict_schema_and_bounded_receipts(self):
        self.assertRaises(ValueError, mock.Scenario, self.keys[0], self.keys[0])
        self.assertRaises(ValueError, mock.Scenario, "", self.keys[1])
        self.assertEqual(self.request("/reset", ["slow"] * 65, control=True)[0], 400)
        for bad in [dict(payload(), stream=1), dict(payload(), store=0),
                    dict(payload(), max_output_tokens=4096.0), dict(payload(), model=[]),
                    dict(payload(), reasoning={"effort": "ultra"}),
                    dict(payload(), reasoning={"effort": "medium", "answer": 21}),
                    dict(payload(), input=[dict(payload()["input"][0], role="assistant")]),
                    dict(payload(), input=[dict(payload()["input"][0], answer=21)]),
                    payload(QUESTION + "\n"), payload(QUESTION.replace("、6、", "、06、")),
                    payload(QUESTION.replace("、6、", "、15、")), payload("A" * 32768)]:
            self.assertEqual(self.request(body=bad)[0], 400)
        duplicate = b'{"model":"untrusted",' + json.dumps(payload()).encode()[1:]
        for bad in (duplicate, b'{}{}', b'\x80'):
            conn = HTTPConnection("127.0.0.1", self.api, timeout=3)
            try:
                conn.request("POST", "/v1/responses", bad, {"Authorization": "Bearer " + self.keys[0]})
                self.assertEqual(conn.getresponse().status, 400)
            finally:
                conn.close()
        self.assertEqual(self.inspect()["calls"], 0)
        for _ in range(300):
            self.state.record("primary", {"kind": "rejected"})
        info = self.inspect()
        self.assertEqual(len(info["requests"]), 256)
        self.assertEqual(info["rejected"], 315)
        self.assertTrue(all("prompt" not in item for item in info["requests"]))

    def wait_for_count(self, field, count):
        deadline = time.monotonic() + 2
        while time.monotonic() < deadline:
            if self.inspect()[field] == count:
                return
            time.sleep(0.01)
        self.fail(f"counter {field} did not reach {count}")

    def test_delayed_request_termination_and_reset(self):
        self.reset("slow", "timeout", "late")
        with patch.dict(mock.DELAYS, late=0.25):
            for count in range(1, 4):
                conn = HTTPConnection("127.0.0.1", self.api, timeout=3)
                try:
                    conn.request("POST", "/v1/responses", json.dumps(payload()),
                                 {"Authorization": "Bearer " + self.keys[1]})
                    self.wait_for_count("calls", count)
                finally:
                    conn.close()
                self.wait_for_count("cancelled", count)
            self.wait_for_count("late_attempts", 1)
            self.assertEqual(self.inspect()["accounts"]["secondary"]["cancelled"], 3)
            # A delayed worker marking a stale receipt must not affect new counters.
            item, counters = self.state.record("primary", {"kind": "calls"})
            self.reset("correct")
            self.state.mark(item, counters, "cancelled")
            self.assertEqual(self.inspect()["cancelled"], 0)

    def test_ambiguous_authentication_and_body_framing(self):
        for field in ("authorization", "content-length", "transfer-encoding"):
            conn = HTTPConnection("127.0.0.1", self.api, timeout=3)
            raw = json.dumps(payload()).encode()
            try:
                conn.putrequest("POST", "/v1/responses")
                conn.putheader("Authorization", "Bearer " + self.keys[0])
                conn.putheader("Content-Length", str(len(raw)))
                if field == "authorization":
                    conn.putheader(field, "Bearer " + self.keys[1])
                elif field == "content-length":
                    conn.putheader(field, str(len(raw)))
                else:
                    conn.putheader(field, "chunked")
                conn.endheaders(raw)
                result = conn.getresponse()
                self.assertEqual(result.status, 401 if field == "authorization" else 400)
                result.read()
            finally:
                conn.close()
        info = self.inspect()
        self.assertEqual((info["calls"], info["rejected"]), (0, 3))
        self.assertEqual(info["accounts"]["unknown"]["rejected"], 1)
        self.assertEqual(info["accounts"]["primary"]["rejected"], 2)

    def test_control_cli(self):
        with patch.object(mock, "CONTROL", ("127.0.0.1", self.control)):
            with redirect_stdout(StringIO()) as out:
                mock.main(["reset", "correct", "json"])
            self.assertEqual(json.loads(out.getvalue())["script"], ["correct", "json"])
            self.request(body=payload())
            with redirect_stdout(StringIO()) as out:
                mock.main(["inspect"])
            self.assertEqual(json.loads(out.getvalue())["calls"], 1)
            with self.assertRaises(SystemExit) as failure:
                mock.main(["reset", self.keys[0]])
            self.assertNotIn(self.keys[0], str(failure.exception))
            self.assertEqual(self.inspect()["calls"], 1)

    def test_concurrent_requests_have_one_sequence(self):
        with ThreadPoolExecutor(max_workers=4) as pool:
            statuses = list(pool.map(lambda i: self.request(body=payload(), key=i % 2)[0], range(20)))
        self.assertEqual(statuses.count(503), 4)
        self.assertEqual(self.inspect()["calls"], 20)
        self.assertEqual([r["mode"] for r in self.inspect()["requests"]],
                         ["correct", "correct", "incorrect", "ungradable", "server_error"] * 4)


if __name__ == "__main__":
    unittest.main()
