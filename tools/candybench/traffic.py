"""对隔离网关按固定到达率发送普通 Responses 请求，不重试，不丢弃迟到项。"""

from collections import Counter, deque
from concurrent.futures import ThreadPoolExecutor
import http.client
import json
import math
import re
import secrets
import socket
import threading
import time


_LIMIT = 64 * 1024
_MODEL = "gpt-5.4"
_ANSWER = "LAB_GATEWAY_OK"


def _serial(result):
    match = re.fullmatch(r"resp_lab_([1-9][0-9]{0,17})", result["id"])
    message, = result["output"]
    part, = message["content"]
    usage = result["usage"]
    if (not match or result["model"] != _MODEL or result["status"] != "completed"
            or result.get("error") or message["role"] != "assistant"
            or part["type"] != "output_text" or part["text"] != _ANSWER
            or (usage["input_tokens"], usage["output_tokens"], usage["total_tokens"]) != (23, 7, 30)):
        raise ValueError
    return int(match[1])


def _stream(response, row, due):
    """只计首个非空文本增量。网关可在 response.completed 后直接结束流。"""
    remaining = _LIMIT
    created = None
    text = ""
    serial = 0
    done = False
    while True:
        line = response.readline(remaining + 1)
        if not line:
            break
        remaining -= len(line)
        if remaining < 0:
            raise ValueError
        line = line.strip()
        if not line or line.startswith((b":", b"event:")):
            continue
        if not line.startswith(b"data:"):
            raise ValueError
        payload = line[5:].strip()
        if serial and not done and payload == b"[DONE]":
            done = True
            continue
        if serial:
            raise ValueError
        event = json.loads(payload)
        kind = event["type"]
        if kind == "response.created" and created is None:
            created = event["response"]["id"]
        elif not created:
            raise ValueError
        elif kind == "response.output_text.delta":
            delta = event["delta"]
            if not isinstance(delta, str):
                raise ValueError
            if delta and not text:
                row["ttft_ms"] = (time.monotonic() - due) * 1000
            text += delta
        elif kind == "response.completed":
            result = event["response"]
            if result["id"] != created or text != _ANSWER:
                raise ValueError
            serial = _serial(result)
        elif kind not in ("response.output_item.added", "response.content_part.added",
                          "response.output_text.done", "response.content_part.done", "response.output_item.done"):
            raise ValueError
    if not serial:
        raise ValueError
    return serial


def _receive(response, row, due):
    mime = response.getheader("Content-Type", "").split(";")[0].strip().lower()
    if mime != ("text/event-stream" if row["stream"] else "application/json"):
        raise ValueError
    if row["stream"]:
        serial = _stream(response, row, due)
    else:
        raw = response.read(_LIMIT + 1)
        if len(raw) > _LIMIT:
            raise ValueError
        serial = _serial(json.loads(raw))
    # 应用可能仅把上游回执保存到账本，未转发自定义响应头。
    receipt = response.getheader("X-Candy-Mock-Receipt")
    if response.length or (receipt is not None and receipt != f"load-{serial}"):
        raise ValueError
    return serial


def run(port, key, rps, seconds, start):
    """start 使用 time.monotonic()，计划时刻固定，不由上一请求的完成时刻决定。"""
    if type(port) is not int or not 1024 <= port <= 65535:
        raise ValueError("需要回环高位端口")
    if type(key) is not str or not re.fullmatch(r"[!-~]+", key):
        raise ValueError("业务密钥格式无效")
    if (type(rps) is not int or rps <= 0 or type(seconds) is not int or seconds <= 0
            or type(start) not in (int, float) or not math.isfinite(start)):
        raise ValueError("无效的到达率、时长或起点")

    local = threading.local()
    connections = []
    suffix = secrets.token_hex(6).upper()
    headers = {"Authorization": "Bearer " + key, "Content-Type": "application/json"}

    def send(i, due):
        stream = bool(i % 2)
        marker = f"CANDY_LAB_NORMAL_{i}_{suffix}"
        body = json.dumps({"model": _MODEL, "stream": stream, "input": [
            {"role": "user", "content": [{"type": "input_text", "text": marker}]}
        ]}).encode()
        if not hasattr(local, "conn"):
            local.conn = http.client.HTTPConnection("127.0.0.1", port, timeout=10)
            connections.append(local.conn)
        conn = local.conn
        request_headers = dict(headers, Accept="text/event-stream" if stream else "application/json")
        row = dict(i=i, stream=stream, latency_ms=None, ttft_ms=None,
                   lag_ms=(time.monotonic() - due) * 1000, serial=0, error="")
        try:
            conn.request("POST", "/v1/responses", body, request_headers)
            with conn.getresponse() as response:
                if response.status != 200:
                    row["error"] = f"http_{response.status}"
                else:
                    row["serial"] = _receive(response, row, due)
        except (socket.timeout, TimeoutError):
            row["error"] = "timeout"
        except (OSError, http.client.HTTPException):
            row["error"] = "transport"
        except (ValueError, TypeError, KeyError, IndexError, AttributeError, RecursionError):
            row["error"] = "semantic"
        row["latency_ms"] = (time.monotonic() - due) * 1000
        if row["error"]:
            conn.close()
        elif not stream:
            row["ttft_ms"] = row["latency_ms"]
        return row

    jobs = deque()
    rows = []
    try:
        with ThreadPoolExecutor(max_workers=64) as pool:
            for i in range(rps * seconds):
                due = start + i / rps
                while (remaining := due - time.monotonic()) > 0:
                    time.sleep(remaining)
                jobs.append(pool.submit(send, i, due))
                # 仅回收已完成的任务，不等待空闲线程或改变下一次计划时刻。
                while jobs and jobs[0].done():
                    rows.append(jobs.popleft().result())
            rows.extend(job.result() for job in jobs)
    finally:
        for conn in connections:
            conn.close()
    receipts = Counter(r["serial"] for r in rows if r["serial"])
    for row in rows:
        if receipts[row["serial"]] > 1:
            row["error"] = "duplicate"
    return rows


def _quantiles(values):
    ordered = sorted(values)
    n = len(ordered)
    return dict(n=n, **{f"p{p}": ordered[math.ceil(p * n / 100) - 1] if n else None
                      for p in (50, 95, 99)})


def stats(rows):
    """延迟和流式首字时间只计成功样本，发起迟到和错误统计覆盖所有计划项。"""
    ok = [r for r in rows if not r["error"]]
    errors = Counter(r["error"] for r in rows if r["error"])
    return dict(planned=len(rows), ok=len(ok), errors=len(rows) - len(ok), error_counts=dict(errors),
                latency_ms=_quantiles(r["latency_ms"] for r in ok),
                sse_ttft_ms=_quantiles(r["ttft_ms"] for r in ok if r["stream"]),
                lag_ms=_quantiles(r["lag_ms"] for r in rows))
