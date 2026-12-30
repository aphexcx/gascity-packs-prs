"""Tests for find_latest_inbound_for_session's escalating scan windows.

The gc events endpoint returns events oldest-first with no descending
order, and ``limit`` keeps the OLDEST slice of the window — so the scan
starts narrow (a newest-slice view) and widens only when nothing
matched. These tests pin the window ladder, the wide-window fallback
for long-idle sessions, and the never-silent truncation warning.
"""

from __future__ import annotations

import pathlib
import sys
from typing import Any

import pytest

TESTS_DIR = pathlib.Path(__file__).resolve().parent
sys.path.insert(0, str(TESTS_DIR))

from gc_mock import GcMock  # type: ignore  # noqa: E402

PACK_DIR = TESTS_DIR.parent
SCRIPTS_DIR = PACK_DIR / "scripts"
sys.path.insert(0, str(SCRIPTS_DIR))


@pytest.fixture
def gc_mock() -> "GcMock":
    g = GcMock(city_name="test-city")
    yield g
    g.close()


@pytest.fixture(autouse=True)
def _isolate_env(
    monkeypatch: pytest.MonkeyPatch,
    tmp_path: pathlib.Path,
    gc_mock: "GcMock",
) -> None:
    monkeypatch.setenv("GC_API_BASE_URL", gc_mock.url)
    monkeypatch.setenv("GC_CITY_NAME", "test-city")
    monkeypatch.setenv("GC_CITY_PATH", str(tmp_path))
    monkeypatch.setenv("SLACK_WORKSPACE_ID", "T0TESTWS")
    monkeypatch.setenv("GC_SESSION_ID", "gc-test-session")
    # Ambient GC_SESSION_NAME (tests may run inside a gc session) must
    # not leak into the identity-candidate set.
    monkeypatch.delenv("GC_SESSION_NAME", raising=False)
    monkeypatch.delenv("GC_SLACK_ADAPTER_ENV", raising=False)


def _import_common():
    sys.modules.pop("slack_intake_common", None)
    import slack_intake_common  # type: ignore

    return slack_intake_common


def _events_calls(gc_mock: "GcMock") -> list[dict[str, str]]:
    return [c.query for c in gc_mock.calls() if c.path.endswith("/events")]


def test_recent_inbound_resolves_in_first_window(gc_mock: "GcMock") -> None:
    common = _import_common()
    gc_mock.register_inbound_event(
        target_session="gc-test-session", conversation_id="D0RECENT",
    )

    event = common.find_latest_inbound_for_session("gc-test-session")

    assert event is not None
    assert event["payload"]["conversation_id"] == "D0RECENT"
    calls = _events_calls(gc_mock)
    assert len(calls) == 1, f"expected single narrow-window query, got {calls}"
    assert calls[0].get("since") == common._INBOUND_SCAN_WINDOWS[0]


def test_old_inbound_found_via_widened_window(gc_mock: "GcMock") -> None:
    # Latest inbound is 3h old: outside 10m and 2h, inside 48h. The old
    # single-shot 2h scan returned None here and reply-current fell back
    # to a non-threaded channel publish.
    common = _import_common()
    gc_mock.register_inbound_event(
        target_session="gc-test-session",
        conversation_id="D0OVERNIGHT",
        age_seconds=3 * 3600,
    )

    event = common.find_latest_inbound_for_session("gc-test-session")

    assert event is not None
    assert event["payload"]["conversation_id"] == "D0OVERNIGHT"
    sinces = [c.get("since") for c in _events_calls(gc_mock)]
    assert sinces == list(common._INBOUND_SCAN_WINDOWS), (
        f"expected full ladder before the wide-window hit, got {sinces}"
    )


def test_no_inbound_returns_none_after_all_windows(gc_mock: "GcMock") -> None:
    common = _import_common()

    assert common.find_latest_inbound_for_session("gc-test-session") is None
    sinces = [c.get("since") for c in _events_calls(gc_mock)]
    assert sinces == list(common._INBOUND_SCAN_WINDOWS)


def test_latest_match_wins_within_a_window(gc_mock: "GcMock") -> None:
    common = _import_common()
    gc_mock.register_inbound_event(
        target_session="gc-test-session", conversation_id="D0OLDER", age_seconds=120,
    )
    gc_mock.register_inbound_event(
        target_session="other-session", conversation_id="D0NOISE", age_seconds=60,
    )
    gc_mock.register_inbound_event(
        target_session="gc-test-session", conversation_id="D0NEWEST", age_seconds=5,
    )

    event = common.find_latest_inbound_for_session("gc-test-session")

    assert event is not None
    assert event["payload"]["conversation_id"] == "D0NEWEST"


def test_name_bound_session_matched_via_gc_alias(gc_mock: "GcMock") -> None:
    # Name-bound sessions (gc slack bind <name>) produce inbound events
    # whose target_session is the NAME, while the calling environment
    # knows the session by GC_SESSION_ID. The lookup must resolve the
    # id's alias/session_name via GET /sessions and match on any of
    # them (hw-94w5k finding #2). The name counts, because gc's own record
    # gives it to the session's seat for good (gp-h9smd).
    common = _import_common()
    gc_mock.register_session(session_id="gc-test-session", alias="mayor", lasting="mayor")
    gc_mock.register_inbound_event(
        target_session="mayor", conversation_id="C0NAMED",
    )

    event = common.find_latest_inbound_for_session("gc-test-session")

    assert event is not None
    assert event["payload"]["conversation_id"] == "C0NAMED"


def test_name_bound_session_matched_via_env_name(
    gc_mock: "GcMock",
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # Even when gc's /sessions doesn't know the session (restart races,
    # restricted listing), GC_SESSION_NAME from the calling environment
    # still matches the name-carrying event. gc's record of the session
    # says that the name is its seat's: without that the line can be
    # another session's, and nothing is answered (gp-h9smd).
    common = _import_common()
    monkeypatch.setenv("GC_SESSION_NAME", "mayor")
    gc_mock.register_inbound_event(
        target_session="mayor", conversation_id="C0ENVNAME",
    )
    with pytest.raises(common.InboundOwnerUnknown):
        common.find_latest_inbound_for_session("gc-test-session")
    gc_mock.register_session(session_id="gc-test-session", lasting="mayor", listed=False)

    event = common.find_latest_inbound_for_session("gc-test-session")

    assert event is not None
    assert event["payload"]["conversation_id"] == "C0ENVNAME"


def test_explicit_other_session_ignores_ambient_env_name(
    gc_mock: "GcMock",
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # `--session <other>` must not inherit the CURRENT process's
    # GC_SESSION_NAME: a newer inbound targeting the ambient name would
    # otherwise win the scan and misroute the reply/reaction.
    common = _import_common()
    monkeypatch.setenv("GC_SESSION_NAME", "mayor")  # current session's name
    gc_mock.register_inbound_event(
        target_session="mayor", conversation_id="C0AMBIENT", age_seconds=5,
    )
    gc_mock.register_inbound_event(
        target_session="other-session", conversation_id="C0THEIRS", age_seconds=60,
    )

    event = common.find_latest_inbound_for_session("other-session")

    assert event is not None
    assert event["payload"]["conversation_id"] == "C0THEIRS", (
        "ambient GC_SESSION_NAME leaked into an explicit --session lookup"
    )


def test_identity_candidates_degrade_without_sessions_endpoint(
    gc_mock: "GcMock",
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # A gc build without GET /sessions (or a failing call) must degrade
    # to env-derived candidates, not raise out of the lookup.
    common = _import_common()

    real_gc_get = common.gc_get

    def failing_gc_get(path: str) -> dict[str, Any]:
        if path == "/sessions":
            raise common.GCAPIError("GET /sessions -> 404")
        return real_gc_get(path)

    monkeypatch.setattr(common, "gc_get", failing_gc_get)
    gc_mock.register_inbound_event(
        target_session="gc-test-session", conversation_id="D0FALLBACK",
    )

    event = common.find_latest_inbound_for_session("gc-test-session")

    assert event is not None
    assert event["payload"]["conversation_id"] == "D0FALLBACK"


def test_truncated_scan_warns_on_stderr(
    monkeypatch: pytest.MonkeyPatch,
    capsys: pytest.CaptureFixture[str],
) -> None:
    # The server reporting total > len(items) means the oldest-first
    # limit cut off the newest events — exactly the ones the scan is
    # after. That must never pass silently.
    common = _import_common()

    def fake_request(method: str, url: str, body: Any = None, **kwargs: Any) -> dict[str, Any]:
        return {"items": [], "total": 750}

    monkeypatch.setattr(common, "_request", fake_request)

    assert common.find_latest_inbound_for_session("gc-test-session") is None
    err = capsys.readouterr().err
    assert "truncated to 0/750" in err
    assert err.count("warning: inbound event scan") == len(common._INBOUND_SCAN_WINDOWS)


def test_thread_lookup_returns_root_for_threaded_inbound(gc_mock: "GcMock") -> None:
    # gp-i62: the transcript entry for a thread-reply inbound carries the
    # thread root in ReplyToMessageID (adapter stamps Slack's thread_ts
    # there). The full event→transcript chain must surface it so
    # reply-current can inherit the thread.
    common = _import_common()
    gc_mock.register_inbound_event(
        target_session="gc-test-session", conversation_id="C0THREADED",
    )
    gc_mock.register_transcript_entry(
        conversation_id="C0THREADED",
        provider_message_id="1700000200.000200",
        reply_to_message_id="1700000100.000100",
    )

    match = common.find_latest_inbound_thread_for_session("gc-test-session")

    assert match is not None
    mid, thread_root, conv = match
    assert mid == "1700000200.000200"
    assert thread_root == "1700000100.000100"
    assert conv["conversation_id"] == "C0THREADED"


def test_thread_lookup_returns_empty_root_for_plain_inbound(gc_mock: "GcMock") -> None:
    common = _import_common()
    gc_mock.register_inbound_event(
        target_session="gc-test-session", conversation_id="C0PLAIN",
    )
    gc_mock.register_transcript_entry(
        conversation_id="C0PLAIN",
        provider_message_id="1700000200.000200",
    )

    match = common.find_latest_inbound_thread_for_session("gc-test-session")

    assert match is not None
    mid, thread_root, conv = match
    assert mid == "1700000200.000200"
    assert thread_root == ""
    assert conv["conversation_id"] == "C0PLAIN"


# --- peer posts use the same reply-anchor lookup as human posts ------------


@pytest.mark.parametrize("peer_label", ["Synthetic Peer", "peer-bot Synthetic Peer"])
def test_peer_bot_event_can_be_latest_inbound(gc_mock: "GcMock", peer_label: str) -> None:
    common = _import_common()
    gc_mock.register_inbound_event(
        target_session="gc-test-session",
        conversation_id="C0HUMAN",
        actor="example",
        age_seconds=120,
    )
    gc_mock.register_inbound_event(
        target_session="gc-test-session",
        conversation_id="C0PEER",
        actor=peer_label,
        age_seconds=5,
    )

    event = common.find_latest_inbound_for_session("gc-test-session")

    assert event is not None
    assert event["payload"]["actor"] == peer_label
    assert event["payload"]["conversation_id"] == "C0PEER"


def test_reaction_event_never_wins_latest_inbound(gc_mock: "GcMock") -> None:
    # Same contract for reaction notifications (gp-by3): the adapter
    # stamps "reaction: <name>" as the Actor display name, and the
    # scan must anchor on the human message the reaction rode in after
    # — a reaction's provider id is an event_ts, not a postable ts.
    common = _import_common()
    gc_mock.register_inbound_event(
        target_session="gc-test-session",
        conversation_id="C0HUMAN",
        actor="example",
        age_seconds=120,
    )
    gc_mock.register_inbound_event(
        target_session="gc-test-session",
        conversation_id="C0HUMAN",
        actor="reaction: example",
        age_seconds=5,
    )

    event = common.find_latest_inbound_for_session("gc-test-session")

    assert event is not None
    assert event["payload"]["actor"] == "example"


def test_only_peer_bot_events_resolve_normally(gc_mock: "GcMock") -> None:
    common = _import_common()
    gc_mock.register_inbound_event(
        target_session="gc-test-session",
        conversation_id="C0PEERONLY",
        actor="peer-bot citadel",
    )

    event = common.find_latest_inbound_for_session("gc-test-session")
    assert event is not None
    assert event["payload"]["conversation_id"] == "C0PEERONLY"
    sinces = [c.get("since") for c in _events_calls(gc_mock)]
    assert sinces == [common._INBOUND_SCAN_WINDOWS[0]]


@pytest.mark.parametrize("peer_root", ["", "1786291400.000001"])
def test_thread_lookup_and_default_reply_use_latest_peer(gc_mock: "GcMock", peer_root: str) -> None:
    common = _import_common()
    gc_mock.register_inbound_event(
        target_session="gc-test-session", conversation_id="C0OTHER", actor="Synthetic Human", age_seconds=120,
    )
    gc_mock.register_inbound_event(
        target_session="gc-test-session", conversation_id="C0MIXED", actor="Synthetic Peer", age_seconds=5,
    )
    gc_mock.register_transcript_entry(
        conversation_id="C0MIXED",
        provider_message_id="1786291000.000100",
        reply_to_message_id="1786290000.000001",
        actor_display_name="example",
    )
    gc_mock.register_transcript_entry(
        conversation_id="C0MIXED",
        provider_message_id="1786291500.000200",
        reply_to_message_id=peer_root,
        actor_display_name="Synthetic Peer",
        actor_is_bot=True,
    )

    match = common.find_latest_inbound_thread_for_session("gc-test-session")

    assert match is not None
    mid, thread_root, conv = match
    assert mid == "1786291500.000200"
    assert thread_root == peer_root
    assert conv["conversation_id"] == "C0MIXED"

    # Exercise the command with the real event + transcript lookup chain;
    # the newer peer must not inherit the older human's unrelated thread.
    sys.modules.pop("slack_chat_reply_current", None)
    import slack_chat_reply_current as reply
    assert reply.main(["--session", "gc-test-session", "--body", "synthetic answer"]) == 0
    outbound = [c for c in gc_mock.calls() if c.method == "POST" and c.path.endswith("/extmsg/outbound")]
    assert len(outbound) == 1
    assert outbound[0].body["conversation"]["conversation_id"] == "C0MIXED"
    assert outbound[0].body.get("reply_to_message_id", "") == peer_root
