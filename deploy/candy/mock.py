"""Isolated Responses fixture. Only the container's loopback can change the script.

python3 -B mock.py serve                 # needs two fresh CANDY_*_KEY values
python3 -B mock.py reset                 # restore the five-round cycle
python3 -B mock.py reset correct slow    # alternate success / delayed success
python3 -B mock.py inspect               # bounded, sanitized receipt log
"""

from collections import deque
import hashlib
import hmac
from http.client import HTTPConnection
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
import re
import select
import sys
from threading import BoundedSemaphore, Lock, Thread
import time


CONTROL = ("127.0.0.1", 8090)
GPT6_MODELS = ("gpt-6.1-sol", "gpt-6-astra", "gpt-6.3-astra", "gpt-6.2-sol")
MODELS = ("gpt-5.4", "gpt-5.5", *GPT6_MODELS)
EFFORTS = ("low", "medium", "high", "xhigh")
DEFAULT = ("correct", "correct", "incorrect", "ungradable", "server_error")
ERRORS = {"unauthorized": 401, "forbidden": 403, "rate_limited": 429, "server_error": 503}
DELAYS = {"slow": 20, "late": 4, "timeout": 100}
# The message is deliberately unrelated to any limit. It must stay out of
# reports, receipts and the UI, even when an error arrives inside HTTP 200.
LIMIT_MESSAGE = "CANDY_FIXTURE_MESSAGE_DO_NOT_EXPOSE"
LIMITS = {
    "limit_requests": (429, {"code": "rate_limit_exceeded"}, {
        "x-ratelimit-remaining-requests": "0", "x-ratelimit-reset-requests": "14s", "Retry-After": "5",
    }),
    "limit_tokens": (429, {"code": "rate_limit_exceeded"}, {
        "x-ratelimit-remaining-tokens": "0", "x-ratelimit-reset-tokens": "2s",
    }),
    "limit_credit": (429, {"code": "credit_balance_exhausted"}, {}),
    "limit_quota": (429, {"code": "insufficient_quota"}, {}),
    "limit_window": (429, {"type": "usage_limit_reached"}, {
        "x-codex-primary-used-percent": "100", "x-codex-primary-window-minutes": "300",
        "x-codex-primary-reset-after-seconds": "40",
        "x-codex-secondary-used-percent": "100", "x-codex-secondary-window-minutes": "10080",
        "x-codex-secondary-reset-after-seconds": "90",
    }),
    "limit_sse": (200, {"type": "usage_limit_reached", "resets_in_seconds": 16}, {}),
    "limit_json": (200, {"code": "project_spend_limit_exceeded"}, {}),
    "limit_unknown": (429, {}, {"Retry-After": "120"}),
}
MODES = set(DEFAULT) | set(ERRORS) | set(DELAYS) | set(LIMITS) | {
    "json", "empty", "empty_body", "truncated", "disconnected", "duplicate", "invalid_marker",
    "model_mismatch", "effort_mismatch", "cancelled", "error", "long",
}

# Deliberately independent of the service's template and solver. The only
# variable input is six canonical ASCII numbers in [3,14].
CELL = r"([3-9]|1[0-4])"
ROW = "、".join([CELL] * 3)
QUESTION = re.compile(
    rf"袋中有苹果、桃子、西瓜三种口味的糖果。按这一口味顺序，圆形分别有 {ROW} 颗，五角星形分别有 {ROW} 颗。"
    r"你能凭触感选择形状，取出前无法辨认口味。取后不放回，必须事先确定两种形状各取多少颗。"
    r"最少共取多少颗，才能保证有两颗形状不同的糖果，其中一颗是苹果味，另一颗是桃子味？"
    r"请说明取法及为什么不能更少。最后一行仅写 FINAL_ANSWER: 后接一个十进制整数，全文只出现一次该标记。"
)
OAUTH_INSTRUCTIONS = "请独立解答用户的题目，遵守题面指定的输出格式。"
# v0.2.30 backend/internal/pkg/openai/instructions.txt is used only for 'hi'.
HI_INSTRUCTIONS_SHA256 = "42842be69650ae563d212695e8d3f3591534908fd8ca33b63f742daf41f88b65"
PROBE = "Call the probe_ping function with ok=true to acknowledge readiness. You must use the tool."
PROBE_TOOL = {
    "type": "function", "name": "probe_ping", "description": "Capability probe. Call to acknowledge.",
    "parameters": {"type": "object", "properties": {"ok": {"type": "boolean"}}, "required": ["ok"]},
}


def solve(numbers):
    """Minimize the four minimal sufficient allocations above the two watermelon floors."""
    a, b, c, d, e, f = numbers
    # Beyond (c+1,f+1), force both target flavors in one shape, or
    # force opposite flavors in the two shapes. Ties favor fewer circles.
    x, y = min(((max(a, b), 0), (0, max(d, e)), (a, e), (b, d)),
               key=lambda xy: (sum(xy), xy[0]))
    return c + 1 + x, f + 1 + y


def supported_efforts(model):
    return EFFORTS + ("max",) if model in GPT6_MODELS else EFFORTS


def classify(body):
    """Only return allowlisted values. Never record or echo invalid payloads."""
    if not isinstance(body, dict) or body.get("model") not in MODELS:
        return None
    try:
        text = body["input"][0]["content"][0]["text"]
    except (KeyError, TypeError, IndexError):
        return None
    if not isinstance(text, str) or body["input"] != [
        {"role": "user", "content": [{"type": "input_text", "text": text}]}
    ]:
        return None
    base = {"model", "input", "stream"}
    if text == PROBE:
        if (body.keys() == base | {"tools", "tool_choice", "max_output_tokens"}
                and body["stream"] is False and body["tools"] == [PROBE_TOOL]
                and body["tool_choice"] == "required" and type(body["max_output_tokens"]) is int
                and body["max_output_tokens"] == 512):
            return {"kind": "probes", "model": body["model"]}
        return None
    if body.get("stream") is not True:
        return None
    if text == "hi":
        if body.keys() - base - {"instructions", "store"} or body.get("store", False) is not False:
            return None
        if "instructions" in body:
            instructions = body["instructions"]
            if not isinstance(instructions, str) or (instructions != "probe" and
                    hashlib.sha256(instructions.encode()).hexdigest() != HI_INSTRUCTIONS_SHA256):
                return None
        return {"kind": "connectivity", "model": body["model"]}
    match = QUESTION.fullmatch(text)
    if not match or body.get("store") is not False:
        return None
    reasoning = body.get("reasoning")
    if (not isinstance(reasoning, dict) or reasoning.keys() != {"effort"}
            or reasoning["effort"] not in supported_efforts(body["model"])):
        return None
    base |= {"reasoning", "store"}
    if body.keys() == base | {"instructions"} and body["instructions"] == OAUTH_INSTRUCTIONS:
        profile = "oauth"
    elif (body.keys() == base | {"max_output_tokens"} and type(body["max_output_tokens"]) is int
          and body["max_output_tokens"] == 4096):
        profile = "apikey"
    else:
        return None
    numbers = list(map(int, match.groups()))
    circles, stars = solve(numbers)
    return {"kind": "calls", "model": body["model"], "effort": reasoning["effort"],
            "profile": profile, "prompt": text, "numbers": numbers, "circles": circles, "stars": stars,
            "expected": circles + stars}


def counters():
    return dict(received=0, models=0, connectivity=0, probes=0, rejected=0, calls=0,
                cancelled=0, late_attempts=0)


class Scenario:
    """Script position and receipt order are assigned together, before any delay."""

    def __init__(self, primary, secondary, delay=0, *, tertiary=""):
        if primary == secondary or any(
            not re.fullmatch(r"[!-~]{16,512}", key) for key in (primary, secondary)
        ):
            raise ValueError("two distinct fixture keys required")
        self.credentials = {"primary": "Bearer " + primary, "secondary": "Bearer " + secondary}
        if tertiary:
            if tertiary in (primary, secondary) or not re.fullmatch(r"[!-~]{16,512}", tertiary):
                raise ValueError("invalid third fixture")
            self.credentials["tertiary"] = "Bearer " + tertiary
        self.delay = delay
        self.lock = Lock()
        self.reset([])

    def account(self, headers):
        values = headers.get_all("Authorization", [])
        if len(values) == 1 and values[0].isascii():
            for name, expected in self.credentials.items():
                if hmac.compare_digest(values[0], expected):
                    return name
        return "unknown"

    def reset(self, modes):
        if not isinstance(modes, list) or len(modes) > 64 or any(
            not isinstance(m, str) or m not in MODES for m in modes
        ):
            return False
        with self.lock:
            self.script = tuple(modes) or DEFAULT
            self.requests = deque(maxlen=256)
            self.accounts = {name: counters() for name in (*self.credentials, "unknown")}
            self.totals = counters()
        return True

    def record(self, account, fields, *, tools=False, context=False):
        with self.lock:
            kind = fields["kind"]
            item = dict(fields, account=account, tools=tools, context=context,
                        received_ms=time.time_ns() // 1_000_000)
            if kind == "calls":
                item["mode"] = self.script[self.totals["calls"] % len(self.script)]
            counts = self.totals, self.accounts[account]
            for group in counts:
                group["received"] += 1
                group[kind] += 1
            item["sequence"] = self.totals["received"]
            # Model discovery is counted separately from POST /responses.
            if kind != "models":
                self.requests.append(item)
            return item, counts

    def mark(self, item, counts, field):
        # A late completion after reset can only touch its own generation.
        with self.lock:
            if not item.get(field):
                item[field] = True
                for group in counts:
                    group[field] += 1

    def inspect(self):
        with self.lock:
            return dict(self.totals, script=self.script, accounts={k: v.copy() for k, v in self.accounts.items()},
                        requests=[item.copy() for item in self.requests])


def encode(obj):
    return json.dumps(obj, ensure_ascii=False, separators=(",", ":")).encode()


def answer(item):
    if item["kind"] == "connectivity":
        return "hi"
    mode = item["mode"]
    if mode == "empty":
        return ""
    total = item["expected"]
    a, b, c, d, e, f = item["numbers"]
    explanation = (
        f"圆形取 {item['circles']} 颗，五角星形取 {item['stars']} 颗。"
        f"为避免一种形状全是西瓜味，至少先取 {c+1} 颗圆形和 {f+1} 颗星形。"
        "还要保证某一形状同时有苹果和桃子，或两种形状分别保证相反的目标口味。"
        f"四种办法至少各需再取 {max(a,b)}、{max(d,e)}、{a+e}、{b+d} 颗，"
        f"因此最少共取 {total} 颗。"
    )
    if mode == "long":
        explanation += "\n" + "用于检查长文本换行与键盘滚动。" * 400
    if mode == "invalid_marker":
        return explanation + "\nFINAL_ANSWER：" + str(total)
    value = str(total + (mode == "incorrect")) + (" 颗" if mode == "ungradable" else "")
    return explanation + "\nFINAL_ANSWER: " + value


def response_body(item):
    """Serialize a complete JSON response, SSE turn, or intended protocol fault."""
    mode, model, effort = item.get("mode"), item["model"], item.get("effort")
    rid, mid = f"resp_{item['sequence']}", f"msg_{item['sequence']}"
    if mode == "model_mismatch":
        model = next(m for m in MODELS if m != model)
    if mode == "effort_mismatch":
        effort = next(e for e in supported_efforts(model) if e != effort)
    response = {"id": rid, "object": "response", "status": "completed", "model": model,
                "output": [], "usage": {"input_tokens": 160, "output_tokens": 107,
                                         "output_tokens_details": {"reasoning_tokens": 12}}}
    if effort:
        response["reasoning"] = {"effort": effort}
    if item["kind"] == "probes":
        response["output"] = [{"type": "function_call", "name": "probe_ping",
                               "call_id": "call_probe", "arguments": '{"ok":true}'}]
        return "application/json", encode(response)
    if mode == "empty_body":
        return "application/json", b""
    text = answer(item)
    message = {"id": mid, "type": "message", "role": "assistant", "status": "completed",
               "content": [{"type": "output_text", "text": text}]}
    if text:
        response["output"].append(message)
    if mode == "json":
        return "application/json", encode(response)
    frames = []
    if text:
        location = dict(response_id=rid, output_index=0, content_index=0, item_id=mid)
        for chunk in text.splitlines(keepends=True):
            frames.append(dict(location, type="response.output_text.delta", delta=chunk))
    if mode == "disconnected":
        pass  # Deliberate EOF after apparently valid answer digits.
    elif mode == "error":
        frames.append({"type": "error", "code": "server_error"})
    elif mode in ("truncated", "cancelled"):
        response["status"] = "incomplete" if mode == "truncated" else "cancelled"
        if mode == "truncated":
            response["incomplete_details"] = {"reason": "max_output_tokens"}
        frames.append({"type": "response." + response["status"], "response": response})
    else:
        if text:
            frames.append(dict(location, type="response.output_text.done", text=text))
            frames.append(dict(type="response.output_item.done", response_id=rid, output_index=0, item=message))
        frames.append({"type": "response.completed", "response": response})
        if mode == "duplicate":
            frames.append(frames[-1])
    wire = b"".join(b"data: " + encode(frame) + b"\n\n" for frame in frames)
    if mode != "disconnected":
        wire += b"data: [DONE]\n\n"
    return "text/event-stream", wire


class Server(ThreadingHTTPServer):
    """Bound pending requests, handler threads, and per-socket I/O time."""

    def __init__(self, address, handler, state):
        self.state = state
        self.slots = BoundedSemaphore(24)
        super().__init__(address, handler)

    def process_request(self, request, address):
        request.settimeout(5)
        if not self.slots.acquire(blocking=False):
            self.shutdown_request(request)
            return
        try:
            super().process_request(request, address)
        except BaseException:
            self.slots.release()
            raise

    def process_request_thread(self, request, address):
        try:
            super().process_request_thread(request, address)
        finally:
            self.slots.release()

    def handle_error(self, request, client_address):
        # Exceptions must not dump raw paths, headers, or request bodies.
        print('{"error":"mock_handler_failed"}', file=sys.stderr)


def unique_object(pairs):
    result = dict(pairs)
    if len(result) != len(pairs):
        raise ValueError("duplicate field")
    return result


class Handler(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def send_error(self, code, *args, **kwargs):
        self.send_json(code, {"error": "invalid_request"})

    def reply(self, code, content_type, data, headers=None):
        self.send_response(code)
        self.send_header("Content-Type", content_type)
        self.send_header("Content-Length", str(len(data)))
        self.send_header("Connection", "close")
        if headers:
            for key, value in headers.items():
                self.send_header(key, value)
        self.end_headers()
        self.wfile.write(data)

    def send_json(self, code, obj):
        self.reply(code, "application/json", encode(obj))

    def body(self):
        lengths = self.headers.get_all("Content-Length", [])
        if (len(lengths) != 1 or not re.fullmatch("[0-9]{1,5}", lengths[0])
                or "Transfer-Encoding" in self.headers or "Content-Encoding" in self.headers):
            raise ValueError("invalid framing")
        size = int(lengths[0])
        if not 0 < size <= 32768:
            raise ValueError("invalid size")
        raw = self.rfile.read(size)
        if len(raw) != size:
            raise ValueError("incomplete body")
        return json.loads(raw.decode(), object_pairs_hook=unique_object)


class Upstream(Handler):
    def send_scripted(self, item):
        mode = item.get("mode")
        if mode in ERRORS:
            return self.send_json(ERRORS[mode], {"error": {"code": "fixture_error"}})
        if mode in LIMITS:
            status, fields, headers = LIMITS[mode]
            error = dict(fields, message=LIMIT_MESSAGE)
            if mode == "limit_sse":
                event = encode({"type": "error", "error": error})
                return self.reply(status, "text/event-stream", b"data: " + event + b"\n\ndata: [DONE]\n\n")
            return self.reply(status, "application/json", encode({"error": error}), headers)
        self.reply(200, *response_body(item))

    def do_GET(self):
        if self.path == "/health":
            return self.send_json(200, {"status": "ok"})
        manifest = re.fullmatch(r"/backend-api/codex/models(?:\?client_version=[0-9.]{1,24})?", self.path)
        if self.path != "/v1/models" and not manifest:
            return self.send_error(404)
        state = self.server.state
        account = state.account(self.headers)
        if account == "unknown":
            state.record(account, {"kind": "rejected"})
            return self.send_error(401)
        state.record(account, {"kind": "models"})
        if manifest:
            return self.send_json(200, {"models": [dict(slug=m) for m in MODELS]})
        self.send_json(200, {"object": "list", "data": [
            dict(id=model, object="model", owned_by="fixture", reasoning=True,
                 supported_reasoning_levels=supported_efforts(model), input_modalities=["text"],
                 supported_endpoints=["/responses"], default_reasoning_level="medium")
            for model in MODELS
        ]})

    def do_POST(self):
        if self.path not in ("/v1/responses", "/backend-api/codex/responses"):
            return self.send_error(404)
        state = self.server.state
        account = state.account(self.headers)
        body, fields = None, None
        try:
            body = self.body()
            if account != "unknown":
                fields = classify(body)
        except (ValueError, RecursionError, OSError):
            pass
        obj = body if isinstance(body, dict) else {}
        item, counts = state.record(
            account, fields or {"kind": "rejected"}, tools="tools" in obj or "tool_choice" in obj,
            context=any(k in obj for k in ("previous_response_id", "messages", "conversation"))
            or (isinstance(obj.get("input"), list) and len(obj["input"]) > 1),
        )
        if not fields:
            return self.send_error(401 if account == "unknown" else 400)
        mode = item.get("mode")
        wait = DELAYS.get(mode, state.delay) if mode else 0
        try:
            # Detect socket close even before response headers. This measures
            # the connection only; it does not infer who initiated cancellation.
            if wait:
                deadline = time.monotonic() + wait
                if select.select([self.connection], [], [], wait)[0]:
                    state.mark(item, counts, "cancelled")
                    if mode != "late":
                        return
                    time.sleep(max(0, deadline - time.monotonic()))
                    state.mark(item, counts, "late_attempts")
            self.send_scripted(item)
        except OSError:
            state.mark(item, counts, "cancelled")


class Control(Handler):
    def do_GET(self):
        if self.path != "/inspect":
            return self.send_error(404)
        self.send_json(200, self.server.state.inspect())

    def do_POST(self):
        if self.path != "/reset":
            return self.send_error(404)
        try:
            if self.server.state.reset(self.body()):
                return self.send_json(200, self.server.state.inspect())
        except (ValueError, RecursionError, OSError):
            pass
        self.send_error(400)


def main(args):
    if args in ([], ["serve"]):
        try:
            state = Scenario(os.environ.get("CANDY_PRIMARY_KEY", ""),
                             os.environ.get("CANDY_SECONDARY_KEY", ""), delay=0.55,
                             tertiary=os.environ.get("CANDY_TERTIARY_KEY", ""))
        except ValueError:
            raise SystemExit('{"error":"invalid_fixture_keys"}')
        with Server(("0.0.0.0", 8081), Upstream, state) as api, Server(CONTROL, Control, state) as control:
            worker = Thread(target=control.serve_forever, daemon=True)
            worker.start()
            try:
                api.serve_forever()
            finally:
                control.shutdown()
                worker.join()
        return
    if args != ["inspect"] and args[0] != "reset":
        raise SystemExit('{"error":"invalid_action"}')
    conn = HTTPConnection(*CONTROL, timeout=3)
    try:
        if args[0] == "inspect":
            conn.request("GET", "/inspect")
        else:
            conn.request("POST", "/reset", encode(args[1:]))
        result = conn.getresponse()
        if result.status != 200:
            raise SystemExit('{"error":"invalid_action"}')
        print(encode(json.loads(result.read())).decode())
    except (ValueError, OSError):
        raise SystemExit('{"error":"control_unavailable"}')
    finally:
        conn.close()


if __name__ == "__main__":
    main(sys.argv[1:])
