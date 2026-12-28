#!/usr/bin/env python3
"""CLI helper for opt-in acknowledged Slack delivery verbs:

- ``gc slack ack --delivery-id <id>`` -> POST /internal/inbound/ack
- ``gc slack drain-unacked``          -> POST /internal/inbound/session-start
- ``gc slack context-reset``          -> POST /internal/session/context-reset

``drain-unacked`` is wired into ``SessionStart`` hooks and obeys N1:
it enforces a strict wall-clock hard bound (default 2.0s) and ALWAYS fails open
with exit code 0 and a single status line on adapter down, missing socket,
hang/timeout, or HTTP refusal so session start never stalls (the adapter's
5 s poll fallback drains unacknowledged messages regardless).
"""

from __future__ import annotations

import argparse
import http.client
import json
import os
import signal
import socket
import sys
import time
import urllib.parse
from typing import Any

import slack_intake_common as common

DEFAULT_DRAIN_TIMEOUT_SECONDS = 2.0
DEFAULT_CONTEXT_RESET_TIMEOUT_SECONDS = 2.0
DEFAULT_ACK_TIMEOUT_SECONDS = 5.0


class _HardDeadlineExceeded(Exception):
    """Raised by SIGALRM when the wall-clock hard bound expires."""


class _UnixHTTPConnection(http.client.HTTPConnection):
    """HTTP/1.1 client over a local Unix domain socket."""

    def __init__(self, socket_path: str, timeout: float) -> None:
        super().__init__("localhost", timeout=timeout)
        self._socket_path = socket_path

    def connect(self) -> None:
        sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        sock.settimeout(self.timeout)
        sock.connect(self._socket_path)
        self.sock = sock


def _resolve_session(explicit: str) -> str:
    if explicit.strip():
        return explicit.strip()
    return os.environ.get("GC_SESSION_ID", "").strip()


def _resolve_incarnation(explicit: str) -> str:
    """Resolve the per-process incarnation key.

    CHECK FIRST (gascity origin/integration f2300f8c48): session_key survives
    kill-and-resume, whereas GC_INSTANCE_TOKEN is minted fresh on every
    reconciler wake (with GC_RUNTIME_EPOCH incrementing alongside it).
    """
    if explicit.strip():
        return explicit.strip()
    if tok := os.environ.get("GC_INSTANCE_TOKEN", "").strip():
        return tok
    if epoch := os.environ.get("GC_RUNTIME_EPOCH", "").strip():
        return f"gen:{epoch}"
    if key := os.environ.get("GC_SESSION_KEY", "").strip():
        return key
    if key := os.environ.get("SESSION_KEY", "").strip():
        return key
    return ""


def _resolve_target(path: str) -> tuple[str, str]:
    """Return ('http', full_url) or ('uds', socket_path)."""
    if adapter_url := os.environ.get("SLACK_ADAPTER_URL", "").strip():
        return "http", adapter_url.rstrip("/") + path
    if sock := os.environ.get("GC_SERVICE_SOCKET", "").strip():
        return "uds", sock
    return "http", common._adapter_endpoint(path)


def _post_json_bounded(path: str, payload: dict[str, Any], timeout: float) -> tuple[int, dict[str, Any]]:
    """Issue a POST with a strict wall-clock deadline (connect + write + read)."""
    bound = max(0.05, float(timeout))
    deadline = time.monotonic() + bound
    mode, target = _resolve_target(path)
    body = json.dumps(payload).encode("utf-8")
    headers = {
        "Content-Type": "application/json",
        "Accept": "application/json",
        "X-GC-Request": "gc-slack-ack",
    }

    prev_handler = None
    armed = False
    if hasattr(signal, "SIGALRM") and hasattr(signal, "setitimer"):
        def _alarm(_signum: int, _frame: Any) -> None:
            raise _HardDeadlineExceeded(f"exceeded {bound:.2f}s bound")

        prev_handler = signal.signal(signal.SIGALRM, _alarm)
        signal.setitimer(signal.ITIMER_REAL, bound)
        armed = True

    conn: http.client.HTTPConnection | None = None
    try:
        remaining = max(0.05, deadline - time.monotonic())
        if mode == "uds":
            if not os.path.exists(target):
                raise FileNotFoundError(f"socket missing: {target}")
            conn = _UnixHTTPConnection(target, timeout=remaining)
            req_path = path
        else:
            parsed = urllib.parse.urlsplit(target)
            if not parsed.hostname:
                raise ValueError(f"invalid adapter URL: {target}")
            port = parsed.port or (443 if parsed.scheme == "https" else 80)
            if parsed.scheme == "https":
                conn = http.client.HTTPSConnection(parsed.hostname, port, timeout=remaining)
            else:
                conn = http.client.HTTPConnection(parsed.hostname, port, timeout=remaining)
            req_path = parsed.path or "/"
            if parsed.query:
                req_path += "?" + parsed.query

        conn.request("POST", req_path, body=body, headers=headers)
        if conn.sock is not None:
            conn.sock.settimeout(max(0.05, deadline - time.monotonic()))
        resp = conn.getresponse()
        raw = resp.read(65536)
        status = resp.status
        parsed_body: dict[str, Any] = {}
        if raw:
            try:
                val = json.loads(raw.decode("utf-8"))
                if isinstance(val, dict):
                    parsed_body = val
            except ValueError:
                parsed_body = {}
        return status, parsed_body
    finally:
        if armed:
            signal.setitimer(signal.ITIMER_REAL, 0)
            if prev_handler is not None:
                signal.signal(signal.SIGALRM, prev_handler)
        if conn is not None:
            try:
                conn.close()
            except OSError:
                pass


def _cmd_drain_unacked(argv: list[str]) -> int:
    """Fail-open SessionStart hook entrypoint (N1)."""
    default_timeout = DEFAULT_DRAIN_TIMEOUT_SECONDS
    if raw_env := os.environ.get("SLACK_DRAIN_UNACKED_TIMEOUT", "").strip():
        try:
            v = float(raw_env)
            if v > 0:
                default_timeout = v
        except ValueError:
            pass

    parser = argparse.ArgumentParser(prog="gc slack drain-unacked")
    parser.add_argument("--session", default="", help="Target session ID (default: $GC_SESSION_ID)")
    parser.add_argument("--incarnation", default="", help="Session incarnation key (default: $GC_INSTANCE_TOKEN)")
    parser.add_argument("--timeout", type=float, default=default_timeout, help="Hard wall-clock bound in seconds")
    parser.add_argument("--json", dest="as_json", action="store_true", help="Emit JSON output")
    try:
        args = parser.parse_args(argv)
    except SystemExit as exc:
        # N1: fail open even on malformed hook flags.
        msg = "slack drain-unacked: fail-open (invalid arguments); 5s adapter poll will drain"
        print(json.dumps({"ok": False, "fail_open": True, "reason": "invalid arguments"}) if "--json" in argv else msg)
        return 0 if exc.code != 0 else 0

    bound = args.timeout if args.timeout and args.timeout > 0 else DEFAULT_DRAIN_TIMEOUT_SECONDS
    session_id = _resolve_session(args.session)
    incarnation = _resolve_incarnation(args.incarnation)

    def _fail_open(reason: str) -> int:
        clean = " ".join(str(reason).splitlines()).strip() or "unavailable"
        if args.as_json:
            print(json.dumps({"ok": False, "fail_open": True, "reason": clean, "bound_seconds": bound}))
        else:
            print(f"slack drain-unacked: fail-open ({clean}); 5s adapter poll will drain")
        return 0

    if not session_id:
        return _fail_open("missing session_id")

    payload: dict[str, Any] = {"session_id": session_id}
    if incarnation:
        payload["incarnation_key"] = incarnation

    try:
        status, data = _post_json_bounded("/internal/inbound/session-start", payload, bound)
    except _HardDeadlineExceeded as exc:
        return _fail_open(f"timeout {exc}")
    except FileNotFoundError as exc:
        return _fail_open(str(exc))
    except (OSError, http.client.HTTPException, ValueError, common.GCAPIError, common.AdapterError) as exc:
        return _fail_open(str(exc))
    except Exception as exc:  # noqa: BLE001 — fail open on any hook error (N1)
        return _fail_open(str(exc))

    if status != 200 or not data.get("ok"):
        err = data.get("error") or f"HTTP {status}"
        return _fail_open(f"refused ({err})")

    drained = int(data.get("drained") or 0)
    if args.as_json:
        print(json.dumps({"ok": True, "session_id": session_id, "incarnation_key": incarnation, "drained": drained}))
    else:
        print(f"slack drain-unacked: ok session={session_id} drained={drained}")
    return 0


def _cmd_context_reset(argv: list[str]) -> int:
    """Fail-open SessionStart hook entrypoint for a compaction or /clear.

    The provider replaced the session's context under the same gc session, so
    the adapter drops what it recorded as delivered to that session and its
    next reminder in each thread quotes the thread whole once. The hook line
    calls it with no arguments; it is bounded and always exits 0, like
    drain-unacked, so session start never stalls.
    """
    default_timeout = DEFAULT_CONTEXT_RESET_TIMEOUT_SECONDS
    if raw_env := os.environ.get("SLACK_CONTEXT_RESET_TIMEOUT", "").strip():
        try:
            v = float(raw_env)
            if v > 0:
                default_timeout = v
        except ValueError:
            pass

    parser = argparse.ArgumentParser(prog="gc slack context-reset")
    parser.add_argument("--session", default="", help="Target session ID (default: $GC_SESSION_ID)")
    parser.add_argument("--timeout", type=float, default=default_timeout, help="Hard wall-clock bound in seconds")
    parser.add_argument("--json", dest="as_json", action="store_true", help="Emit JSON output")
    try:
        args = parser.parse_args(argv)
    except SystemExit:
        msg = "slack context-reset: fail-open (invalid arguments); the next reminder may count lines as delivered"
        print(json.dumps({"ok": False, "fail_open": True, "reason": "invalid arguments"}) if "--json" in argv else msg)
        return 0

    bound = args.timeout if args.timeout and args.timeout > 0 else DEFAULT_CONTEXT_RESET_TIMEOUT_SECONDS
    session_id = _resolve_session(args.session)

    def _fail_open(reason: str) -> int:
        clean = " ".join(str(reason).splitlines()).strip() or "unavailable"
        if args.as_json:
            print(json.dumps({"ok": False, "fail_open": True, "reason": clean, "bound_seconds": bound}))
        else:
            print(f"slack context-reset: fail-open ({clean}); the next reminder may count lines as delivered")
        return 0

    if not session_id:
        return _fail_open("missing session_id")

    try:
        status, data = _post_json_bounded("/internal/session/context-reset", {"session_id": session_id}, bound)
    except _HardDeadlineExceeded as exc:
        return _fail_open(f"timeout {exc}")
    except Exception as exc:  # noqa: BLE001 — fail open on any hook error (N1)
        return _fail_open(str(exc))

    if status != 200 or not data.get("ok"):
        err = data.get("error") or f"HTTP {status}"
        return _fail_open(f"refused ({err})")

    def _count(key: str) -> int:
        try:
            return int(data.get(key) or 0)
        except (TypeError, ValueError, OverflowError):
            return 0

    dropped, channel = _count("company"), _count("channel")
    if args.as_json:
        print(json.dumps({"ok": True, "session_id": session_id, "company": dropped, "channel": channel}))
    else:
        print(f"slack context-reset: ok session={session_id} company={dropped} channel={channel}")
    return 0


def _cmd_ack(argv: list[str]) -> int:
    parser = argparse.ArgumentParser(prog="gc slack ack")
    parser.add_argument("--delivery-id", required=True, help="Delivery ID from [acked-delivery:<id>]")
    parser.add_argument("--session", default="", help="Session ID (default: $GC_SESSION_ID)")
    parser.add_argument("--incarnation", default="", help="Session incarnation key (default: $GC_INSTANCE_TOKEN)")
    parser.add_argument("--timeout", type=float, default=DEFAULT_ACK_TIMEOUT_SECONDS, help="Request timeout in seconds")
    parser.add_argument("--json", dest="as_json", action="store_true", help="Emit JSON output")
    args = parser.parse_args(argv)

    delivery_id = args.delivery_id.strip()
    if not delivery_id:
        print("gc slack ack: --delivery-id is required", file=sys.stderr)
        return 2
    session_id = _resolve_session(args.session)
    incarnation = _resolve_incarnation(args.incarnation)
    payload: dict[str, Any] = {
        "delivery_id": delivery_id,
        "session_id": session_id,
        "incarnation_key": incarnation,
    }
    try:
        status, data = _post_json_bounded("/internal/inbound/ack", payload, args.timeout)
    except Exception as exc:  # noqa: BLE001
        print(f"gc slack ack: {exc}", file=sys.stderr)
        return 1

    if status != 200 or not data.get("ok"):
        err = data.get("error") or f"HTTP {status}"
        print(f"gc slack ack: {err}", file=sys.stderr)
        return 1

    if args.as_json:
        print(json.dumps(data, sort_keys=True))
    else:
        print(f"acked delivery_id={delivery_id} session={session_id or '-'} incarnation={incarnation or '-'}")
    return 0


def main(argv: list[str]) -> int:
    if not argv:
        print("usage: slack_chat_ack.py <ack|drain-unacked|context-reset> [args...]", file=sys.stderr)
        return 2
    sub, rest = argv[0], argv[1:]
    if sub == "drain-unacked":
        return _cmd_drain_unacked(rest)
    if sub == "context-reset":
        return _cmd_context_reset(rest)
    if sub == "ack":
        return _cmd_ack(rest)
    print(f"unknown subcommand: {sub}", file=sys.stderr)
    return 2


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
