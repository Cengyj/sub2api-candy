"""离线测试，所有子进程仅在临时目录内执行本机 shell。"""
import json
from pathlib import Path
import subprocess
import tempfile
import time
import unittest
from unittest.mock import patch

if __package__:
    from . import resources
else:
    import resources


IDS = {"app": "a" * 64, "mock": "b" * 64}


class SummaryTest(unittest.TestCase):
    def test_window_uses_uptime_and_working_set(self):
        sampler = resources.Sampler(IDS, 15)
        sampler.rows["app"] = [
            resources._parse(b"10.0 0 555555555 0 0 0 0 0", 1),
            resources._parse(b"11.0 50000 4194304 1048576 100 200 10 21", 2),
            resources._parse(b"11.5 100000 6291456 1048576 120 200 11 25", 3),
            resources._parse(b"13.0 550000 1024 2048 200 260 13 30", 5),
            resources._parse(b"14.0 999999 555555555 0 1000 2000 30 40", 6),
        ]
        summary = sampler.summary(2, 5)
        self.assertEqual(summary["app"], dict(
            samples=3, duration_s=2, cpu_cores=.25, peak_working_set_mib=5,
            read_bytes=100, write_bytes=60, nr_throttled=3, throttled_usec=9))
        self.assertIsNone(summary["mock"]["peak_working_set_mib"])
        one = sampler.summary(5, 5)["app"]
        self.assertEqual(one["peak_working_set_mib"], 0)
        self.assertIsNone(one["cpu_cores"])
        self.assertIsNone(one["read_bytes"])
        json.dumps([sampler.rows, summary], allow_nan=False)

    def test_unavailable_counters(self):
        a = resources._parse(b"10 55 512 100 234 12 - -", 1)
        b = resources._parse(b"11 50 512 100 230 17 - -", 2)
        summary = resources._summary([a, b])
        for k in ("read_bytes", "nr_throttled", "throttled_usec", "cpu_cores"):
            self.assertIsNone(summary[k])
        self.assertEqual(summary["write_bytes"], 5)
        self.assertIsNone(resources._summary([a, a])["write_bytes"])
        for line in (b"1 2", b"nan 1 2 3 4 5 6 7", b"1 - 2 3 4 5 6 7"):
            with self.assertRaises(ValueError):
                resources._parse(line, 0)

    def test_bad_arguments(self):
        for ids in ({}, {"app": "a" * 12}, {"app": "--help"}, dict(IDS, mock="a" * 64)):
            with self.assertRaises(ValueError):
                resources.Sampler(ids, 10)
        for timeout in (-1, 0, float("nan"), float("inf")):
            with self.assertRaises(ValueError):
                resources.Sampler(IDS, timeout)


class ShellTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        for key, val in {
            "cgroup": "0::/",
            "uptime": "123.45 987.65",
            "cpu.stat": "user_usec 1\nusage_usec 200\nnr_throttled 12\nthrottled_usec 300",
            "memory.current": "8000",
            "memory.stat": "anon 345\ninactive_file 321",
            "io.stat": "8:0 rbytes=123 wbytes=234 rios=1\n8:1 wbytes=346 dbytes=789 rbytes=456",
        }.items():
            (self.root / key).write_text(val + "\n")
        self.procs = []
        real_popen = subprocess.Popen

        def local(args, **kwargs):
            self.assertEqual(args[:3], ["docker", "exec", "-i"])
            self.assertIn(args[3], IDS.values())
            self.assertEqual(args[4:6], ["sh", "-ec"])
            script = (args[6].replace("/proc/uptime", "uptime")
                      .replace("/proc/self/cgroup", "cgroup").replace("/sys/fs/cgroup", "."))
            proc = real_popen(["/bin/bash", "-ec", script], cwd=self.root, **kwargs)
            self.procs.append(proc)
            return proc

        substitute = patch.object(resources.subprocess, "Popen", side_effect=local)
        substitute.start()
        self.addCleanup(substitute.stop)

    def tearDown(self):
        for p in self.procs:
            self.assertIsNotNone(p.poll())
            self.assertTrue(p.stdin.closed and p.stdout.closed)

    def test_persistent_shell(self):
        with patch.object(resources, "_PERIOD", .02), resources.Sampler(IDS, 4) as sampler:
            deadline = time.monotonic() + 2
            while min(map(len, sampler.rows.values())) < 2 and time.monotonic() < deadline:
                time.sleep(.01)
        self.assertEqual(len(self.procs), len(IDS))
        for rows in sampler.rows.values():
            self.assertGreaterEqual(len(rows), 2)
            self.assertEqual(rows[0], dict(at=rows[0]["at"], uptime_s=123.45, usage_usec=200,
                                          memory_current=8000, inactive_file=321, read_bytes=579,
                                          write_bytes=580, nr_throttled=12, throttled_usec=300))

    def test_missing_counters_abort_startup(self):
        (self.root / "cpu.stat").write_text("user_usec 7\n")
        with self.assertRaises(ValueError):
            with resources.Sampler(IDS, 4):
                self.fail("missing CPU sample")

    def test_reject_host_cgroup(self):
        (self.root / "cgroup").write_text("0::/docker/example\n")
        with self.assertRaises(RuntimeError):
            with resources.Sampler(IDS, 4):
                self.fail("unexpected cgroup namespace")

    def test_failed_background_sample(self):
        with self.assertRaisesRegex(ValueError, "usage_usec"):
            with patch.object(resources, "_PERIOD", .02), resources.Sampler(IDS, 4) as sampler:
                (self.root / "cpu.stat").write_text("user_usec 7\n")
                sampler._thread.join(2)

    def test_context_error_is_preserved(self):
        with self.assertRaisesRegex(RuntimeError, "lab stopped"):
            with resources.Sampler(IDS, 4):
                raise RuntimeError("lab stopped")

    def test_automatic_timeout(self):
        (self.root / "io.stat").write_text("")
        (self.root / "cpu.stat").write_text("usage_usec 200\n")
        with resources.Sampler(IDS, .3) as sampler:
            sampler._thread.join(2)
            self.assertFalse(sampler._thread.is_alive())
            self.assertTrue(all(p.poll() is not None for p in self.procs))
        self.assertIsNone(sampler.rows["app"][0]["nr_throttled"])
        self.assertEqual(sampler.rows["app"][0]["read_bytes"], 0)


if __name__ == "__main__":
    unittest.main()
