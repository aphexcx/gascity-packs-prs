"""Tests for seat own-app receipt metadata and fallback stderr notices (gp-bs9bt)."""

from __future__ import annotations

import json
import pathlib
import sys

import pytest

PACK_DIR = pathlib.Path(__file__).resolve().parent.parent
SCRIPTS_DIR = PACK_DIR / "scripts"
if str(SCRIPTS_DIR) not in sys.path:
    sys.path.insert(0, str(SCRIPTS_DIR))


def _load(mod_name: str):
    for name in (mod_name, "slack_intake_common"):
        sys.modules.pop(name, None)
    import slack_intake_common as common  # type: ignore
    mod = __import__(mod_name)
    return mod, common


def _fallback_receipt(err: str = "not_in_channel", *, file_id: str = "") -> dict:
    r: dict = {
        "delivered": True,
        "conversation": {"conversation_id": "C0123", "kind": "room"},
        "metadata": {
            "posted_as": "switchboard",
            "posted_app_id": "A0SWITCH01",
            "own_app": err,
            "own_app_agent": "boxes-intake",
        },
    }
    if file_id:
        r["file_id"] = file_id
    else:
        r["message_id"] = "1700.001"
    return r


def test_publish_to_channel_fallback_prints_plain_sentence_and_exits_zero(
    monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture[str]
) -> None:
    ptc_mod, common = _load("slack_chat_publish_to_channel")
    monkeypatch.setenv("SLACK_WORKSPACE_ID", "T0123")
    monkeypatch.setenv("GC_SESSION_ID", "ci-wisp-example")
    monkeypatch.setattr(
        common,
        "publish_to_channel_via_adapter",
        lambda **kwargs: _fallback_receipt("not_in_channel"),
    )

    rc = ptc_mod.main(["--conversation-id", "C0123", "--body", "hello"])
    captured = capsys.readouterr()
    assert rc == 0
    out = json.loads(captured.out)
    assert out["metadata"]["posted_as"] == "switchboard"
    assert out["metadata"]["posted_app_id"] == "A0SWITCH01"
    assert out["metadata"]["own_app"] == "not_in_channel"
    assert "posted on the mayor's app:" in captured.err
    assert "boxes-intake" in captured.err
    assert "C0123" in captured.err


def test_publish_fallback_prints_plain_sentence_and_exits_zero(
    monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture[str]
) -> None:
    publish_mod, common = _load("slack_chat_publish")
    monkeypatch.setenv("SLACK_WORKSPACE_ID", "T0123")
    monkeypatch.setenv("GC_SESSION_ID", "ci-wisp-example")
    monkeypatch.setattr(common, "gc_city_name", lambda: "city")
    monkeypatch.setattr(
        common,
        "look_up_binding",
        lambda sid: {
            "scope_id": "city",
            "provider": "slack",
            "account_id": "T0123",
            "conversation_id": "C0123",
            "kind": "room",
        },
    )
    monkeypatch.setattr(
        common,
        "publish_via_gc_outbound",
        lambda **kwargs: {"Receipt": _fallback_receipt("channel_not_found")},
    )

    rc = publish_mod.main(["--body", "hello"])
    captured = capsys.readouterr()
    assert rc == 0
    out = json.loads(captured.out)
    assert out["metadata"]["posted_as"] == "switchboard"
    assert out["metadata"]["own_app"] == "channel_not_found"
    assert "posted on the mayor's app:" in captured.err
    assert "boxes-intake" in captured.err
    assert "C0123" in captured.err


def test_reply_current_adapter_road_fallback_prints_plain_sentence_and_exits_zero(
    monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture[str]
) -> None:
    reply_mod, common = _load("slack_chat_reply_current")
    monkeypatch.setenv("SLACK_WORKSPACE_ID", "T0123")
    monkeypatch.setenv("GC_SESSION_ID", "ci-wisp-example")
    monkeypatch.delenv("GC_SESSION_NAME", raising=False)
    monkeypatch.setattr(common, "gc_city_name", lambda: "city")
    monkeypatch.setattr(common, "find_latest_inbound_thread_for_session", lambda sid: None)
    monkeypatch.setattr(
        common,
        "publish_via_adapter",
        lambda **kwargs: _fallback_receipt("not_in_channel"),
    )

    rc = reply_mod.main([
        "--conversation-id", "C0123",
        "--reply-to", "1700.000",
        "--via", "adapter",
        "--body", "reply",
    ])
    captured = capsys.readouterr()
    assert rc == 0
    out = json.loads(captured.out)
    assert out["metadata"]["posted_as"] == "switchboard"
    assert out["metadata"]["own_app"] == "not_in_channel"
    assert "posted on the mayor's app:" in captured.err
    assert "boxes-intake" in captured.err
    assert "C0123" in captured.err


def test_upload_missing_scope_fallback_prints_plain_sentence_and_exits_zero(
    tmp_path: pathlib.Path,
    monkeypatch: pytest.MonkeyPatch,
    capsys: pytest.CaptureFixture[str],
) -> None:
    upload_mod, common = _load("slack_chat_upload")
    sample = tmp_path / "note.txt"
    sample.write_text("hi", encoding="utf-8")
    monkeypatch.setenv("SLACK_WORKSPACE_ID", "T0123")
    monkeypatch.setenv("GC_SESSION_ID", "ci-wisp-example")
    monkeypatch.setattr(common, "gc_city_name", lambda: "city")
    monkeypatch.setattr(
        common,
        "upload_via_adapter",
        lambda **kwargs: _fallback_receipt("missing_scope", file_id="F_SW_1"),
    )

    rc = upload_mod.main(["--file", str(sample), "--conversation-id", "C0123"])
    captured = capsys.readouterr()
    assert rc == 0
    out = json.loads(captured.out)
    assert out["file_id"] == "F_SW_1"
    assert out["metadata"]["posted_as"] == "switchboard"
    assert out["metadata"]["own_app"] == "missing_scope"
    assert "posted on the mayor's app:" in captured.err
    assert "boxes-intake" in captured.err
    assert "missing_scope" in captured.err


def test_failed_session_lookup_is_said_and_exits_zero(
    monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture[str]
) -> None:
    ptc_mod, common = _load("slack_chat_publish_to_channel")
    monkeypatch.setenv("SLACK_WORKSPACE_ID", "T0123")
    monkeypatch.setenv("GC_SESSION_ID", "ci-wisp-example")
    receipt = _fallback_receipt("session_lookup_failed")
    del receipt["metadata"]["own_app_agent"]  # gc did not say who it is
    monkeypatch.setattr(common, "publish_to_channel_via_adapter", lambda **kwargs: receipt)

    assert ptc_mod.main(["--conversation-id", "C0123", "--body", "hello"]) == 0
    captured = capsys.readouterr()
    out = json.loads(captured.out)["metadata"]
    assert (out["posted_as"], out["own_app"]) == ("switchboard", "session_lookup_failed")
    assert "posted on the mayor's app: gc did not say in time which session this is" in captured.err
    # Said to any session gc did not name, so it must not claim an app exists.
    assert "if it has an app of its own" in captured.err


def test_own_app_success_prints_no_fallback_stderr(
    monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture[str]
) -> None:
    ptc_mod, common = _load("slack_chat_publish_to_channel")
    monkeypatch.setenv("SLACK_WORKSPACE_ID", "T0123")
    monkeypatch.setenv("GC_SESSION_ID", "ci-wisp-example")
    monkeypatch.setattr(
        common,
        "publish_to_channel_via_adapter",
        lambda **kwargs: {
            "delivered": True,
            "message_id": "1700.002",
            "metadata": {"posted_as": "boxes-intake", "posted_app_id": "A0BOXES01"},
        },
    )

    rc = ptc_mod.main(["--conversation-id", "C0123", "--body", "hello"])
    captured = capsys.readouterr()
    assert rc == 0
    out = json.loads(captured.out)
    assert out["metadata"] == {"posted_as": "boxes-intake", "posted_app_id": "A0BOXES01"}
    assert captured.err == ""
