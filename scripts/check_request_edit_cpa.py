"""Exercise request editing in an isolated Linux CPA container.

Requires Docker, a built Linux library, and the selected CPA image. An optional
local plugin state supplies one credential for two small real-upstream probes.
The existing CPA service and its configuration are never modified.
"""

import argparse
import hashlib
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
from pathlib import Path
import shutil
import socket
import subprocess
import threading
import time
import urllib.error
import urllib.request
import uuid

from check_plugin import check_plugin


def run(args):
    root = Path(args.work_dir).resolve()
    root.mkdir(mode=0o700, parents=True, exist_ok=False)
    library = Path(args.library).resolve()
    check_plugin(library, args.version)
    auths = root / "auths"
    plugins = auths / "plugins/linux/amd64"
    data = auths / "plugin-data/mistral-bridge-comum"
    plugins.mkdir(parents=True)
    data.mkdir(parents=True, mode=0o700)
    shutil.copy2(library, plugins / "mistral-bridge-comum.so")
    captures = []
    capture_lock = threading.Lock()

    class Upstream(BaseHTTPRequestHandler):
        def log_message(self, *_):
            pass

        def do_POST(self):
            body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
            headers = {k.lower(): v for k, v in self.headers.items()}
            with capture_lock:
                captures.append({"body": body, "headers": headers})
            usage = {"prompt_tokens": 7, "completion_tokens": 1, "total_tokens": 8}
            if body.get("stream"):
                events = [
                    {"id": "mock", "object": "chat.completion.chunk", "model": "mock-upstream", "choices": [{"index": 0, "delta": {"content": "OK"}}]},
                    {"id": "mock", "object": "chat.completion.chunk", "model": "mock-upstream", "choices": [{"index": 0, "delta": {}, "finish_reason": "stop"}], "usage": usage},
                ]
                payload = ("".join("data: " + json.dumps(e) + "\n\n" for e in events) + "data: [DONE]\n\n").encode()
                content_type = "text/event-stream"
            else:
                payload = json.dumps({"id": "mock", "object": "chat.completion", "model": "mock-upstream", "choices": [{"index": 0, "message": {"role": "assistant", "content": "OK"}, "finish_reason": "stop"}], "usage": usage}).encode()
                content_type = "application/json"
            self.send_response(200)
            self.send_header("Content-Type", content_type)
            self.send_header("Content-Length", str(len(payload)))
            self.end_headers()
            self.wfile.write(payload)

    mock = ThreadingHTTPServer(("127.0.0.1", 0), Upstream)
    threading.Thread(target=mock.serve_forever, daemon=True).start()
    with socket.socket() as reserved:
        reserved.bind(("127.0.0.1", 0))
        port = reserved.getsockname()[1]
    config = {
        "config-version": 8,
        "server": {"host": "127.0.0.1", "port": port},
        "access": {"api-keys": ["request-edit-test-client"]},
        "management": {"allow-remote": False, "secret-key": "request-edit-test-management", "disable-control-panel": True},
        "plugins": {"enabled": True, "dir": "/root/.cli-proxy-api/plugins", "configs": {"mistral-bridge-comum": {"enabled": True}}},
    }
    config_path = root / "config.yaml"
    config_path.write_text(json.dumps(config), encoding="utf-8")
    config_path.chmod(0o600)
    state = {
        "keys": [{"id": "mock-key", "label": "Mock upstream", "secret": "mock-secret", "base_url": f"http://127.0.0.1:{mock.server_port}/v1", "enabled": True, "channel": "vibe"}],
        "models": [{"id": "mock-model", "client_model": "request-edit-test", "upstream_model": "mock-upstream", "key_id": "mock-key", "enabled": True}],
        "catalog": [], "debug_mode": True,
    }
    state_path = data / "state.json"
    state_path.write_text(json.dumps(state), encoding="utf-8")
    state_path.chmod(0o600)
    container = "mistralbridge-request-edit-" + uuid.uuid4().hex[:8]
    subprocess.run(["docker", "run", "-d", "--name", container, "--network", "host", "-v", f"{auths}:/root/.cli-proxy-api", "-v", f"{config_path}:/CLIProxyAPI/config.yaml", args.image], check=True, stdout=subprocess.DEVNULL)
    report = {"image": args.image, "version": args.version, "binary_sha256": hashlib.sha256(library.read_bytes()).hexdigest(), "container": container, "port": port, "checks": []}
    api_root = "/v0/management/plugins/mistral-bridge-comum"

    def http(path, body=None, method=None, management=True, headers=None):
        request_headers = {"Authorization": "Bearer " + ("request-edit-test-management" if management else "request-edit-test-client")}
        request_headers.update(headers or {})
        payload = None
        if body is not None:
            payload = json.dumps(body).encode()
            request_headers["Content-Type"] = "application/json"
        request = urllib.request.Request(f"http://127.0.0.1:{port}" + path, data=payload, method=method, headers=request_headers)
        try:
            with urllib.request.urlopen(request, timeout=60) as response:
                return response.status, response.read()
        except urllib.error.HTTPError as error:
            return error.code, error.read()

    def api(path, body=None, method=None):
        status, response = http(api_root + path, body, method)
        assert status == 200, f"{path}: expected HTTP 200, got {status}"
        return json.loads(response)

    def ready():
        for _ in range(80):
            try:
                status, response = http("/v1/models", management=False)
                if status == 200 and any(m["id"] == "request-edit-test" for m in json.loads(response).get("data", [])):
                    return
            except (OSError, urllib.error.URLError):
                pass
            time.sleep(0.25)
        raise AssertionError("isolated CPA did not publish the test model")

    def passed(name):
        report["checks"].append(name)
        print("PASS " + name, flush=True)

    def wait_new_log(model, stream, existing):
        for _ in range(80):
            rows = api("/logs")["logs"]
            row = next((row for row in rows if row["id"] not in existing and row["model"] == model and row.get("stream", False) == stream), None)
            if row is not None:
                return row
            time.sleep(0.05)
        raise AssertionError("completion log was not published")

    def chat(stream=False, endpoint="chat/completions", extra=None, expected=200):
        body = {"model": "request-edit-test", "stream": stream, "seed": 42, "metadata": {"source": "rename", "drop": "delete", "rows": [{"id": 1}, {"id": 2}]}}
        messages = [{"role": "developer", "content": "Reply OK."}, {"role": "user", "content": "Test."}]
        if endpoint == "responses":
            body.update(input=messages, max_output_tokens=32)
        else:
            body.update(messages=messages, max_completion_tokens=32, store=False, stream_options={"include_usage": True})
        body.update(extra or {})
        before = len(captures)
        status, response = http("/v1/" + endpoint, body, management=False, headers={"X-Client-Tag": "client-tag", "X-Unmapped": "unmapped"})
        assert status == expected, f"{endpoint} stream={stream}: expected {expected}, got {status}"
        if expected != 200:
            assert len(captures) == before, "rejected edit still sent an upstream request"
            return None
        assert len(captures) == before + 1, "completion did not reach the mock upstream"
        if stream:
            marker = b"[DONE]" if endpoint == "chat/completions" else b"response.completed"
            assert marker in response, "SSE response did not finish"
        else:
            assert json.loads(response).get("object") == ("chat.completion" if endpoint == "chat/completions" else "response")
        return captures[-1]

    def publish_models():
        current = api("/state")
        api("/config", {"models_revision": current["models_revision"]}, "PATCH")

    try:
        ready()
        assert api("/state")["request_edit"] == {"builtin_enabled": True, "auto_drop_incompatible": True, "rules": []}
        passed("legacy state defaults to enabled builtin mappings")
        status, page = http("/v0/resource/plugins/mistral-bridge-comum/console")
        assert status == 200 and "请求编辑".encode() in page and b"requestRuleForm" in page
        (root / "console.html").write_bytes(page)
        before = len(captures)
        preview = api("/request-edit/preview", {"body": {"messages": [], "seed": 9007199254740993, "max_completion_tokens": 64}, "headers": {"Authorization": "client-secret", "X-Tag": "tag"}}, "POST")
        assert preview["body"]["random_seed"] == 9007199254740993 and preview["body"]["max_tokens"] == 64
        assert "Authorization" not in preview["headers"] and len(captures) == before
        passed("management preview preserves integers and performs no upstream call")
        for stream in [False, True]:
            existing = {row["id"] for row in api("/logs")["logs"]}
            capture = chat(stream)
            body = capture["body"]
            assert body["model"] == "mock-upstream" and body["max_tokens"] == 32 and body["random_seed"] == 42
            assert body["messages"][0]["role"] == "system" and body["stream"] == stream
            assert "store" not in body and "stream_options" not in body and "seed" not in body
            assert capture["headers"]["authorization"] == "Bearer mock-secret" and "x-client-tag" not in capture["headers"]
            wait_new_log("request-edit-test", stream, existing)
            passed("native Chat aliases and transport, stream=" + str(stream))
        before_import = len(captures)
        records = api("/request-edit/debug-records?page_size=1")
        assert records["total"] >= 2 and len(records["records"]) == 1 and records["pages"] >= 2
        imported = api("/request-edit/debug-record?id=" + records["records"][0]["id"])
        assert imported["kind"] == "original_request" and imported["source"]["model"] == "request-edit-test"
        assert imported["format"] == "openai" and imported["source"]["original_available"] and imported["source"]["executor_available"]
        assert imported["headers"]["Authorization"] == ["[redacted]"]
        assert imported["headers"]["X-Client-Tag"] == ["client-tag"]
        imported_body = json.loads(imported["body_json"])
        assert imported_body["model"] == "request-edit-test" and imported_body["seed"] == 42 and imported_body["max_completion_tokens"] == 32
        assert imported_body["messages"][0]["role"] == "developer" and imported_body["store"] is False
        upstream_import = api("/request-edit/debug-record?id=" + records["records"][0]["id"] + "&kind=upstream_request")
        upstream_body = json.loads(upstream_import["body_json"])
        assert upstream_body["model"] == "mock-upstream" and upstream_body["random_seed"] == 42 and "seed" not in upstream_body
        assert "store" not in upstream_body and upstream_body["messages"][0]["role"] == "system"
        executor_import = api("/request-edit/debug-record?id=" + records["records"][0]["id"] + "&kind=executor_request")
        assert executor_import["kind"] == "executor_request" and executor_import["format"] == "openai"
        assert "mock-secret" not in json.dumps(imported) and len(captures) == before_import
        preview = api("/request-edit/preview", {"body": imported_body, "headers": imported["headers"]}, "POST")
        assert preview["body"]["random_seed"] == 42 and len(captures) == before_import
        assert api("/request-edit/debug-records?search=not-a-real-request")["total"] == 0
        status, _ = http(api_root + "/request-edit/debug-record?id=" + "f" * 24)
        assert status == 404
        passed("true original request, executor input and upstream snapshots remain distinct and import offline")
        rules = [
            {"name": "temperature", "enabled": True, "action": "set", "target": "body", "path": "/temperature", "value_json": "0.3", "overwrite": True},
            {"name": "forward header", "enabled": True, "action": "copy", "source": "header", "from": "x-client-tag", "target": "header", "path": "X-Forwarded-Tag", "overwrite": True},
            {"name": "header to body", "enabled": True, "action": "copy", "source": "header", "from": "X-Client-Tag", "target": "body", "path": "/metadata/client_tag", "overwrite": True},
            {"name": "copy converted message", "enabled": True, "action": "copy", "source": "body", "from": "/messages/0/content", "target": "body", "path": "/metadata/first_message", "overwrite": True},
            {"name": "rename metadata", "enabled": True, "action": "move", "source": "body", "from": "/metadata/source", "target": "body", "path": "/metadata/renamed", "overwrite": True},
            {"name": "remove metadata", "enabled": True, "action": "delete", "target": "body", "path": "/metadata/drop"},
            {"name": "array member", "enabled": True, "action": "set", "target": "body", "path": "/metadata/rows/*/edited", "value_json": "true", "overwrite": True},
        ]
        saved = api("/request-edit", {"rules": rules}, "PATCH")
        assert all(rule["id"] for rule in saved["rules"])
        for endpoint in ["chat/completions", "responses"]:
            for stream in [False, True]:
                existing = {row["id"] for row in api("/logs")["logs"]}
                capture = chat(stream, endpoint)
                body = capture["body"]
                assert body["temperature"] == 0.3 and body["metadata"]["client_tag"] == "client-tag", "input headers are missing from the executor"
                assert body["metadata"]["first_message"] == body["messages"][0]["content"]
                if endpoint == "chat/completions":
                    assert body["metadata"]["renamed"] == "rename" and "source" not in body["metadata"] and "drop" not in body["metadata"]
                    assert all(item["edited"] for item in body["metadata"]["rows"])
                assert capture["headers"]["x-forwarded-tag"] == "client-tag" and "x-unmapped" not in capture["headers"]
                row = wait_new_log("request-edit-test", stream, existing)
                original = api("/request-edit/debug-record?id=" + row["id"])
                original_body = json.loads(original["body_json"])
                assert original["kind"] == "original_request" and original["headers"]["X-Client-Tag"] == ["client-tag"]
                assert original_body["metadata"]["source"] == "rename" and original_body["metadata"]["drop"] == "delete"
                assert "temperature" not in original_body and "client_tag" not in original_body["metadata"]
                if endpoint == "responses":
                    assert "input" in original_body and "messages" not in original_body and original_body["max_output_tokens"] == 32
                    assert original["format"] == "openai-response"
                    executor = api("/request-edit/debug-record?id=" + row["id"] + "&kind=executor_request")
                    assert "messages" in json.loads(executor["body_json"]) and executor["format"] == "openai"
                else:
                    assert original_body["messages"][0]["role"] == "developer"
                passed("ordered body/header rules via " + endpoint + ", stream=" + str(stream))
        override = {"name": "last temperature", "enabled": True, "action": "set", "target": "body", "path": "/temperature", "value_json": "0.7", "overwrite": True}
        saved = api("/request-edit", {"rules": [saved["rules"][0], override]}, "PATCH")
        assert chat()["body"]["temperature"] == 0.7
        saved["rules"].reverse()
        api("/request-edit", {"rules": saved["rules"]}, "PATCH")
        assert chat()["body"]["temperature"] == 0.3
        saved["rules"][-1]["enabled"] = False
        api("/request-edit", {"rules": saved["rules"]}, "PATCH")
        assert chat()["body"]["temperature"] == 0.7
        passed("reordering and individual rule toggles change actual requests")
        api("/request-edit", {"builtin_enabled": False, "auto_drop_incompatible": False}, "PATCH")
        capture = chat()
        assert capture["body"]["seed"] == 42 and capture["body"]["temperature"] == 0.7
        assert capture["body"]["messages"][0]["role"] == "developer"
        subprocess.run(["docker", "restart", container], check=True, stdout=subprocess.DEVNULL)
        ready()
        assert not api("/state")["request_edit"]["builtin_enabled"] and not api("/state")["request_edit"]["auto_drop_incompatible"] and chat()["body"]["temperature"] == 0.7
        passed("independent builtin switch and custom rules survive a CPA restart")
        before = api("/state")["request_edit"]
        status, _ = http(api_root + "/request-edit", {"rules": [{"name": "invalid auth", "enabled": True, "action": "set", "target": "header", "path": "Authorization", "value_json": '"wrong"'}]}, "PATCH")
        assert status == 400 and api("/state")["request_edit"] == before
        passed("invalid rule is rejected without changing saved configuration")
        bad_parent = {"name": "bad parent", "enabled": True, "action": "set", "target": "body", "path": "/metadata/source/tag", "value_json": '"tag"', "overwrite": True}
        api("/request-edit", {"builtin_enabled": True, "auto_drop_incompatible": True, "rules": [bad_parent]}, "PATCH")
        chat(expected=400)
        passed("runtime path errors return HTTP 400 before upstream transport")
        api("/request-edit", {"rules": []}, "PATCH")

        # The fallback runs after explicit edits, and stores its own summaries
        # even when request debugging is disabled.
        api("/debug", {"enabled": False}, "PATCH")
        extension = {"client_extension": {"project": "auto-drop", "api_key": "do-not-log"}}
        for stream in [False, True]:
            existing = {row["id"] for row in api("/logs")["logs"]}
            capture = chat(stream, extra=extension)
            assert "client_extension" not in capture["body"]
            row = wait_new_log("request-edit-test", stream, existing)
            assert row["dropped_count"] == 1 and row["dropped_fields"][0]["path"] == "/client_extension"
            assert "auto-drop" in row["dropped_fields"][0]["value"] and "do-not-log" not in json.dumps(row)
            assert not row.get("debug_available")
            filtered = api("/logs?search=client_extension")
            assert filtered["total"] >= 1
            passed("automatic field cleanup and redacted request log without debug, stream=" + str(stream))
        api("/request-edit", {"auto_drop_incompatible": False}, "PATCH")
        assert "client_extension" in chat(extra=extension)["body"]
        api("/request-edit", {"auto_drop_incompatible": True}, "PATCH")
        rule = {"name": "recover client extension", "enabled": True, "action": "move", "source": "body", "from": "/client_extension", "target": "body", "path": "/metadata/client_extension", "overwrite": True}
        api("/request-edit", {"rules": [rule]}, "PATCH")
        assert "client_extension" in chat(extra=extension)["body"]["metadata"]
        assert not api("/logs")["logs"][0].get("dropped_count")
        api("/request-edit", {"rules": []}, "PATCH")
        preview = api("/request-edit/preview", {"body": {"messages": [], "client_extension": "preview"}, "headers": {}}, "POST")
        assert preview["dropped_count"] == 1 and preview["dropped_fields"][0]["path"] == "/client_extension"
        passed("independent cleanup toggle, custom mapping priority and discard preview")
        api("/debug", {"enabled": True}, "PATCH")

        existing = {row["id"] for row in api("/logs")["logs"]}
        chat(extra={"client_extension": {"project": "original-capture"}})
        row = wait_new_log("request-edit-test", False, existing)
        original = api("/request-edit/debug-record?id=" + row["id"])
        upstream = api("/request-edit/debug-record?id=" + row["id"] + "&kind=upstream_request")
        assert json.loads(original["body_json"])["client_extension"]["project"] == "original-capture"
        assert "client_extension" not in json.loads(upstream["body_json"])
        preview = api("/request-edit/preview", {"body": json.loads(original["body_json"]), "headers": original["headers"], "source_format": original["format"]}, "POST")
        assert preview["dropped_count"] == 1 and preview["dropped_fields"][0]["path"] == "/client_extension"
        passed("raw original import preserves discarded client fields and reproduces cleanup in preview")

        api("/debug", {"enabled": False}, "PATCH")
        model = next(m for m in api("/state")["models"] if m["id"] == "mock-model")

        def set_image_pruning(**policy):
            saved = api("/models", {**model, "image_pruning": policy}, "POST")
            return next(m["image_pruning"] for m in saved["models"] if m["id"] == model["id"])

        numbered = [{"role": "user", "content": [{"type": "image_url", "image_url": {"url": f"https://example.test/{i}.png"}}]} for i in range(41)]
        assert chat(extra={"messages": numbered})["body"]["messages"] == numbered
        defaults = set_image_pruning(enabled=True)
        assert defaults == {"enabled": True, "strategy": "batch", "limit": 20, "batch_size": 10}
        subprocess.run(["docker", "restart", container], check=True, stdout=subprocess.DEVNULL)
        ready()
        assert next(m for m in api("/state")["models"] if m["id"] == model["id"])["image_pruning"] == defaults
        passed("legacy image pruning is off and batch defaults survive a restart")
        previous = []
        for total, dropped in [(20, 0), (21, 10), (22, 10), (30, 10), (31, 20), (41, 30)]:
            stream = total % 2 == 0
            messages = numbered[:total]
            existing = {row["id"] for row in api("/logs")["logs"]}
            sent = chat(stream, extra={"messages": messages})["body"]["messages"]
            preview = api("/request-edit/preview", {"body": {"model": model["client_model"], "messages": messages}}, "POST")
            row = wait_new_log(model["client_model"], stream, existing)
            assert sent == preview["body"]["messages"] and sent[dropped:] == messages[dropped:]
            assert all(m["content"] == [{"type": "text", "text": "[图片因数量上限已省略]"}] for m in sent[:dropped])
            assert not row.get("debug_available") and preview.get("image_pruning") == row.get("image_pruning")
            if dropped:
                summary = row["image_pruning"]
                assert (summary["total"], summary["kept"], summary["dropped"]) == (total, total - dropped, dropped)
                assert len(summary["paths"]) == dropped and "example.test" not in json.dumps(summary)
            if total in (22, 30):
                assert previous == sent[:len(previous)], "appending images changed the batch prefix"
            previous = sent
        passed("20/21/22/30/31/41 images, stable batch prefix, preview and both executor logs")
        urls = [message["content"][0]["image_url"]["url"] for message in numbered[:21]]
        inputs = [{"role": "user", "content": [{"type": "input_image", "image_url": url} for url in urls]}]
        for stream in (False, True):
            sent = chat(stream, "responses", {"input": inputs})["body"]["messages"]
            parts = sent[0]["content"]
            assert [part["image_url"]["url"] for part in parts if part["type"] == "image_url"] == urls[10:]
            assert sum(part.get("text") == "[图片因数量上限已省略]" for part in parts) == 10
        passed("Responses input_image conversion and pruning in normal and streaming requests")
        set_image_pruning(strategy="sliding_window", limit=4)
        for stream in (False, True):
            sent = chat(stream, extra={"messages": numbered})["body"]["messages"]
            assert sent[-4:] == numbered[-4:] and all(m["content"][0]["type"] == "text" for m in sent[:-4])
        assert not set_image_pruning(enabled=False)["enabled"]
        assert chat(extra={"messages": numbered})["body"]["messages"] == numbered
        api("/debug", {"enabled": True}, "PATCH")
        passed("sliding window with custom limit and disabling pruning restore the requested image counts")

        if args.live_state:
            live_path = Path(args.live_state).resolve()
            live_hash = hashlib.sha256(live_path.read_bytes()).hexdigest()
            live = json.loads(live_path.read_text())
            mapping = next(m for m in live["models"] if m["enabled"])
            candidates = [k for k in live["keys"] if k["enabled"] and (not mapping.get("key_id") or k["id"] == mapping["key_id"])]
            credential = max(candidates, key=lambda k: k.get("priority", 0))
            original_proxy = api("/state").get("proxy_url", "")
            created_key = None
            created_model = None
            try:
                api("/proxy", {"proxy_url": live.get("proxy_url", "")}, "PATCH")
                created_key = api("/keys", {"label": "Temporary real upstream smoke", "secret": credential["secret"], "base_url": credential.get("base_url", "https://api.mistral.ai/v1"), "channel": credential.get("channel", "auto"), "enabled": True}, "POST")
                saved_models = api("/models", {"client_model": "request-edit-real-smoke", "upstream_model": mapping["upstream_model"], "key_id": created_key["id"], "enabled": True}, "POST")
                created_model = next(m for m in saved_models["models"] if m["client_model"] == "request-edit-real-smoke")
                publish_models()
                for stream in [False, True]:
                    existing = {row["id"] for row in api("/logs")["logs"]}
                    body = {"model": "request-edit-real-smoke", "messages": [{"role": "user", "content": "Reply with only OK."}], "stream": stream, "max_completion_tokens": 16, "seed": 7, "store": False, "client_extension": {"project": "real-auto-drop"}}
                    status, response = http("/v1/chat/completions", body, management=False)
                    assert status == 200, f"real upstream stream={stream}: HTTP {status}"
                    if stream:
                        assert b"[DONE]" in response
                        usage = [json.loads(line[5:].strip()).get("usage") for line in response.splitlines() if line.startswith(b"data:") and line[5:].strip() != b"[DONE]"]
                        usage = next((item for item in reversed(usage) if item), None)
                    else:
                        usage = json.loads(response).get("usage")
                    assert usage and usage.get("prompt_tokens", 0) > 0 and usage.get("total_tokens", 0) > 0, "native Mistral usage was not returned"
                    row = wait_new_log("request-edit-real-smoke", stream, existing)
                    assert row["dropped_count"] == 1 and row["dropped_fields"][0]["path"] == "/client_extension"
                    report.setdefault("real_upstream", []).append({"stream": stream, "http_status": status, "usage": usage})
                    passed("real Mistral completion and native usage, stream=" + str(stream))
            finally:
                if created_model:
                    api("/models/delete", {"id": created_model["id"]}, "DELETE")
                if created_key:
                    api("/keys/delete", {"id": created_key["id"]}, "DELETE")
                api("/proxy", {"proxy_url": original_proxy}, "PATCH")
                publish_models()
            assert hashlib.sha256(live_path.read_bytes()).hexdigest() == live_hash, "existing plugin state was modified"
            passed("live CPA plugin state remains unchanged")

        for _ in range(100):
            rows = [json.loads(line) for line in (data / "requests.jsonl").read_text().splitlines()]
            streamed = [row for row in rows if row.get("stream") and row.get("status") == "ok"]
            if streamed and all(row.get("usage_known") and row.get("total_tokens", 0) > 0 for row in streamed):
                break
            time.sleep(0.05)
        else:
            raise AssertionError("stream usage was not retained in plugin logs")
        for row in rows:
            if row.get("debug_available"):
                debug = json.loads((data / "debug-logs" / (row["id"] + ".json")).read_text())
                if debug["request"].get("method"):
                    assert debug["request"]["headers"].get("Authorization") == ["[redacted]"]
                else:
                    assert row.get("http_status") == 400, "missing request in a transport debug record"
                assert debug["original_request"]["headers"].get("Authorization") == ["[redacted]"]
                assert debug["executor_request"]["format"] == "openai"
                assert row.get("original_request_available") and row.get("executor_request_available")
        passed("stream token logs and edited request debug redaction")
        report["passed"] = True
    except Exception:
        report["passed"] = False
        raise
    finally:
        (root / "verification.json").write_text(json.dumps(report, indent=2), encoding="utf-8")
        mock.shutdown()
        mock.server_close()
        if not args.keep:
            subprocess.run(["docker", "rm", "-f", container], check=True, stdout=subprocess.DEVNULL)
        print("REPORT " + str(root / "verification.json"), flush=True)
        if args.keep:
            print(f"CONSOLE http://127.0.0.1:{port}/v0/resource/plugins/mistral-bridge-comum/console", flush=True)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--library", required=True)
    parser.add_argument("--version", default="0.3.3")
    parser.add_argument("--work-dir", required=True, help="new directory for isolated fixtures")
    parser.add_argument("--image", default="eceasy/cli-proxy-api:v8.0.78")
    parser.add_argument("--live-state", help="optional local plugin state for two real-upstream requests")
    parser.add_argument("--keep", action="store_true", help="retain the isolated CPA container for console QA")
    run(parser.parse_args())
