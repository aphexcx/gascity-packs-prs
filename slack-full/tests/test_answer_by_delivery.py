"""An answer follows a delivery by id (gp-h9smd).

A session answers "the newest line" without naming a conversation. The line counts as its own
when gc's record of it, or the adapter's note of the delivery, bears the session's id. A
record that gives only a name counts when such a note agrees, or when the name is the lasting
name that gc's own record gives the session's seat. Any other name can be another session's by
now. Then nothing is sent: not to that room, and not to an older one.
"""

from __future__ import annotations

import datetime
import pathlib
import sys
from typing import Any

import pytest

TESTS_DIR = pathlib.Path(__file__).resolve().parent
sys.path.insert(0, str(TESTS_DIR))

from gc_mock import GcMock  # type: ignore  # noqa: E402

SCRIPTS_DIR = TESTS_DIR.parent / "scripts"
sys.path.insert(0, str(SCRIPTS_DIR))

ME = "ci-2"


@pytest.fixture
def gc_mock() -> "GcMock":
    g = GcMock(city_name="test-city")
    yield g
    g.close()


@pytest.fixture(autouse=True)
def _env(monkeypatch: pytest.MonkeyPatch, tmp_path: pathlib.Path, gc_mock: "GcMock") -> None:
    monkeypatch.setenv("GC_API_BASE_URL", gc_mock.url)
    monkeypatch.setenv("GC_CITY_NAME", "test-city")
    monkeypatch.setenv("GC_CITY_PATH", str(tmp_path))
    monkeypatch.setenv("SLACK_WORKSPACE_ID", "T0TESTWS")
    monkeypatch.setenv("GC_SESSION_ID", ME)
    for name in ("GC_SESSION_NAME", "GC_SLACK_ADAPTER_ENV", "SLACK_ADAPTER_PUBLISH_URL"):
        monkeypatch.delenv(name, raising=False)


class Rig:
    """The scripts over the fake gc, with the adapter's log and gc's session records."""

    def __init__(self, monkeypatch: pytest.MonkeyPatch, gc_mock: "GcMock") -> None:
        sys.modules.pop("slack_intake_common", None)
        sys.modules.pop("slack_chat_reply_current", None)
        import slack_chat_reply_current as reply  # type: ignore
        import slack_intake_common as common  # type: ignore

        reply.common = common
        self.common, self.reply, self.gc = common, reply, gc_mock
        self.items: list[dict[str, Any]] = []
        self.copies: list[dict[str, Any]] = []

        def adapter_json(method: str, path: str, body: Any = None) -> dict[str, Any]:
            if path == "/mention-only/deliveries?session_id=" + ME:
                return {"items": self.items, "room_copies": self.copies}
            return {"items": []}

        monkeypatch.setattr(common, "_adapter_json", adapter_json)

    def session(self, alias: str, lasting: str = "", name: str = "") -> None:
        self.gc.register_session(session_id=ME, alias=alias, session_name=name, lasting=lasting)

    def line(self, target: str, room: str, age: int, agent: str = "") -> None:
        self.gc.register_inbound_event(target_session=target, conversation_id=room, age_seconds=age)
        event = self.gc._inbound_events[-1]
        event["ts"] = (datetime.datetime.now(datetime.timezone.utc) - datetime.timedelta(seconds=age)).isoformat()
        if agent:
            event["payload"]["target_agent"] = agent

    def copy(self, room: str, age: int, took: int = 1) -> None:
        now = datetime.datetime.now(datetime.timezone.utc)
        self.copies.insert(0, {"session_id": ME, "id": ME, "channel_id": room, "ts": "1700000000.000100", "reason": "room",
                               "sent_at": (now - datetime.timedelta(seconds=age)).isoformat(),
                               "received_at": (now - datetime.timedelta(seconds=age - took)).isoformat()})

    def room(self) -> str | None:
        event = self.common.find_latest_inbound_for_session(ME)
        return event["payload"]["conversation_id"] if event else None


@pytest.fixture
def rig(monkeypatch: pytest.MonkeyPatch, gc_mock: "GcMock") -> Rig:
    return Rig(monkeypatch, gc_mock)


def test_a_name_that_moved_gives_no_room(rig: Rig) -> None:
    # The room is bound by the name "desk", another session's when the line came. This session
    # got the name later, and has had an older line of its own in another room.
    rig.session("desk", lasting="planner")
    rig.line(ME, "C0MINE", age=300)
    rig.line("desk", "C0THEIRS", age=60)
    with pytest.raises(rig.common.InboundOwnerUnknown):
        rig.room()


def test_the_reply_command_sends_nothing(rig: Rig, monkeypatch: pytest.MonkeyPatch, tmp_path: pathlib.Path) -> None:
    rig.session("desk", lasting="planner")
    rig.line(ME, "C0MINE", age=300)
    rig.line("desk", "C0THEIRS", age=60)
    sent: list[Any] = []
    monkeypatch.setattr(rig.common, "publish_via_gc_outbound", lambda **kw: sent.append(kw) or {})
    monkeypatch.setattr(rig.common, "publish_via_adapter", lambda **kw: sent.append(kw) or {})
    body = tmp_path / "body.txt"
    body.write_text("an answer")
    with pytest.raises(SystemExit) as refused:
        rig.reply.main(["--body-file", str(body)])
    assert "--conversation-id" in str(refused.value)
    assert "C0THEIRS" not in str(refused.value) and "C0MINE" not in str(refused.value)
    assert sent == []


def test_a_conversation_that_is_named_keeps_its_thread(
        rig: Rig, monkeypatch: pytest.MonkeyPatch, tmp_path: pathlib.Path, capsys: pytest.CaptureFixture) -> None:
    # The caller says where the answer goes. Whom the line went to decides nothing then, and the
    # answer goes into the thread of the room's newest line, as it does for every room.
    rig.session("desk", lasting="planner")
    rig.line("desk", "C0NAMED", age=60)
    rig.gc.register_transcript_entry(conversation_id="C0NAMED", provider_message_id="2.000", reply_to_message_id="1.000")
    sent: list[Any] = []
    monkeypatch.setattr(rig.common, "publish_via_gc_outbound", lambda **kw: sent.append(kw) or {"Receipt": {"Delivered": True}})
    body = tmp_path / "body.txt"
    body.write_text("an answer")
    assert rig.reply.main(["--conversation-id", "C0NAMED", "--body-file", str(body)]) == 0
    assert [(kw["conversation_id"], kw["reply_to_message_id"]) for kw in sent] == [("C0NAMED", "1.000")]
    assert "Nothing is sent" not in capsys.readouterr().err


@pytest.mark.parametrize("command, args", [("slack_chat_react", ["--emoji", "eyes"]), ("slack_chat_upload", ["--thread-current", "--file"])])
def test_the_other_commands_send_nothing(rig: Rig, monkeypatch: pytest.MonkeyPatch, tmp_path: pathlib.Path, command: str, args: list[str]) -> None:
    sys.modules.pop(command, None)
    other = __import__(command)
    monkeypatch.setattr(other, "common", rig.common)
    for sender in ("react_via_adapter", "publish_file_via_adapter", "publish_via_gc_outbound"):
        monkeypatch.setattr(rig.common, sender, lambda *a, **kw: pytest.fail("something was sent"), raising=False)
    if args[-1] == "--file":
        (tmp_path / "shot.png").write_bytes(b"png")
        args = [*args, str(tmp_path / "shot.png")]
    rig.session("desk", lasting="planner")
    rig.line(ME, "C0MINE", age=300)
    rig.line("desk", "C0THEIRS", age=60)
    with pytest.raises(SystemExit) as refused:
        other.main(args)
    assert "--conversation-id" in str(refused.value)


def test_a_note_by_the_id_settles_it(rig: Rig) -> None:
    rig.session("desk", lasting="planner")
    rig.line("desk", "C0MINE", age=60)
    rig.copy("C0MINE", age=61, took=2)
    assert rig.room() == "C0MINE"


@pytest.mark.parametrize("room, age", [("C0OTHER", 61), ("C0MINE", 400)])
def test_a_note_of_another_line_does_not(rig: Rig, room: str, age: int) -> None:
    rig.session("desk", lasting="planner")
    rig.line("desk", "C0MINE", age=60)
    rig.copy(room, age=age, took=2)
    with pytest.raises(rig.common.GCAPIError):
        rig.room()


def test_the_seats_lasting_name_counts(rig: Rig) -> None:
    rig.session("planner", lasting="planner")
    rig.line("planner", "C0MINE", age=60)
    assert rig.room() == "C0MINE"


@pytest.mark.parametrize("target, agent", [("teams__it", ""), ("teams.it", ""), ("", "teams__it"), ("", "teams.it")])
def test_a_seat_with_a_dot_in_its_name(rig: Rig, target: str, agent: str) -> None:
    # gc runs the seat "teams.it" as "teams__it". A room can be bound by either.
    rig.session("teams__it", lasting="teams.it", name="teams__it")
    rig.line(target, "C0MINE", age=60, agent=agent)
    assert rig.room() == "C0MINE"


def test_a_room_that_is_bound_to_the_seat(rig: Rig) -> None:
    # gc's record of such a line has no session and the seat's name as the agent. It is newer
    # than the line that came by the id.
    rig.session("planner", lasting="planner")
    rig.line(ME, "C0OLDER", age=300)
    rig.line("", "C0MINE", age=60, agent="planner")
    assert rig.room() == "C0MINE"


def test_the_id_counts_while_gc_says_nothing_of_the_seat(rig: Rig) -> None:
    rig.session("planner", lasting="planner")
    rig.gc.records_down = True
    rig.line(ME, "C0MINE", age=60)
    assert rig.room() == "C0MINE"
    rig.line("planner", "C0LATER", age=5)
    with pytest.raises(rig.common.GCAPIError):  # nobody can say whose the name was
        rig.room()


@pytest.mark.parametrize("item, counts", [
    ({"session_id": ME}, True),
    ({"session_id": "desk", "id": ME}, True),
    ({"session_id": "planner"}, True),
    ({"session_id": "desk"}, False),
    ({"session_id": "desk", "id": "ci-1"}, False),
])
def test_a_listeners_delivery(rig: Rig, item: dict[str, Any], counts: bool) -> None:
    rig.session("desk", lasting="planner", name="desk-main")
    rig.line(ME, "C0OLDER", age=300)
    now = datetime.datetime.now(datetime.timezone.utc).isoformat()
    rig.items = [{"channel_id": "C0LISTENED", "ts": "1700000000.000200", "reason": "handle", "received_at": now, **item}]
    if counts:
        assert rig.room() == "C0LISTENED"
        return
    with pytest.raises(rig.common.GCAPIError):
        rig.room()


def test_a_session_that_is_called_by_its_name(rig: Rig) -> None:
    # --session takes a name too. It is the session that has the name now.
    rig.session("desk", lasting="planner")
    rig.line("desk", "C0THEIRS", age=60)
    with pytest.raises(rig.common.GCAPIError):
        rig.common.find_latest_inbound_for_session("desk")
    rig.line(ME, "C0MINE", age=5)
    event = rig.common.find_latest_inbound_for_session("desk")
    assert event is not None and event["payload"]["conversation_id"] == "C0MINE"
