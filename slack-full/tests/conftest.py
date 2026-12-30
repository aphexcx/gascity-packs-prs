"""Keep the pack's HTTP clients away from Slack and any running local gc."""

import io
import ipaddress
import json
import os
from pathlib import Path
import re
import socket
import subprocess
import urllib.error
import urllib.request
import weakref

import pytest


@pytest.fixture(autouse=True)
def only_test_servers(monkeypatch, tmp_path_factory):
    # A loopback address alone is not enough. Only allow a socket while a
    # server started by this test is actually listening at that address.
    listeners = weakref.WeakSet()
    refused = []
    listen = socket.socket.listen
    popen = subprocess.Popen.__init__
    child_log = None

    def record_listener(sock, *args, **kwargs):
        listen(sock, *args, **kwargs)
        if (sock.family in (socket.AF_INET, socket.AF_INET6)
                and ipaddress.ip_address(sock.getsockname()[0]).is_loopback):
            listeners.add(sock)

    def allowed():
        return {server.getsockname()[:2] for server in listeners if server.fileno() != -1}

    def guard(connect):
        def checked(sock, address):
            if sock.family in (socket.AF_INET, socket.AF_INET6):
                if address[:2] not in allowed():
                    refused.append(address[:2])
                    raise ConnectionRefusedError(f"no test server at {address}")
            return connect(sock, address)

        return checked

    def start_child(self, args, *pos, **kwargs):
        # CLI tests start fresh interpreters, some with a clean environment.
        # Give them the listening addresses at launch and collect violations
        # even if the command catches the exception and exits successfully.
        nonlocal child_log
        if isinstance(args, (tuple, list)) and Path(args[0]).name.startswith("python"):
            if child_log is None:
                child_log = tmp_path_factory.mktemp("cli-network") / "refused"
            env = dict(os.environ if kwargs.get("env") is None else kwargs["env"])
            guard_dir = str(Path(__file__).with_name("cli_guard"))
            env["PYTHONPATH"] = os.pathsep.join(filter(None, (guard_dir, env.get("PYTHONPATH"))))
            env["TEST_LISTENERS"] = json.dumps(sorted(allowed()))
            env["TEST_REFUSED_LOG"] = str(child_log)
            kwargs["env"] = env
        popen(self, args, *pos, **kwargs)

    monkeypatch.setattr(socket.socket, "listen", record_listener)
    monkeypatch.setattr(socket.socket, "connect", guard(socket.socket.connect))
    monkeypatch.setattr(socket.socket, "connect_ex", guard(socket.socket.connect_ex))
    monkeypatch.setattr(subprocess.Popen, "__init__", start_child)
    yield
    # Clients may deliberately swallow connection errors. Fail even then.
    if child_log is not None and child_log.exists():
        refused.extend(child_log.read_text().splitlines())
    if refused:
        pytest.fail(f"blocked {len(refused)} unexpected connection(s): {refused}")


@pytest.fixture
def adapter_handles(monkeypatch):
    """Stand in for the adapter's own @handle rewrite: (its map, the URLs asked)."""
    handles, asked = {}, []
    other = urllib.request.urlopen

    def urlopen(req, *args, **kwargs):
        url = getattr(req, "full_url", req)
        if not url.endswith("/internal/mentions"):
            return other(req, *args, **kwargs)
        assert req.get_method() == "POST" and req.get_header("X-gc-request")
        asked.append(url)
        text = re.sub(r"(^|[^A-Za-z0-9._-])@([A-Za-z0-9._-]+)",
                      lambda m: m[1] + handles.get(m[2], "@" + m[2]), json.loads(req.data)["text"])
        return io.BytesIO(json.dumps({"text": text}).encode())

    monkeypatch.setattr(urllib.request, "urlopen", urlopen)
    return handles, asked


@pytest.fixture
def empty_gc_reads(monkeypatch):
    """No sessions, inbound events or mention-only registrations by default."""
    base = "http://127.0.0.1:8372"
    monkeypatch.setenv("GC_API_BASE_URL", base)
    root = base + "/v0/city/test-city"
    reads = {
        root + "/sessions": b'{"items":[]}',
        root + "/events": b'{"items":[]}',
        root + "/extmsg/bindings": b'{"items":[]}',
        root + "/svc/slack/mention-only": b'{"channels":{}}',
        root + "/svc/slack/mention-only/deliveries": b'{"items":[]}',
    }

    def urlopen(req, *, timeout):
        url = req.full_url.partition("?")[0]
        if req.get_method() == "GET" and url.startswith(root + "/bead/"):
            raise urllib.error.HTTPError(url, 404, "no such session", {}, io.BytesIO(b"{}"))
        if req.get_method() != "GET" or url not in reads:
            pytest.fail(f"unexpected {req.get_method()} {url}")
        return io.BytesIO(reads[url])

    monkeypatch.setattr(urllib.request, "urlopen", urlopen)
