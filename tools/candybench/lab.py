"""Disposable single-node lab. No external model, existing URL or credentials accepted."""
import contextlib
from functools import lru_cache
import http.client
import json
import os
from pathlib import Path
import re
import secrets
import shutil
import socket
import subprocess
import tempfile
import time
import uuid


HERE = Path(__file__).resolve().parent
BASE = HERE.parents[1] / "deploy/candy"
LIMITS = {"app": (1, 512), "postgres": (1, 512), "redis": (.25, 128), "mock": (.5, 192)}
SETTINGS = """CREATE EXTENSION IF NOT EXISTS pg_stat_statements;
INSERT INTO settings(key,value,updated_at) VALUES
 ('admin_compliance_acknowledgement:1','{"version":"v2026.06.10","admin_user_id":1,"fixture":"isolated test only"}',now()),
 ('openai_codex_version_auto_sync_enabled','false',now()),('claude_code_version_auto_sync_enabled','false',now()),
 ('channel_monitor_enabled','false',now()),('upstream_billing_probe_settings','{"enabled":false,"interval_minutes":30}',now())
ON CONFLICT (key) DO NOTHING;"""


def check(ok, message):
    if not ok:
        raise RuntimeError(message)


@lru_cache(maxsize=1)
def engine_env():
    # Resolve once before the first image lookup. Suppress implicit context
    # selection, compose environment files and unexpected remote connections.
    host = os.environ.get("DOCKER_HOST", "unix:///var/run/docker.sock")
    check(host.startswith("unix:///") and Path(host[7:]).is_socket(),
          "set DOCKER_HOST to the local engine Unix socket")
    env = {k: v for k, v in os.environ.items() if k in
           ("PATH", "HOME", "DOCKER_CONFIG", "LANG", "LC_ALL", "USER")}
    env["DOCKER_HOST"] = host
    return env


def docker(*args, stdin=None, env=None, timeout=60):
    # Do not echo Compose secrets, SQL or unexpected API payloads on errors.
    result = subprocess.run(["docker", *args], input=stdin, capture_output=True,
                            env=env if env is not None else engine_env(), timeout=timeout, text=True)
    if result.returncode:
        errors = re.findall(r"ERROR:\s+(.+)", result.stderr)
        reason = re.sub(r"[a-zA-Z0-9_-]{20,}", "…", errors[0][:150]) if errors else ""
        if args[0] == "compose" and result.stderr:
            reason = re.sub(r"[a-zA-Z0-9_-]{24,}", "…", result.stderr.strip()[-420:])
        raise RuntimeError("docker " + args[0] + " failed " + str(result.returncode) + " " + reason)
    return result.stdout.strip()


def database_errors(postgres, since):
    # Keep only SQLSTATE counts from this disposable PostgreSQL. No error
    # messages, statement text, parameters, or logs of other services.
    check(re.fullmatch(r"[a-f0-9]{12,64}", postgres), "invalid container id")
    lines = subprocess.run(["docker", "logs", "--since", str(since), postgres],
                           env=engine_env(), capture_output=True, timeout=15)
    check(lines.returncode == 0, "unable to collect database error counters")
    counts = {}
    for source in (lines.stdout, lines.stderr):
        for code in re.findall(rb"^candybench ([0-9A-Z]{5}) (?:ERROR|FATAL|PANIC):", source, re.M):
            key = code.decode("ascii")
            counts[key] = counts.get(key, 0) + 1
    return counts


def overlay(options, upstream):
    services = {
        "postgres": {"command": [
            "postgres", "-c", "shared_preload_libraries=pg_stat_statements",
            "-c", "pg_stat_statements.track_planning=on", "-c", "track_commit_timestamp=on",
            "-c", "log_line_prefix=candybench %e ", "-c", "log_min_error_statement=panic"]},
        "app": {"environment": {
            "RUN_MODE": "standard" if options.mode == "standard" else "simple",
            "SIMPLE_MODE_GROUP_ISOLATION": str(options.mode == "isolated").lower(),
            "CANDY_MONITOR_EXPECTED_REPLICAS": "1", "CANDY_MONITOR_FLEET_ATTESTED": "true",
            "CANDY_MONITOR_GUARDED_GROUP_IDS": ""}},
        "mock": {"working_dir": "/mock", "user": "65534:65534", "command": ["python3", "-B", "upstream.py"],
                 "volumes": [{"type": "bind", "source": str(upstream / name),
                              "target": "/mock/" + name, "read_only": True}
                             for name in ("upstream.py", "mock.py")],
                 "environment": {"BIZ_MS": str(options.biz_ms), "CHECK_MS": str(options.check_ms),
                                 "SCRIPT_ACCOUNT": str(options.script_account), "CALL_BUDGET": str(options.budget)}},
        "redis": {},
    }
    for name, (cpu, memory) in LIMITS.items():
        services[name].update(cpus=cpu, mem_limit=f"{memory}m", restart="no",
                              logging={"driver": "local", "options": {"max-size": "4m", "max-file": "2"}})
    # Random private /28s keep the default Docker address pool intact. The
    # engine refuses conflicting ranges before any service can start.
    subnet = f"10.{200+secrets.randbelow(40)}.{secrets.randbelow(256)}."
    networks = {name: {"ipam": {"config": [{"subnet": subnet + suffix}]}}
                for name, suffix in (("sandbox", "0/28"), ("ingress", "16/28"))}
    return {"services": services, "networks": networks}


@contextlib.contextmanager
def disposable(options):
    """Start a fresh project, verify its network, quotas, image IDs and database before use."""
    check(re.fullmatch(r"sub2api-candy-(?:monitor|perf):[0-9a-f]{12}", options.image),
          "use a local sub2api-candy-perf:<commit12> image")
    images = {"app": options.image, "mock": "python:3.13-alpine",
              "postgres": "postgres:18-alpine", "redis": "redis:8.4-alpine"}
    hashes = {k: docker("image", "inspect", "--format", "{{.Id}}", tag) for k, tag in images.items()}
    name = "candyperf-" + secrets.token_hex(10)
    check(not docker("ps", "-aq", "--filter", f"label=com.docker.compose.project={name}"),
          "project already in use")
    for kind in ("volume", "network"):
        check(not docker(kind, "ls", "-q", "--filter", "name=" + name), "project resource conflict")
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        port = s.getsockname()[1]
    with tempfile.TemporaryDirectory(prefix=name) as tmp:
        directory = Path(tmp)
        for src in (HERE / "upstream.py", BASE / "mock.py"):
            dst = directory / src.name
            shutil.copyfile(src, dst)
            dst.chmod(0o444)
        override = directory / "limits.json"
        override.write_text(json.dumps(overlay(options, directory)))
        # There is no persisted .env or client key.
        env = engine_env().copy()
        env.update(CANDY_IMAGE=options.image, CANDY_MOCK_IMAGE=images["mock"], CANDY_PORT=str(port),
                   CANDY_COMMIT=options.image.split(":")[1], ADMIN_EMAIL=name + "@candy.example.test")
        for key in ("POSTGRES_PASSWORD", "REDIS_PASSWORD", "JWT_SECRET", "ADMIN_PASSWORD",
                    "TOTP_ENCRYPTION_KEY", "CANDY_PRIMARY_KEY", "CANDY_SECONDARY_KEY"):
            env[key] = secrets.token_hex(32)
        prefix = ("compose", "-p", name, "--env-file", "/dev/null",
                  "-f", str(BASE / "compose.yaml"), "-f", str(override))
        try:
            docker(*prefix, "up", "--no-build", "--pull", "never", "-d",
                   "--wait", "--wait-timeout", "120", env=env, timeout=160)
            ids = {}
            for service, (cpu, memory) in LIMITS.items():
                cid = docker(*prefix, "ps", "-q", service, env=env)
                check(re.fullmatch("[a-f0-9]{64}", cid), "missing private service")
                info = json.loads(docker("inspect", cid))[0]
                labels = info["Config"]["Labels"]
                host = info["HostConfig"]
                check(labels["com.docker.compose.project"] == name and
                      labels["com.docker.compose.service"] == service and info["Image"] == hashes[service]
                      and host["NanoCpus"] == round(cpu * 1e9) and host["Memory"] == memory * 2**20
                      and info["State"]["Running"],
                      "different container, quota or image")
                expected = {name + "_sandbox"}
                if service == "app":
                    expected.add(name + "_ingress")
                    check(host["PortBindings"] == {"8080/tcp": [{"HostIp": "127.0.0.1", "HostPort": str(port)}]},
                          "unexpected app port")
                check(set(info["NetworkSettings"]["Networks"]) == expected, "unexpected networks")
                ids[service] = cid
            check(docker("network", "inspect", "--format", "{{.Internal}}", name + "_sandbox") == "true"
                  and not re.search(r"(?m)^(default|0\.0\.0\.0/0)\s", docker("exec", ids["app"], "ip", "route")),
                  "isolation check failed")
            lab = Lab(ids, port, env, options)
            lab.images = hashes
            yield lab
            for cid in ids.values():
                check(docker("inspect", "--format",
                             "{{.RestartCount}} {{.State.OOMKilled}} {{.State.Running}}", cid)
                      == "0 false true", "service restarted, stopped or OOM")
        finally:
            # Names are random and no external volumes or networks are specified.
            docker(*prefix, "down", "-v", "--timeout", "6", env=env, timeout=100)


class Lab:
    def __init__(self, ids, port, env, options):
        self.ids, self.port, self.options = ids, port, options
        self.admin = None
        check(self.sql("SELECT (SELECT count(*) FROM accounts)+(SELECT count(*) FROM users)"
                       "+(SELECT count(*) FROM api_keys)+(SELECT count(*) FROM candy_monitor_policies)") == "1",
              "expected empty lab with one administrator")
        self.sql(SETTINGS)
        login = self.api("/auth/login", dict(email=env["ADMIN_EMAIL"], password=env["ADMIN_PASSWORD"]))
        check(login["user"]["id"] == 1 and login["user"]["role"] == "admin", "unexpected admin")
        self.admin = login["access_token"]
        self.setup(env["CANDY_PRIMARY_KEY"])

    def sql(self, text):
        return docker("exec", "-i", self.ids["postgres"], "psql", "-XqAt", "-v", "ON_ERROR_STOP=1",
                      "-U", "candy", "-d", "candy", stdin=text + "\n")

    def rows(self, query):
        return [json.loads(s) for s in self.sql("SELECT row_to_json(t) FROM (" + query + ") t").splitlines()]

    def mock(self, *modes):
        result = docker("exec", self.ids["mock"], "python3", "-B", "mock.py",
                        *("reset", *modes) if modes else ("inspect",))
        return json.loads(result)

    def api(self, path, payload=None, *, method=None, token=None):
        conn = http.client.HTTPConnection("127.0.0.1", self.port, timeout=20)
        headers = {"Content-Type": "application/json", "Idempotency-Key": str(uuid.uuid4())}
        if token or self.admin:
            headers["Authorization"] = "Bearer " + (token or self.admin)
        try:
            conn.request(method or ("GET" if payload is None else "POST"), "/api/v1" + path,
                         None if payload is None else json.dumps(payload), headers)
            r = conn.getresponse()
            data = json.loads(r.read())
            if r.status not in (200, 201) or "data" not in data:
                reason = str(data.get("reason", data.get("code", "")))
                raise RuntimeError(f"{path} HTTP {r.status} {reason if re.fullmatch('[A-Z0-9_]+', reason) else ''}")
            return data["data"]
        finally:
            conn.close()

    def monitor(self, path, payload=None, method=None):
        if payload is not None and not path.endswith("/preview"):
            payload = dict(payload, operation_id=str(uuid.uuid4()))
        return self.api("/admin/candy-monitor" + path, payload, method=method)

    def setup(self, secret):
        opts = self.options
        def group(name):
            return self.api("/admin/groups", dict(
                name=name, platform="openai", rate_multiplier=1, subscription_type="standard",
                allow_live=False, allow_image_generation=False, allow_batch_image_generation=False,
                allow_messages_dispatch=True, default_mapped_model="gpt-5.4"))["id"]

        self.group, self.dest = group("source"), group("recovery")
        # A second binding during intervention exercises isolation and serves as
        # a backup route. Normal throughput cells share *all* tested accounts.
        incident = opts.action != "none"
        self.biz_group = group("traffic") if incident else self.group
        n = opts.accounts
        check(1 <= n <= 4000 and 2 <= opts.slots <= 32 and
              re.fullmatch(r"[0-9a-f]{64}", secret), "invalid fixture")
        extra = json.dumps(dict(openai_responses_supported=True,
                                upstream_request_id_header="X-Candy-Mock-Receipt",
                                openai_compact_mode="force_on"))
        self.sql(f"""BEGIN;
INSERT INTO accounts(name,platform,type,credentials,extra,concurrency,priority,status,schedulable,error_message)
SELECT 'check-'||i,'openai','apikey',
       jsonb_build_object('base_url','http://mock:8081','api_key','{secret}-'||i,
          'model_mapping',jsonb_build_object('gpt-5.4','gpt-5.4','gpt-6.1-sol','gpt-6.1-sol')),
       '{extra}'::jsonb,{opts.slots},1,'active',true,''
FROM generate_series(1,{n+int(incident)}) i ORDER BY i;
INSERT INTO account_groups(account_id,group_id,priority)
SELECT id,{self.group},1 FROM accounts WHERE id<={n};
INSERT INTO account_groups(account_id,group_id,priority)
SELECT id,{self.biz_group},1 FROM accounts WHERE {self.biz_group}<>{self.group};
COMMIT;
ANALYZE accounts; ANALYZE account_groups;""")
        check(self.sql(f"SELECT count(*) FROM accounts WHERE id BETWEEN 1 AND {n}"
                       " AND credentials->>'api_key' LIKE '%-'||id::text") == str(n), "unexpected account ids")
        token, self.uid = self.admin, 1
        if opts.mode == "standard":
            auth = dict(email="load@candy.example.test", password=secrets.token_hex(32))
            user = self.api("/admin/users", dict(auth, username="business", role="user", balance=1000,
                                                concurrency=16, allowed_groups=[self.biz_group]))
            self.uid = user["id"]
            check(self.uid != 1 and user["role"] == "user", "not an ordinary user")
            token = self.api("/auth/login", auth)["access_token"]
        key = self.api("/keys", dict(name="traffic", group_id=self.biz_group), token=token)
        check(key.get("key") and key["group_id"] == self.biz_group, "unexpected key")
        self.key, self.key_id = key["key"], key["id"]
        self.start_balance = self.sql(f"SELECT balance::text FROM users WHERE id={self.uid}")
        check(re.fullmatch(r"[0-9]+(\.[0-9]+)?", self.start_balance), "invalid fixture balance")

    def activate(self):
        current = self.monitor("/settings")
        check(not current["enabled"] and current["version"] == 1, "site already enabled")
        params = {k: current[k] for k in ("version", "daily_budget", "account_budget")}
        self.monitor("/settings", dict(params, enabled=True, concurrency=self.options.concurrency,
                                      allow_removal=False, allow_auto_restore=False), "PUT")
        for _ in range(35):
            ready = docker("exec", self.ids["redis"], "redis-cli", "--raw", "EVAL_RO",
                           """local now=redis.call('TIME')[1]
                           return {redis.call('ZCARD',KEYS[1]),redis.call('ZCOUNT',KEYS[2],'('..now,'+inf'),
                                   redis.call('EXISTS',KEYS[3])}""", "3", "concurrency:owners:v1",
                           "candy:monitor:probe:v1:ready", "concurrency:uncertain:v1")
            if ready.splitlines() == ["1", "1", "0"] and self.monitor("/settings")["fleet_ready"]:
                return
            time.sleep(.35)
        raise RuntimeError("fleet not ready")

    def prepare(self):
        opts = self.options
        cfg = dict(name="throughput", account_ids=[], group_id=self.group, model="gpt-6.1-sol",
                   effort="medium", mode=opts.question, rounds=1, interval_seconds=opts.interval,
                   failure_action=opts.action, failure_threshold=opts.failures, timezone="UTC",
                   target_group_id=self.dest if opts.action == "move" else 0,
                   interval_minutes=0, window_minutes=0, start_hour=0, end_hour=0, daily_budget=0,
                   duration_days=0, accept_unknown_cost=True)
        if opts.action != "none":
            cfg["recovery_mode"] = {1: "next_pass", 3: "three_passes"}.get(
                opts.passes, f"after_{opts.passes}_passes")
        if opts.explicit:
            cfg.update(account_ids=list(range(1, opts.accounts + 1)), group_id=0)
        preview = self.monitor("/policies/preview", dict(config=cfg, enabled=True))
        check(dict({"target_group_id": 0}, **preview["config"]) == cfg and
              preview["members"] == opts.accounts and preview["eligible"] == min(100, opts.accounts),
              "scope or eligibility mismatch: " + str((preview["members"], preview["eligible"],
                      [t.get("reason") for t in preview.get("targets", [])[:1]])))
        return dict(config=cfg, version=0, enabled=True, preview_id=preview["preview_id"])
