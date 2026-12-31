"""Tests for acknowledged delivery CLI verbs and N1/N3 contracts:

- ``gc slack ack --delivery-id <id>``
- ``gc slack drain-unacked`` (N1: fail-open within bounded time, exit 0 + 1 line
  when adapter down, socket missing, hung past bound, or HTTP refused)
- ``gc slack status --unacked`` (N3: counts by receiving session state
  in_turn/idle/stopped/no_session, zero message text)
- Pack command definitions and template fragment opt-in note.
"""

from __future__ import annotations

import http.server
import json
import os
import pathlib
import socket
import subprocess
import sys
import tempfile
import threading
import time
from typing import Any

import pytest

PACK_DIR = pathlib.Path(__file__).resolve().parent.parent
SCRIPTS_DIR = PACK_DIR / "scripts"
COMMANDS_DIR = PACK_DIR / "commands"
TEMPLATE_PATH = PACK_DIR / "template-fragments" / "slack-v0.template.md"


def _run_cmd(script_name: str, args: list[str], env: dict[str, str], timeout: float = 10.0) -> subprocess.CompletedProcess[str]:
    script = SCRIPTS_DIR / script_name
    assert script.is_file(), f"missing script: {script}"
    full_env = {
        "PATH": os.environ.get("PATH", "/usr/bin:/bin"),
        "HOME": os.environ.get("HOME", "/tmp"),
        "GC_PACK_DIR": str(PACK_DIR),
        **env,
    }
    return subprocess.run(
        [sys.executable, str(script), *args],
        env=full_env,
        capture_output=True,
        text=True,
        timeout=timeout,
    )


def _start_http_server(handler_cls: type[http.server.BaseHTTPRequestHandler]):
    srv = http.server.ThreadingHTTPServer(("127.0.0.1", 0), handler_cls)
    t = threading.Thread(target=srv.serve_forever, daemon=True)
    t.start()
    return srv


@pytest.fixture
def disconnected_adapter():
    # Drop the connection without an answer. Never dial a released port
    # which another process could already have taken.
    class Disconnect(http.server.BaseHTTPRequestHandler):
        def handle(self):
            return

    srv = _start_http_server(Disconnect)
    try:
        yield srv.server_port
    finally:
        srv.shutdown()
        srv.server_close()


def test_n1_drain_unacked_fail_open_adapter_down(tmp_path: pathlib.Path, disconnected_adapter) -> None:
    port = disconnected_adapter
    start = time.monotonic()
    res = _run_cmd(
        "slack_chat_ack.py",
        ["drain-unacked", "--session", "session-example", "--incarnation", "tok-1"],
        env={
            "GC_CITY_NAME": "test-city",
            "GC_CITY_PATH": str(tmp_path),
            "GC_API_BASE_URL": f"http://127.0.0.1:{port}",
            "SLACK_ADAPTER_URL": f"http://127.0.0.1:{port}",
        },
    )
    elapsed = time.monotonic() - start
    assert res.returncode == 0, f"drain-unacked must fail open with exit 0; stderr={res.stderr!r}"
    assert "fail-open" in res.stdout
    lines = [ln for ln in res.stdout.strip().splitlines() if ln.strip()]
    assert len(lines) == 1, f"expected exactly 1 output line, got {lines!r}"
    assert elapsed < 2.5, f"exceeded hard bound: {elapsed:.2f}s"


def test_n1_drain_unacked_fail_open_connection_refused() -> None:
    # A private, bound socket with no listener produces a real ECONNREFUSED
    # without releasing a TCP port. Keep the Unix socket path short on macOS.
    with tempfile.TemporaryDirectory(dir="/tmp") as root, socket.socket(socket.AF_UNIX) as reserved:
        path = os.path.join(root, "adapter.sock")
        reserved.bind(path)
        start = time.monotonic()
        res = _run_cmd(
            "slack_chat_ack.py",
            ["drain-unacked", "--session", "session-example", "--incarnation", "tok-1"],
            env={"GC_SERVICE_SOCKET": path, "GC_CITY_PATH": root, "GC_CITY_NAME": "test-city"},
        )
        assert time.monotonic() - start < 2.5
    assert res.returncode == 0, res.stderr
    assert len(res.stdout.splitlines()) == 1
    assert "fail-open" in res.stdout and "Connection refused" in res.stdout


def test_n1_drain_unacked_fail_open_missing_socket(tmp_path: pathlib.Path) -> None:
    missing_sock = tmp_path / "does-not-exist.sock"
    start = time.monotonic()
    res = _run_cmd(
        "slack_chat_ack.py",
        ["drain-unacked", "--session", "session-example", "--incarnation", "tok-1"],
        env={
            "GC_CITY_NAME": "test-city",
            "GC_CITY_PATH": str(tmp_path),
            "GC_SERVICE_SOCKET": str(missing_sock),
        },
    )
    elapsed = time.monotonic() - start
    assert res.returncode == 0, f"missing socket must exit 0; stderr={res.stderr!r}"
    lines = [ln for ln in res.stdout.strip().splitlines() if ln.strip()]
    assert len(lines) == 1, f"expected 1 line, got {lines!r}"
    assert elapsed < 2.5, f"exceeded hard bound: {elapsed:.2f}s"


def test_n1_drain_unacked_fail_open_hung_past_bound(tmp_path: pathlib.Path) -> None:
    release = threading.Event()

    class HangHandler(http.server.BaseHTTPRequestHandler):
        def do_POST(self) -> None:
            release.wait(10.0)
            try:
                self.send_response(200)
                self.end_headers()
                self.wfile.write(b"{}")
            except OSError:
                pass

        def log_message(self, *args: Any) -> None:
            return

    srv = _start_http_server(HangHandler)
    try:
        host, port = srv.server_address
        start = time.monotonic()
        res = _run_cmd(
            "slack_chat_ack.py",
            ["drain-unacked", "--session", "session-example", "--incarnation", "tok-1", "--timeout", "0.5"],
            env={
                "GC_CITY_NAME": "test-city",
                "GC_CITY_PATH": str(tmp_path),
                "SLACK_ADAPTER_URL": f"http://{host}:{port}",
            },
        )
        elapsed = time.monotonic() - start
        assert res.returncode == 0, f"hung adapter must exit 0; stderr={res.stderr!r}"
        lines = [ln for ln in res.stdout.strip().splitlines() if ln.strip()]
        assert len(lines) == 1, f"expected 1 line, got {lines!r}"
        assert elapsed < 1.5, f"hung call exceeded bound: {elapsed:.2f}s"
    finally:
        release.set()
        srv.shutdown()
        srv.server_close()


def test_n1_drain_unacked_fail_open_refused_http(tmp_path: pathlib.Path) -> None:
    class RefuseHandler(http.server.BaseHTTPRequestHandler):
        def do_POST(self) -> None:
            self.send_response(503)
            self.send_header("Content-Type", "application/json")
            self.end_headers()
            self.wfile.write(b'{"error":"refused"}')

        def log_message(self, *args: Any) -> None:
            return

    srv = _start_http_server(RefuseHandler)
    try:
        host, port = srv.server_address
        start = time.monotonic()
        res = _run_cmd(
            "slack_chat_ack.py",
            ["drain-unacked", "--session", "session-example", "--incarnation", "tok-1"],
            env={
                "GC_CITY_NAME": "test-city",
                "GC_CITY_PATH": str(tmp_path),
                "SLACK_ADAPTER_URL": f"http://{host}:{port}",
            },
        )
        elapsed = time.monotonic() - start
        assert res.returncode == 0, f"refused call must exit 0; stderr={res.stderr!r}"
        lines = [ln for ln in res.stdout.strip().splitlines() if ln.strip()]
        assert len(lines) == 1, f"expected 1 line, got {lines!r}"
        assert elapsed < 2.5
    finally:
        srv.shutdown()
        srv.server_close()


def test_drain_unacked_and_ack_happy_path_use_instance_token(tmp_path: pathlib.Path) -> None:
    received: list[tuple[str, dict[str, Any]]] = []

    class OKHandler(http.server.BaseHTTPRequestHandler):
        def do_POST(self) -> None:
            length = int(self.headers.get("Content-Length", "0"))
            raw = self.rfile.read(length) if length > 0 else b"{}"
            received.append((self.path, json.loads(raw.decode("utf-8"))))
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.end_headers()
            if self.path.endswith("/session-start"):
                self.wfile.write(json.dumps({"ok": True, "drained": 2}).encode("utf-8"))
            else:
                self.wfile.write(json.dumps({"ok": True, "acked": True}).encode("utf-8"))

        def log_message(self, *args: Any) -> None:
            return

    srv = _start_http_server(OKHandler)
    try:
        host, port = srv.server_address
        env = {
            "GC_CITY_NAME": "test-city",
            "GC_CITY_PATH": str(tmp_path),
            "GC_SESSION_ID": "session-example",
            "GC_INSTANCE_TOKEN": "tok-live-42",
            "SLACK_ADAPTER_URL": f"http://{host}:{port}",
        }
        r1 = _run_cmd("slack_chat_ack.py", ["drain-unacked"], env=env)
        assert r1.returncode == 0, r1.stderr
        r2 = _run_cmd("slack_chat_ack.py", ["ack", "--delivery-id", "ad-deadbeef"], env=env)
        assert r2.returncode == 0, r2.stderr

        assert len(received) == 2
        assert received[0][0].endswith("/internal/inbound/session-start")
        assert received[0][1]["session_id"] == "session-example"
        assert received[0][1]["incarnation_key"] == "tok-live-42"

        assert received[1][0].endswith("/internal/inbound/ack")
        assert received[1][1]["delivery_id"] == "ad-deadbeef"
        assert received[1][1]["session_id"] == "session-example"
        assert received[1][1]["incarnation_key"] == "tok-live-42"
    finally:
        srv.shutdown()
        srv.server_close()


def test_n3_status_unacked_prints_counts_by_session_state(tmp_path: pathlib.Path) -> None:
    payload = {
        "enabled": True,
        "bound_seconds": 180,
        "health": {
            "state": "unacked_overdue",
            "checked_at": "2026-12-09T07:00:00Z",
            "bound_seconds": 180,
            "unacked_count": 1,
            "overdue_count": 1,
            "oldest_age_seconds": 605,
        },
        "unacked": [
            {
                "delivery_id": "ad-001",
                "channel": "D0EXAMPLE1",
                "message_ts": "1796799000.000001",
                "target_session": "session-example",
                "state": "overdue",
                "age_seconds": 605,
            }
        ],
        "overdue_episodes_by_session_state": {
            "in_turn": 3,
            "idle": 1,
            "stopped": 2,
            "no_session": 0,
        },
    }

    class StatusHandler(http.server.BaseHTTPRequestHandler):
        def do_GET(self) -> None:
            assert self.path.endswith("/internal/inbound/unacked")
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.end_headers()
            self.wfile.write(json.dumps(payload).encode("utf-8"))

        def log_message(self, *args: Any) -> None:
            return

    srv = _start_http_server(StatusHandler)
    try:
        host, port = srv.server_address
        env = {
            "GC_CITY_NAME": "test-city",
            "GC_CITY_PATH": str(tmp_path),
            "SLACK_ADAPTER_URL": f"http://{host}:{port}",
        }
        r = _run_cmd("slack_chat_status.py", ["--unacked"], env=env)
        assert r.returncode == 0, f"status --unacked failed: {r.stderr}"
        assert "unacked_overdue" in r.stdout
        assert "ad-001" in r.stdout
        assert "in_turn" in r.stdout and "3" in r.stdout
        assert "idle" in r.stdout and "1" in r.stdout
        assert "stopped" in r.stdout and "2" in r.stdout
        assert "no_session" in r.stdout and "0" in r.stdout

        rj = _run_cmd("slack_chat_status.py", ["--unacked", "--json"], env=env)
        assert rj.returncode == 0, rj.stderr
        parsed = json.loads(rj.stdout)
        assert parsed["overdue_episodes_by_session_state"] == {
            "in_turn": 3,
            "idle": 1,
            "stopped": 2,
            "no_session": 0,
        }
    finally:
        srv.shutdown()
        srv.server_close()


def test_commands_and_template_opt_in_note_present() -> None:
    for verb in ("ack", "drain-unacked"):
        assert (COMMANDS_DIR / verb / "command.toml").is_file(), f"missing commands/{verb}/command.toml"
        assert (COMMANDS_DIR / verb / "help.md").is_file(), f"missing commands/{verb}/help.md"
        assert (COMMANDS_DIR / f"{verb}.sh").is_file(), f"missing commands/{verb}.sh"
    tmpl = TEMPLATE_PATH.read_text(encoding="utf-8")
    assert "acked-delivery" in tmpl
    assert "gc slack ack" in tmpl
    assert "gc slack drain-unacked" in tmpl


# ---- gc slack context-reset: the compaction / clear hook verb ----------------


def test_context_reset_no_arguments_posts_the_calling_session(tmp_path: pathlib.Path) -> None:
    received: list[tuple[str, dict[str, Any]]] = []

    class OKHandler(http.server.BaseHTTPRequestHandler):
        def do_POST(self) -> None:
            length = int(self.headers.get("Content-Length", "0"))
            raw = self.rfile.read(length) if length > 0 else b"{}"
            received.append((self.path, json.loads(raw.decode("utf-8"))))
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.end_headers()
            self.wfile.write(json.dumps({"ok": True, "session_id": "session-example", "company": 2, "channel": 1}).encode("utf-8"))

        def log_message(self, *args: Any) -> None:
            return

    srv = _start_http_server(OKHandler)
    try:
        host, port = srv.server_address
        res = _run_cmd(
            "slack_chat_ack.py",
            ["context-reset"],
            env={
                "GC_CITY_NAME": "test-city",
                "GC_CITY_PATH": str(tmp_path),
                "GC_SESSION_ID": "session-example",
                "SLACK_ADAPTER_URL": f"http://{host}:{port}",
            },
        )
        assert res.returncode == 0, res.stderr
        assert res.stdout.strip() == "slack context-reset: ok session=session-example company=2 channel=1"
        assert received == [("/internal/session/context-reset", {"session_id": "session-example"})]
    finally:
        srv.shutdown()
        srv.server_close()


@pytest.mark.parametrize("case", ["adapter-down", "refused", "no-session", "bad-flag", "odd-answer"])
def test_context_reset_prints_one_line_and_exits_zero(tmp_path: pathlib.Path, disconnected_adapter, case: str) -> None:
    class RefuseHandler(http.server.BaseHTTPRequestHandler):
        def do_POST(self) -> None:
            if case == "odd-answer":
                # An adapter that answers ok with a count that is not a number.
                self.send_response(200)
                self.send_header("Content-Type", "application/json")
                self.end_headers()
                self.wfile.write(b'{"ok":true,"company":"several"}')
                return
            self.send_response(400)
            self.send_header("Content-Type", "application/json")
            self.end_headers()
            self.wfile.write(b'{"ok":false,"error":"session_id is required"}')

        def log_message(self, *args: Any) -> None:
            return

    srv = _start_http_server(RefuseHandler)
    try:
        host, port = srv.server_address
        env = {
            "GC_CITY_NAME": "test-city",
            "GC_CITY_PATH": str(tmp_path),
            "GC_SESSION_ID": "session-example",
            "SLACK_ADAPTER_URL": f"http://{host}:{port}",
        }
        args = ["context-reset"]
        if case == "adapter-down":
            env["SLACK_ADAPTER_URL"] = f"http://127.0.0.1:{disconnected_adapter}"
        elif case == "no-session":
            del env["GC_SESSION_ID"]
        elif case == "bad-flag":
            args.append("--no-such-flag")
        start = time.monotonic()
        res = _run_cmd("slack_chat_ack.py", args, env=env)
        assert res.returncode == 0, f"{case}: must fail open with exit 0; stderr={res.stderr!r}"
        lines = [ln for ln in res.stdout.strip().splitlines() if ln.strip()]
        prefix = "slack context-reset: ok" if case == "odd-answer" else "slack context-reset: fail-open"
        assert len(lines) == 1 and lines[0].startswith(prefix), lines
        assert time.monotonic() - start < 2.5
    finally:
        srv.shutdown()
        srv.server_close()


def test_context_reset_command_present() -> None:
    assert (COMMANDS_DIR / "context-reset" / "command.toml").is_file()
    assert (COMMANDS_DIR / "context-reset" / "help.md").is_file()
    assert (COMMANDS_DIR / "context-reset.sh").is_file()
