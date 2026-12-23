"""Tests for slack upload's gc-vs-adapter routing path.

Mirror of ``test_slack_chat_reply_current``: by default ``gc slack
upload`` routes through gc's ``/extmsg/outbound-file`` so transcript
recording + peer fanout fire. ``--via adapter`` is preserved as the
diagnostic path that hits the local adapter directly.
"""

from __future__ import annotations

import json
import pathlib
import sys
import urllib.parse
from typing import Any

import pytest

PACK_DIR = pathlib.Path(__file__).resolve().parent.parent
SCRIPTS_DIR = PACK_DIR / "scripts"
sys.path.insert(0, str(SCRIPTS_DIR))


@pytest.fixture(autouse=True)
def _isolate_env(monkeypatch: pytest.MonkeyPatch, tmp_path: pathlib.Path) -> None:
    monkeypatch.setenv("GC_CITY_NAME", "test-city")
    monkeypatch.setenv("GC_CITY_PATH", str(tmp_path))
    monkeypatch.setenv("GC_API_BASE_URL", "http://127.0.0.1:8372")
    monkeypatch.setenv("SLACK_WORKSPACE_ID", "T0TESTWS")
    monkeypatch.setenv("GC_SESSION_ID", "gc-test-session")
    monkeypatch.delenv("GC_SLACK_ADAPTER_ENV", raising=False)


def _import_modules():
    for name in ("slack_chat_upload", "slack_intake_common"):
        sys.modules.pop(name, None)
    import slack_intake_common  # type: ignore
    import slack_chat_upload  # type: ignore
    return slack_chat_upload, slack_intake_common


def _fake_binding() -> dict[str, str]:
    return {
        "scope_id": "test-city",
        "provider": "slack",
        "account_id": "T0TESTWS",
        "conversation_id": "C0123ROOM",
        "kind": "room",
    }


def _make_file(tmp_path: pathlib.Path) -> pathlib.Path:
    p = tmp_path / "report.txt"
    p.write_text("payload bytes", encoding="utf-8")
    return p


def test_default_via_routes_through_gc_outbound_file(
    monkeypatch: pytest.MonkeyPatch,
    tmp_path: pathlib.Path,
    capsys: pytest.CaptureFixture[str],
) -> None:
    upload, common = _import_modules()
    captured: dict[str, Any] = {}

    def fake_request(method: str, url: str, body: dict[str, Any] | None = None,
                     *, csrf: bool = True, timeout: float = 30.0) -> dict[str, Any]:
        captured["method"] = method
        captured["url"] = url
        captured["body"] = body
        captured["csrf"] = csrf
        return {"Receipt": {"Delivered": True, "FileID": "F123"}}

    monkeypatch.setattr(common, "_request", fake_request)
    monkeypatch.setattr(common, "look_up_binding", lambda _sid: _fake_binding())

    file_path = _make_file(tmp_path)
    exit_code = upload.main([
        "--file", str(file_path),
        "--session", "gc-test-session",
        "--initial-comment", "hi peers",
    ])
    assert exit_code == 0
    assert captured["method"] == "POST"
    assert captured["url"] == (
        "http://127.0.0.1:8372/v0/city/test-city/extmsg/outbound-file"
    )
    assert captured["csrf"] is True
    body = captured["body"]
    assert body["session_id"] == "gc-test-session"
    assert body["conversation"]["conversation_id"] == "C0123ROOM"
    assert body["file_path"] == str(file_path.resolve())
    assert body["initial_comment"] == "hi peers"

    # Terse receipt by default (gp-9e7 item 4): no result envelope echo.
    out = json.loads(capsys.readouterr().out)
    assert out == {
        "delivered": True,
        "file_id": "F123",
        "conversation_id": "C0123ROOM",
    }


def test_verbose_restores_full_envelope(
    monkeypatch: pytest.MonkeyPatch,
    tmp_path: pathlib.Path,
    capsys: pytest.CaptureFixture[str],
) -> None:
    upload, common = _import_modules()

    def fake_request(method: str, url: str, body: dict[str, Any] | None = None,
                     *, csrf: bool = True, timeout: float = 30.0) -> dict[str, Any]:
        return {"Receipt": {"Delivered": True, "FileID": "F123"}}

    monkeypatch.setattr(common, "_request", fake_request)
    monkeypatch.setattr(common, "look_up_binding", lambda _sid: _fake_binding())

    file_path = _make_file(tmp_path)
    exit_code = upload.main([
        "--file", str(file_path),
        "--session", "gc-test-session",
        "--verbose",
    ])
    assert exit_code == 0
    out = json.loads(capsys.readouterr().out)
    assert out["via"] == "gc"
    assert out["session_id"] == "gc-test-session"
    assert out["result"]["Receipt"]["FileID"] == "F123"


def test_via_adapter_keeps_direct_adapter_path(
    monkeypatch: pytest.MonkeyPatch,
    tmp_path: pathlib.Path,
    capsys: pytest.CaptureFixture[str],
) -> None:
    upload, common = _import_modules()
    captured: dict[str, Any] = {}

    def fake_request(method: str, url: str, body: dict[str, Any] | None = None,
                     *, csrf: bool = True, timeout: float = 30.0) -> dict[str, Any]:
        captured["method"] = method
        captured["url"] = url
        captured["body"] = body
        captured["csrf"] = csrf
        return {"delivered": True, "file_id": "F999"}

    monkeypatch.setattr(common, "_request", fake_request)
    monkeypatch.setattr(common, "look_up_binding", lambda _sid: _fake_binding())

    file_path = _make_file(tmp_path)
    exit_code = upload.main([
        "--file", str(file_path),
        "--session", "gc-test-session",
        "--via", "adapter",
    ])
    assert exit_code == 0
    assert captured["url"].endswith("/publish-file")
    # No /extmsg/ prefix — adapter-direct path bypasses gc entirely.
    assert "/extmsg/" not in captured["url"]

    # Terse receipt: adapter-direct receipts summarize identically.
    out = json.loads(capsys.readouterr().out)
    assert out == {
        "delivered": True,
        "file_id": "F999",
        "conversation_id": "C0123ROOM",
    }


def test_thread_ts_and_idempotency_propagate_through_gc_path(
    monkeypatch: pytest.MonkeyPatch,
    tmp_path: pathlib.Path,
) -> None:
    upload, common = _import_modules()
    captured: dict[str, Any] = {}

    def fake_request(method: str, url: str, body: dict[str, Any] | None = None,
                     *, csrf: bool = True, timeout: float = 30.0) -> dict[str, Any]:
        captured["body"] = body
        return {"Receipt": {"Delivered": True, "FileID": "F1"}}

    monkeypatch.setattr(common, "_request", fake_request)
    monkeypatch.setattr(common, "look_up_binding", lambda _sid: _fake_binding())

    file_path = _make_file(tmp_path)
    upload.main([
        "--file", str(file_path),
        "--session", "gc-test-session",
        "--thread-ts", "1700000.000100",
        "--idempotency-key", "up-42",
        "--title", "Run 7",
        "--filename", "out.txt",
    ])
    body = captured["body"]
    assert body["reply_to_message_id"] == "1700000.000100"
    assert body["idempotency_key"] == "up-42"
    assert body["title"] == "Run 7"
    assert body["filename"] == "out.txt"


def _upload_thread_current(
    monkeypatch: pytest.MonkeyPatch,
    tmp_path: pathlib.Path,
    lookup: Any,
) -> dict[str, Any]:
    """Run `upload --thread-current` against a stubbed thread lookup."""
    upload, common = _import_modules()
    captured: dict[str, Any] = {}

    def fake_request(method: str, url: str, body: dict[str, Any] | None = None,
                     *, csrf: bool = True, timeout: float = 30.0) -> dict[str, Any]:
        captured["body"] = body
        return {"Receipt": {"Delivered": True, "FileID": "F2"}}

    monkeypatch.setattr(common, "_request", fake_request)
    monkeypatch.setattr(common, "look_up_binding", lambda _sid: _fake_binding())
    monkeypatch.setattr(
        common, "find_latest_inbound_thread_for_session", lookup)

    file_path = _make_file(tmp_path)
    upload.main([
        "--file", str(file_path),
        "--session", "gc-test-session",
        "--thread-current",
    ])
    return captured["body"]


def test_thread_current_unwraps_helper_tuple(
    monkeypatch: pytest.MonkeyPatch,
    tmp_path: pathlib.Path,
) -> None:
    """Regression for the gc-j8h live-smoke bug.

    The lookup returns a tuple; the upload script must extract the ts
    rather than passing the whole tuple as `thread_ts`. Without the
    unpack, gc rejects the request with a 422 because
    `reply_to_message_id` arrives on the wire as a list instead of a
    string.
    """
    body = _upload_thread_current(
        monkeypatch, tmp_path,
        lambda _sid: ("1777779766.848799", "", _fake_binding()))
    # Critical: a plain string, NOT the lookup tuple.
    assert body["reply_to_message_id"] == "1777779766.848799"
    assert isinstance(body["reply_to_message_id"], str)


def test_thread_current_anchors_at_thread_root(
    monkeypatch: pytest.MonkeyPatch,
    tmp_path: pathlib.Path,
) -> None:
    """`upload --thread-current` anchors at the ROOT ts of a thread-reply
    inbound, matching `reply-current --thread-current`.

    upload/help.md promises "same logic as `gc slack reply-current`". While
    upload consumed the mid-only wrapper, a thread-reply inbound anchored
    the upload at the child's own ts — Slack hangs threads off the parent,
    so the file stranded outside the thread the human was reading (gp-i62)
    and the parity claim was false.
    """
    body = _upload_thread_current(
        monkeypatch, tmp_path,
        lambda _sid: ("1786291407.960839", "1786250478.963679", _fake_binding()))
    # Fork rule since jg-vobf70 (65ba31ba): on the gc path the anchor is the
    # inbound's own message id (gc's reply_to_message_id contract resolves the
    # thread from its transcript entry); only the bindingless mention-only
    # path anchors at the thread root. Upstream #293 anchored at the root here.
    assert body["reply_to_message_id"] == "1786291407.960839"


def test_thread_current_unthreaded_uses_own_ts(
    monkeypatch: pytest.MonkeyPatch,
    tmp_path: pathlib.Path,
) -> None:
    """A plain (unthreaded) inbound still anchors the upload at its own ts."""
    body = _upload_thread_current(
        monkeypatch, tmp_path,
        lambda _sid: ("1786291407.960839", "", _fake_binding()))
    assert body["reply_to_message_id"] == "1786291407.960839"


# --------------------------------------------------------------------------
# Accidental-mrkdwn guard (gp-o42) — --initial-comment renders as mrkdwn
# beside the file, so tilde pairs would strike it through.
# --------------------------------------------------------------------------

_RUNWAY_LINE = "• Total out: ~$58.5k → *~$16.5k left on Sep 30* from a $75k start."


def _capture_upload(monkeypatch: pytest.MonkeyPatch) -> dict[str, Any]:
    upload, common = _import_modules()
    captured: dict[str, Any] = {}

    def fake_request(method: str, url: str, body: dict[str, Any] | None = None,
                     *, csrf: bool = True, timeout: float = 30.0) -> dict[str, Any]:
        captured["body"] = body
        return {"Receipt": {"Delivered": True, "FileID": "F7"}}

    monkeypatch.setattr(common, "_request", fake_request)
    monkeypatch.setattr(common, "look_up_binding", lambda _sid: _fake_binding())
    captured["upload"] = upload
    return captured


def test_initial_comment_is_guarded_by_default(
    monkeypatch: pytest.MonkeyPatch,
    tmp_path: pathlib.Path,
) -> None:
    import slack_mrkdwn  # type: ignore
    captured = _capture_upload(monkeypatch)

    exit_code = captured["upload"].main([
        "--file", str(_make_file(tmp_path)),
        "--session", "gc-test-session",
        "--initial-comment", _RUNWAY_LINE,
    ])
    assert exit_code == 0
    comment = captured["body"]["initial_comment"]
    assert "~" not in comment  # no pairable ASCII tilde reaches Slack
    assert comment == _RUNWAY_LINE.replace("~", slack_mrkdwn.TILDE_SUBSTITUTE)


def test_initial_comment_raw_flag_skips_the_guard(
    monkeypatch: pytest.MonkeyPatch,
    tmp_path: pathlib.Path,
) -> None:
    captured = _capture_upload(monkeypatch)

    exit_code = captured["upload"].main([
        "--file", str(_make_file(tmp_path)),
        "--session", "gc-test-session",
        "--initial-comment", _RUNWAY_LINE,
        "--raw",
    ])
    assert exit_code == 0
    assert captured["body"]["initial_comment"] == _RUNWAY_LINE


def test_via_adapter_branch_is_guarded_too(
    monkeypatch: pytest.MonkeyPatch,
    tmp_path: pathlib.Path,
) -> None:
    # Upload guards inline in main() rather than in a shared body loader,
    # and both --via branches read the one guarded variable. Pin the
    # adapter branch as well so a future refactor cannot guard only the
    # default path while the suite stays green.
    import slack_mrkdwn  # type: ignore
    captured = _capture_upload(monkeypatch)

    exit_code = captured["upload"].main([
        "--file", str(_make_file(tmp_path)),
        "--session", "gc-test-session",
        "--via", "adapter",
        "--initial-comment", _RUNWAY_LINE,
    ])
    assert exit_code == 0
    assert captured["body"]["initial_comment"] == \
        _RUNWAY_LINE.replace("~", slack_mrkdwn.TILDE_SUBSTITUTE)


# --- bindingless mode (--conversation-id), added for ci-ta49 / gp-8z7 -----
#
# Mirrors `gc slack publish-to-channel`: an explicit conversation id
# skips the extmsg-binding lookup and posts straight to the adapter's
# /publish-file, so sessions with no binding (mayor / chief-of-staff)
# can attach files to any channel.


def _forbid_binding_lookup(common, monkeypatch: pytest.MonkeyPatch) -> None:
    def _boom(_sid: str):
        raise AssertionError(
            "look_up_binding must not be called in bindingless mode")
    monkeypatch.setattr(common, "look_up_binding", _boom)


def test_conversation_id_posts_bindingless_via_adapter(
    monkeypatch: pytest.MonkeyPatch,
    tmp_path: pathlib.Path,
    capsys: pytest.CaptureFixture[str],
) -> None:
    upload, common = _import_modules()
    captured: dict[str, Any] = {}

    def fake_request(method: str, url: str, body: dict[str, Any] | None = None,
                     *, csrf: bool = True, timeout: float = 30.0) -> dict[str, Any]:
        captured["method"] = method
        captured["url"] = url
        captured["body"] = body
        return {"delivered": True, "file_id": "F0EVIDENCE"}

    monkeypatch.setattr(common, "_request", fake_request)
    _forbid_binding_lookup(common, monkeypatch)

    file_path = _make_file(tmp_path)
    exit_code = upload.main([
        "--file", str(file_path),
        "--session", "gc-mayor",
        "--conversation-id", "C0INCIDENT",
        "--initial-comment", "evidence photo",
    ])
    assert exit_code == 0
    assert captured["method"] == "POST"
    assert captured["url"].endswith("/publish-file")
    assert "/extmsg/" not in captured["url"]
    body = captured["body"]
    assert body["session_id"] == "gc-mayor"
    assert body["conversation"] == {
        "scope_id": "test-city",
        "provider": "slack",
        "account_id": "T0TESTWS",
        "conversation_id": "C0INCIDENT",
        "kind": "room",
    }
    assert body["initial_comment"] == "evidence photo"

    # Terse receipt by default (gp-9e7 item 4).
    out = json.loads(capsys.readouterr().out)
    assert out == {
        "delivered": True,
        "file_id": "F0EVIDENCE",
        "conversation_id": "C0INCIDENT",
    }


def test_conversation_id_kind_and_thread_ts_propagate(
    monkeypatch: pytest.MonkeyPatch,
    tmp_path: pathlib.Path,
) -> None:
    upload, common = _import_modules()
    captured: dict[str, Any] = {}

    def fake_request(method: str, url: str, body: dict[str, Any] | None = None,
                     *, csrf: bool = True, timeout: float = 30.0) -> dict[str, Any]:
        captured["body"] = body
        return {"delivered": True, "file_id": "F1"}

    monkeypatch.setattr(common, "_request", fake_request)
    _forbid_binding_lookup(common, monkeypatch)

    file_path = _make_file(tmp_path)
    exit_code = upload.main([
        "--file", str(file_path),
        "--session", "gc-mayor",
        "--conversation-id", "D0DMCHAN",
        "--kind", "dm",
        "--thread-ts", "1785000000.000200",
    ])
    assert exit_code == 0
    body = captured["body"]
    assert body["conversation"]["kind"] == "dm"
    assert body["reply_to_message_id"] == "1785000000.000200"


def test_conversation_id_delivered_false_exits_nonzero(
    monkeypatch: pytest.MonkeyPatch,
    tmp_path: pathlib.Path,
    capsys: pytest.CaptureFixture[str],
) -> None:
    """HTTP 200 + delivered=false must exit 1, like publish-to-channel."""
    upload, common = _import_modules()

    def fake_request(method: str, url: str, body: dict[str, Any] | None = None,
                     *, csrf: bool = True, timeout: float = 30.0) -> dict[str, Any]:
        return {"delivered": False, "failure_kind": "auth",
                "error": "missing_scope"}

    monkeypatch.setattr(common, "_request", fake_request)
    _forbid_binding_lookup(common, monkeypatch)

    file_path = _make_file(tmp_path)
    exit_code = upload.main([
        "--file", str(file_path),
        "--session", "gc-mayor",
        "--conversation-id", "C0INCIDENT",
    ])
    assert exit_code == 1
    err = capsys.readouterr().err
    assert "delivered=false" in err
    assert "failure_kind=auth" in err


def test_conversation_id_schema_mismatch_fails_closed(
    monkeypatch: pytest.MonkeyPatch,
    tmp_path: pathlib.Path,
    capsys: pytest.CaptureFixture[str],
) -> None:
    upload, common = _import_modules()

    def fake_request(method: str, url: str, body: dict[str, Any] | None = None,
                     *, csrf: bool = True, timeout: float = 30.0) -> dict[str, Any]:
        return {"some_other_field": "value"}

    monkeypatch.setattr(common, "_request", fake_request)
    _forbid_binding_lookup(common, monkeypatch)

    file_path = _make_file(tmp_path)
    exit_code = upload.main([
        "--file", str(file_path),
        "--session", "gc-mayor",
        "--conversation-id", "C0INCIDENT",
    ])
    assert exit_code == 1
    assert "schema_mismatch" in capsys.readouterr().err


def test_binding_path_receipt_still_not_gated(
    monkeypatch: pytest.MonkeyPatch,
    tmp_path: pathlib.Path,
) -> None:
    """Pins the legacy contract: without --conversation-id, upload prints
    the receipt and exits 0 even when delivered=false (documented
    fall-through for missing_scope). Changing that is out of scope for
    gp-8z7 — this test exists so a future change to it is deliberate."""
    upload, common = _import_modules()

    def fake_request(method: str, url: str, body: dict[str, Any] | None = None,
                     *, csrf: bool = True, timeout: float = 30.0) -> dict[str, Any]:
        return {"Receipt": {"Delivered": False, "FailureKind": "auth"}}

    monkeypatch.setattr(common, "_request", fake_request)
    monkeypatch.setattr(common, "look_up_binding", lambda _sid: _fake_binding())

    file_path = _make_file(tmp_path)
    exit_code = upload.main([
        "--file", str(file_path),
        "--session", "gc-test-session",
    ])
    assert exit_code == 0


def test_conversation_id_rejects_via_gc(tmp_path: pathlib.Path) -> None:
    upload, _ = _import_modules()
    file_path = _make_file(tmp_path)
    with pytest.raises(SystemExit) as exc:
        upload.main([
            "--file", str(file_path),
            "--conversation-id", "C0INCIDENT",
            "--via", "gc",
        ])
    assert "--via gc" in str(exc.value)


def test_conversation_id_rejects_thread_current(tmp_path: pathlib.Path) -> None:
    upload, _ = _import_modules()
    file_path = _make_file(tmp_path)
    with pytest.raises(SystemExit) as exc:
        upload.main([
            "--file", str(file_path),
            "--conversation-id", "C0INCIDENT",
            "--thread-current",
        ])
    assert "--thread-ts" in str(exc.value)


def test_kind_requires_conversation_id(tmp_path: pathlib.Path) -> None:
    upload, _ = _import_modules()
    file_path = _make_file(tmp_path)
    with pytest.raises(SystemExit) as exc:
        upload.main([
            "--file", str(file_path),
            "--kind", "dm",
        ])
    assert "--conversation-id" in str(exc.value)


def test_conversation_id_requires_workspace_id(
    monkeypatch: pytest.MonkeyPatch,
    tmp_path: pathlib.Path,
) -> None:
    upload, common = _import_modules()
    monkeypatch.setenv("SLACK_WORKSPACE_ID", "")
    _forbid_binding_lookup(common, monkeypatch)
    file_path = _make_file(tmp_path)
    with pytest.raises(SystemExit) as exc:
        upload.main([
            "--file", str(file_path),
            "--session", "gc-mayor",
            "--conversation-id", "C0INCIDENT",
        ])
    assert "SLACK_WORKSPACE_ID" in str(exc.value)


# --- two rooms on one session (gp-c1kg6) ----------------------------------
#
# Faked at the HTTP transport, so the real binding, event and transcript
# lookups run: the wrong room came from combining them.

_ROOM_1, _ROOM_2 = "C0ROOM1", "C0ROOM2"
_ROOM_TS = {_ROOM_1: "1700000001.000100", _ROOM_2: "1700000002.000200"}


def _two_room_transport(
    monkeypatch: pytest.MonkeyPatch,
    common: Any,
    *,
    bound_as: str,
    current_room: str | None,
) -> list[tuple[str, dict[str, Any]]]:
    """gc with both rooms bound to ``bound_as``, room 2 last; returns the POSTs."""
    def conversation(room: str) -> dict[str, str]:
        return {**_fake_binding(), "conversation_id": room}

    posts: list[tuple[str, dict[str, Any]]] = []

    def fake_request(method: str, url: str, body: dict[str, Any] | None = None,
                     *, csrf: bool = True, timeout: float = 30.0) -> dict[str, Any]:
        if method == "POST":
            posts.append((url, body or {}))
            return {"Receipt": {"Delivered": True, "FileID": "F1"}}
        parsed = urllib.parse.urlsplit(url)
        query = {k: v[0] for k, v in urllib.parse.parse_qs(parsed.query).items()}
        if parsed.path.endswith("/sessions"):
            return {"items": [{"id": "gc-test-session", "alias": "test-agent"}]}
        if parsed.path.endswith("/extmsg/bindings"):
            return {"items": [
                {"Status": "active", "Conversation": conversation(room)}
                for room in (_ROOM_1, _ROOM_2) if query["session_id"] == bound_as]}
        if parsed.path.endswith("/events"):
            return {"items": [] if current_room is None else [{
                "type": "extmsg.inbound", "ts": "2026-12-23T20:00:00Z",
                "payload": {"provider": "slack", "conversation_id": current_room,
                            "target_session": bound_as}}]}
        if parsed.path.endswith("/extmsg/transcript"):
            room = query["conversation_id"]
            return {"items": [{
                "Kind": "inbound", "ProviderMessageID": _ROOM_TS[room],
                "Conversation": conversation(room)}]}
        if parsed.path.endswith("/mention-only/deliveries"):
            return {"items": []}
        raise AssertionError(f"unexpected request: {method} {url}")

    monkeypatch.setattr(common, "_request", fake_request)
    return posts


@pytest.mark.parametrize("via", ["gc", "adapter"])
@pytest.mark.parametrize("current_room", [_ROOM_1, _ROOM_2])
def test_thread_current_uploads_to_the_current_turns_room(
    monkeypatch: pytest.MonkeyPatch,
    tmp_path: pathlib.Path,
    capsys: pytest.CaptureFixture[str],
    current_room: str,
    via: str,
) -> None:
    """The file goes to the turn's room, not to the room bound last."""
    upload, common = _import_modules()
    posts = _two_room_transport(
        monkeypatch, common, bound_as="gc-test-session", current_room=current_room)

    assert upload.main(["--file", str(_make_file(tmp_path)),
                        "--thread-current", "--via", via]) == 0
    assert len(posts) == 1
    url, body = posts[0]
    assert url.endswith("/extmsg/outbound-file" if via == "gc" else "/publish-file")
    assert body["conversation"] == {**_fake_binding(), "conversation_id": current_room}
    assert body["reply_to_message_id"] == _ROOM_TS[current_room]
    assert json.loads(capsys.readouterr().out)["conversation_id"] == current_room


@pytest.mark.parametrize("current_room", [_ROOM_1, _ROOM_2])
def test_thread_current_with_rooms_bound_by_agent_name_refuses(
    monkeypatch: pytest.MonkeyPatch,
    tmp_path: pathlib.Path,
    current_room: str,
) -> None:
    """Rooms bound by agent name leave the session with no binding of its own."""
    upload, common = _import_modules()
    posts = _two_room_transport(
        monkeypatch, common, bound_as="test-agent", current_room=current_room)

    with pytest.raises(SystemExit) as exc:
        upload.main(["--file", str(_make_file(tmp_path)), "--thread-current"])
    assert "no active extmsg binding" in str(exc.value)
    assert posts == []


def test_thread_current_without_a_current_turn_refuses(
    monkeypatch: pytest.MonkeyPatch,
    tmp_path: pathlib.Path,
) -> None:
    upload, common = _import_modules()
    posts = _two_room_transport(
        monkeypatch, common, bound_as="gc-test-session", current_room=None)

    with pytest.raises(SystemExit) as exc:
        upload.main(["--file", str(_make_file(tmp_path)), "--thread-current"])
    assert "no inbound to thread under" in str(exc.value)
    assert posts == []
