"""Exercise an isolated native build or an ephemeral Compose project, without a Google account."""
import argparse
import gzip
import http.client
import json
import os
from pathlib import Path
import secrets
import socket
import subprocess
import tempfile
import time


def free_port():
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


def check_console(port):
    # Exercise the actual embedded files through the API compression middleware.
    client = http.client.HTTPConnection("127.0.0.1", port, timeout=30)
    try:
        for path in ("/", "/app.js", "/records.js", "/style.css", "/replay.js"):
            client.request("GET", path, headers={"Accept-Encoding": "gzip"})
            reply = client.getresponse()
            compressed = reply.read()
            assert reply.status == 200 and reply.getheader("Content-Encoding") == "gzip", path
            assert "Accept-Encoding" in reply.getheader("Vary", ""), path
            plain = gzip.decompress(compressed)
            client.request("GET", path, headers={"Accept-Encoding": "gzip;q=0"})
            reply = client.getresponse()
            assert reply.status == 200 and not reply.getheader("Content-Encoding"), path
            assert reply.read() == plain, path
            if path == "/records.js":
                assert b"capturePacks" in plain
                client.request("GET", path, headers={"Accept-Encoding": "gzip", "Range": "bytes=10-40"})
                reply = client.getresponse()
                assert reply.status == 206 and reply.read() == plain[10:41], path
    finally:
        client.close()


def exercise(port, key, version, container, proc=None):
    def request(path, status=200, data=None, api_key=None, admin=True):
        client = http.client.HTTPConnection("127.0.0.1", port, timeout=30)
        headers = {}
        if api_key:
            headers["X-Api-Key"] = api_key
        body = None
        if data is not None:
            if admin:
                headers["Authorization"] = "Bearer " + key
            headers["Content-Type"] = "application/json"
            body = json.dumps(data)
        try:
            client.request("GET" if data is None else "POST", path, body, headers)
            reply = client.getresponse()
            raw = reply.read()
            if reply.status != status:
                raise RuntimeError(f"{path} returned {reply.status}, expected {status}")
            return json.loads(raw) if path != "/" else raw
        finally:
            client.close()

    deadline = time.monotonic() + 30
    while True:
        if proc and proc.poll() is not None:
            raise RuntimeError(f"Exited during startup ({proc.returncode})")
        try:
            page = request("/")
            break
        except (ConnectionError, http.client.RemoteDisconnected):
            if time.monotonic() >= deadline:
                raise
            time.sleep(1)
    assert b"GG Gateway" in page and b"/app.js" in page
    check_console(port)
    request("/admin/state", 401, data={}, admin=False)
    state = request("/admin/state", data={})
    assert state["version"] == version and not state["started"]
    assert bool(state["docker"]) == container
    if not container:
        request("/admin/settings", data={"port": port, "ipv6": False})
    assert request("/health", 503) == {"ok": False}
    request("/admin/start", data={})
    assert request("/health") == {"ok": True}
    request("/v1/models", 401)
    request("/v1beta/models", 401)
    request("/v1/chat/completions", 401, data={}, admin=False)
    request("/v1beta/models/demo:generateContent", 401, data={}, admin=False)
    stateless = ("/v1/responses", "/v1/interactions", "/v1beta/interactions")
    for path in stateless:
        request(path, 401, data={}, admin=False)
    for _ in range(10):
        state = request("/admin/state", data={})
        if not state["starting"]:
            break
        time.sleep(1)
    assert state["started"] and not state["starting"]
    key_id = state["keys"][0]["id"]
    api_key = request("/admin/reveal", data={"id": key_id})["value"]
    assert request("/v1/models", api_key=api_key)["data"]
    assert request("/v1beta/models", api_key=api_key)["models"]
    for path in stateless:
        rejected = request(path, 400, data={"model": "pg-gemini-3.8-flash", "input": "hi", "store": True},
                           api_key=api_key, admin=False)["error"]
        assert "store" in rejected["message"]
        if path.endswith("/interactions"):
            assert rejected["code"] == "invalid_request"
        else:
            assert rejected["type"] == "invalid_request_error"
    if container:
        diagnostic = request("/admin/diagnose", data={})
        assert "可启动" in diagnostic["浏览器"], diagnostic["浏览器"]
    request("/admin/stop", data={})
    assert request("/health", 503) == {"ok": False}
    print(f"Go v{version} smoke test passed, container={container}")


def main():
    parser = argparse.ArgumentParser()
    group = parser.add_mutually_exclusive_group(required=True)
    group.add_argument("--binary", type=Path)
    group.add_argument("--container-port", type=int)
    parser.add_argument("--version", required=True)
    args = parser.parse_args()
    if args.container_port:
        exercise(args.container_port, os.environ["GG_ADMIN_KEY"], args.version, True)
        return
    with tempfile.TemporaryDirectory() as data:
        port = free_port()
        key = secrets.token_urlsafe(27)
        env = {k: v for k, v in os.environ.items() if not k.startswith("GG_")}
        if os.name == "nt":
            env["GG_ADMIN_KEY"] = key
        else:
            init = [str(args.binary.resolve()), "init", "--data", data, "--password-stdin"]
            subprocess.run(init, check=True, input=key.encode(), env=env)
            # Re-running the installer must not rotate a saved password.
            second = subprocess.run(init, input=secrets.token_urlsafe(27).encode(), env=env, capture_output=True)
            assert second.returncode != 0 and key.encode() not in second.stderr
        cmd = [str(args.binary.resolve())]
        if os.name != "nt":
            cmd.append("serve")
        cmd.extend(["--no-open", "--admin", f"127.0.0.1:{port}", "--data", data])
        proc = subprocess.Popen(cmd, env=env)
        try:
            exercise(port, key, args.version, False, proc)
        finally:
            if proc.poll() is None:
                proc.terminate()
            proc.wait(timeout=15)


if __name__ == "__main__":
    main()
