#!/usr/bin/env python3
"""Exercise the real Compose URL workflow on disposable, private resources."""
import argparse
import base64
from contextlib import suppress
import hashlib
import json
import os
import re
from pathlib import Path
import secrets
import shlex
import subprocess
import tempfile
import time
import urllib.error
import urllib.request
import uuid

from ports import loopback_ports

ROOT = Path(__file__).resolve().parents[2]
os.umask(0o077)


def run(args, **kwargs):
    result = subprocess.run(args, text=True, capture_output=True, **kwargs)
    if result.returncode:
        details = [line for line in result.stderr.splitlines() if any(term in line.lower()
                   for term in ("error", "failed", "invalid", "unhealthy", "denied"))]
        raise RuntimeError(f"{args[0]} exited with {result.returncode}: " + "\n".join(details[-8:]))
    return result.stdout.strip()


def wait_for(check, label, timeout=60):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if check():
            print(label + ": PASS", flush=True)
            return
        time.sleep(0.25)
    raise AssertionError(label + ": timed out")


def main(publicfetch):
    run(["docker", "ps", "--format", "{{.Names}}\t{{.Ports}}"])
    run(["docker", "volume", "ls", "--format", "{{.Name}}"])
    with tempfile.TemporaryDirectory(prefix="relay-processing-compose-") as directory:
        work = Path(directory)
        work.chmod(0o755)
        private, public = work / "signing.pem", work / "public.pem"
        run(["openssl", "genpkey", "-algorithm", "ED25519", "-out", str(private)])
        run(["openssl", "pkey", "-in", str(private), "-pubout", "-out", str(public)])
        public.chmod(0o444)
        env = {key: value for key, value in os.environ.items() if not key.startswith(
            ("COMPOSE_", "RELAY_", "POSTGRES_", "KAFKA_", "CONTENT_", "PROCESSING_", "IDENTITY_", "DELIVERY_"))}
        settings = {}
        for service in ("core", "content", "delivery", "identity", "processing"):
            for line in (ROOT / "deploy/env" / (service + ".env.template")).read_text().splitlines():
                if line and not line.startswith("#"):
                    key, value = line.split("=", 1)
                    settings[key] = value
        project = "relay-processing-check-" + secrets.token_hex(6)
        kafka_port, content_port, metrics_port, processing_port = loopback_ports(4)
        settings.update(COMPOSE_PROJECT_NAME=project, POSTGRES_EXTERNAL_PORT="0",
                        KAFKA_EXTERNAL_PORT=str(kafka_port), CONTENT_HTTP_PORT="0",
                        RELAY_PROCESSING_TOKEN=secrets.token_hex(32),
                        RELAY_DELIVERY_TOKEN=secrets.token_hex(32),
                        DELIVERY_CURSOR_SIGNING_KEY=secrets.token_hex(32),
                        CONTENT_CURSOR_SIGNING_KEY=secrets.token_hex(32),
                        CONTENT_RATE_LIMIT_KEY=secrets.token_hex(32))
        for key in settings:
            if key.endswith("_PASSWORD"):
                settings[key] = secrets.token_hex(24)
        envfile = work / "stack.env"
        envfile.write_text("".join(f"{key}={value}\n" for key, value in settings.items()))
        envfile.chmod(0o600)

        override = work / "test.yml"
        lines = ["services:"]
        for service in ("content", "processing", "delivery"):
            prefix = service.upper() + "_"
            lines += [f"  {service}:", "    env_file: !reset []", "    environment:"]
            for key in (prefix + "DB", prefix + "APP_USER", prefix + "APP_PASSWORD"):
                lines.append(f"      {key}: {json.dumps(settings[key])}")
            if service == "content":
                for key in ("CONTENT_CURSOR_SIGNING_KEY", "CONTENT_RATE_LIMIT_KEY"):
                    lines.append(f"      {key}: {json.dumps(settings[key])}")
                lines += ["    ports: !override",
                          f'      - "127.0.0.1:{content_port}:8080"',
                          f'      - "127.0.0.1:{metrics_port}:9092"']
            if service in ("content", "delivery"):
                lines += ["    volumes: !override", f"      - {json.dumps(str(public) + ':/run/keys/identity-public.pem:ro')}"]
            if service == "processing":
                lines += ["    ports: !override", f'      - "127.0.0.1:{processing_port}:8081"']
        lines += ["  kafka:", "    environment:", '      KAFKA_HEAP_OPTS: "-Xms256m -Xmx512m"']
        override.write_text("\n".join(lines) + "\n")
        base = ["docker", "compose", "--env-file", str(envfile), "-f", str(ROOT / "compose.yml"), "-f", str(override)]
        command = [*base, "-f", str(ROOT / "deploy/compose/processing/local.yml"),
                   "-f", str(ROOT / "deploy/compose/delivery/local.yml"), "--profile", "processing", "--profile", "delivery"]

        def compose(*args):
            return run([*command, *args], cwd=ROOT, env=env)

        def sql(statement, database="relay_processing"):
            return run([*command, "exec", "-T", "postgres", "psql", "-U", settings["POSTGRES_ADMIN_USER"],
                        "-d", database, "-v", "ON_ERROR_STOP=1", "-At"], input=statement, env=env)

        opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
        token, csrf = "", secrets.token_urlsafe(32)

        def request(port, path, method="GET", body=None, expected=200, access=None):
            headers = {}
            if access is not None:
                headers = {"Cookie": f"__Host-relay_access={access}; __Host-relay_csrf={csrf}",
                           "Origin": "https://localhost", "X-CSRF-Token": csrf}
            if body is not None:
                headers.update({"Content-Type": "application/json", "Idempotency-Key": str(uuid.uuid4())})
            req = urllib.request.Request(f"http://127.0.0.1:{port}{path}", method=method, headers=headers,
                                         data=None if body is None else json.dumps(body).encode())
            try:
                response = opener.open(req, timeout=5)
            except urllib.error.HTTPError as error:
                response = error
            with response:
                assert response.status == expected, f"{method} {path}: {response.status}, expected {expected}"
                raw = response.read()
                return json.loads(raw) if raw and response.headers.get_content_type() == "application/json" else None

        def sign(owner):
            def encode(value):
                return base64.urlsafe_b64encode(value).decode().rstrip("=")
            now = int(time.time())
            header = {"alg": "EdDSA", "kid": "local-1", "typ": "relay-at+jwt"}
            claims = {"iss": "relay-identity", "aud": ["relay-api"], "sub": owner, "sid": str(uuid.uuid4()),
                      "iat": now, "exp": now + 300, "csrf_hash": encode(hashlib.sha256(csrf.encode()).digest())}
            signing = work / "input"
            signing.write_text(encode(json.dumps(header).encode()) + "." + encode(json.dumps(claims).encode()))
            signature = work / "signature"
            run(["openssl", "pkeyutl", "-sign", "-rawin", "-inkey", str(private), "-in", str(signing), "-out", str(signature)])
            return signing.read_text() + "." + encode(signature.read_bytes())

        def metrics(port):
            with opener.open(f"http://127.0.0.1:{port}/metrics", timeout=5) as response:
                assert response.status == 200
                text = response.read().decode()
            assert settings["RELAY_PROCESSING_TOKEN"] not in text
            allowed = {"operation", "outcome", "phase", "reason", "action", "kind", "state", "le"}
            for line in text.splitlines():
                if line.startswith("#") or "{" not in line:
                    continue
                labels = re.findall(r'(\w+)="([^"]*)"', line.split("}", 1)[0])
                metric = line.split("{", 1)[0]
                names = {name for name, _ in labels}
                if metric == "relay_processing_errors_total":
                    assert names == {"component", "reason"}
                elif metric.startswith("relay_grpc_server_duration_seconds_"):
                    expected = {"method", "code"}
                    if metric.endswith("_bucket"):
                        expected.add("le")
                    assert names == expected, "unexpected gRPC metric labels"
                elif metric.startswith("relay_http_"):
                    assert names <= {"operation", "status", "le"}, "unbounded HTTP metric label"
                else:
                    assert names <= allowed, f"unexpected metric labels for {metric}"
            return text

        def sample(text, key):
            for line in text.splitlines():
                if line.startswith(key + " "):
                    return float(line.split()[1])
            raise AssertionError("missing metric " + key)

        def ready(port):
            try:
                request(port, "/readyz")
                return True
            except (urllib.error.URLError, TimeoutError, AssertionError):
                return False

        def stop_processing(label, allow_deadline=False):
            identifier = compose("ps", "-aq", "processing")
            compose("stop", "processing")
            stopped = json.loads(run(["docker", "inspect", identifier]))[0]["State"]
            assert not stopped["OOMKilled"]
            events = [json.loads(line) for line in run([
                "docker", "events", "--since", "5m", "--until", str(int(time.time()) + 2),
                "--filter", "container=" + identifier, "--filter", "event=kill", "--filter", "event=die",
                "--format", "{{json .}}"
            ]).splitlines()]
            signal = max(event["timeNano"] for event in events if event["Action"] == "kill"
                         and event["Actor"]["Attributes"].get("signal") == "15")
            exited = next(event["timeNano"] for event in events if event["Action"] == "die" and event["timeNano"] > signal)
            elapsed = (exited - signal) / 1_000_000_000
            observations = []
            for line in compose("logs", "--no-color", "--since", str(signal // 1_000_000_000 - 1), "processing").splitlines():
                if "{" not in line:
                    continue
                try:
                    entry = json.loads(line[line.index("{"):])
                except json.JSONDecodeError:
                    continue
                if entry.get("ts", 0) >= signal / 1_000_000_000 - 0.1:
                    observations.append(entry)
            deadline = any(
                (entry.get("msg") == "Processing shutdown deadline exceeded"
                 and entry.get("reason") == "shutdown_deadline")
                or (entry.get("msg") == "Processing shutdown phase"
                    and entry.get("phase") == "river" and entry.get("outcome") == "deadline")
                for entry in observations
            )
            code = stopped["ExitCode"]
            print(f"{label}: SIGTERM exit={code} in {elapsed:.3f}s, deadline={deadline}", flush=True)
            for entry in observations:
                if entry.get("msg") == "Processing shutdown started":
                    print(f"  app shutdown started {entry['ts'] - signal / 1e9:.3f}s after SIGTERM", flush=True)
                if entry.get("msg") == "Processing shutdown phase":
                    print("  shutdown phase=" + entry["phase"] + " outcome=" + entry["outcome"]
                          + " seconds=" + str(entry["duration"]), flush=True)
            assert elapsed < 15, f"{label}: shutdown took {elapsed:.3f}s"
            if code == 0:
                assert not deadline, "shutdown deadline reported as success"
                completed = {entry.get("phase") for entry in observations
                             if entry.get("msg") == "Processing shutdown phase" and entry.get("outcome") == "success"}
                assert {"http", "river", "background", "clients", "postgres"} <= completed, completed
            else:
                assert allow_deadline and code == 1 and deadline, "unexpected Processing shutdown failure"
            print(label + ": PASS", flush=True)

        try:
            compose("config", "--quiet")
            print("Building and starting the canonical Processing Compose workflow", flush=True)
            run(["task", "workflow:up", "WORKFLOW_COMPOSE=" + shlex.join(base)], cwd=ROOT, env=env)
            identifier = compose("ps", "-q", "processing")
            container = json.loads(run(["docker", "inspect", identifier]))[0]
            host = container["HostConfig"]
            assert host["NanoCpus"] == 2_000_000_000 and host["Memory"] == 512 * 1024 * 1024
            assert host["MemorySwap"] == host["Memory"] and container["Config"]["User"] == "app"
            runtime_env = dict(line.split("=", 1) for line in container["Config"]["Env"])
            assert not runtime_env.get("PROCESSING_MIGRATOR_PASSWORD") and not runtime_env.get("PROCESSING_MIGRATOR_USER")
            assert container["State"]["Health"]["Status"] == "healthy"
            print("Non-root runtime, 2 CPU/512 MiB, no swap and migrator credentials: PASS", flush=True)
            admin = compose("port", "processing", "8081").rsplit(":", 1)[1]
            content = compose("port", "content", "8080").rsplit(":", 1)[1]
            content_metrics = compose("port", "content", "9092").rsplit(":", 1)[1]
            wait_for(lambda: ready(content), "Content readiness")
            compose("exec", "-T", "processing", "/app/processing", "health")

            request(content, "/metrics", expected=404)
            assert sample(metrics(content_metrics), "relay_content_snapshot_up") == 1
            assert sample(metrics(admin), "relay_processing_snapshot_up") == 1
            targets = [str(uuid.uuid4()) for _ in range(3)]
            try:
                for index, state in enumerate(("pending", "result_pending", "completed")):
                    result_fields = ",result_id,result_hash,result_outcome" if index in (1, 2) else ""
                    result_values = f",'{uuid.uuid4()}',decode(repeat('00',32),'hex'),'failed'" if index in (1, 2) else ""
                    completed = "now()" if state == "completed" else "NULL"
                    sql(f"INSERT INTO processing.runs(run_id,item_id,generation,operation,state,created_at,updated_at,completed_at{result_fields}) "
                        f"VALUES('{targets[index]}','{uuid.uuid4()}',1,'extract_web','{state}',now()-interval '60 seconds',now(),{completed}{result_values});")
                    if index in (1, 2):
                        sql(f"INSERT INTO processing.results(run_id,result_id,schema_version,payload,payload_hash,created_at) "
                            f"SELECT run_id,result_id,1,convert_to('private-metrics-body','UTF8'),result_hash,now()-interval '30 seconds' "
                            f"FROM processing.runs WHERE run_id='{targets[index]}';")
                text = metrics(admin)
                for state in ("pending", "result_pending"):
                    assert sample(text, 'relay_processing_runs{state="' + state + '"}') == 1
                    age = sample(text, 'relay_processing_oldest_run_age_seconds{state="' + state + '"}')
                    lower, upper = (25, 45) if state == "result_pending" else (55, 75)
                    assert lower <= age <= upper, f"{state} age {age}, expected [{lower},{upper}]"
                assert sample(text, "relay_processing_retained_payloads") == 2
                assert "private-metrics-body" not in text and all(target not in text for target in targets)
            finally:
                sql("DELETE FROM processing.runs WHERE run_id IN (" + ",".join("'" + value + "'" for value in targets) + ");")
            sql("REVOKE SELECT ON processing.results FROM processing_app;")
            text = metrics(admin)
            assert sample(text, "relay_processing_snapshot_up") == 0 and "relay_processing_runs{" not in text
            sql("GRANT SELECT ON processing.results TO processing_app;")
            sql("REVOKE SELECT ON content.outbox FROM content_app;", database="relay_content")
            text = metrics(content_metrics)
            assert sample(text, "relay_content_snapshot_up") == 0 and "relay_content_outbox_pending " not in text
            sql("GRANT SELECT ON content.outbox TO content_app;", database="relay_content")
            print("Real metrics SQL: active states, ages, retained payloads and unknown DB failure: PASS", flush=True)

            sql("REVOKE INSERT ON processing.inbox FROM processing_app;")
            request(admin, "/readyz", expected=503)
            request(admin, "/healthz")
            sql("GRANT INSERT ON processing.inbox TO processing_app;")
            request(admin, "/readyz")
            sql("REVOKE USAGE ON SEQUENCE processing.river_job_id_seq FROM processing_app;")
            request(admin, "/readyz", expected=503)
            sql("GRANT USAGE ON SEQUENCE processing.river_job_id_seq TO processing_app;")
            request(admin, "/readyz")
            sql("ALTER ROLE processing_app SET default_transaction_read_only=on; "
                "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE usename='processing_app';")
            request(admin, "/readyz", expected=503)
            request(admin, "/healthz")
            sql("ALTER ROLE processing_app RESET default_transaction_read_only; "
                "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE usename='processing_app';")
            wait_for(lambda: ready(admin), "Readiness recovers after DB connections are replaced")
            print("Readiness rejects missing handoff/sequence privileges and read-only DB; liveness survives: PASS", flush=True)

            owner = str(uuid.uuid4())
            token = sign(owner)
            foreign = sign(str(uuid.uuid4()))
            compose("stop", "processing", "kafka")
            request(content, "/readyz")
            source = "https://go.dev/doc/effective_go" if publicfetch else "http://127.0.0.1/blocked-compose-fixture"
            captured = request(content, "/api/v1/items", "POST", {"source_type": "url", "url": source}, 201, token)
            item_id = str(uuid.UUID(captured["item_id"]))
            path = "/api/v1/items/" + item_id
            assert request(content, path, access=token)["processing"]["state"] == "pending"
            text = metrics(content_metrics)
            assert sample(text, "relay_content_outbox_pending") >= 1
            assert sample(text, 'relay_http_requests_total{operation="CaptureItem",status="201"}') >= 1
            assert sample(text, 'relay_http_request_duration_seconds_count{operation="CaptureItem",status="201"}') >= 1
            if not publicfetch:
                wait_for(lambda: 'relay_content_outbox_publish_total{outcome="error"}' in metrics(content_metrics),
                         "Outbox broker outage is observed")
            print("Capture persists while Processing and Kafka are stopped: PASS", flush=True)
            compose("up", "-d", "--wait", "kafka", "processing")
            admin = compose("port", "processing", "8081").rsplit(":", 1)[1]
            content = compose("port", "content", "8080").rsplit(":", 1)[1]

            def terminal():
                observed = request(content, path, access=token)
                state = observed["processing"]["state"]
                if publicfetch and state == "failed":
                    raise AssertionError("Public fetch failed: " + observed["processing"]["error_code"])
                if state != ("ready" if publicfetch else "failed"):
                    return False
                if publicfetch:
                    assert "goroutines" in observed["enrichment"]["plain_text"].lower()
                else:
                    assert observed["processing"]["error_code"] == "blocked_destination"
                return True
            wait_for(terminal, "Container Capture -> Kafka -> Processing -> Content terminal result", 120)
            if publicfetch:
                found = request(content, "/api/v1/items/search?q=goroutines", access=token)
                assert item_id in json.dumps(found)
                assert item_id not in json.dumps(request(content, "/api/v1/items/search?q=goroutines", access=foreign))
            request(content, path, access=foreign, expected=404)
            wait_for(lambda: sql(f"SELECT state='completed' AND NOT EXISTS (SELECT 1 FROM processing.results p WHERE p.run_id=r.run_id) FROM processing.runs r WHERE item_id='{item_id}';") == "t",
                     "Local completion and result payload cleanup")
            text = metrics(admin)
            fetch_outcome = "success" if publicfetch else "blocked_destination"
            assert sample(text, 'relay_processing_operation_duration_seconds_count{operation="fetch",outcome="' + fetch_outcome + '"}') >= 1
            if publicfetch:
                assert sample(text, 'relay_processing_operation_duration_seconds_count{operation="parser",outcome="ready"}') >= 1
            assert sample(text, 'relay_processing_operation_duration_seconds_count{operation="apply",outcome="accepted"}') >= 1
            assert all(value not in text for value in (source, token, csrf, owner, item_id))
            assert sample(text, "relay_processing_retained_payloads") == 0
            print("Real fetch/parser/Apply observations, payload cleanup and bounded private-free labels: PASS", flush=True)

            if not publicfetch:
                compose("stop", "processing")
                captured_retry = request(content, "/api/v1/items", "POST",
                                         {"source_type": "url", "url": source + "-retry"}, 201, token)
                retry_id = str(uuid.UUID(captured_retry["item_id"]))
                wait_for(lambda: sql(f"SELECT count(*) FROM content.outbox WHERE aggregate_id='{retry_id}' AND published_at IS NOT NULL;",
                                     database="relay_content") == "1", "Retry fixture published before Content outage")
                compose("stop", "content")
                sql("REVOKE DELETE ON processing.inbox FROM processing_app;")
                compose("up", "-d", "--no-deps", "processing")
                admin = compose("port", "processing", "8081").rsplit(":", 1)[1]

                def observed_failures():
                    try:
                        text = metrics(admin)
                    except (urllib.error.URLError, TimeoutError):
                        return False
                    return ('relay_processing_worker_retries_total{phase="extract",reason="content_unavailable"}' in text
                            and 'relay_processing_cleanup_batches_total{outcome="internal_error"}' in text)

                wait_for(observed_failures, "Real Content retry and cleanup rollback error counters")
                sql("GRANT DELETE ON processing.inbox TO processing_app;")
                wait_for(lambda: ready(admin), "Readiness restored after cleanup privilege repair")
                compose("start", "content")
                content = compose("port", "content", "8080").rsplit(":", 1)[1]
                wait_for(lambda: ready(content), "Content restarted after observed outage")
                wait_for(lambda: sql(f"SELECT state='completed' FROM processing.runs WHERE item_id='{retry_id}';") == "t",
                         "Observed retry recovers after Content restart")

            prefix = "http://127.0.0.1/"
            long_url = prefix + "x" * (8192 - len(prefix))
            capture = request(content, "/api/v1/items", "POST", {"source_type": "url", "url": long_url}, 201, token)

            def long_url_blocked():
                item = request(content, "/api/v1/items/" + capture["item_id"], access=token)
                result = item["processing"]
                return result["state"] == "failed" and result["error_code"] == "blocked_destination"
            wait_for(long_url_blocked, "8192-byte URL reaches destination validation", 120)

            stop_processing("Healthy shutdown")
            recovery = request(content, "/api/v1/items", "POST", {"source_type": "url",
                               "url": source + "?shutdown_recovery=" + str(uuid.uuid4())}, 201, token)
            recovery_id = str(uuid.UUID(recovery["item_id"]))
            wait_for(lambda: sql(f"SELECT count(*) FROM content.outbox WHERE aggregate_id='{recovery_id}' AND published_at IS NOT NULL;",
                                database="relay_content") == "1", "Recovery fixture durably published")
            compose("stop", "content")
            compose("up", "-d", "--no-deps", "processing")
            assert "content" not in compose("ps", "--status", "running", "--services").splitlines()
            admin = compose("port", "processing", "8081").rsplit(":", 1)[1]
            wait_for(lambda: ready(admin), "Processing restarted without Content")
            wait_for(lambda: sql(f"SELECT count(*) FROM processing.runs WHERE item_id='{recovery_id}' AND state='pending';") == "1",
                     "Unfinished recovery run admitted before dependency outage")
            compose("stop", "kafka")
            request(admin, "/readyz")
            request(admin, "/healthz")
            compose("exec", "-T", "processing", "/app/processing", "health")
            compose("stop", "postgres")
            request(admin, "/readyz", expected=503)
            request(admin, "/healthz")
            text = metrics(admin)
            assert sample(text, "relay_processing_snapshot_up") == 0 and "relay_processing_runs{" not in text
            stop_processing("Dependency outage shutdown", allow_deadline=True)
            compose("up", "-d", "--wait", "--no-deps", "postgres", "kafka")
            compose("up", "-d", "--wait", "--no-deps", "content")
            compose("up", "-d", "--wait", "--no-deps", "processing")
            content = compose("port", "content", "8080").rsplit(":", 1)[1]
            wait_for(lambda: ready(content), "Content restored after shutdown")
            wait_for(lambda: sql(f"SELECT count(*) FROM processing.runs WHERE item_id='{recovery_id}' AND state='completed';") == "1",
                     "Unfinished run completes after process/dependency restart", 180)
            observed = request(content, "/api/v1/items/" + recovery_id, access=token)
            assert observed["processing"]["state"] == ("ready" if publicfetch else "failed")
            assert sql(f"SELECT count(*) FROM processing.runs WHERE item_id='{recovery_id}';") == "1"
            stop_processing("Recovered healthy shutdown")
            compose("up", "-d", "--wait", "--no-deps", "processing")
            admin = compose("port", "processing", "8081").rsplit(":", 1)[1]
            request(admin, "/readyz")
            compose("pause", "postgres")
            try:
                request(admin, "/readyz", expected=503)
                request(admin, "/healthz")
                stop_processing("Unresponsive database shutdown", allow_deadline=True)
            finally:
                compose("unpause", "postgres")
        except Exception:
            with suppress(RuntimeError):
                print(compose("ps", "--all"), flush=True)
            raise
        finally:
            compose("down", "--volumes", "--remove-orphans")
            assert not run(["docker", "ps", "-aq", "--filter", "label=com.docker.compose.project=" + project])
            assert not run(["docker", "volume", "ls", "-q", "--filter", "label=com.docker.compose.project=" + project])
            print("Only the disposable project containers/networks/volumes removed", flush=True)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--publicfetch", action="store_true", help="Also require real outbound HTTPS/parser/accepted Search")
    main(parser.parse_args().publicfetch)
