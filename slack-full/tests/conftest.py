"""Keep the pack's HTTP clients away from Slack and any running local gc."""

import contextlib
import io
import ipaddress
import json
import os
from pathlib import Path
import re
import socket
import subprocess
import sys
import tempfile
import urllib.request
import weakref

import pytest


def _offline_command(item, argv):
    """Only the pack's offline build, doctor and guard harnesses need exceptions."""
    source = item.path.name
    program = Path(argv[0]).name
    if source == "test_adapter_run_sh.py":
        return program == "run.sh" or argv[:2] in (["git", "check-ignore"], ["git", "ls-files"])
    if source == "test_prebuilt_adapter.py":
        return program == "run.sh" or (
            program == "sh" and len(argv) > 1
            and Path(argv[1]).name in {"_cli.sh", "import-app.sh", "check-binaries.sh"})
    if source == "test_doctor_env.py":
        return program in {"check-env.sh", "check-funnel.sh"}
    if source == "test_cli_sh.py":
        if argv[:2] == ["/bin/sh", "-c"]:
            return item.name == "test_cli_manual_build_replaces_legacy_wrapper"
        return program in {"cc", "gcc", "check-binaries.sh"} or (
            program in {"import-app.sh", "map-channel.sh", "map-rig.sh", "sync-commands.sh",
                        "enable-room-launch.sh", "post-message.sh"} and argv[1:2] == ["--marker"])
    if source == "test_network_guard.py":
        return argv == [sys.executable, "-I", "-m", "pytest", "-q", "--tb=short", "pack", "test_neighbor.py"]
    return False


class _Violations:
    """Share one log across CLI interpreters and forked test workers."""

    def __init__(self, stack):
        self.stack = stack
        self.path = None

    def shared_path(self):
        if self.path is None:
            self.path = Path(self.stack.enter_context(tempfile.TemporaryDirectory())) / "refused"
        return self.path

    def record(self, operation):
        with self.shared_path().open("a", encoding="utf-8") as log:
            print(operation, file=log)

    def check(self):
        if self.path is not None and self.path.exists():
            refused = self.path.read_text().splitlines()
            pytest.fail(f"blocked {len(refused)} unexpected operation(s): {refused}")


# Python audit hooks cannot be removed. Activate this one only during a pack
# test, including setup and finalizers for fixtures wider than function scope.
_active = None


def _check_launch(event, args):
    if _active is None:
        return
    if event == "os.fork":
        # The child inherits our socket patches, but not a shared Python list.
        _active.shared_path()
    elif event in {"os.system", "os.exec", "os.spawn", "os.posix_spawn"}:
        _active.record(event)
        raise PermissionError(f"unguarded child: {event}")


sys.addaudithook(_check_launch)


@pytest.hookimpl(wrapper=True, tryfirst=True)
def pytest_runtest_protocol(item):
    global _active
    # Pytest dispatches the protocol hook globally in a multi-pack run.
    if Path(__file__).parent not in item.path.parents:
        return (yield)
    with contextlib.ExitStack() as stack, pytest.MonkeyPatch.context() as monkeypatch:
        _active = _Violations(stack)
        try:
            _only_test_servers(item, monkeypatch, _active)
            return (yield)
        finally:
            _active = None


@pytest.hookimpl(wrapper=True, tryfirst=True)
def pytest_runtest_teardown(item):
    yield
    # Clients may deliberately swallow errors. Fail even then.
    if _active is not None:
        _active.check()


def _only_test_servers(item, monkeypatch, violations):
    listeners = weakref.WeakSet()
    listen = socket.socket.listen
    popen = subprocess.Popen.__init__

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
                    violations.record(address[:2])
                    raise ConnectionRefusedError(f"no test server at {address}")
            return connect(sock, address)

        return checked

    def start_child(self, args, *pos, **kwargs):
        # CLI tests start fresh interpreters, some with a clean environment.
        # Give them the listening addresses at launch and collect violations
        # even if the command catches the exception and exits successfully.
        argv = [os.fsdecode(arg) for arg in args] if isinstance(args, (tuple, list)) else []
        if pos or kwargs.get("shell") or kwargs.get("executable") is not None:
            argv = []
        if (len(argv) > 1 and argv[0] == sys.executable
                and (argv[1] in ("-c", "-m") or not argv[1].startswith("-"))):
            env = dict(os.environ if kwargs.get("env") is None else kwargs["env"])
            guard_dir = str(Path(__file__).with_name("cli_guard"))
            env["PYTHONPATH"] = os.pathsep.join(filter(None, (guard_dir, env.get("PYTHONPATH"))))
            env["TEST_LISTENERS"] = json.dumps(sorted(allowed()))
            env["TEST_REFUSED_LOG"] = str(violations.shared_path())
            kwargs["env"] = env
        elif not argv or not _offline_command(item, argv):
            violations.record("unguarded child")
            raise PermissionError("unguarded child")
        popen(self, args, *pos, **kwargs)

    monkeypatch.setattr(socket.socket, "listen", record_listener)
    monkeypatch.setattr(socket.socket, "connect", guard(socket.socket.connect))
    monkeypatch.setattr(socket.socket, "connect_ex", guard(socket.socket.connect_ex))
    monkeypatch.setattr(subprocess.Popen, "__init__", start_child)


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
        if req.get_method() != "GET" or url not in reads:
            pytest.fail(f"unexpected {req.get_method()} {url}")
        return io.BytesIO(reads[url])

    monkeypatch.setattr(urllib.request, "urlopen", urlopen)
