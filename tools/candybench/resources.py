"""按秒采集隔离容器的 cgroup v2 计数器。调用方先验证各完整 ID 的归属。"""
import math
import os
import re
import select
import subprocess
import threading
import time


# 一条持久会话只用 ash 内建命令。每个空行触发一次采样，断连或失去心跳时退出。
_SCRIPT = r"""
set -f
read -r group </proc/self/cgroup
[ "$group" = "0::/" ]
cd /sys/fs/cgroup
while IFS= read -r -t 15 tick; do
    read -r up rest </proc/uptime
    usage=- nr=- thr=- inactive=-
    while read -r k v rest; do
        case "$k" in
            usage_usec) usage=$v ;;
            nr_throttled) nr=$v ;;
            throttled_usec) thr=$v ;;
        esac
    done <cpu.stat
    read -r current <memory.current
    while read -r k v rest; do
        if [ "$k" = inactive_file ]; then inactive=$v; break; fi
    done <memory.stat
    rb=0 wb=0
    while read -r device fields; do
        for item in $fields; do
            case "$item" in
                rbytes=*) rb=$((rb + ${item#*=})) ;;
                wbytes=*) wb=$((wb + ${item#*=})) ;;
            esac
        done
    done <io.stat
    printf '%s %s %s %s %s %s %s %s\n' "$up" "$usage" "$current" "$inactive" "$rb" "$wb" "$nr" "$thr"
done
"""
_PERIOD = 1.0
_FIELDS = ("usage_usec", "memory_current", "inactive_file", "read_bytes", "write_bytes",
           "nr_throttled", "throttled_usec")


def _parse(line, at):
    values = line.split()
    if len(values) != len(_FIELDS) + 1 or not re.fullmatch(rb"\d+(?:\.\d+)?", values[0]):
        raise ValueError("invalid cgroup sample")
    row = dict(at=at, uptime_s=float(values[0]))
    if not math.isfinite(row["uptime_s"]):
        raise ValueError("invalid uptime")
    for key, value in zip(_FIELDS, values[1:]):
        if value.isdigit():
            row[key] = int(value)
        elif value == b"-" and key in ("nr_throttled", "throttled_usec"):
            row[key] = None
        else:
            raise ValueError("invalid cgroup metric: " + key)
    return row


def _summary(rows):
    duration = rows[-1]["uptime_s"] - rows[0]["uptime_s"] if rows else 0.0

    def delta(key):
        if duration <= 0 or rows[0][key] is None or rows[-1][key] is None:
            return None
        diff = rows[-1][key] - rows[0][key]
        return diff if diff >= 0 else None

    cpu = delta("usage_usec")
    peak = max((max(0, r["memory_current"] - r["inactive_file"]) for r in rows), default=None)
    return dict(samples=len(rows), duration_s=max(0.0, duration),
                cpu_cores=cpu / (duration * 1e6) if cpu is not None else None,
                peak_working_set_mib=peak / 2**20 if peak is not None else None,
                read_bytes=delta("read_bytes"), write_bytes=delta("write_bytes"),
                nr_throttled=delta("nr_throttled"), throttled_usec=delta("throttled_usec"))


class Sampler:
    def __init__(self, ids, timeout_s, *, env=None):
        self._env = env
        self._ids = dict(ids)
        if (not self._ids or any(not isinstance(cid, str) or not re.fullmatch("[0-9a-f]{64}", cid)
                                 for cid in self._ids.values())
                or len(set(self._ids.values())) != len(self._ids)):
            raise ValueError("expected distinct full container IDs")
        if not math.isfinite(timeout_s) or timeout_s <= 0:
            raise ValueError("expected a positive sampling timeout")
        self.rows = {name: [] for name in self._ids}
        self._timeout = timeout_s
        self._procs = {}
        self._stop = threading.Event()
        self._error = None

    def summary(self, start, end):
        """用宿主单调时钟选窗口，用容器 uptime 差计算真实采样时长。"""
        return {name: _summary([r for r in rows if start <= r["at"] <= end])
                for name, rows in self.rows.items()}

    def __enter__(self):
        self._end = time.monotonic() + self._timeout
        try:
            for name, cid in self._ids.items():
                self._procs[name] = subprocess.Popen(
                    ["docker", "exec", "-i", cid, "sh", "-ec", _SCRIPT],
                    stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, bufsize=0,
                    env=self._env)
            self._capture()  # 先确认全部可读，避免把 docker exec 启动成本计入测试。
            self._thread = threading.Thread(target=self._loop, daemon=True)
            self._thread.start()
        except BaseException:
            self._reap()
            raise
        return self

    def _capture(self):
        deadline = min(self._end, time.monotonic() + 8)
        pending = {}
        for name, proc in self._procs.items():
            try:
                proc.stdin.write(b"\n")
            except BrokenPipeError as exc:
                raise RuntimeError(f"{name}: cgroup sampler exited early") from exc
            pending[proc.stdout] = (name, b"")
        while pending and not self._stop.is_set():
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                raise TimeoutError("cgroup sampling timed out")
            for pipe in select.select(list(pending), [], [], min(.25, remaining))[0]:
                name, data = pending[pipe]
                chunk = os.read(pipe.fileno(), 1024)
                data += chunk
                if not chunk or len(data) > 1024:
                    raise RuntimeError(f"{name}: cannot read private cgroup v2 counters")
                if b"\n" in data:
                    self.rows[name].append(_parse(data, time.monotonic()))
                    del pending[pipe]
                else:
                    pending[pipe] = (name, data)

    def _loop(self):
        try:
            tick = time.monotonic()
            while True:
                tick = min(self._end, tick + _PERIOD)
                if self._stop.wait(tick - time.monotonic()) or tick >= self._end:
                    break
                self._capture()
                if time.monotonic() > tick + _PERIOD:
                    tick = time.monotonic()
        except Exception as exc:
            self._error = exc
        finally:
            self._reap()

    def _reap(self):
        for proc in self._procs.values():
            proc.stdin.close()
        deadline = time.monotonic() + 2
        for proc in self._procs.values():
            try:
                proc.wait(timeout=max(0, deadline - time.monotonic()))
            except subprocess.TimeoutExpired:
                proc.kill()
                proc.wait()
            proc.stdout.close()

    def __exit__(self, exc_type, exc_value, traceback):
        self._stop.set()
        self._thread.join()
        if self._error is not None and exc_type is None:
            raise self._error
