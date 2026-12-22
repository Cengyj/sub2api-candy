"""Docker endpoint selection must fail before the first container operation."""
import os
from pathlib import Path
import unittest
from unittest.mock import patch

if __package__:
    from . import lab
else:
    import lab


class EndpointTest(unittest.TestCase):
    def setUp(self):
        lab.engine_env.cache_clear()
        self.addCleanup(lab.engine_env.cache_clear)

    def test_forbid_remote_or_missing_socket(self):
        for host in ("tcp://other.test:1234", "ssh://other.test", "unix://relative", "unix:///not/a/socket"):
            with patch.dict(os.environ, {"DOCKER_HOST": host}), patch.object(lab.subprocess, "run") as run:
                with self.assertRaises(RuntimeError):
                    lab.docker("image", "inspect", "unused")
                run.assert_not_called()

    def test_engine_does_not_depend_on_later_context_changes(self):
        host = "unix:///tmp/synthetic.sock"
        with patch.dict(os.environ, {"DOCKER_HOST": host, "DOCKER_CONTEXT": "other",
                                     "COMPOSE_FILE": "other", "ADMIN_PASSWORD": "unused"}), \
                patch.object(Path, "is_socket", return_value=True):
            env = lab.engine_env()
            self.assertEqual(env["DOCKER_HOST"], host)
            for k in ("DOCKER_CONTEXT", "COMPOSE_FILE", "ADMIN_PASSWORD"):
                self.assertNotIn(k, env)
            os.environ["DOCKER_HOST"] = "tcp://different.test"
            self.assertEqual(lab.engine_env()["DOCKER_HOST"], host)

    @patch.object(lab, "engine_env", return_value={})
    @patch.object(lab.subprocess, "run")
    def test_database_error_counters_only(self, run, env):
        run.return_value = lab.subprocess.CompletedProcess(
            [], 0, b"candybench 55P03 ERROR: extra\ncandybench 00000 LOG: test\n",
            b"candybench 55P03 ERROR: message\ncandybench 40001 ERROR: example\n")
        self.assertEqual(lab.database_errors("abc123"*2, 1000.42), {"55P03": 2, "40001": 1})
        run.assert_called_once_with(["docker", "logs", "--since", "1000.42", "abc123"*2],
                                    env={}, capture_output=True, timeout=15)
        with self.assertRaises(RuntimeError):
            lab.database_errors("different-project", 0)
        self.assertEqual(run.call_count, 1)
