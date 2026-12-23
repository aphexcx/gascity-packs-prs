"""Tests for slack reply-current's gc-vs-adapter publish path.

The behavior under test: by default, replies should route through gc's
``/extmsg/outbound`` so peer fanout + transcript recording fire. Only the
explicit ``--via adapter`` opt-in skips gc and hits the local adapter.
"""

from __future__ import annotations

import argparse
import http.client
import io
import json
import pathlib
import sys
import urllib.error
import urllib.parse
from typing import Any

import pytest

PACK_DIR = pathlib.Path(__file__).resolve().parent.parent
SCRIPTS_DIR = PACK_DIR / "scripts"
sys.path.insert(0, str(SCRIPTS_DIR))


@pytest.fixture(autouse=True)
def _isolate_env(monkeypatch: pytest.MonkeyPatch, tmp_path: pathlib.Path, empty_gc_reads) -> None:
    monkeypatch.setenv("GC_CITY_NAME", "test-city")
    monkeypatch.setenv("GC_CITY_PATH", str(tmp_path))
    monkeypatch.setenv("SLACK_WORKSPACE_ID", "T0TESTWS")
    monkeypatch.setenv("GC_SESSION_ID", "gc-test-session")
    monkeypatch.delenv("GC_SLACK_ADAPTER_ENV", raising=False)


def _import_modules():
    for name in ("slack_chat_reply_current", "slack_intake_common"):
        sys.modules.pop(name, None)
    import slack_intake_common  # type: ignore
    import slack_chat_reply_current  # type: ignore
    return slack_chat_reply_current, slack_intake_common


def test_default_via_routes_through_gc_outbound(monkeypatch: pytest.MonkeyPatch) -> None:
    rc, common = _import_modules()
    captured: dict[str, Any] = {}

    def fake_request(method: str, url: str, body: dict[str, Any] | None = None,
                     *, csrf: bool = True, timeout: float = 30.0) -> dict[str, Any]:
        captured["method"] = method
        captured["url"] = url
        captured["body"] = body
        captured["csrf"] = csrf
        return {"Receipt": {"Delivered": True, "MessageID": "1700000.000100"}}

    monkeypatch.setattr(common, "_request", fake_request)
    monkeypatch.setattr(common, "find_latest_inbound_for_session", lambda _sid: None)
    monkeypatch.setattr(common, "look_up_binding", lambda _sid: None)

    exit_code = rc.main([
        "--session", "gc-test-session",
        "--conversation-id", "D0123ROOM",
        "--body", "*hello*",
    ])
    assert exit_code == 0
    assert captured["method"] == "POST"
    assert captured["url"] == "http://127.0.0.1:8372/v0/city/test-city/extmsg/outbound"
    assert captured["csrf"] is True
    assert captured["body"]["session_id"] == "gc-test-session"
    assert captured["body"]["conversation"] == {
        "scope_id": "test-city",
        "provider": "slack",
        "account_id": "T0TESTWS",
        "conversation_id": "D0123ROOM",
        "kind": "dm",
    }
    assert captured["body"]["text"] == "*hello*"


def test_terse_receipt_by_default_verbose_restores_envelope(
        monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture) -> None:
    """gp-9e7 item 4: the default stdout is the terse receipt — no result
    envelope, no echo of the outbound text; --verbose restores today's
    full print byte-for-byte."""
    rc, common = _import_modules()

    def fake_request(method: str, url: str, body: dict[str, Any] | None = None,
                     *, csrf: bool = True, timeout: float = 30.0) -> dict[str, Any]:
        return {"Receipt": {"Delivered": True, "MessageID": "1700000.000100",
                            "Entry": {"text": "*hello*"}}}

    monkeypatch.setattr(common, "_request", fake_request)
    monkeypatch.setattr(common, "find_latest_inbound_for_session", lambda _sid: None)
    monkeypatch.setattr(common, "look_up_binding", lambda _sid: None)

    argv = [
        "--session", "gc-test-session",
        "--conversation-id", "C0123ROOM",
        "--reply-to", "1690.5",
        "--body", "*hello*",
    ]
    assert rc.main(argv) == 0
    captured_stdout = capsys.readouterr().out
    assert json.loads(captured_stdout) == {
        "delivered": True,
        "message_id": "1700000.000100",
        "conversation_id": "C0123ROOM",
        "thread_ts": "1690.5",
        "reply_to_message_id": "1690.5",
    }
    assert "*hello*" not in captured_stdout

    assert rc.main(argv + ["--verbose"]) == 0
    out = json.loads(capsys.readouterr().out)
    assert out["session_id"] == "gc-test-session"
    assert out["via"] == "gc"
    assert out["result"]["Receipt"]["Entry"]["text"] == "*hello*"


def test_via_adapter_keeps_direct_adapter_path(monkeypatch: pytest.MonkeyPatch) -> None:
    rc, common = _import_modules()
    captured: dict[str, Any] = {}

    def fake_request(method: str, url: str, body: dict[str, Any] | None = None,
                     *, csrf: bool = True, timeout: float = 30.0) -> dict[str, Any]:
        captured["method"] = method
        captured["url"] = url
        captured["body"] = body
        captured["csrf"] = csrf
        return {"delivered": True, "message_id": "1700000.000200"}

    monkeypatch.setattr(common, "_request", fake_request)
    monkeypatch.setattr(common, "find_latest_inbound_for_session", lambda _sid: None)
    monkeypatch.setattr(common, "look_up_binding", lambda _sid: None)

    exit_code = rc.main([
        "--session", "gc-test-session",
        "--conversation-id", "D0123ROOM",
        "--body", "diag",
        "--via", "adapter",
    ])
    assert exit_code == 0
    assert captured["url"].endswith("/publish")
    # gc-5rz Phase A: the supervised adapter is reached via the gc /svc
    # proxy, which requires X-GC-Request on private mutation endpoints
    # — so even the adapter-direct path carries csrf=True.
    assert captured["csrf"] is True
    assert "/extmsg/" not in captured["url"]


def test_idempotency_and_reply_to_propagate(monkeypatch: pytest.MonkeyPatch) -> None:
    rc, common = _import_modules()
    captured: dict[str, Any] = {}

    def fake_request(method: str, url: str, body: dict[str, Any] | None = None,
                     *, csrf: bool = True, timeout: float = 30.0) -> dict[str, Any]:
        captured["body"] = body
        return {"Receipt": {"Delivered": True}}

    monkeypatch.setattr(common, "_request", fake_request)
    monkeypatch.setattr(common, "find_latest_inbound_for_session", lambda _sid: None)
    monkeypatch.setattr(common, "look_up_binding", lambda _sid: None)

    rc.main([
        "--session", "gc-test-session",
        "--conversation-id", "D0123ROOM",
        "--body", "x",
        "--reply-to", "1700000.000100",
        "--idempotency-key", "key-42",
    ])
    assert captured["body"]["reply_to_message_id"] == "1700000.000100"
    assert captured["body"]["idempotency_key"] == "key-42"


def test_auto_derives_stable_idempotency_key(monkeypatch: pytest.MonkeyPatch) -> None:
    """gpk-lbhl: with no --idempotency-key, the key is derived and stable.

    Two identical invocations (the shape of a retry after a delivered-but-
    timed-out POST) must send the SAME idempotency_key so the adapter
    dedupes the second post instead of duplicating the reply.
    """
    rc, common = _import_modules()
    keys: list[str] = []

    def fake_request(method: str, url: str, body: dict[str, Any] | None = None,
                     *, csrf: bool = True, timeout: float = 30.0) -> dict[str, Any]:
        keys.append((body or {}).get("idempotency_key", ""))
        return {"Receipt": {"Delivered": True}}

    monkeypatch.setattr(common, "_request", fake_request)
    monkeypatch.setattr(common, "find_latest_inbound_for_session", lambda _sid: None)
    monkeypatch.setattr(common, "look_up_binding", lambda _sid: None)

    argv = [
        "--session", "gc-test-session",
        "--conversation-id", "D0123ROOM",
        "--body", "x",
        "--reply-to", "1700000.000100",
    ]
    assert rc.main(argv) == 0
    assert rc.main(argv) == 0
    assert keys[0] != ""
    assert keys[0] == keys[1]
    assert keys[0].startswith("reply-current:")


def test_derived_key_varies_with_body(monkeypatch: pytest.MonkeyPatch) -> None:
    """A different body yields a different fingerprint (no cross-collapse)."""
    rc, common = _import_modules()
    keys: list[str] = []

    def fake_request(method: str, url: str, body: dict[str, Any] | None = None,
                     *, csrf: bool = True, timeout: float = 30.0) -> dict[str, Any]:
        keys.append((body or {}).get("idempotency_key", ""))
        return {"Receipt": {"Delivered": True}}

    monkeypatch.setattr(common, "_request", fake_request)
    monkeypatch.setattr(common, "find_latest_inbound_for_session", lambda _sid: None)
    monkeypatch.setattr(common, "look_up_binding", lambda _sid: None)

    base = ["--session", "gc-test-session", "--conversation-id", "D0123ROOM",
            "--reply-to", "1700000.000100"]
    assert rc.main(base + ["--body", "first"]) == 0
    assert rc.main(base + ["--body", "second"]) == 0
    assert keys[0] != keys[1]


def test_reply_current_exits_nonzero_on_adapter_delivered_false(
        monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture) -> None:
    """Mirror gpk-5sk's gate for the reply-current CLI on the adapter route.

    Added in response to Copilot review on PR #14 — the prior commit landed
    the delivered-false gate without a regression test for this CLI.
    """
    rc, common = _import_modules()

    def fake_request(method: str, url: str, body: dict[str, Any] | None = None,
                     *, csrf: bool = True, timeout: float = 30.0) -> dict[str, Any]:
        return {"delivered": False, "failure_kind": "rate_limited"}

    monkeypatch.setattr(common, "_request", fake_request)
    monkeypatch.setattr(common, "find_latest_inbound_for_session", lambda _sid: None)
    monkeypatch.setattr(common, "look_up_binding", lambda _sid: None)

    exit_code = rc.main([
        "--session", "gc-test-session",
        "--conversation-id", "D0123ROOM",
        "--body", "rejected",
        "--via", "adapter",
    ])
    assert exit_code == 1
    err = capsys.readouterr().err
    assert "delivered=false" in err
    assert "failure_kind=rate_limited" in err


def test_reply_current_exits_nonzero_on_gc_outbound_delivered_false(
        monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture) -> None:
    """Same gate via the default gc /extmsg/outbound route (capitalized shape)."""
    rc, common = _import_modules()

    def fake_request(method: str, url: str, body: dict[str, Any] | None = None,
                     *, csrf: bool = True, timeout: float = 30.0) -> dict[str, Any]:
        return {"Receipt": {"Delivered": False, "FailureKind": "not_found"}}

    monkeypatch.setattr(common, "_request", fake_request)
    monkeypatch.setattr(common, "find_latest_inbound_for_session", lambda _sid: None)
    monkeypatch.setattr(common, "look_up_binding", lambda _sid: None)

    exit_code = rc.main([
        "--session", "gc-test-session",
        "--conversation-id", "D0123ROOM",
        "--body", "x",
    ])
    assert exit_code == 1
    err = capsys.readouterr().err
    assert "delivered=false" in err
    assert "failure_kind=not_found" in err


@pytest.mark.parametrize("outcome", [
    "accepted", "pending", "refused", "timeout", "missing", "wrong_key", "old_server", "unreadable",
])
def test_outbound_timeout_checks_receipt_without_reposting(monkeypatch, capsys, outcome):
    rc, common = _import_modules()
    key = "key + /?&=#"
    session = "session+1&2"
    calls = []

    class StalledResponse(io.BytesIO):
        def read(self):
            raise TimeoutError("body stalled after POST")

    def urlopen(req, *, timeout):
        calls.append(req.get_method())
        url = urllib.parse.urlsplit(req.full_url)
        if req.get_method() == "POST":
            assert url.path == "/v0/city/test-city/extmsg/outbound"
            assert json.loads(req.data)["idempotency_key"] == key
            return StalledResponse()
        assert url.path == "/v0/city/test-city/extmsg/outbound/receipt"
        assert urllib.parse.parse_qs(url.query) == {"session_id": [session], "idempotency_key": [key]}
        if outcome == "timeout":
            raise TimeoutError("lookup stalled")
        if outcome == "old_server":
            raise urllib.error.HTTPError(req.full_url, 404, "Not Found", {}, io.BytesIO())
        if outcome == "unreadable":
            return io.BytesIO(b"\xff")
        receipt = {
            "accepted": {"Delivered": True, "MessageID": "1700.001"},
            "pending": {"Delivered": None, "FailureKind": "unknown"},
            "refused": {"Delivered": False, "FailureKind": "rate_limited"},
            "missing": {},
            "wrong_key": {"Delivered": True, "MessageID": "wrong", "IdempotencyKey": "other"},
        }[outcome]
        return io.BytesIO(json.dumps({"IdempotencyKey": key, **receipt}).encode())

    monkeypatch.setattr(common.urllib.request, "urlopen", urlopen)
    monkeypatch.setattr(common, "session_is_mention_only_in", lambda *_: pytest.fail("unsafe fallback"))
    code = rc.main(["--session", session, "--conversation-id", "C0123ROOM", "--reply-to", "1690.5",
                    "--body", "hello", "--idempotency-key", key])
    output = capsys.readouterr()
    result = json.loads(output.out)
    assert calls == ["POST", "GET"]
    assert result["thread_ts"] == "1690.5"
    if outcome == "accepted":
        assert code == 0 and result["delivered"] is True
        assert result["message_id"] == "1700.001"
    elif outcome == "refused":
        assert code == 1 and result["delivered"] is False
        assert result["failure_kind"] == "rate_limited"
    else:
        assert code != 0 and result["delivered"] is None
        assert result["failure_kind"] == "unknown"
        assert result["idempotency_key"] == key
        assert "delivered=false" not in output.err
        assert "read the thread" in output.err and "do not resend" in output.err


@pytest.mark.parametrize("ending", [
    500, 502, 503, 504, "reset_read", "reset_headers", "closed", "cut_body",
    "wrapped_reset", "bad_json", "empty", "no_receipt", "invalid_delivery",
])
def test_outbound_lost_response_checks_receipt_once(monkeypatch, capsys, ending):
    rc, common = _import_modules()
    calls = []

    class BrokenResponse(io.BytesIO):
        def read(self):
            if ending == "reset_read":
                raise ConnectionResetError("reset while reading")
            raise http.client.IncompleteRead(b'{"Receipt":', 40)

    def urlopen(req, *, timeout):
        url = urllib.parse.urlsplit(req.full_url)
        calls.append((req.get_method(), url.path.rsplit("/", 1)[-1]))
        if req.get_method() == "GET":
            assert url.path.endswith("/extmsg/outbound/receipt")
            assert urllib.parse.parse_qs(url.query)["idempotency_key"] == ["sent-key"]
            return io.BytesIO(b'{"Delivered":null}')
        assert url.path.endswith("/extmsg/outbound")
        assert json.loads(req.data)["idempotency_key"] == "sent-key"
        if isinstance(ending, int):
            raise urllib.error.HTTPError(req.full_url, ending, "unavailable", {}, io.BytesIO())
        if ending == "reset_headers":
            raise ConnectionResetError("reset before headers")
        if ending == "wrapped_reset":
            raise urllib.error.URLError(ConnectionResetError("reset during write"))
        if ending == "closed":
            raise http.client.RemoteDisconnected("closed without response")
        if ending in ("reset_read", "cut_body"):
            return BrokenResponse()
        return io.BytesIO({
            "bad_json": b'{"Receipt":',
            "empty": b"",
            "no_receipt": b'{"Receipt":{}}',
            "invalid_delivery": b'{"Receipt":{"Delivered":"false"}}',
        }[ending])

    monkeypatch.setattr(common.urllib.request, "urlopen", urlopen)
    monkeypatch.setattr(common, "session_is_mention_only_in", lambda *_: True)
    code = rc.main(["--conversation-id", "C0123ROOM", "--reply-to", "1690.5",
                    "--body", "hello", "--idempotency-key", "sent-key"])
    output = capsys.readouterr()
    assert calls == [("POST", "outbound"), ("GET", "receipt")]
    receipt = json.loads(output.out)
    assert code == 1 and receipt["delivered"] is None
    assert receipt["idempotency_key"] == "sent-key" and receipt["failure_kind"] == "unknown"
    assert "read the thread, do not resend" in output.err


@pytest.mark.parametrize("delivered", [True, False])
def test_lost_response_uses_settled_answer(monkeypatch, capsys, delivered):
    rc, common = _import_modules()
    calls = []

    def urlopen(req, *, timeout):
        calls.append(req.get_method())
        if req.get_method() == "POST":
            raise http.client.RemoteDisconnected()
        return io.BytesIO(json.dumps({"Delivered": delivered, "FailureKind": "auth"}).encode())

    monkeypatch.setattr(common.urllib.request, "urlopen", urlopen)
    monkeypatch.setattr(common, "session_is_mention_only_in", lambda *_: True)
    code = rc.main(["--conversation-id", "C0123ROOM", "--reply-to", "1690.5", "--body", "hi"])
    assert calls == ["POST", "GET"]
    assert json.loads(capsys.readouterr().out)["delivered"] is delivered
    assert code == (0 if delivered else 1)


@pytest.mark.parametrize("failure", [400, 409, 422, "refused"])
def test_definite_outbound_failure_skips_receipt_lookup(monkeypatch, capsys, failure):
    rc, common = _import_modules()
    calls = []

    def urlopen(req, *, timeout):
        calls.append(req.get_method())
        if failure == "refused":
            raise urllib.error.URLError(ConnectionRefusedError())
        raise urllib.error.HTTPError(req.full_url, failure, "rejected", {}, io.BytesIO())

    monkeypatch.setattr(common.urllib.request, "urlopen", urlopen)
    monkeypatch.setattr(common, "session_is_mention_only_in", lambda *_: False)
    assert rc.main(["--conversation-id", "C0123ROOM", "--reply-to", "1690.5", "--body", "hi"]) == 1
    assert json.loads(capsys.readouterr().out)["delivered"] is False
    assert calls == ["POST"]


def test_mention_only_listing_cannot_rule_out_group_publish(monkeypatch, capsys):
    rc, common = _import_modules()
    sends = []

    def urlopen(req, *, timeout):
        if req.get_method() == "GET":
            return io.BytesIO(b'{"Delivered":true,"MessageID":"1700.003"}')
        # A group participant needs no direct binding. Slack accepted the
        # first send before gc's response stalled.
        sends.append(urllib.parse.urlsplit(req.full_url).path.rsplit("/", 1)[-1])
        raise TimeoutError("lost response")

    monkeypatch.setattr(common, "session_is_mention_only_in", lambda *_: True)
    monkeypatch.setattr(common.urllib.request, "urlopen", urlopen)
    assert rc.main(["--conversation-id", "C0123ROOM", "--reply-to", "1690.5", "--body", "hi"]) == 0
    assert json.loads(capsys.readouterr().out)["message_id"] == "1700.003"
    assert sends == ["outbound"]


@pytest.mark.parametrize("route", ["explicit", "mention_only", "fallback"])
def test_adapter_timeout_reports_unknown_without_lookup(monkeypatch, capsys, route):
    rc, common = _import_modules()
    calls = []

    def urlopen(req, *, timeout):
        assert req.get_method() == "POST"
        assert json.loads(req.data)["idempotency_key"] == "sent-key"
        calls.append(urllib.parse.urlsplit(req.full_url).path.rsplit("/", 1)[-1])
        if calls[-1] == "outbound":
            return io.BytesIO(b'{"Receipt":{"Delivered":false,"FailureKind":"auth"}}')
        raise TimeoutError("adapter reply stalled")

    monkeypatch.setattr(common.urllib.request, "urlopen", urlopen)
    monkeypatch.setattr(common, "session_is_mention_only_in", lambda *_: True)
    args = ["--conversation-id", "C0123ROOM", "--body", "hello", "--idempotency-key", "sent-key"]
    if route == "mention_only":
        monkeypatch.setattr(common, "find_latest_inbound_thread_for_session", lambda _: (
            "1690.5", "", {"conversation_id": "C0123ROOM", "mention_only": "1"}))
        args.append("--thread-current")
    else:
        args.extend(["--reply-to", "1690.5"])
        if route == "explicit":
            args.extend(["--via", "adapter"])
    assert rc.main(args) == 1
    assert calls == (["outbound", "publish"] if route == "fallback" else ["publish"])
    output = capsys.readouterr()
    receipt = json.loads(output.out)
    assert receipt["delivered"] is None and receipt["failure_kind"] == "unknown"
    assert receipt["idempotency_key"] == "sent-key"
    assert "read the thread, do not resend" in output.err


def test_late_post_replays_same_key_without_second_slack_send(monkeypatch, capsys):
    rc, common = _import_modules()
    sends = []
    requests = []

    def urlopen(req, *, timeout):
        requests.append(req.get_method())
        if req.get_method() == "GET":
            assert urllib.parse.parse_qs(urllib.parse.urlsplit(req.full_url).query)["idempotency_key"] == sends
            return io.BytesIO(b'{"Delivered":null,"FailureKind":"unknown"}')
        key = json.loads(req.data)["idempotency_key"]
        # Model gc's keyed replay window. The first request finishes after
        # the lookup and its stored receipt answers the caller's retry.
        if key not in sends:
            sends.append(key)
            raise urllib.error.URLError(TimeoutError("no response"))
        return io.BytesIO(b'{"Receipt":{"Delivered":true,"MessageID":"1700.002"}}')

    monkeypatch.setattr(common.urllib.request, "urlopen", urlopen)
    argv = ["--conversation-id", "C0123ROOM", "--reply-to", "1690.5", "--body", "hello"]
    assert rc.main(argv + ["--verbose"]) != 0
    first = json.loads(capsys.readouterr().out)["result"]["Receipt"]
    assert first["Delivered"] is None
    assert first["IdempotencyKey"] == sends[0] and sends[0]
    assert requests == ["POST", "GET"]
    assert rc.main(argv) == 0
    assert json.loads(capsys.readouterr().out)["message_id"] == "1700.002"
    assert requests == ["POST", "GET", "POST"]
    assert len(sends) == 1


@pytest.mark.parametrize("returned_key", ["pending", "", None])
def test_replayed_unknown_receipt_stays_unknown(monkeypatch, capsys, returned_key):
    rc, common = _import_modules()
    receipt = {"Delivered": None, "FailureKind": "unknown"}
    if returned_key is not None:
        receipt["IdempotencyKey"] = returned_key
    monkeypatch.setattr(common, "gc_post", lambda *_: {"Receipt": receipt})
    assert rc.main(["--conversation-id", "C0123ROOM", "--reply-to", "1690.5",
                    "--body", "hello", "--idempotency-key", "pending"]) != 0
    output = capsys.readouterr()
    result = json.loads(output.out)
    assert result["delivered"] is None and result["idempotency_key"] == "pending"
    assert "delivered=false" not in output.err


# --------------------------------------------------------------------------
# Thread inheritance from the latest inbound (gp-i62).
# --------------------------------------------------------------------------


def _inbound_conv(conversation_id: str) -> dict[str, str]:
    return {
        "scope_id": "test-city",
        "provider": "slack",
        "account_id": "T0TESTWS",
        "conversation_id": conversation_id,
        "kind": "room",
    }


def test_threaded_inbound_inherits_thread_ts(monkeypatch: pytest.MonkeyPatch) -> None:
    """gp-i62 repro: threaded inbound + explicit --conversation-id.

    Twice on 2026-08-09 an inbound carrying thread context ('in thread
    1786250478.963679') was answered with reply-current --conversation-id,
    and the reply landed at CHANNEL level. The reply must inherit the
    inbound's thread root by default.
    """
    rc, common = _import_modules()
    captured: dict[str, Any] = {}

    def fake_request(method: str, url: str, body: dict[str, Any] | None = None,
                     *, csrf: bool = True, timeout: float = 30.0) -> dict[str, Any]:
        captured["body"] = body
        return {"Receipt": {"Delivered": True}}

    monkeypatch.setattr(common, "_request", fake_request)
    monkeypatch.setattr(
        common, "find_latest_inbound_thread_for_session",
        lambda _sid: ("1786291407.960839", "1786250478.963679", _inbound_conv("C0GASTOWN")))

    exit_code = rc.main([
        "--session", "gc-test-session",
        "--conversation-id", "C0GASTOWN",
        "--body", "reply",
    ])
    assert exit_code == 0
    assert captured["body"]["reply_to_message_id"] == "1786250478.963679"


def test_unthreaded_inbound_stays_channel_level(monkeypatch: pytest.MonkeyPatch) -> None:
    """A plain (unthreaded) inbound keeps the channel-level reply."""
    rc, common = _import_modules()
    captured: dict[str, Any] = {}

    def fake_request(method: str, url: str, body: dict[str, Any] | None = None,
                     *, csrf: bool = True, timeout: float = 30.0) -> dict[str, Any]:
        captured["body"] = body
        return {"Receipt": {"Delivered": True}}

    monkeypatch.setattr(common, "_request", fake_request)
    monkeypatch.setattr(
        common, "find_latest_inbound_thread_for_session",
        lambda _sid: ("1786291407.960839", "", _inbound_conv("C0GASTOWN")))

    exit_code = rc.main([
        "--session", "gc-test-session",
        "--conversation-id", "C0GASTOWN",
        "--body", "reply",
    ])
    assert exit_code == 0
    assert "reply_to_message_id" not in captured["body"]


def test_thread_not_inherited_across_conversations(monkeypatch: pytest.MonkeyPatch) -> None:
    """An explicit --conversation-id naming a DIFFERENT conversation than the
    latest inbound must not borrow that inbound's thread anchor — a foreign
    thread_ts would strand the reply."""
    rc, common = _import_modules()
    captured: dict[str, Any] = {}

    def fake_request(method: str, url: str, body: dict[str, Any] | None = None,
                     *, csrf: bool = True, timeout: float = 30.0) -> dict[str, Any]:
        captured["body"] = body
        return {"Receipt": {"Delivered": True}}

    monkeypatch.setattr(common, "_request", fake_request)
    monkeypatch.setattr(
        common, "find_latest_inbound_thread_for_session",
        lambda _sid: ("1786291407.960839", "1786250478.963679", _inbound_conv("C0ELSEWHERE")))

    exit_code = rc.main([
        "--session", "gc-test-session",
        "--conversation-id", "C0GASTOWN",
        "--body", "reply",
    ])
    assert exit_code == 0
    assert "reply_to_message_id" not in captured["body"]


def test_no_thread_flag_forces_channel_level(monkeypatch: pytest.MonkeyPatch) -> None:
    rc, common = _import_modules()
    captured: dict[str, Any] = {}

    def fake_request(method: str, url: str, body: dict[str, Any] | None = None,
                     *, csrf: bool = True, timeout: float = 30.0) -> dict[str, Any]:
        captured["body"] = body
        return {"Receipt": {"Delivered": True}}

    monkeypatch.setattr(common, "_request", fake_request)
    monkeypatch.setattr(
        common, "find_latest_inbound_thread_for_session",
        lambda _sid: ("1786291407.960839", "1786250478.963679", _inbound_conv("C0GASTOWN")))

    exit_code = rc.main([
        "--session", "gc-test-session",
        "--conversation-id", "C0GASTOWN",
        "--body", "reply",
        "--no-thread",
    ])
    assert exit_code == 0
    assert "reply_to_message_id" not in captured["body"]


def test_no_thread_rejects_reply_to_combination(monkeypatch: pytest.MonkeyPatch) -> None:
    rc, common = _import_modules()
    monkeypatch.setattr(common, "find_latest_inbound_for_session", lambda _sid: None)
    monkeypatch.setattr(common, "look_up_binding", lambda _sid: None)
    with pytest.raises(SystemExit, match="--no-thread cannot be combined"):
        rc.main([
            "--session", "gc-test-session",
            "--conversation-id", "C0GASTOWN",
            "--body", "x",
            "--reply-to", "1700000.000100",
            "--no-thread",
        ])


def test_explicit_reply_to_wins_over_inherited_thread(monkeypatch: pytest.MonkeyPatch) -> None:
    rc, common = _import_modules()
    captured: dict[str, Any] = {}

    def fake_request(method: str, url: str, body: dict[str, Any] | None = None,
                     *, csrf: bool = True, timeout: float = 30.0) -> dict[str, Any]:
        captured["body"] = body
        return {"Receipt": {"Delivered": True}}

    monkeypatch.setattr(common, "_request", fake_request)

    def fail_lookup(_sid: str):
        raise AssertionError("--reply-to must not trigger the inheritance lookup")

    monkeypatch.setattr(common, "find_latest_inbound_thread_for_session", fail_lookup)

    exit_code = rc.main([
        "--session", "gc-test-session",
        "--conversation-id", "C0GASTOWN",
        "--body", "reply",
        "--reply-to", "1700000.000100",
    ])
    assert exit_code == 0
    assert captured["body"]["reply_to_message_id"] == "1700000.000100"


def test_thread_current_anchors_at_thread_root(monkeypatch: pytest.MonkeyPatch) -> None:
    """--thread-current on a thread-reply inbound anchors at the ROOT ts.

    Slack threads hang off the parent message; thread_ts pointing at a
    child message strands the reply. Before gp-i62 this used the child's
    own ts."""
    rc, common = _import_modules()
    captured: dict[str, Any] = {}

    def fake_request(method: str, url: str, body: dict[str, Any] | None = None,
                     *, csrf: bool = True, timeout: float = 30.0) -> dict[str, Any]:
        captured["body"] = body
        return {"Receipt": {"Delivered": True}}

    monkeypatch.setattr(common, "_request", fake_request)
    monkeypatch.setattr(
        common, "find_latest_inbound_thread_for_session",
        lambda _sid: ("1786291407.960839", "1786250478.963679", _inbound_conv("C0GASTOWN")))

    exit_code = rc.main([
        "--session", "gc-test-session",
        "--conversation-id", "C0GASTOWN",
        "--body", "reply",
        "--thread-current",
    ])
    assert exit_code == 0
    assert captured["body"]["reply_to_message_id"] == "1786250478.963679"


def test_thread_current_unthreaded_uses_own_ts(monkeypatch: pytest.MonkeyPatch) -> None:
    """--thread-current on a plain inbound threads under that message itself."""
    rc, common = _import_modules()
    captured: dict[str, Any] = {}

    def fake_request(method: str, url: str, body: dict[str, Any] | None = None,
                     *, csrf: bool = True, timeout: float = 30.0) -> dict[str, Any]:
        captured["body"] = body
        return {"Receipt": {"Delivered": True}}

    monkeypatch.setattr(common, "_request", fake_request)
    monkeypatch.setattr(
        common, "find_latest_inbound_thread_for_session",
        lambda _sid: ("1786291407.960839", "", _inbound_conv("C0GASTOWN")))

    exit_code = rc.main([
        "--session", "gc-test-session",
        "--conversation-id", "C0GASTOWN",
        "--body", "reply",
        "--thread-current",
    ])
    assert exit_code == 0
    assert captured["body"]["reply_to_message_id"] == "1786291407.960839"


def test_inheritance_lookup_failure_degrades_to_channel_level(
        monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture) -> None:
    """A gc outage during the best-effort inheritance lookup must not sink
    the reply (--via adapter works without gc) — warn and post unthreaded."""
    rc, common = _import_modules()
    captured: dict[str, Any] = {}

    def fake_request(method: str, url: str, body: dict[str, Any] | None = None,
                     *, csrf: bool = True, timeout: float = 30.0) -> dict[str, Any]:
        captured["body"] = body
        return {"delivered": True}

    monkeypatch.setattr(common, "_request", fake_request)

    def failing_lookup(_sid: str):
        raise common.GCAPIError("GET /events failed: connection refused")

    monkeypatch.setattr(common, "find_latest_inbound_thread_for_session", failing_lookup)

    exit_code = rc.main([
        "--session", "gc-test-session",
        "--conversation-id", "C0GASTOWN",
        "--body", "reply",
        "--via", "adapter",
    ])
    assert exit_code == 0
    assert "reply_to_message_id" not in captured["body"]
    assert "thread-inheritance lookup failed" in capsys.readouterr().err


def test_inheritance_lookup_timeout_degrades_to_channel_level(
        monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture) -> None:
    """A *wedged* gc degrades like a refused one.

    A refused connection reaches the guard as GCAPIError (URLError), but a
    gc that accepts the connection and then stalls raises a bare
    TimeoutError out of resp.read() — an OSError, not a GCAPIError. That
    shape used to escape the degrade guard and kill the reply with a
    traceback, on a path that made no gc call at all before inheritance
    existed. _request wraps it so every best-effort caller degrades.
    """
    rc, common = _import_modules()
    published: dict[str, Any] = {}

    def wedged_urlopen(*_args: Any, **_kwargs: Any):
        raise TimeoutError("timed out")

    # Only the lookup goes over HTTP here; publish is stubbed, so the real
    # find_latest_inbound_thread_for_session -> _request path runs.
    monkeypatch.setattr(common.urllib.request, "urlopen", wedged_urlopen)
    monkeypatch.setattr(
        common, "publish_via_adapter",
        lambda **kwargs: published.update(kwargs) or {"delivered": True})

    exit_code = rc.main([
        "--session", "gc-test-session",
        "--conversation-id", "C0GASTOWN",
        "--body", "reply",
        "--via", "adapter",
    ])
    assert exit_code == 0
    assert published["reply_to_message_id"] == ""
    assert "thread-inheritance lookup failed" in capsys.readouterr().err


def test_request_wraps_timeout_as_gcapi_error(monkeypatch: pytest.MonkeyPatch) -> None:
    """_request turns a read timeout into GCAPIError for every caller.

    urllib raises TimeoutError (an OSError, not a URLError) when the server
    accepts the connection and then stalls, so without this wrap it slips
    past every `except GCAPIError` degrade guard in the pack.
    """
    _rc, common = _import_modules()

    def wedged_urlopen(*_args: Any, **_kwargs: Any):
        raise TimeoutError("timed out")

    monkeypatch.setattr(common.urllib.request, "urlopen", wedged_urlopen)
    with pytest.raises(common.GCAPIError) as exc:
        common._request("GET", "http://127.0.0.1:8372/v0/city/test-city/events",
                        csrf=False)
    assert "timed out" in str(exc.value)


def test_inheritance_lookup_reset_degrades_to_channel_level(
        monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture) -> None:
    """A gc that dies mid-response degrades like one that stalls.

    The stall arrives as TimeoutError, but a gc killed after the headers
    sends an RST and resp.read() raises ConnectionResetError — neither a
    URLError nor a TimeoutError, so it escaped both of _request's wrapping
    arms and killed the reply with a traceback on the same best-effort path
    the timeout wrap exists to keep alive.
    """
    rc, common = _import_modules()
    published: dict[str, Any] = {}

    class _ResetResponse:
        def __enter__(self) -> "_ResetResponse":
            return self

        def __exit__(self, *_exc: Any) -> bool:
            return False

        def read(self) -> bytes:
            raise ConnectionResetError(104, "Connection reset by peer")

    # Headers arrive, then the body read is reset: the shape that reaches
    # read() rather than urlopen(). Publish is stubbed, so the real
    # find_latest_inbound_thread_for_session -> _request path runs.
    monkeypatch.setattr(common.urllib.request, "urlopen",
                        lambda *_a, **_k: _ResetResponse())
    monkeypatch.setattr(
        common, "publish_via_adapter",
        lambda **kwargs: published.update(kwargs) or {"delivered": True})

    exit_code = rc.main([
        "--session", "gc-test-session",
        "--conversation-id", "C0GASTOWN",
        "--body", "reply",
        "--via", "adapter",
    ])
    assert exit_code == 0
    assert published["reply_to_message_id"] == ""
    assert "thread-inheritance lookup failed" in capsys.readouterr().err


def test_inheritance_logs_the_anchor_and_reports_it(
        monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture) -> None:
    """Inheriting an anchor is announced on stderr and in the result JSON.

    The re-anchor is the one decision on the success path that rewrites
    where the reply lands, and the anchor is the conversation's newest
    inbound rather than provably the message being answered — so a reply
    in an unexpected thread has to be traceable to the inbound that
    donated the ts, or the report is unreproducible.
    """
    rc, common = _import_modules()

    def fake_request(method: str, url: str, body: dict[str, Any] | None = None,
                     *, csrf: bool = True, timeout: float = 30.0) -> dict[str, Any]:
        return {"Receipt": {"Delivered": True}}

    monkeypatch.setattr(common, "_request", fake_request)
    monkeypatch.setattr(
        common, "find_latest_inbound_thread_for_session",
        lambda _sid: ("1786291407.960839", "1786250478.963679", _inbound_conv("C0GASTOWN")))

    exit_code = rc.main([
        "--session", "gc-test-session",
        "--conversation-id", "C0GASTOWN",
        "--body", "reply",
    ])
    assert exit_code == 0
    streams = capsys.readouterr()
    assert "inheriting thread 1786250478.963679 from inbound 1786291407.960839" in streams.err
    assert json.loads(streams.out)["reply_to_message_id"] == "1786250478.963679"


# --------------------------------------------------------------------------
# Company-context awareness (company rooms 2b) — additive to the legacy path.
# --------------------------------------------------------------------------

import os as _os  # noqa: E402

_DIRECTORY = {
    "schema_version": 1,
    "agents": [
        {"name": "ollie", "app_id": "A0AAAAAA1", "bot_user_id": "U0AAAAAA1"},
        {"name": "riley", "app_id": "A0AAAAAA2", "bot_user_id": "U0AAAAAA2"},
    ],
    "rooms": [{
        "name": "orchestrator-team", "team_id": "T0AAAAAAA", "channel_id": "C0AAAAAAA",
        "members": ["ollie", "riley"], "ambient_wake": ["ollie"],
        "mention_wake": ["ollie", "riley"],
    }],
}
_BINDINGS = {
    "schema_version": 1,
    "bindings": [
        {"room": "orchestrator-team", "agent": "ollie", "session": "ollie-main"},
        {"room": "orchestrator-team", "agent": "riley", "session": "riley-main"},
    ],
}


def _import_outbound():
    sys.modules.pop("slack_company_outbound", None)
    sys.modules.pop("slack_company_directory", None)
    import slack_company_outbound  # type: ignore
    return slack_company_outbound


def _setup_company(outbound, tmp_path: pathlib.Path) -> None:
    slackdir = tmp_path / ".gc" / "slack"
    slackdir.mkdir(parents=True, exist_ok=True)
    (slackdir / "company_directory.json").write_text(json.dumps(_DIRECTORY))
    (slackdir / "company_bindings.json").write_text(json.dumps(_BINDINGS))
    for agent in ("ollie", "riley"):
        sdir = outbound.secrets_dir()
        sdir.mkdir(parents=True, exist_ok=True)
        _os.chmod(sdir, 0o700)
        p = sdir / f"bot-token-{agent}.txt"
        p.write_text(f"xoxb-{agent}")
        _os.chmod(p, 0o600)


def _write_delegation(outbound, *, ts: str, nonce: str) -> str:
    record = {
        "schema_version": 1, "generation": 1, "nonce": nonce,
        "room": "orchestrator-team", "team_id": "T0AAAAAAA", "channel_id": "C0AAAAAAA",
        "ts": ts, "thread_root_ts": "1700000000.000100",
        "requester_agent": "ollie", "requester_bot_user_id": "U0AAAAAA1",
        "requester_session": "ollie-main",
        "expected_responder_agent": "riley", "expected_responder_bot_user_id": "U0AAAAAA2",
        "created_at": outbound._rfc3339(outbound._now()), "ttl_seconds": 86400,
        "status": "pending", "result_ts": "", "result_claimed_at": "",
    }
    key = outbound.delegation_filename("T0AAAAAAA", "C0AAAAAAA", ts)
    ddir = outbound.delegations_dir()
    ddir.mkdir(parents=True, exist_ok=True)
    (ddir / key).write_text(json.dumps(record))
    return key


def _write_turn(outbound, *, session: str, kind: str, agent: str,
                ts: str, delegation_key: str = "", **overrides) -> dict:
    tdir = outbound.turns_dir()
    tdir.mkdir(parents=True, exist_ok=True)
    turn = {
        "schema_version": 1, "session": session, "receipt_id": "in-x",
        "team_id": "T0AAAAAAA", "channel_id": "C0AAAAAAA", "ts": ts,
        "room": "orchestrator-team", "kind": kind,
        "thread_root_ts": "1700000000.000100", "agent": agent,
        "delegation_key": delegation_key, "delivered_at": "2026-07-17T12:00:00Z",
    }
    turn.update(overrides)
    (tdir / f"{session}.json").write_text(json.dumps(turn))
    return turn


def test_company_peer_delegation_posts_result(
        monkeypatch: pytest.MonkeyPatch, tmp_path: pathlib.Path) -> None:
    rc, _common = _import_modules()
    outbound = _import_outbound()
    _setup_company(outbound, tmp_path)
    key = _write_delegation(outbound, ts="1700000000.000500", nonce="gcs-result00000000000")
    _write_turn(outbound, session="riley-main", kind="peer_delegation", agent="riley",
                ts="1700000000.000500", delegation_key=key)
    monkeypatch.setenv("GC_SESSION_NAME", "riley-main")

    captured: list = []

    def fake_post(method, token, payload, *, api_base, timeout):
        captured.append({"token": token, "payload": payload})
        return 200, {}, {"ok": True, "ts": "1700000000.000700"}
    monkeypatch.setattr(outbound, "_slack_web_post", fake_post)

    rc_code = rc.main(["--body", "the answer is 42"])
    assert rc_code == 0
    assert len(captured) == 1
    p = captured[0]["payload"]
    # Acting agent's own token, the requester mentioned first, into the root.
    assert captured[0]["token"] == "xoxb-riley"
    assert p["text"].startswith("<@U0AAAAAA1> ")
    assert p["thread_ts"] == "1700000000.000100"
    assert p["metadata"]["event_type"] == "gc_delegation_result"
    assert p["metadata"]["event_payload"]["nonce"] == "gcs-result00000000000"
    assert p["metadata"]["event_payload"]["delegation_ts"] == "1700000000.000500"


def test_company_peer_result_posts_synthesis_as_written(
        monkeypatch: pytest.MonkeyPatch, tmp_path: pathlib.Path, adapter_handles) -> None:
    rc, _common = _import_modules()
    outbound = _import_outbound()
    _setup_company(outbound, tmp_path)
    key = _write_delegation(outbound, ts="1700000000.000500", nonce="gcs-synth000000000000")
    _write_turn(outbound, session="ollie-main", kind="peer_result", agent="ollie",
                ts="1700000000.000700", delegation_key=key)
    monkeypatch.setenv("GC_SESSION_NAME", "ollie-main")

    captured: list = []

    def fake_post(method, token, payload, *, api_base, timeout):
        captured.append({"token": token, "payload": payload})
        return 200, {}, {"ok": True, "ts": "1700000000.000900"}
    monkeypatch.setattr(outbound, "_slack_web_post", fake_post)

    body = "<@U12345678> says <b>42</b> & <!here> <@U0AAAAAA2> <@UUNKNOWN>"
    rc_code = rc.main(["--body", body])
    assert rc_code == 0
    p = captured[0]["payload"]
    assert captured[0]["token"] == "xoxb-ollie"
    assert p["thread_ts"] == "1700000000.000100"
    assert p["text"] == body
    # Synthesis is durable-intent-backed: it carries a reconcile-only metadata
    # nonce, which the router does not read.
    assert p["metadata"]["event_type"] == "gc_delegation_synthesis"
    assert p["metadata"]["event_payload"]["nonce"].startswith("gcs-")


def test_company_origin_ts_mismatch_is_hard_error(
        monkeypatch: pytest.MonkeyPatch, tmp_path: pathlib.Path) -> None:
    rc, _common = _import_modules()
    outbound = _import_outbound()
    _setup_company(outbound, tmp_path)
    key = _write_delegation(outbound, ts="1700000000.000500", nonce="gcs-result11111111111")
    _write_turn(outbound, session="riley-main", kind="peer_delegation", agent="riley",
                ts="1700000000.000500", delegation_key=key)
    monkeypatch.setenv("GC_SESSION_NAME", "riley-main")
    monkeypatch.setattr(outbound, "_slack_web_post",
                        lambda *a, **k: (200, {}, {"ok": True, "ts": "x"}))

    with pytest.raises(SystemExit) as exc:
        rc.main(["--body", "x", "--origin-ts", "1700000000.999999"])
    assert "origin-ts" in str(exc.value)


@pytest.mark.parametrize("channel", ["C0AAAAAAA", "C12345678"], ids=["bound", "unbound"])
def test_company_room_without_turn_missing_extmsg_group(monkeypatch, tmp_path, capsys, channel):
    rc, common = _import_modules()
    outbound = _import_outbound()
    _setup_company(outbound, tmp_path)
    monkeypatch.setenv("GC_SESSION_NAME", "ollie-main")
    monkeypatch.setenv("SLACK_WORKSPACE_ID", "T0AAAAAAA")
    monkeypatch.setattr(common, "session_is_mention_only_in", lambda *_: False)
    monkeypatch.setattr(common, "publish_via_adapter", lambda **kw: pytest.fail("adapter retry"))
    monkeypatch.setattr(outbound, "_slack_web_post", lambda *a, **kw: pytest.fail("no turn"))
    monkeypatch.setattr(common, "find_latest_inbound_for_session", lambda _sid: None)
    posts = []

    def missing_group(req, *, timeout):
        assert req.get_method() == "POST" and req.full_url.endswith("/extmsg/outbound")
        posts.append(json.loads(req.data)["conversation"]["conversation_id"])
        detail = io.BytesIO(b'{"code":"extmsg-group-not-found"}')
        raise urllib.error.HTTPError(req.full_url, 404, "Not Found", {}, detail)

    monkeypatch.setattr(common.urllib.request, "urlopen", missing_group)
    assert rc.main(["--conversation-id", channel, "--body", "reply"]) == 1
    assert posts == [channel]
    captured = capsys.readouterr()
    failure = json.loads(captured.out)
    assert failure["delivered"] is False
    assert "404" in failure["error"] and "extmsg-group-not-found" in failure["error"]
    if channel == "C0AAAAAAA":
        assert "reply-current --turn-ref <ref>" in failure["error"]
        assert "reply-current --turn-ref <ref>" in captured.err


def test_no_company_pointer_falls_through_to_legacy(
        monkeypatch: pytest.MonkeyPatch, tmp_path: pathlib.Path) -> None:
    """GC_SESSION_NAME set but no pointer → legacy gc /extmsg/outbound path."""
    rc, common = _import_modules()
    monkeypatch.setenv("GC_SESSION_NAME", "riley-main")
    captured: dict = {}

    def fake_request(method, url, body=None, *, csrf=True, timeout=30.0):
        captured["url"] = url
        return {"Receipt": {"Delivered": True}}
    monkeypatch.setattr(common, "_request", fake_request)
    monkeypatch.setattr(common, "find_latest_inbound_for_session", lambda _sid: None)
    monkeypatch.setattr(common, "look_up_binding", lambda _sid: None)

    rc_code = rc.main(["--session", "gc-test-session",
                       "--conversation-id", "D0123ROOM", "--body", "legacy"])
    assert rc_code == 0
    assert captured["url"].endswith("/extmsg/outbound")


def test_company_peer_input_posts_root_reply_as_written(
        monkeypatch: pytest.MonkeyPatch, tmp_path: pathlib.Path, adapter_handles) -> None:
    """P-A: a keyless peer_input wake replies into the thread root with the
    acting token — no delegation record involved, no mention added."""
    rc, _common = _import_modules()
    outbound = _import_outbound()
    _setup_company(outbound, tmp_path)
    # peer_input carries NO delegation_key (the keyless pointer must parse).
    _write_turn(outbound, session="riley-main", kind="peer_input", agent="riley",
                ts="1700000000.000500")
    monkeypatch.setenv("GC_SESSION_NAME", "riley-main")

    captured: list = []

    def fake_post(method, token, payload, *, api_base, timeout):
        captured.append({"token": token, "payload": payload})
        return 200, {}, {"ok": True, "ts": "1700000000.000800"}
    monkeypatch.setattr(outbound, "_slack_web_post", fake_post)

    rc_code = rc.main(["--body", "on it <b> & @here"])
    assert rc_code == 0
    assert len(captured) == 1
    p = captured[0]["payload"]
    assert captured[0]["token"] == "xoxb-riley"
    assert p["thread_ts"] == "1700000000.000100"
    assert p["text"] == "on it <b> & @here"
    assert "metadata" not in p  # ordinary reply carries no gc metadata


def test_keyless_peer_input_pointer_parses(
        monkeypatch: pytest.MonkeyPatch, tmp_path: pathlib.Path) -> None:
    """P-A: a peer_input pointer written without delegation_key parses (the Go
    keyless-pointer schema round-trips) rather than raising OutboundError."""
    outbound = _import_outbound()
    _setup_company(outbound, tmp_path)
    tdir = outbound.turns_dir()
    tdir.mkdir(parents=True, exist_ok=True)
    turn = {
        "schema_version": 1, "session": "riley-main", "receipt_id": "in-x",
        "team_id": "T0AAAAAAA", "channel_id": "C0AAAAAAA", "ts": "1700000000.000500",
        "room": "orchestrator-team", "kind": "peer_input",
        "thread_root_ts": "1700000000.000100", "agent": "riley",
        "delivered_at": "2026-07-17T12:00:00Z",
    }  # NOTE: no "delegation_key" key at all.
    (tdir / "riley-main.json").write_text(json.dumps(turn))
    parsed = outbound.read_current_turn("riley-main")
    assert parsed is not None and parsed["kind"] == "peer_input"


def _install_claimed_fixture(outbound, fixture_name: str) -> str:
    """Copy a golden claimed record into the delegations dir under its own key.

    The pruner evicts terminal records keyed on ``result_claimed_at`` (falling
    back to ``created_at``); the golden fixtures freeze both to their authoring
    date, which ages past the retention floor. Re-stamp both to now so the
    record survives the prune inside post_peer_synthesis and reaches the gate.
    """
    fixtures = pathlib.Path(__file__).resolve().parent / "fixtures" / "company"
    data = json.loads((fixtures / fixture_name).read_text())
    _fresh = outbound._rfc3339(outbound._now())
    data["created_at"] = _fresh
    if data.get("result_claimed_at"):
        data["result_claimed_at"] = _fresh
    key = outbound.delegation_filename(data["team_id"], data["channel_id"], data["ts"])
    ddir = outbound.delegations_dir()
    ddir.mkdir(parents=True, exist_ok=True)
    (ddir / key).write_text(json.dumps(data))
    return key


def test_company_synthesis_gate_refuses_then_allow_partial_passes(
        monkeypatch: pytest.MonkeyPatch, tmp_path: pathlib.Path,
        capsys: pytest.CaptureFixture) -> None:
    """D2: reply-current refuses a not-ready synthesis and forwards
    --allow-partial through to post_peer_synthesis (which records the flag)."""
    rc, _common = _import_modules()
    outbound = _import_outbound()
    _setup_company(outbound, tmp_path)
    monkeypatch.setattr(outbound, "_sleep", lambda *_a, **_k: None)
    key = _install_claimed_fixture(outbound, "claimed_delegation_not_ready.json")
    _write_turn(outbound, session="ollie-main", kind="peer_result", agent="ollie",
                ts="1700000000.000700", delegation_key=key)
    monkeypatch.setenv("GC_SESSION_NAME", "ollie-main")

    captured: list = []

    def fake_post(method, token, payload, *, api_base, timeout):
        captured.append(payload)
        return 200, {}, {"ok": True, "ts": "1700000000.000900"}
    monkeypatch.setattr(outbound, "_slack_web_post", fake_post)

    # Without --allow-partial the not-ready snapshot hard-errors (exit 1).
    with pytest.raises(SystemExit) as exc:
        rc.main(["--body", "too early"])
    assert "not ready" in str(exc.value)
    assert captured == []
    capsys.readouterr()  # drain

    # With --allow-partial it posts; the full report (which records
    # allow_partial) prints under --verbose — the default is the terse
    # receipt, same contract as the legacy path (gp-9e7 item 4, 4a).
    assert rc.main(["--body", "partial", "--allow-partial", "--verbose"]) == 0
    assert len(captured) == 1
    printed = json.loads(capsys.readouterr().out)
    assert printed["allow_partial"] is True


def test_company_turn_terse_receipt_default_verbose_full(
        monkeypatch: pytest.MonkeyPatch, tmp_path: pathlib.Path,
        capsys: pytest.CaptureFixture) -> None:
    """gp-9e7 item 4 fix round (4a): the company-turn path follows the
    same terse-default / --verbose-full receipt contract as the legacy
    path — the default stdout carries delivered + conversation_id (+
    message_id / thread_ts), and --verbose restores the full company
    report."""
    rc, _common = _import_modules()
    outbound = _import_outbound()
    _setup_company(outbound, tmp_path)
    _write_turn(outbound, session="ollie-main", kind="ambient", agent="ollie",
                ts="1700000000.000500")
    monkeypatch.setenv("GC_SESSION_NAME", "ollie-main")
    monkeypatch.setattr(outbound, "_slack_web_post",
                        lambda *a, **k: (200, {}, {"ok": True, "ts": "1700000000.000800"}))

    assert rc.main(["--body", "answering the room"]) == 0
    printed = json.loads(capsys.readouterr().out)
    assert printed == {
        "delivered": True,
        "conversation_id": "C0AAAAAAA",
        "message_id": "1700000000.000800",
        "thread_ts": "1700000000.000100",
    }

    assert rc.main(["--body", "answering the room", "--verbose"]) == 0
    full = json.loads(capsys.readouterr().out)
    assert full["status"] == "posted"
    assert full["kind"] == "ambient"
    assert full["posted_ts"] == "1700000000.000800"
    assert "delivered" not in full  # the verbose print is the raw report


def test_company_parked_report_is_delivered_false_exit_1(
        monkeypatch: pytest.MonkeyPatch, tmp_path: pathlib.Path,
        capsys: pytest.CaptureFixture) -> None:
    """A parked company post (transient failure held by a durable
    intent) is not a confirmed delivery: the terse receipt must say
    delivered=false / failure_kind=parked with the recovery note as
    error, and the command exits 1 — the same delivered=false contract
    as the legacy path."""
    rc, _common = _import_modules()
    outbound = _import_outbound()
    _setup_company(outbound, tmp_path)
    key = _write_delegation(outbound, ts="1700000000.000500", nonce="gcs-parked00000000000")
    _write_turn(outbound, session="riley-main", kind="peer_delegation", agent="riley",
                ts="1700000000.000500", delegation_key=key)
    monkeypatch.setenv("GC_SESSION_NAME", "riley-main")
    monkeypatch.setattr(outbound, "_sleep", lambda *_a, **_k: None)

    def transient_post(method, token, payload, *, api_base, timeout):
        return 500, {}, {"ok": False, "error": "internal_error"}
    monkeypatch.setattr(outbound, "_slack_web_post", transient_post)

    assert rc.main(["--body", "the answer is 42"]) == 1
    out = capsys.readouterr()
    printed = json.loads(out.out)
    assert printed["delivered"] is False
    assert printed["failure_kind"] == "parked"
    assert printed["conversation_id"] == "C0AAAAAAA"
    assert "recovery is automatic" in printed["error"]
    assert "delivered=false" in out.err


@pytest.mark.parametrize("kind", ["ambient", "thread_ambient", "targeted"])
def test_company_ambient_targeted_posts_root_reply(
        monkeypatch: pytest.MonkeyPatch, tmp_path: pathlib.Path, kind: str) -> None:
    """Human-authored room turns answer into the room thread root with the
    acting token, instead of falling through to legacy resolution."""
    rc, common = _import_modules()
    outbound = _import_outbound()
    _setup_company(outbound, tmp_path)
    _write_turn(outbound, session="ollie-main", kind=kind, agent="ollie",
                ts="1700000000.000500")
    monkeypatch.setenv("GC_SESSION_NAME", "ollie-main")

    captured: list = []

    def fake_post(method, token, payload, *, api_base, timeout):
        captured.append({"token": token, "payload": payload})
        return 200, {}, {"ok": True, "ts": "1700000000.000800"}
    monkeypatch.setattr(outbound, "_slack_web_post", fake_post)

    # Legacy path must NOT be reached (it would POST via common._request).
    # Read-only GETs are allowed: the mention-only delivery-log lookup
    # (and its gc identity-candidate query) runs BEFORE the company
    # dispatch (jg-vobf70 r4) and finds nothing here.
    def boom_request(method, url, *_a, **_k):
        if method == "GET":
            return {}
        raise AssertionError("legacy resolution must not run for a company turn")
    monkeypatch.setattr(common, "_request", boom_request)

    rc_code = rc.main(["--body", "answering the room"])
    assert rc_code == 0
    assert len(captured) == 1
    p = captured[0]["payload"]
    assert captured[0]["token"] == "xoxb-ollie"
    assert p["thread_ts"] == "1700000000.000100"
    assert "<@" not in p["text"]
    assert "metadata" not in p


def test_company_turn_ref_keeps_concurrent_room_reply_in_origin_thread(
        monkeypatch: pytest.MonkeyPatch, tmp_path: pathlib.Path) -> None:
    """A later #it wake must not redirect a reply to an earlier alerts turn.

    Both rooms deliberately bind the same agent session, reproducing the
    production failure mode where the mutable room pointer is overwritten
    while the first turn is still running.  The immutable turn reference from
    the first reminder must continue to select its exact channel and thread.
    """
    rc, _common = _import_modules()
    outbound = _import_outbound()
    _setup_company(outbound, tmp_path)

    slackdir = tmp_path / ".gc" / "slack"
    directory = json.loads(json.dumps(_DIRECTORY))
    directory["rooms"] = [
        {
            "name": "pd-alerts-internal", "team_id": "T0AAAAAAA",
            "channel_id": "C0ALERTS00", "members": ["riley"],
            "ambient_wake": ["riley"], "mention_wake": ["riley"],
        },
        {
            "name": "it", "team_id": "T0AAAAAAA",
            "channel_id": "C0ITROOM000", "members": ["riley"],
            "ambient_wake": ["riley"], "mention_wake": ["riley"],
        },
    ]
    bindings = {
        "schema_version": 1,
        "bindings": [
            {"room": "pd-alerts-internal", "agent": "riley", "session": "riley-main"},
            {"room": "it", "agent": "riley", "session": "riley-main"},
        ],
    }
    (slackdir / "company_directory.json").write_text(json.dumps(directory))
    (slackdir / "company_bindings.json").write_text(json.dumps(bindings))

    alerts_ref = "gct-aaaaaaaaaaaaaaaaaaaa"
    alerts_turn = _write_turn(
        outbound, session="riley-main", kind="targeted", agent="riley",
        ts="1700000000.000500")
    alerts_turn.update({
        "turn_ref": alerts_ref,
        "receipt_id": "in-alerts",
        "channel_id": "C0ALERTS00",
        "room": "pd-alerts-internal",
        "thread_root_ts": "1700000000.000100",
    })
    ref_dir = outbound.turns_dir() / "by-ref"
    ref_dir.mkdir(parents=True, exist_ok=True)
    (ref_dir / f"{alerts_ref}.json").write_text(json.dumps(alerts_turn))

    # A newer #it delivery overwrites the legacy mutable pointer before Riley
    # finishes composing the alerts response.
    _write_turn(
        outbound, session="riley-main", kind="targeted", agent="riley",
        ts="1700000001.000500", turn_ref="gct-bbbbbbbbbbbbbbbbbbbb",
        receipt_id="in-it", channel_id="C0ITROOM000", room="it",
        thread_root_ts="1700000001.000100",
        delivered_at="2026-07-17T12:00:01Z")
    monkeypatch.setenv("GC_SESSION_NAME", "riley-main")

    captured: list = []

    def fake_post(method, token, payload, *, api_base, timeout):
        captured.append({"token": token, "payload": payload})
        return 200, {}, {"ok": True, "ts": "1700000002.000800"}
    monkeypatch.setattr(outbound, "_slack_web_post", fake_post)

    assert rc.main([
        "--turn-ref", alerts_ref, "--body", "the alert is resolved",
    ]) == 0
    assert len(captured) == 1
    assert captured[0]["token"] == "xoxb-riley"
    assert captured[0]["payload"]["channel"] == "C0ALERTS00"
    assert captured[0]["payload"]["thread_ts"] == "1700000000.000100"


def test_company_post_rollout_pointer_without_turn_ref_fails_closed(
        monkeypatch: pytest.MonkeyPatch, tmp_path: pathlib.Path) -> None:
    rc, _common = _import_modules()
    outbound = _import_outbound()
    _setup_company(outbound, tmp_path)
    turn_ref = "gct-cccccccccccccccccccc"
    _write_turn(
        outbound, session="riley-main", kind="targeted", agent="riley",
        ts="1700000000.000500", turn_ref=turn_ref)
    monkeypatch.setenv("GC_SESSION_NAME", "riley-main")
    captured: list = []
    monkeypatch.setattr(
        outbound, "_slack_web_post",
        lambda *args, **kwargs: captured.append((args, kwargs)))

    with pytest.raises(SystemExit) as exc:
        rc.main(["--body", "must not guess"])
    assert "--turn-ref" in str(exc.value)
    assert captured == []


def test_company_turn_ref_rejects_cross_session_and_tampered_route(
        monkeypatch: pytest.MonkeyPatch, tmp_path: pathlib.Path) -> None:
    rc, _common = _import_modules()
    outbound = _import_outbound()
    _setup_company(outbound, tmp_path)
    turn_ref = "gct-dddddddddddddddddddd"
    turn = _write_turn(
        outbound, session="riley-main", kind="targeted", agent="riley",
        ts="1700000000.000500", turn_ref=turn_ref)
    ref_dir = outbound.turns_dir() / "by-ref"
    ref_dir.mkdir(parents=True, exist_ok=True)
    (ref_dir / f"{turn_ref}.json").write_text(json.dumps(turn))
    captured: list = []
    monkeypatch.setattr(
        outbound, "_slack_web_post",
        lambda *args, **kwargs: captured.append((args, kwargs)))

    monkeypatch.setenv("GC_SESSION_NAME", "ollie-main")
    with pytest.raises(SystemExit) as exc:
        rc.main(["--turn-ref", turn_ref, "--body", "cross-session"])
    assert "spoof guard" in str(exc.value)

    monkeypatch.setenv("GC_SESSION_NAME", "riley-main")
    turn["channel_id"] = "C0TAMPERED0"
    (ref_dir / f"{turn_ref}.json").write_text(json.dumps(turn))
    with pytest.raises(SystemExit) as exc:
        rc.main(["--turn-ref", turn_ref, "--body", "tampered"])
    assert "directory route" in str(exc.value)
    assert captured == []


def test_company_turn_ref_requires_bound_session_env(
        monkeypatch: pytest.MonkeyPatch) -> None:
    rc, _common = _import_modules()
    monkeypatch.delenv("GC_SESSION_NAME", raising=False)
    with pytest.raises(SystemExit) as exc:
        rc.main([
            "--turn-ref", "gct-eeeeeeeeeeeeeeeeeeee", "--body", "x",
        ])
    assert "GC_SESSION_NAME" in str(exc.value)


# --------------------------------------------------------------------------
# Per-agent DM reply path (Phase 4) — reply-current diverts to the DM pointer.
# --------------------------------------------------------------------------

def _write_dm_bindings(outbound, *, session: str = "ollie-main", agent: str = "ollie") -> None:
    slackdir = pathlib.Path(_os.environ["GC_CITY_PATH"]) / ".gc" / "slack"
    slackdir.mkdir(parents=True, exist_ok=True)
    (slackdir / "dm_bindings.json").write_text(json.dumps({
        "schema_version": 1, "dm_bindings": [{"agent": agent, "session": session}]}))


def _write_dm_turn(outbound, *, session: str, agent: str = "ollie",
                   ts: str = "1700000000.000900",
                   delivered_at: str = "2026-07-18T12:00:05Z") -> None:
    tdir = outbound.turns_dir()
    tdir.mkdir(parents=True, exist_ok=True)
    turn = {
        "schema_version": 1, "session": session, "receipt_id": "in-dm",
        "team_id": "T0AAAAAAA", "channel_id": "D0HUMANOLLIE", "ts": ts,
        "room": "", "kind": "dm", "thread_root_ts": ts, "agent": agent,
        "owner_app_id": "A0AAAAAA1", "delivered_at": delivered_at,
    }
    dm_dir = tdir / "dm"
    dm_dir.mkdir(parents=True, exist_ok=True)
    (dm_dir / f"{session}.json").write_text(json.dumps(turn))


def test_company_dm_pointer_posts_dm_reply(
        monkeypatch: pytest.MonkeyPatch, tmp_path: pathlib.Path) -> None:
    rc, _common = _import_modules()
    outbound = _import_outbound()
    _setup_company(outbound, tmp_path)
    _write_dm_bindings(outbound, session="ollie-main")
    _write_dm_turn(outbound, session="ollie-main")
    monkeypatch.setenv("GC_SESSION_NAME", "ollie-main")

    captured: list = []

    def fake_post(method, token, payload, *, api_base, timeout):
        captured.append({"token": token, "payload": payload})
        return 200, {}, {"ok": True, "ts": "1700000000.001000"}
    monkeypatch.setattr(outbound, "_slack_web_post", fake_post)

    rc_code = rc.main(["--body", "hello human"])
    assert rc_code == 0
    assert len(captured) == 1
    p = captured[0]["payload"]
    assert captured[0]["token"] == "xoxb-ollie"  # owner agent token
    assert p["channel"] == "D0HUMANOLLIE"
    assert p["text"] == "hello human"
    assert "<@" not in p["text"]
    assert p["metadata"]["event_type"] == "gc_dm_reply"


def test_company_kind_override_selects_room_over_newer_dm(
        monkeypatch: pytest.MonkeyPatch, tmp_path: pathlib.Path) -> None:
    rc, _common = _import_modules()
    outbound = _import_outbound()
    _setup_company(outbound, tmp_path)
    _write_dm_bindings(outbound, session="ollie-main")
    # Room pointer (older) + DM pointer (newer). Newest would pick DM.
    _write_turn(outbound, session="ollie-main", kind="targeted", agent="ollie",
                ts="1700000000.000500")
    _write_dm_turn(outbound, session="ollie-main", delivered_at="2026-07-18T13:00:00Z")
    monkeypatch.setenv("GC_SESSION_NAME", "ollie-main")

    captured: list = []

    def fake_post(method, token, payload, *, api_base, timeout):
        captured.append({"token": token, "payload": payload})
        return 200, {}, {"ok": True, "ts": "1700000000.001000"}
    monkeypatch.setattr(outbound, "_slack_web_post", fake_post)

    # --kind room forces the room pointer despite the newer DM.
    assert rc.main(["--body", "to the room", "--kind", "room"]) == 0
    p = captured[0]["payload"]
    assert p["channel"] == "C0AAAAAAA"  # room channel, not the DM channel
    assert "metadata" not in p  # ambient/targeted room reply carries no metadata


def test_company_newest_dm_wins_without_override(
        monkeypatch: pytest.MonkeyPatch, tmp_path: pathlib.Path) -> None:
    rc, _common = _import_modules()
    outbound = _import_outbound()
    _setup_company(outbound, tmp_path)
    _write_dm_bindings(outbound, session="ollie-main")
    _write_turn(outbound, session="ollie-main", kind="targeted", agent="ollie",
                ts="1700000000.000500")  # delivered 2026-07-17T12:00:00Z
    _write_dm_turn(outbound, session="ollie-main", delivered_at="2026-07-18T13:00:00Z")
    monkeypatch.setenv("GC_SESSION_NAME", "ollie-main")

    captured: list = []

    def fake_post(method, token, payload, *, api_base, timeout):
        captured.append({"token": token, "payload": payload})
        return 200, {}, {"ok": True, "ts": "1700000000.001000"}
    monkeypatch.setattr(outbound, "_slack_web_post", fake_post)

    assert rc.main(["--body", "auto"]) == 0
    assert captured[0]["payload"]["channel"] == "D0HUMANOLLIE"  # DM wins (newer)


def test_kind_room_does_not_hijack_non_company_session(
        monkeypatch: pytest.MonkeyPatch, tmp_path: pathlib.Path) -> None:
    """A non-company session passing --kind room must reach the legacy path,
    not error on a missing company room pointer (regression guard)."""
    rc, common = _import_modules()
    monkeypatch.setenv("GC_SESSION_NAME", "not-a-company-session")
    monkeypatch.setenv("SLACK_WORKSPACE_ID", "T0TESTWS")

    seen = {}

    def fake_publish(**kwargs):
        seen.update(kwargs)
        return {"delivered": True}
    monkeypatch.setattr(common, "publish_via_gc_outbound", fake_publish)
    monkeypatch.setattr(common, "current_session_id", lambda: "sess-id")

    rc_code = rc.main(["--conversation-id", "C0LEGACY", "--kind", "room", "--body", "hi"])
    assert rc_code == 0
    assert seen["kind"] == "room"  # honored as the legacy conversation kind


# --------------------------------------------------------------------------
# Accidental-mrkdwn guard (gp-o42) — tilde pairs must not strike through.
# --------------------------------------------------------------------------

_RUNWAY_LINE = "• Total out: ~$58.5k → *~$16.5k left on Sep 30* from a $75k start."


def test_body_tildes_are_guarded_by_default(monkeypatch: pytest.MonkeyPatch) -> None:
    rc, common = _import_modules()
    import slack_mrkdwn
    captured: dict[str, Any] = {}

    def fake_request(method, url, body=None, *, csrf=True, timeout=30.0):
        captured["body"] = body
        return {"Receipt": {"Delivered": True, "MessageID": "1700000.000100"}}

    monkeypatch.setattr(common, "_request", fake_request)
    monkeypatch.setattr(common, "find_latest_inbound_for_session", lambda _sid: None)
    monkeypatch.setattr(common, "find_latest_inbound_thread_for_session",
                        lambda _sid: None, raising=False)
    monkeypatch.setattr(common, "look_up_binding", lambda _sid: None)

    exit_code = rc.main([
        "--session", "gc-test-session",
        "--conversation-id", "C0BEZ3CQK5X",
        "--body", _RUNWAY_LINE,
    ])
    assert exit_code == 0
    text = captured["body"]["text"]
    assert "~" not in text  # no pairable ASCII tildes reach Slack
    assert text == _RUNWAY_LINE.replace("~", slack_mrkdwn.TILDE_SUBSTITUTE)


def test_raw_flag_skips_the_mrkdwn_guard(monkeypatch: pytest.MonkeyPatch) -> None:
    rc, common = _import_modules()
    captured: dict[str, Any] = {}

    def fake_request(method, url, body=None, *, csrf=True, timeout=30.0):
        captured["body"] = body
        return {"Receipt": {"Delivered": True, "MessageID": "1700000.000100"}}

    monkeypatch.setattr(common, "_request", fake_request)
    monkeypatch.setattr(common, "find_latest_inbound_for_session", lambda _sid: None)
    monkeypatch.setattr(common, "find_latest_inbound_thread_for_session",
                        lambda _sid: None, raising=False)
    monkeypatch.setattr(common, "look_up_binding", lambda _sid: None)

    exit_code = rc.main([
        "--session", "gc-test-session",
        "--conversation-id", "C0BEZ3CQK5X",
        "--body", _RUNWAY_LINE,
        "--raw",
    ])
    assert exit_code == 0
    assert captured["body"]["text"] == _RUNWAY_LINE


def test_company_path_guards_tildes_too(
        monkeypatch: pytest.MonkeyPatch, tmp_path: pathlib.Path) -> None:
    # Acceptance case: the mayor's reply-current diverts into the company
    # path; the exact runway body must land with zero pairable tildes and
    # intentional *bold* intact — no caller changes.
    rc, _common = _import_modules()
    import slack_mrkdwn
    outbound = _import_outbound()
    _setup_company(outbound, tmp_path)
    _write_turn(outbound, session="ollie-main", kind="ambient", agent="ollie",
                ts="1700000000.000300")
    monkeypatch.setenv("GC_SESSION_NAME", "ollie-main")

    captured: list = []

    def fake_post(method, token, payload, *, api_base, timeout):
        captured.append({"token": token, "payload": payload})
        return 200, {}, {"ok": True, "ts": "1700000000.000900"}
    monkeypatch.setattr(outbound, "_slack_web_post", fake_post)

    rc_code = rc.main(["--body", _RUNWAY_LINE])
    assert rc_code == 0
    text = captured[0]["payload"]["text"]
    assert "~" not in text
    assert "*" in text  # bold delimiters untouched
    assert slack_mrkdwn.TILDE_SUBSTITUTE in text


def test_company_path_raw_flag_passes_tildes(
        monkeypatch: pytest.MonkeyPatch, tmp_path: pathlib.Path) -> None:
    rc, _common = _import_modules()
    outbound = _import_outbound()
    _setup_company(outbound, tmp_path)
    _write_turn(outbound, session="ollie-main", kind="ambient", agent="ollie",
                ts="1700000000.000300")
    monkeypatch.setenv("GC_SESSION_NAME", "ollie-main")

    captured: list = []

    def fake_post(method, token, payload, *, api_base, timeout):
        captured.append({"token": token, "payload": payload})
        return 200, {}, {"ok": True, "ts": "1700000000.000900"}
    monkeypatch.setattr(outbound, "_slack_web_post", fake_post)

    rc_code = rc.main(["--body", _RUNWAY_LINE, "--raw"])
    assert rc_code == 0
    assert captured[0]["payload"]["text"] == _RUNWAY_LINE


# --------------------------------------------------------------------------
# --turn-ts exact anchoring (gp-6j3): anchor the reply to the inbound the
# session is answering, never to whatever inbound arrived last. Fleet repro
# (8/20, two cities in one hour): a threaded ask answered TOP-LEVEL twice
# because a newer top-level inbound had displaced the scan anchor, and a
# ship announcement landed in a foreign thread because the latest inbound
# happened to be threaded.
# --------------------------------------------------------------------------


def _forbid_latest_scan(monkeypatch: pytest.MonkeyPatch, common) -> None:
    def _fail(_sid):
        raise AssertionError("--turn-ts must not scan for the latest inbound")
    monkeypatch.setattr(common, "find_latest_inbound_thread_for_session", _fail)


def test_turn_ts_threaded_inbound_anchors_at_its_root(
        monkeypatch: pytest.MonkeyPatch) -> None:
    rc, common = _import_modules()
    captured: dict[str, Any] = {}

    def fake_request(method: str, url: str, body: dict[str, Any] | None = None,
                     *, csrf: bool = True, timeout: float = 30.0) -> dict[str, Any]:
        captured["body"] = body
        return {"Receipt": {"Delivered": True}}

    monkeypatch.setattr(common, "_request", fake_request)
    _forbid_latest_scan(monkeypatch, common)
    calls: dict[str, Any] = {}

    def fake_by_ts(conv, ts):
        calls["conv"] = conv
        calls["ts"] = ts
        return "1700000.000100", conv

    monkeypatch.setattr(common, "find_inbound_thread_by_ts", fake_by_ts)
    code = rc.main([
        "--session", "gc-test-session",
        "--conversation-id", "C0AAAA",
        "--turn-ts", "1700000.000200",
        "--body", "recap",
    ])
    assert code == 0
    assert calls["ts"] == "1700000.000200"
    assert calls["conv"]["conversation_id"] == "C0AAAA"
    assert captured["body"]["reply_to_message_id"] == "1700000.000100"


def test_turn_ts_unthreaded_inbound_posts_channel_level(
        monkeypatch: pytest.MonkeyPatch) -> None:
    """Top-level triggering inbound → channel-level post, even when a newer
    THREADED inbound exists (the scan that would have borrowed its thread
    must not run at all)."""
    rc, common = _import_modules()
    captured: dict[str, Any] = {}

    def fake_request(method: str, url: str, body: dict[str, Any] | None = None,
                     *, csrf: bool = True, timeout: float = 30.0) -> dict[str, Any]:
        captured["body"] = body
        return {"Receipt": {"Delivered": True}}

    monkeypatch.setattr(common, "_request", fake_request)
    _forbid_latest_scan(monkeypatch, common)
    monkeypatch.setattr(common, "find_inbound_thread_by_ts",
                        lambda conv, ts: ("", conv))
    code = rc.main([
        "--session", "gc-test-session",
        "--conversation-id", "C0AAAA",
        "--turn-ts", "1700000.000200",
        "--body", "shipped CN-CRM",
    ])
    assert code == 0
    assert "reply_to_message_id" not in captured["body"]


def test_turn_ts_lookup_miss_fails_fast(monkeypatch: pytest.MonkeyPatch) -> None:
    """A ts with no transcript entry (older coalesced-batch member) must be
    a hard error with explicit-anchor guidance, not a silent top-level post."""
    rc, common = _import_modules()
    published: list[Any] = []

    def fake_request(*args: Any, **kwargs: Any) -> dict[str, Any]:
        # Only POSTs publish. The transcript miss also consults the
        # adapter's mention-only delivery log (a GET, jg-vobf70) before
        # failing; that read must not count as a publish.
        if args and args[0] == "POST":
            published.append(args)
        return {"Receipt": {"Delivered": True}}

    monkeypatch.setattr(common, "_request", fake_request)
    _forbid_latest_scan(monkeypatch, common)
    monkeypatch.setattr(common, "find_inbound_thread_by_ts", lambda conv, ts: None)
    with pytest.raises(SystemExit) as exc:
        rc.main([
            "--session", "gc-test-session",
            "--conversation-id", "C0AAAA",
            "--turn-ts", "1700000.000300",
            "--body", "x",
        ])
    msg = str(exc.value)
    assert "--reply-to" in msg and "--no-thread" in msg
    assert not published, "nothing may publish on an unresolvable anchor"


def test_explicit_reply_to_wins_over_turn_ts(monkeypatch: pytest.MonkeyPatch) -> None:
    rc, common = _import_modules()
    captured: dict[str, Any] = {}

    def fake_request(method: str, url: str, body: dict[str, Any] | None = None,
                     *, csrf: bool = True, timeout: float = 30.0) -> dict[str, Any]:
        captured["body"] = body
        return {"Receipt": {"Delivered": True}}

    monkeypatch.setattr(common, "_request", fake_request)
    _forbid_latest_scan(monkeypatch, common)

    def _no_lookup(conv, ts):
        raise AssertionError("--reply-to must skip the --turn-ts lookup")
    monkeypatch.setattr(common, "find_inbound_thread_by_ts", _no_lookup)
    code = rc.main([
        "--session", "gc-test-session",
        "--conversation-id", "C0AAAA",
        "--turn-ts", "1700000.000200",
        "--reply-to", "1700000.000900",
        "--body", "x",
    ])
    assert code == 0
    assert captured["body"]["reply_to_message_id"] == "1700000.000900"


def test_no_thread_with_turn_ts_posts_channel_level(
        monkeypatch: pytest.MonkeyPatch) -> None:
    rc, common = _import_modules()
    captured: dict[str, Any] = {}

    def fake_request(method: str, url: str, body: dict[str, Any] | None = None,
                     *, csrf: bool = True, timeout: float = 30.0) -> dict[str, Any]:
        captured["body"] = body
        return {"Receipt": {"Delivered": True}}

    monkeypatch.setattr(common, "_request", fake_request)
    _forbid_latest_scan(monkeypatch, common)

    def _no_lookup(conv, ts):
        raise AssertionError("--no-thread must skip the --turn-ts lookup")
    monkeypatch.setattr(common, "find_inbound_thread_by_ts", _no_lookup)
    code = rc.main([
        "--session", "gc-test-session",
        "--conversation-id", "C0AAAA",
        "--turn-ts", "1700000.000200",
        "--no-thread",
        "--body", "x",
    ])
    assert code == 0
    assert "reply_to_message_id" not in captured["body"]


def test_thread_current_with_turn_ts_threads_under_turn_inbound(
        monkeypatch: pytest.MonkeyPatch) -> None:
    """--thread-current + --turn-ts anchors under the TURN inbound: its
    thread root when threaded, the message itself when top-level."""
    rc, common = _import_modules()
    captured: dict[str, Any] = {}

    def fake_request(method: str, url: str, body: dict[str, Any] | None = None,
                     *, csrf: bool = True, timeout: float = 30.0) -> dict[str, Any]:
        captured["body"] = body
        return {"Receipt": {"Delivered": True}}

    monkeypatch.setattr(common, "_request", fake_request)
    _forbid_latest_scan(monkeypatch, common)

    monkeypatch.setattr(common, "find_inbound_thread_by_ts",
                        lambda conv, ts: ("", conv))
    code = rc.main([
        "--session", "gc-test-session",
        "--conversation-id", "C0AAAA",
        "--turn-ts", "1700000.000200",
        "--thread-current",
        "--body", "x",
    ])
    assert code == 0
    assert captured["body"]["reply_to_message_id"] == "1700000.000200"

    monkeypatch.setattr(common, "find_inbound_thread_by_ts",
                        lambda conv, ts: ("1700000.000100", conv))
    code = rc.main([
        "--session", "gc-test-session",
        "--conversation-id", "C0AAAA",
        "--turn-ts", "1700000.000200",
        "--thread-current",
        "--body", "x",
    ])
    assert code == 0
    assert captured["body"]["reply_to_message_id"] == "1700000.000100"


def test_turn_ts_refused_on_live_company_turn(
        monkeypatch: pytest.MonkeyPatch, tmp_path: pathlib.Path) -> None:
    """A live company turn diverts reply-current to the company room, so a
    channel-binding --turn-ts anchor would be silently ignored — refuse it
    and point at --turn-ref instead."""
    rc, _common = _import_modules()
    outbound = _import_outbound()
    _setup_company(outbound, tmp_path)
    _write_turn(outbound, session="ollie-main", kind="ambient", agent="ollie",
                ts="1700000000.000500")
    monkeypatch.setenv("GC_SESSION_NAME", "ollie-main")
    with pytest.raises(SystemExit) as exc:
        rc.main(["--body", "x", "--turn-ts", "1700000000.000500"])
    assert "--turn-ref" in str(exc.value)


def test_find_inbound_thread_by_ts_matches_exact_entry(
        monkeypatch: pytest.MonkeyPatch) -> None:
    _rc, common = _import_modules()
    items = [
        {"Kind": "inbound", "ProviderMessageID": "3.0", "ReplyToMessageID": "9.9",
         "Conversation": {"ConversationID": "C1", "Kind": "room"}},
        # Synthetic reactions are not postable messages; the peer inbound is.
        {"Kind": "inbound", "ProviderMessageID": "2.0", "ReplyToMessageID": "7.7",
         "Actor": {"is_bot": True, "display_name": "reaction: fixture"},
         "Conversation": {"ConversationID": "C1", "Kind": "room"}},
        {"Kind": "inbound", "ProviderMessageID": "2.0", "ReplyToMessageID": "8.8",
         "Actor": {"is_bot": True},
         "Conversation": {"ConversationID": "C1", "Kind": "room"}},
        {"Kind": "inbound", "ProviderMessageID": "2.0", "ReplyToMessageID": "1.5",
         "Actor": {"is_bot": False},
         "Conversation": {"ConversationID": "C1", "Kind": "room"}},
    ]
    monkeypatch.setattr(common, "gc_get", lambda path: {"items": items})
    conv = {"conversation_id": "C1", "provider": "slack", "kind": "room"}

    match = common.find_inbound_thread_by_ts(conv, "2.0")
    assert match is not None
    thread_root, got_conv = match
    assert thread_root == "8.8"
    assert got_conv["conversation_id"] == "C1"

    assert common.find_inbound_thread_by_ts(conv, "3.0") == (
        "9.9", {"scope_id": "test-city", "provider": "slack",
                "account_id": "T0TESTWS", "conversation_id": "C1",
                "kind": "room"})
    assert common.find_inbound_thread_by_ts(conv, "7.7") is None


# --- gp-ios (pc_7fe644e666a6): send-pipeline failures leave a JSON envelope ---
#
# A publish failure used to surface as a bare SystemExit message on
# stderr with an EMPTY stdout — "non-JSON (empty/error)" to the calling
# agent, indistinguishable from a crashed script. The pipeline failure
# paths (session resolution, publish) now always leave a machine-readable
# delivered=false envelope on stdout while keeping exit code 1.

def test_publish_failure_emits_json_envelope(
    monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture[str]
) -> None:
    rc, common = _import_modules()

    def failing_request(method: str, url: str, body: dict[str, Any] | None = None,
                        *, csrf: bool = True, timeout: float = 30.0) -> dict[str, Any]:
        raise common.GCAPIError(f"POST {url} -> 422: invalid conversation")

    monkeypatch.setattr(common, "_request", failing_request)
    monkeypatch.setattr(common, "find_latest_inbound_for_session", lambda _sid: None)
    monkeypatch.setattr(common, "look_up_binding", lambda _sid: None)

    exit_code = rc.main([
        "--session", "gc-test-session",
        "--conversation-id", "C0TESTCHAN",
        "--body", "hello",
    ])
    assert exit_code == 1
    out = capsys.readouterr()
    envelope = json.loads(out.out)  # stdout must parse as JSON, never be empty
    assert envelope["delivered"] is False
    assert envelope["stage"] == "publish"
    assert "invalid conversation" in envelope["error"]
    assert envelope["conversation_id"] == "C0TESTCHAN"
    assert envelope["session_id"] == "gc-test-session"
    assert envelope["via"] == "gc"
    assert "publish failed" in out.err


def test_session_resolution_failure_emits_json_envelope(
    monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture[str]
) -> None:
    rc, common = _import_modules()

    def raise_gcapi() -> str:
        raise common.GCAPIError("could not resolve session id for name 'x'")

    monkeypatch.setattr(common, "current_session_id", raise_gcapi)

    exit_code = rc.main([
        "--conversation-id", "C0TESTCHAN",
        "--body", "hello",
    ])
    assert exit_code == 1
    out = capsys.readouterr()
    envelope = json.loads(out.out)
    assert envelope["delivered"] is False
    assert envelope["stage"] == "session-resolution"
    assert envelope["conversation_id"] == "C0TESTCHAN"


def test_usage_errors_still_raise_system_exit(monkeypatch: pytest.MonkeyPatch) -> None:
    rc, _common = _import_modules()
    # Caller errors are not pipeline failures: the message IS the product.
    with pytest.raises(SystemExit, match="either --body or --body-file"):
        rc.main(["--session", "s", "--conversation-id", "C1"])


# --- gp-ios: the mrkdwn guard fails OPEN — a guard fault never blocks a send --

def test_guard_crash_fails_open_to_unguarded_body(
    monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture[str]
) -> None:
    rc, common = _import_modules()
    captured: dict[str, Any] = {}

    def fake_request(method: str, url: str, body: dict[str, Any] | None = None,
                     *, csrf: bool = True, timeout: float = 30.0) -> dict[str, Any]:
        captured["body"] = body
        return {"Receipt": {"Delivered": True, "MessageID": "1700000.000200"}}

    monkeypatch.setattr(common, "_request", fake_request)
    monkeypatch.setattr(common, "find_latest_inbound_for_session", lambda _sid: None)
    monkeypatch.setattr(common, "look_up_binding", lambda _sid: None)

    def exploding_guard(_text: str) -> str:
        raise RuntimeError("synthetic guard fault")

    monkeypatch.setattr(rc.slack_mrkdwn, "escape_accidental_mrkdwn", exploding_guard)

    exit_code = rc.main([
        "--session", "gc-test-session",
        "--conversation-id", "C0TESTCHAN",
        "--body", "approx ~$5k and ~$6k",
    ])
    assert exit_code == 0
    # The body went out UNGUARDED (raw tildes intact) rather than not at all.
    assert captured["body"]["text"] == "approx ~$5k and ~$6k"
    err = capsys.readouterr().err
    assert "accidental-mrkdwn guard failed" in err


# --------------------------------------------------------------------------
# No inbound to answer (gp-c1kg6): the saved binding names the room only when
# it is the session's one room.
# --------------------------------------------------------------------------


def _reply_without_inbound(
        monkeypatch: pytest.MonkeyPatch, bindings: dict[str, list[tuple[str, str]]],
) -> tuple[Any, list[dict[str, Any]]]:
    """gc with no inbound event; ``bindings`` maps an identity to (room, status)."""
    rc, common = _import_modules()
    posts: list[dict[str, Any]] = []

    def fake_request(method: str, url: str, body: dict[str, Any] | None = None,
                     *, csrf: bool = True, timeout: float = 30.0) -> dict[str, Any]:
        if method == "POST":
            posts.append(body or {})
            return {"Receipt": {"Delivered": True, "MessageID": "9.000"}}
        parsed = urllib.parse.urlsplit(url)
        if parsed.path.endswith("/sessions"):
            return {"items": [{"id": "gc-test-session", "alias": "test-agent"}]}
        if parsed.path.endswith("/extmsg/bindings"):
            identity = urllib.parse.parse_qs(parsed.query)["session_id"][0]
            return {"items": [
                {"Status": status, "Conversation": {
                    "scope_id": "test-city", "provider": "slack", "account_id": "T0TESTWS",
                    "conversation_id": room, "kind": "room"}}
                for room, status in bindings.get(identity, [])]}
        return {"items": []}

    monkeypatch.setattr(common, "_request", fake_request)
    return rc, posts


@pytest.mark.parametrize("bindings", [
    {"gc-test-session": [("C0ROOM1", "active"), ("C0ROOM2", "active")]},
    {"gc-test-session": [("C0ROOM1", "active")], "test-agent": [("C0ROOM2", "active")]},
], ids=["by-session", "by-session-and-agent-name"])
def test_no_inbound_and_two_bound_rooms_refuses(
        monkeypatch: pytest.MonkeyPatch, bindings: dict[str, list[tuple[str, str]]]) -> None:
    rc, posts = _reply_without_inbound(monkeypatch, bindings)
    with pytest.raises(SystemExit) as exc:
        rc.main(["--session", "gc-test-session", "--body", "hello"])
    assert "bound to 2 rooms" in str(exc.value)
    assert posts == []


@pytest.mark.parametrize("bindings", [
    [("C0ROOM1", "active")],
    [("C0ROOM1", "active"), ("C0ROOM1", "active")],
    [("C0ROOM1", "active"), ("C0ROOM2", "ended")],
], ids=["one", "one-bound-twice", "other-ended"])
def test_no_inbound_and_one_bound_room_still_replies_there(
        monkeypatch: pytest.MonkeyPatch, bindings: list[tuple[str, str]]) -> None:
    rc, posts = _reply_without_inbound(monkeypatch, {"gc-test-session": bindings})
    assert rc.main(["--session", "gc-test-session", "--body", "hello"]) == 0
    assert [p["conversation"]["conversation_id"] for p in posts] == ["C0ROOM1"]


# --------------------------------------------------------------------------
# Mention-only deliveries vs company pointers (jg-vobf70 round 4 — citadel
# gate MAJOR on PR #35): a company-room/DM pointer must not intercept
# `reply-current --thread-current` when a NEWER mention-only delivery is the
# inbound being answered. Modelled on the gate's mock: old company turn
# present, newer mention-only delivery in the adapter's log.
# --------------------------------------------------------------------------

_MO_ADAPTER_BASE = "http://127.0.0.1:8372/v0/city/test-city/svc/slack"


def _mention_only_delivery(channel: str, ts: str, thread_ts: str,
                           received_at: str) -> dict[str, Any]:
    return {
        "session_id": "ollie-main", "channel_id": channel, "ts": ts,
        "thread_ts": thread_ts, "reason": "bot_mention", "received_at": received_at,
    }


def _company_pointer_and_mention_only(
        monkeypatch: pytest.MonkeyPatch, tmp_path: pathlib.Path, *,
        pointer_delivered_at: str, delivery_received_at: str):
    """Session ollie-main: live company room turn + one mention-only delivery."""
    rc, common = _import_modules()
    outbound = _import_outbound()
    _setup_company(outbound, tmp_path)
    _write_turn(outbound, session="ollie-main", kind="ambient", agent="ollie",
                ts="1700000000.000500", delivered_at=pointer_delivered_at)
    monkeypatch.setenv("GC_SESSION_NAME", "ollie-main")

    company_posts: list[dict[str, Any]] = []

    def fake_company_post(method, token, payload, *, api_base, timeout):
        company_posts.append({"token": token, "payload": payload})
        return 200, {}, {"ok": True, "ts": "1700000000.000800"}
    monkeypatch.setattr(outbound, "_slack_web_post", fake_company_post)

    legacy_posts: list[tuple[str, dict[str, Any]]] = []

    def fake_request(method: str, url: str, body: dict[str, Any] | None = None,
                     *, csrf: bool = True, timeout: float = 30.0) -> dict[str, Any]:
        if method == "POST":
            legacy_posts.append((url, body or {}))
            return {"delivered": True, "message_id": "9.000"}
        return {}
    monkeypatch.setattr(common, "_request", fake_request)
    monkeypatch.setattr(common, "_scan_gc_inbound_events", lambda _sid: None)
    monkeypatch.setattr(
        common, "mention_only_deliveries_via_adapter",
        lambda _sid: [_mention_only_delivery("C0B2Y13DRMK", "2.000", "1.000",
                                             delivery_received_at)])
    monkeypatch.setattr(common, "look_up_binding",
                        lambda _sid: pytest.fail("binding lookup must not run"))
    return rc, company_posts, legacy_posts


def test_thread_current_newer_mention_only_delivery_beats_company_pointer(
        monkeypatch: pytest.MonkeyPatch, tmp_path: pathlib.Path,
        capsys: pytest.CaptureFixture) -> None:
    """Gate repro: the company pointer is OLDER than the mention-only
    delivery → the reply must land in the mention-only thread via the
    adapter, and the company dispatch must not run."""
    rc, company_posts, legacy_posts = _company_pointer_and_mention_only(
        monkeypatch, tmp_path,
        pointer_delivered_at="2026-09-10T07:00:00Z",
        delivery_received_at="2026-09-10T08:00:00Z")

    code = rc.main(["--session", "ollie-main", "--body", "on it", "--thread-current"])
    assert code == 0
    assert company_posts == [], "company dispatch intercepted a newer mention-only delivery"
    assert len(legacy_posts) == 1
    url, body = legacy_posts[0]
    assert url == _MO_ADAPTER_BASE + "/publish"
    assert body["conversation"]["conversation_id"] == "C0B2Y13DRMK"
    assert body["reply_to_message_id"] == "1.000"
    assert "mention-only" in capsys.readouterr().err


def test_thread_current_provisional_mention_only_delivery_never_beats_company_pointer(
        monkeypatch: pytest.MonkeyPatch, tmp_path: pathlib.Path) -> None:
    """codex r7 P1: the adapter logs a delivery ahead of the POST and gc
    concludes it at the session's next idle boundary. While it is still
    provisional the session has not seen it — the company turn it IS
    answering must not be diverted into the public room."""
    rc, company_posts, legacy_posts = _company_pointer_and_mention_only(
        monkeypatch, tmp_path,
        pointer_delivered_at="2026-09-10T07:00:00Z",
        delivery_received_at="2026-09-10T08:00:00Z")
    common = rc.common
    provisional = dict(_mention_only_delivery("C0B2Y13DRMK", "2.000", "1.000", "2026-09-10T08:00:00Z"),
                       provisional=True)
    monkeypatch.setattr(common, "mention_only_deliveries_via_adapter", lambda _sid: [provisional])

    code = rc.main(["--session", "ollie-main", "--body", "answering the room", "--thread-current"])
    assert code == 0
    assert legacy_posts == [], "a provisional mention-only record diverted a company reply"
    assert len(company_posts) == 1


def test_upload_thread_current_answers_a_company_turn_newer_than_the_mention_only_room(
        monkeypatch: pytest.MonkeyPatch, tmp_path: pathlib.Path) -> None:
    """codex r7 P1: company deliveries move pointers, not extmsg.inbound
    events, so an OLDER mention-only delivery can look like the latest
    inbound. upload --thread-current must not post the file into that
    (public) room while the session is answering a newer company turn; it
    goes to the company turn's thread (gp-dy9ee; it refused before)."""
    rc, _company_posts, legacy_posts = _company_pointer_and_mention_only(
        monkeypatch, tmp_path,
        pointer_delivered_at="2026-09-10T09:00:00Z",
        delivery_received_at="2026-09-10T08:00:00Z")
    sys.modules.pop("slack_chat_upload", None)
    import slack_chat_upload as upload  # type: ignore
    assert upload.common is rc.common
    f = tmp_path / "shot.png"
    f.write_bytes(b"\x89PNG")

    assert upload.main(["--file", str(f), "--session", "ollie-main", "--thread-current"]) == 0
    url, body = legacy_posts.pop()
    assert url == _MO_ADAPTER_BASE + "/publish-file"
    assert body["conversation"]["conversation_id"] == "C0AAAAAAA"
    assert body["reply_to_message_id"] == "1700000000.000100"

    # A strictly newer mention-only delivery is the inbound being answered.
    rc.common.mention_only_deliveries_via_adapter = (
        lambda _sid: [_mention_only_delivery("C0B2Y13DRMK", "2.000", "1.000", "2026-09-10T10:00:00Z")])
    assert upload.main(["--file", str(f), "--session", "ollie-main", "--thread-current"]) == 0
    assert legacy_posts[0][0] == _MO_ADAPTER_BASE + "/publish-file"
    assert legacy_posts[0][1]["reply_to_message_id"] == "1.000"


def test_thread_current_company_pointer_wins_when_newer_than_mention_only(
        monkeypatch: pytest.MonkeyPatch, tmp_path: pathlib.Path) -> None:
    """Unchanged behaviour: the company turn is the newest inbound → the
    company dispatch answers into the room thread root."""
    rc, company_posts, legacy_posts = _company_pointer_and_mention_only(
        monkeypatch, tmp_path,
        pointer_delivered_at="2026-09-10T09:00:00Z",
        delivery_received_at="2026-09-10T08:00:00Z")

    code = rc.main(["--session", "ollie-main", "--body", "answering the room", "--thread-current"])
    assert code == 0
    assert legacy_posts == [], "legacy/mention-only path must not run for a newer company turn"
    assert len(company_posts) == 1
    assert company_posts[0]["token"] == "xoxb-ollie"
    assert company_posts[0]["payload"]["thread_ts"] == "1700000000.000100"


def test_turn_ts_naming_a_mention_only_delivery_bypasses_company_pointer(
        monkeypatch: pytest.MonkeyPatch, tmp_path: pathlib.Path) -> None:
    """--turn-ts <mention-only ts> on a session with a live company turn
    resolves the mention-only delivery instead of refusing (the refusal is
    for channel-binding inbounds, which this is not)."""
    rc, company_posts, legacy_posts = _company_pointer_and_mention_only(
        monkeypatch, tmp_path,
        pointer_delivered_at="2026-09-10T09:00:00Z",
        delivery_received_at="2026-09-10T08:00:00Z")

    code = rc.main(["--session", "ollie-main", "--conversation-id", "C0B2Y13DRMK",
                    "--turn-ts", "2.000", "--body", "on it"])
    assert code == 0
    assert company_posts == []
    assert len(legacy_posts) == 1
    url, body = legacy_posts[0]
    assert url == _MO_ADAPTER_BASE + "/publish"
    assert body["reply_to_message_id"] == "1.000"


def test_same_second_mention_only_delivery_and_company_pointer_refuse(
        monkeypatch: pytest.MonkeyPatch, tmp_path: pathlib.Path) -> None:
    """codex r4 P1: the adapter writes company delivered_at at whole-second
    RFC3339 while mention-only received_at keeps fractions. A delivery at
    .100 within the pointer's second is a TIE, not newer. Neither is known to
    be the current turn, so nothing is sent (gp-dy9ee; company won before)."""
    rc, company_posts, legacy_posts = _company_pointer_and_mention_only(
        monkeypatch, tmp_path,
        pointer_delivered_at="2026-09-10T08:00:00Z",
        delivery_received_at="2026-09-10T08:00:00.100000Z")

    with pytest.raises(SystemExit) as exc:
        rc.main(["--session", "ollie-main", "--body", "answering the room", "--thread-current"])
    assert "cannot tell which turn is newer" in str(exc.value)
    assert legacy_posts == []
    assert company_posts == []


def test_turn_ts_pins_the_named_mention_only_room_over_a_newer_one(
        monkeypatch: pytest.MonkeyPatch, tmp_path: pathlib.Path) -> None:
    """codex r4 P2: --turn-ts names a delivery in C1 while a newer delivery
    sits in C2 and no --conversation-id is given → the reply must go to C1
    (at its thread root), not to whatever room is newest."""
    rc, company_posts, legacy_posts = _company_pointer_and_mention_only(
        monkeypatch, tmp_path,
        pointer_delivered_at="2026-09-10T09:00:00Z",
        delivery_received_at="2026-09-10T08:00:00Z")
    common = sys.modules["slack_intake_common"]  # the instance rc imported
    monkeypatch.setattr(
        common, "mention_only_deliveries_via_adapter",
        lambda _sid: [
            _mention_only_delivery("C2NEWER", "5.000", "4.000", "2026-09-10T08:30:00Z"),
            _mention_only_delivery("C1OLDER", "2.000", "1.000", "2026-09-10T08:00:00Z"),
        ])
    monkeypatch.setattr(common, "find_inbound_thread_by_ts", lambda conv, ts: None)

    code = rc.main(["--session", "ollie-main", "--turn-ts", "2.000", "--body", "on it"])
    assert code == 0
    assert company_posts == []
    assert len(legacy_posts) == 1
    url, body = legacy_posts[0]
    assert url == _MO_ADAPTER_BASE + "/publish"
    assert body["conversation"]["conversation_id"] == "C1OLDER"
    assert body["reply_to_message_id"] == "1.000"


@pytest.mark.parametrize("flag,explicit_conversation", [
    ("--reply-to", True), ("--reply-to", False),
    ("--turn-ts", True), ("--turn-ts", False), ("conversation-only", True),
])
def test_company_explicit_bound_target_uses_ordinary_route(
        monkeypatch, tmp_path, flag, explicit_conversation):
    """A company pointer must not capture an explicitly addressed bound turn."""
    rc, company_posts, posts = _company_pointer_and_mention_only(
        monkeypatch, tmp_path, pointer_delivered_at="2026-09-10T09:00:00Z",
        delivery_received_at="2026-09-10T08:00:00Z")
    common = sys.modules["slack_intake_common"]
    target = {"scope_id": "test-city", "provider": "slack", "account_id": "T0TESTWS",
              "conversation_id": "C_INBOUND", "kind": "room"}
    monkeypatch.setattr(common, "gc_get", lambda path: {"items": [
        {"Status": "active", "Conversation": target},
        {"Status": "active", "Conversation": dict(target, conversation_id="C_NEWER")},
    ]} if path.startswith("/extmsg/bindings?") else {})
    monkeypatch.setattr(common, "find_latest_inbound_for_session", lambda sid: {
        "payload": {"conversation_id": "C_INBOUND"}})
    monkeypatch.setattr(common, "find_inbound_thread_by_ts", lambda conv, ts: ("100.000001", target))
    monkeypatch.setattr(common, "find_latest_inbound_thread_for_session",
                        lambda sid: ("100.000002", "100.000001", target))
    argv = ["--session", "ollie-main", "--body", "answer the bound inbound"]
    if explicit_conversation or flag == "conversation-only":
        argv += ["--conversation-id", "C_INBOUND"]
    if flag != "conversation-only":
        argv += [flag, "100.000001" if flag == "--reply-to" else "100.000002"]
    assert rc.main(argv) == 0
    assert company_posts == []
    assert len(posts) == 1
    url, body = posts[0]
    assert url.endswith("/extmsg/outbound")
    assert body["conversation"]["conversation_id"] == "C_INBOUND"
    assert body["reply_to_message_id"] == "100.000001"


@pytest.mark.parametrize("selector,value", [
    ("--origin-ts", "1700000000.000001"),  # stale
    ("--origin-ts", "1700000000.000500"),  # fresh, but a conflicting target
    ("--turn-ref", "gct-aaaaaaaaaaaaaaaaaaaa"),
    ("--kind", "room"),
])
@pytest.mark.parametrize("channel,via", [
    ("C_INBOUND", "gc"), ("C0AAAAAAA", "adapter"),
])
def test_company_selector_refuses_conflicting_bound_target(
        monkeypatch, tmp_path, selector, value, channel, via):
    """A bound channel or different thread cannot silently discard a company pin."""
    rc, company_posts, posts = _company_pointer_and_mention_only(
        monkeypatch, tmp_path, pointer_delivered_at="2026-09-10T09:00:00Z",
        delivery_received_at="2026-09-10T08:00:00Z")
    common = rc.common
    outbound = sys.modules["slack_company_outbound"]
    if selector == "--turn-ref":
        turn = outbound.read_current_turn("ollie-main")
        turn["turn_ref"] = value
        ref_dir = outbound.turns_dir() / "by-ref"
        ref_dir.mkdir(parents=True, exist_ok=True)
        (ref_dir / f"{value}.json").write_text(json.dumps(turn))
    target = {"scope_id": "test-city", "provider": "slack", "account_id": "T0TESTWS",
              "conversation_id": channel, "kind": "room"}
    monkeypatch.setattr(common, "gc_get", lambda path: {"items": [
        {"Status": "active", "Conversation": target},
    ]} if path.startswith("/extmsg/bindings?") else {})

    with pytest.raises(SystemExit) as exc:
        rc.main(["--conversation-id", channel, "--reply-to", "100.000001",
                 selector, value, "--body", "do not discard the pin", "--via", via])
    error = str(exc.value)
    assert selector in error and f"{channel}/100.000001" in error
    assert "drop" in error and "selector" in error and "target" in error
    assert company_posts == [] and posts == []


@pytest.mark.parametrize("selector,value", [
    ("--origin-ts", "1700000000.000001"),
    ("--origin-ts", "1700000000.000500"),
    ("--turn-ref", "gct-aaaaaaaaaaaaaaaaaaaa"),
    ("--kind", "room"),
])
def test_company_selector_matching_target_preserves_company_validation(
        monkeypatch, tmp_path, selector, value):
    """Matching targets keep fresh pins and the company's stale-origin refusal."""
    rc, company_posts, posts = _company_pointer_and_mention_only(
        monkeypatch, tmp_path, pointer_delivered_at="2026-09-10T09:00:00Z",
        delivery_received_at="2026-09-10T08:00:00Z")
    outbound = sys.modules["slack_company_outbound"]
    if selector == "--turn-ref":
        turn = outbound.read_current_turn("ollie-main")
        turn["turn_ref"] = value
        ref_dir = outbound.turns_dir() / "by-ref"
        ref_dir.mkdir(parents=True, exist_ok=True)
        (ref_dir / f"{value}.json").write_text(json.dumps(turn))
    argv = ["--conversation-id", "C0AAAAAAA", "--reply-to", "1700000000.000100",
            selector, value, "--body", "keep the company pin"]
    if selector == "--origin-ts" and value == "1700000000.000001":
        with pytest.raises(SystemExit, match="does not match the current turn ts"):
            rc.main(argv)
        assert company_posts == []
    else:
        assert rc.main(argv) == 0
        assert len(company_posts) == 1
        assert company_posts[0]["token"] == "xoxb-ollie"
        assert company_posts[0]["payload"]["channel"] == "C0AAAAAAA"
        assert company_posts[0]["payload"]["thread_ts"] == "1700000000.000100"
    assert posts == []


@pytest.mark.parametrize("bound_identity", [
    "gc-test-session", "ollie-main", "ollie-alias", "ollie-reported", None,
])
def test_company_explicit_target_checks_all_session_identities(
        monkeypatch, tmp_path, bound_identity):
    """Default invocation honors name/alias bindings and still rejects an unbound target."""
    rc, company_posts, posts = _company_pointer_and_mention_only(
        monkeypatch, tmp_path, pointer_delivered_at="2026-09-10T09:00:00Z",
        delivery_received_at="2026-09-10T08:00:00Z")
    common = sys.modules["slack_intake_common"]
    target = {"scope_id": "test-city", "provider": "slack", "account_id": "T0TESTWS",
              "conversation_id": "C_INBOUND", "kind": "room"}

    def bindings(path):
        if path == "/sessions":
            return {"items": [{"id": "gc-test-session", "alias": "ollie-alias",
                               "session_name": "ollie-reported"}]}
        if path == f"/extmsg/bindings?session_id={bound_identity}":
            return {"items": [{"Status": "active", "Conversation": target}]}
        return {"items": []}

    monkeypatch.setattr(common, "gc_get", bindings)
    argv = ["--conversation-id", "C_INBOUND", "--reply-to", "100.000001",
            "--body", "answer the bound inbound"]
    if bound_identity is None:
        with pytest.raises(SystemExit, match="no active binding") as exc:
            rc.main(argv)
        assert "C_INBOUND/100.000001" in str(exc.value)
        assert "C0AAAAAAA/1700000000.000100" in str(exc.value)
        assert posts == []
    else:
        assert rc.main(argv) == 0
        assert len(posts) == 1
        url, body = posts[0]
        assert url.endswith("/extmsg/outbound")
        assert body["session_id"] == "gc-test-session"
        assert body["conversation"] == target
        assert body["reply_to_message_id"] == "100.000001"
    assert company_posts == []


@pytest.mark.parametrize("membership", [
    "gc-test-session", "ollie-main", "ollie-alias", "ollie-reported",
    "owner", "nonmember", "closed", "other-group", "other-workspace",
    "missing-group", "unavailable", "second-page",
])
def test_company_explicit_group_target_uses_live_participation(
        monkeypatch, tmp_path, membership):
    """Group-only members may reply; absent/stale membership must never post."""
    rc, company_posts, posts = _company_pointer_and_mention_only(
        monkeypatch, tmp_path, pointer_delivered_at="2026-09-10T09:00:00Z",
        delivery_received_at="2026-09-10T08:00:00Z")
    common = rc.common
    import slack_chat_bind_room as bind_room
    monkeypatch.setattr(bind_room, "common", common)
    group = {}
    participants = []
    bindings = []

    def bind_post(path, body):
        if path == "/extmsg/groups":
            group.update(ID="group-room", RootConversation=body["root_conversation"])
            return group
        if path == "/extmsg/participants":
            participants.append({
                "id": "participant-" + body["handle"], "status": "open",
                "labels": ["gc:extmsg-participant", "extmsg:group:participant:v1:group-room"],
                "metadata": {"group_id": body["group_id"], "handle": body["handle"],
                             "session_id": body["session_id"], "public": "true"},
            })
            return {"ID": participants[-1]["id"]}
        if path == "/extmsg/unbind":
            # --group-only (upstream #313) removes direct bindings first.
            return {}
        if path == "/extmsg/bind":
            bindings.append({"Status": "active", "SessionID": body["session_id"],
                             "Conversation": body["conversation"]})
            return {"ID": "binding-owner"}
        raise AssertionError(path)

    def gc_get(path):
        parsed = urllib.parse.urlsplit(path)
        query = dict(urllib.parse.parse_qsl(parsed.query))
        if parsed.path == "/sessions":
            return {"items": [{"id": "gc-test-session", "alias": "ollie-alias",
                               "session_name": "ollie-reported"}]}
        if parsed.path == "/extmsg/bindings":
            return {"items": [b for b in bindings if b["SessionID"] == query["session_id"]]}
        if parsed.path == "/extmsg/groups":
            if membership in ("missing-group", "unavailable"):
                raise common.GCAPIError("group lookup unavailable or not found")
            if query != group["RootConversation"]:
                raise common.GCAPIError("group not found for conversation")
            return group
        if parsed.path == "/beads":
            assert query["label"] == "extmsg:group:participant:v1:group-room"
            if membership == "second-page" and "cursor" not in query:
                return {"items": [], "next_cursor": "next+page/="}
            if membership == "second-page":
                assert query["cursor"] == "next+page/="
            return {"items": participants}
        raise AssertionError(path)

    monkeypatch.setattr(common, "gc_get", gc_get)
    identity = membership if membership in {
        "gc-test-session", "ollie-main", "ollie-alias", "ollie-reported",
    } else "gc-test-session"
    if membership == "nonmember":
        identity = "another-session"
    # Upstream #313: every ambient bind-room declares its outbound publisher
    # (--binding-owner) or --group-only. The owner case declares the identity;
    # every other case declares the room group-routed, which leaves the live
    # participation check (gp-8tp1) as the only membership authority.
    argv = ["C_GROUP", identity, "--no-protocol-nudge"]
    if membership == "owner":
        argv += ["--binding-owner", identity]
    else:
        argv += ["--group-only"]
    with monkeypatch.context() as binding_setup:
        binding_setup.setattr(common, "gc_post", bind_post)
        assert bind_room.main(argv) == 0
    if membership == "closed":
        participants[0]["status"] = "closed"
    elif membership == "other-group":
        participants[0]["metadata"]["group_id"] = "another-group"
    elif membership == "other-workspace":
        group["RootConversation"]["account_id"] = "T_OTHER"

    argv = ["--conversation-id", "C_GROUP", "--reply-to", "100.000001",
            "--body", "answer the group inbound"]
    if membership in {"nonmember", "closed", "other-group", "other-workspace",
                       "missing-group", "unavailable"}:
        with pytest.raises(SystemExit, match="conflicts with live company turn"):
            rc.main(argv)
        assert posts == []
    else:
        assert rc.main(argv) == 0
        assert len(posts) == 1
        url, body = posts[0]
        assert url.endswith("/extmsg/outbound")
        assert body["session_id"] == "gc-test-session"
        assert body["conversation"] == {
            "scope_id": "test-city", "provider": "slack", "account_id": "T0TESTWS",
            "conversation_id": "C_GROUP", "kind": "room",
        }
        assert body["reply_to_message_id"] == "100.000001"
    assert company_posts == []


@pytest.mark.parametrize("flag", ["--reply-to", "--turn-ts", "conversation-only"])
@pytest.mark.parametrize("binding_state", ["absent", "inactive", "other-workspace", "unavailable"])
def test_company_explicit_unbound_target_refuses_both_destinations(
        monkeypatch, tmp_path, flag, binding_state):
    """Fail before any post instead of redirecting an unbound explicit target."""
    rc, company_posts, posts = _company_pointer_and_mention_only(
        monkeypatch, tmp_path, pointer_delivered_at="2026-09-10T09:00:00Z",
        delivery_received_at="2026-09-10T08:00:00Z")
    common = sys.modules["slack_intake_common"]
    def bindings(path):
        if binding_state == "unavailable":
            raise common.GCAPIError("gc unavailable")
        if binding_state == "absent":
            return {"items": []}
        return {"items": [{"Status": "inactive" if binding_state == "inactive" else "active",
                           "Conversation": {"scope_id": "test-city", "provider": "slack",
                                            "account_id": "T_OTHER" if binding_state == "other-workspace" else "T0TESTWS",
                                            "conversation_id": "C_INBOUND", "kind": "room"}}]}
    monkeypatch.setattr(common, "gc_get", bindings)
    argv = ["--session", "ollie-main", "--conversation-id", "C_INBOUND", "--body", "do not redirect"]
    if flag != "conversation-only":
        argv += [flag, "100.000001"]
    with pytest.raises(SystemExit) as exc:
        rc.main(argv)
    error = str(exc.value)
    assert "C_INBOUND" in error and "C0AAAAAAA/1700000000.000100" in error
    assert "\n" not in error
    assert company_posts == [] and posts == []


@pytest.mark.parametrize("explicit_conversation", [True, False])
def test_company_matching_explicit_reply_keeps_company_route(monkeypatch, tmp_path, explicit_conversation):
    """Naming the current company root must preserve the acting-agent route."""
    rc, company_posts, posts = _company_pointer_and_mention_only(
        monkeypatch, tmp_path, pointer_delivered_at="2026-09-10T09:00:00Z",
        delivery_received_at="2026-09-10T08:00:00Z")
    argv = ["--body", "company answer", "--reply-to", "1700000000.000100"]
    if explicit_conversation:
        argv += ["--conversation-id", "C0AAAAAAA"]
    assert rc.main(argv) == 0
    assert posts == [] and len(company_posts) == 1
    assert company_posts[0]["payload"]["channel"] == "C0AAAAAAA"
    assert company_posts[0]["payload"]["thread_ts"] == "1700000000.000100"


@pytest.mark.parametrize("flag", ["--reply-to", "--turn-ts"])
@pytest.mark.parametrize("bound", [True, False])
def test_company_other_thread_in_same_channel_honored_only_when_bound(
        monkeypatch, tmp_path, flag, bound):
    """Channel equality must not hide a requested thread different from the pointer."""
    rc, company_posts, posts = _company_pointer_and_mention_only(
        monkeypatch, tmp_path, pointer_delivered_at="2026-09-10T09:00:00Z",
        delivery_received_at="2026-09-10T08:00:00Z")
    common = sys.modules["slack_intake_common"]
    conv = {"scope_id": "test-city", "provider": "slack", "account_id": "T0TESTWS",
            "conversation_id": "C0AAAAAAA", "kind": "room"}
    monkeypatch.setattr(common, "gc_get", lambda path: {"items": [
        {"Status": "active", "Conversation": conv}] if bound else []})
    monkeypatch.setattr(common, "find_inbound_thread_by_ts", lambda c, ts: ("100.000001", conv))
    argv = ["--session", "ollie-main", "--conversation-id", "C0AAAAAAA",
            flag, "100.000001", "--body", "another thread", "--via", "adapter"]
    if bound:
        assert rc.main(argv) == 0
        assert len(posts) == 1
        assert posts[0][1]["conversation"]["conversation_id"] == "C0AAAAAAA"
        assert posts[0][1]["reply_to_message_id"] == "100.000001"
    else:
        with pytest.raises(SystemExit) as exc:
            rc.main(argv)
        assert "C0AAAAAAA/100.000001" in str(exc.value)
        assert "C0AAAAAAA/1700000000.000100" in str(exc.value)
        assert posts == []
    assert company_posts == []


@pytest.mark.parametrize("flag", ["--reply-to", "--turn-ts"])
def test_company_explicit_thread_without_channel_refuses_unbound_target(monkeypatch, tmp_path, flag):
    """A thread-only override must resolve its channel before checking membership."""
    rc, company_posts, posts = _company_pointer_and_mention_only(
        monkeypatch, tmp_path, pointer_delivered_at="2026-09-10T09:00:00Z",
        delivery_received_at="2026-09-10T08:00:00Z")
    common = sys.modules["slack_intake_common"]
    monkeypatch.setattr(common, "find_latest_inbound_for_session", lambda sid: {
        "payload": {"conversation_id": "C_UNBOUND"}})
    with pytest.raises(SystemExit) as exc:
        rc.main(["--session", "ollie-main", flag, "100.000001", "--body", "do not send"])
    assert "C_UNBOUND/100.000001" in str(exc.value)
    assert "C0AAAAAAA/1700000000.000100" in str(exc.value)
    assert posts == [] and company_posts == []


@pytest.mark.parametrize("bound", [True, False])
def test_company_dm_top_level_pointer_does_not_swallow_explicit_thread(monkeypatch, tmp_path, bound):
    """The DM company verb posts top-level for a root turn; --reply-to must thread."""
    rc, company_posts, posts = _company_pointer_and_mention_only(
        monkeypatch, tmp_path, pointer_delivered_at="2026-09-10T09:00:00Z",
        delivery_received_at="2026-09-10T08:00:00Z")
    outbound = sys.modules["slack_company_outbound"]
    common = sys.modules["slack_intake_common"]
    _write_dm_bindings(outbound)
    _write_dm_turn(outbound, session="ollie-main", delivered_at="2026-09-10T10:00:00Z")
    conv = {"scope_id": "test-city", "provider": "slack", "account_id": "T0TESTWS",
            "conversation_id": "D0HUMANOLLIE", "kind": "dm"}
    monkeypatch.setattr(common, "gc_get", lambda path: {"items": [
        {"Status": "active", "Conversation": conv}] if bound else []})
    argv = ["--session", "ollie-main", "--conversation-id", "D0HUMANOLLIE",
            "--reply-to", "1700000000.000900", "--body", "thread this DM"]
    if bound:
        assert rc.main(argv) == 0
        assert len(posts) == 1
        assert posts[0][1]["reply_to_message_id"] == "1700000000.000900"
    else:
        with pytest.raises(SystemExit, match="D0HUMANOLLIE"):
            rc.main(argv)
        assert posts == []
    assert company_posts == []


@pytest.mark.parametrize("kind,channel", [("dm", "D0HUMANOLLIE"), ("mpim", "G0GROUP")])
@pytest.mark.parametrize("target", ["matching", "other-conversation", "threaded-pointer"])
def test_company_dm_family_no_thread_without_ordinary_binding(
        monkeypatch, tmp_path, kind, channel, target):
    """Keep a matching top-level company route; refuse destinations it cannot serve."""
    rc, company_posts, posts = _company_pointer_and_mention_only(
        monkeypatch, tmp_path, pointer_delivered_at="2026-09-10T09:00:00Z",
        delivery_received_at="2026-09-10T08:00:00Z")
    outbound = sys.modules["slack_company_outbound"]
    _write_dm_bindings(outbound)
    _write_dm_turn(outbound, session="ollie-main", delivered_at="2026-09-10T10:00:00Z")
    pointer = outbound.turns_dir() / "dm" / "ollie-main.json"
    turn = json.loads(pointer.read_text())
    turn.update(kind=kind, channel_id=channel)
    if target == "threaded-pointer":
        turn["thread_root_ts"] = "1700000000.000100"
    pointer.unlink()
    pointer = outbound.turns_dir() / kind / "ollie-main.json"
    pointer.parent.mkdir(exist_ok=True)
    pointer.write_text(json.dumps(turn))
    requested = "C_UNBOUND" if target == "other-conversation" else channel
    argv = ["--session", "ollie-main", "--conversation-id", requested,
            "--no-thread", "--body", "top-level company answer"]
    if target == "matching":
        assert rc.main(argv) == 0
        assert len(company_posts) == 1 and posts == []
        payload = company_posts[0]["payload"]
        assert payload["channel"] == channel
        assert not payload.get("thread_ts")
    else:
        with pytest.raises(SystemExit, match="no active binding") as exc:
            rc.main(argv)
        assert requested in str(exc.value) and channel in str(exc.value)
        assert company_posts == [] and posts == []


def test_reply_to_trims_whitespace_before_publishing(monkeypatch):
    """Validation and the outbound payload must use the same normalized anchor."""
    rc, common = _import_modules()
    monkeypatch.delenv("GC_SESSION_NAME", raising=False)
    posts = []

    def fake_request(method, url, body=None, **kwargs):
        if method == "POST":
            posts.append(body)
        return {"Receipt": {"Delivered": True, "MessageID": "1700000.000200"}}

    monkeypatch.setattr(common, "_request", fake_request)
    assert rc.main(["--session", "gc-test-session", "--conversation-id", "C1",
                    "--reply-to", " 100.000001 ", "--body", "thread this"]) == 0
    assert len(posts) == 1
    assert posts[0]["reply_to_message_id"] == "100.000001"


# --------------------------------------------------------------------------
# A company turn and a gc-bound turn on one session (gp-dy9ee): the "current"
# form of each command answers the NEWER of the two.
# --------------------------------------------------------------------------

_GC_ROOM, _GC_TS, _GC_ROOT = "C0GCBOUND", "1800000000.000200", "1800000000.000100"
_GC_AT = "2026-09-10T08:00:00Z"
_COMPANY_ROOM, _COMPANY_TS, _COMPANY_ROOT = "C0AAAAAAA", "1700000000.000500", "1700000000.000100"


def _run_current(
        command: str, monkeypatch: pytest.MonkeyPatch, tmp_path: pathlib.Path, *,
        company_at: str, gc_at: str | None = _GC_AT, session: str = "gc-test-session",
        gc_down: bool = False, **turn: Any,
) -> list[tuple[str, str, str]]:
    """Run one command's "current" form; return its sends as (road, room, anchor).

    Session gc-test-session is ollie-main: it holds a company turn and a turn
    from a gc-bound room. A second gc room is bound last, so no send may use
    the binding to pick its room.
    """
    rc, common = _import_modules()
    outbound = _import_outbound()
    _setup_company(outbound, tmp_path)
    _write_turn(outbound, session="ollie-main",
                **{"kind": "ambient", "agent": "ollie", "ts": _COMPANY_TS,
                   "delivered_at": company_at, **turn})
    monkeypatch.setenv("GC_SESSION_ID", "gc-test-session")
    monkeypatch.setenv("GC_SESSION_NAME", "ollie-main")
    sends: list[tuple[str, str, str]] = []

    def conversation(room: str) -> dict[str, str]:
        return {"scope_id": "test-city", "provider": "slack", "account_id": "T0TESTWS",
                "conversation_id": room, "kind": "room"}

    def fake_company_post(method, token, payload, *, api_base, timeout):
        sends.append(("company", payload["channel"], payload.get("thread_ts", "")))
        return 200, {}, {"ok": True, "ts": "1700000000.000800"}

    def fake_request(method: str, url: str, body: dict[str, Any] | None = None,
                     *, csrf: bool = True, timeout: float = 30.0) -> dict[str, Any]:
        parsed = urllib.parse.urlsplit(url)
        if method == "POST":
            sends.append((parsed.path.rsplit("/", 1)[-1], body["conversation"]["conversation_id"],
                          body.get("reply_to_message_id", "")))
            return {"delivered": True, "message_id": "9.000", "file_id": "F1"}
        if parsed.path.endswith("/events"):
            if gc_down:
                raise common.GCAPIError("GET /events failed")
            return {"items": [] if gc_at is None else [{
                "type": "extmsg.inbound", "ts": gc_at,
                "payload": {"provider": "slack", "conversation_id": _GC_ROOM,
                            "target_session": session}}]}
        if parsed.path.endswith("/extmsg/bindings"):
            return {"items": [{"Status": "active", "Conversation": conversation(room)}
                              for room in (_GC_ROOM, "C0BOUNDLAST")]}
        if parsed.path.endswith("/extmsg/transcript"):
            return {"items": [{"Kind": "inbound", "ProviderMessageID": _GC_TS,
                               "ReplyToMessageID": _GC_ROOT,
                               "Conversation": conversation(_GC_ROOM)}]}
        return {"items": []}

    def fake_react(*, conversation_id, message_id, **_kw):
        sends.append(("react", conversation_id, message_id))
        return {"delivered": True}

    monkeypatch.setattr(outbound, "_slack_web_post", fake_company_post)
    monkeypatch.setattr(common, "_request", fake_request)
    monkeypatch.setattr(common, "react_via_adapter", fake_react)
    who = ["--session", session]
    if command == "reply":
        assert rc.main([*who, "--body", "on it", "--thread-current"]) == 0
    elif command == "upload":
        sys.modules.pop("slack_chat_upload", None)
        import slack_chat_upload as upload  # type: ignore
        f = tmp_path / "shot.png"
        f.write_bytes(b"\x89PNG")
        assert upload.main([*who, "--file", str(f), "--thread-current"]) == 0
    else:
        sys.modules.pop("slack_chat_react", None)
        import slack_chat_react as react  # type: ignore
        assert react.main([*who, "--current"]) == 0
    return sends


_COMMANDS = ("reply", "upload", "react")


@pytest.mark.parametrize("command, expected", [
    ("reply", ("company", _COMPANY_ROOM, _COMPANY_ROOT)),
    ("upload", ("publish-file", _COMPANY_ROOM, _COMPANY_ROOT)),
    ("react", ("react", _COMPANY_ROOM, _COMPANY_TS)),
])
@pytest.mark.parametrize("gc_at", [_GC_AT, None], ids=["older-gc-turn", "no-gc-turn"])
def test_current_answers_the_newer_company_turn(
        monkeypatch: pytest.MonkeyPatch, tmp_path: pathlib.Path,
        command: str, expected: tuple[str, str, str], gc_at: str | None) -> None:
    assert _run_current(command, monkeypatch, tmp_path, gc_at=gc_at,
                        company_at="2026-09-10T09:00:00Z") == [expected]


@pytest.mark.parametrize("command, expected", [
    ("reply", ("outbound", _GC_ROOM, _GC_ROOT)),
    ("upload", ("outbound-file", _GC_ROOM, _GC_TS)),
    ("react", ("react", _GC_ROOM, _GC_TS)),
])
def test_current_answers_the_newer_gc_bound_turn(
        monkeypatch: pytest.MonkeyPatch, tmp_path: pathlib.Path,
        command: str, expected: tuple[str, str, str]) -> None:
    assert _run_current(command, monkeypatch, tmp_path,
                        company_at="2026-09-10T07:00:00Z") == [expected]


@pytest.mark.parametrize("command", _COMMANDS)
@pytest.mark.parametrize("company_at, gc_at", [
    ("2026-09-10T08:00:00Z", "2026-09-10T08:00:00.700Z"),
    ("not a time", _GC_AT),
    ("2026-09-10T09:00:00Z", "not a time"),
], ids=["same-second", "bad-company-time", "bad-gc-time"])
def test_current_refuses_turns_it_cannot_order(
        monkeypatch: pytest.MonkeyPatch, tmp_path: pathlib.Path,
        command: str, company_at: str, gc_at: str) -> None:
    """The company pointer is stamped in whole seconds, so within one second
    the order is unknown."""
    with pytest.raises(SystemExit) as exc:
        _run_current(command, monkeypatch, tmp_path, company_at=company_at, gc_at=gc_at)
    assert "cannot tell which turn is newer" in str(exc.value)


@pytest.mark.parametrize("command", _COMMANDS)
def test_current_refuses_when_gc_cannot_say(
        monkeypatch: pytest.MonkeyPatch, tmp_path: pathlib.Path, command: str) -> None:
    with pytest.raises(SystemExit) as exc:
        _run_current(command, monkeypatch, tmp_path, gc_down=True,
                     company_at="2026-09-10T09:00:00Z")
    assert "GET /events failed" in str(exc.value)


@pytest.mark.parametrize("command", ("upload", "react"))
def test_current_for_another_session_ignores_this_sessions_company_turn(
        monkeypatch: pytest.MonkeyPatch, tmp_path: pathlib.Path, command: str) -> None:
    sends = _run_current(command, monkeypatch, tmp_path, session="gc-other-session",
                         company_at="2026-09-10T09:00:00Z")
    assert [(room, anchor) for _road, room, anchor in sends] == [(_GC_ROOM, _GC_TS)]


@pytest.mark.parametrize("kind", ["dm", "mpim"])
def test_upload_to_an_unthreaded_company_dm_turn_stays_unthreaded(
        monkeypatch: pytest.MonkeyPatch, tmp_path: pathlib.Path, kind: str) -> None:
    """Same place the company DM reply posts: top level unless the human threaded."""
    outbound = _import_outbound()
    monkeypatch.setattr(outbound, "turns_dir", lambda: tmp_path / "turns")
    (tmp_path / "turns" / kind).mkdir(parents=True)
    (tmp_path / "turns" / kind / "ollie-main.json").write_text(json.dumps({
        "schema_version": 1, "session": "ollie-main", "receipt_id": "in-x",
        "team_id": "T0AAAAAAA", "channel_id": "D0AAAAAAA", "ts": "5.000", "room": "",
        "kind": kind, "thread_root_ts": "5.000", "agent": "ollie",
        "owner_app_id": "A0AAAAAAA", "delivered_at": _GC_AT}))
    monkeypatch.setenv("GC_SESSION_NAME", "ollie-main")
    _rc, common = _import_modules()
    sys.modules.pop("slack_chat_upload", None)
    import slack_chat_upload as upload  # type: ignore
    posts: list[dict[str, Any]] = []
    monkeypatch.setattr(common, "_request", lambda method, url, body=None, **_kw: (
        posts.append(body) or {"delivered": True, "file_id": "F1"}) if method == "POST" else {"items": []})
    f = tmp_path / "shot.png"
    f.write_bytes(b"\x89PNG")
    assert upload.main(["--file", str(f), "--thread-current"]) == 0
    assert posts[0]["conversation"]["conversation_id"] == "D0AAAAAAA"
    assert posts[0]["conversation"]["kind"] == ("dm" if kind == "dm" else "room")
    assert "reply_to_message_id" not in posts[0]
