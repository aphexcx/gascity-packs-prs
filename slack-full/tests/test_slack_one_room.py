"""A command that names no room acts only where one room alone can be meant (gp-0c48l).

``upload``, a bare ``react``, an implicit ``reply-current`` and ``delegate``
refuse when lines of more than one room or direct message reached the session, or
were tried, in the last 4 hours. They used to pick the latest line, and an
order of deliveries was found twice in which that was the wrong room.
"""

from __future__ import annotations

import datetime
import json
import os
import re
import time
import urllib.parse

import pytest

from test_seat_channel_turn import SEAT_TOKEN, city, record_posts  # noqa: F401

BOUND, LANE, SEAT, DM = "C0BOUND", "C0LANE", "C0SEATOPEN", "D0OLLIEDM"
TS = {BOUND: "1700000000.001000", LANE: "1700000000.002000", SEAT: "1700000000.003000",
      DM: "1700000000.004000", "C0FOURTH": "1700000000.005000", "C0FIFTH": "1700000000.006000"}
REF = {room: f"gct-{n:020x}" for n, room in enumerate(TS)}
SECRET = "the words of a customer"


def ago(minutes: float) -> str:
    at = datetime.datetime.now(datetime.timezone.utc) - datetime.timedelta(minutes=minutes)
    return at.isoformat().replace("+00:00", "Z")


class Session:
    """What ollie's session heard, by each road, and what its commands sent."""

    def __init__(self, outbound, monkeypatch, tmp_path):
        self.outbound, self.events, self.records, self.sent = outbound, [], [], []
        self.file = tmp_path / "report.pdf"
        self.file.write_bytes(b"made up")
        self.posts = record_posts(monkeypatch, outbound)
        self.log_fails = ""  # what the adapter answers in place of the lane's records

    # --- the roads a line comes by; minutes is how long ago ---

    def bound(self, room=BOUND, *, minutes, provider="slack", session="ollie-dm"):
        """gc's own binding."""
        self.events.append((minutes, {"type": "extmsg.inbound", "ts": ago(minutes), "payload": {
            "provider": provider, "conversation_id": room, "target_session": session}}))

    def lane(self, room=LANE, *, minutes, posted=None, **more):
        """The mention-only lane. posted: gc took it only then. provisional: gc
        did not take it yet, or nobody knows."""
        self.records.append({"session_id": "ollie-dm", "channel_id": room, "ts": TS[room], "thread_ts": "",
                             "reason": "bot_mention", "received_at": ago(minutes),
                             **({} if posted is None else {"posted_at": ago(posted)}), **more})

    def turn(self, room=SEAT, *, minutes, kind="seat_channel", pointer=True, tried=None, session="ollie-dm", **more):
        """A company line. pointer=False: no pointer names it. tried: its last
        try, where that is not the first."""
        turn = {"schema_version": 1, "turn_ref": REF[room], "session": session, "receipt_id": "in-" + room,
                "team_id": "T0AAAAAAA", "channel_id": room, "ts": TS[room], "room": "",
                "kind": kind, "thread_root_ts": TS[room], "agent": "ollie",
                "owner_app_id": "A0AAAAAA1", "delivered_at": ago(minutes)[:19] + "Z"}
        if kind == "ambient":
            turn.update(room="team", owner_app_id="")
        turn.update(more)
        folder = self.outbound.turns_dir()
        paths = [folder / "by-ref" / f"{REF[room]}.json"]
        if pointer:
            paths.append((folder / kind if kind != "ambient" else folder) / f"{session}.json")
        for path in paths:
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(json.dumps(turn))
        at = time.time() - 60 * (minutes if tried is None else tried)
        os.utime(paths[0], (at, at))

    # --- the commands ---

    def run(self, command: str, *argv: str) -> int:
        name, *flags = command.split()
        if name == "upload":
            import slack_chat_upload as module
            flags += ["--file", str(self.file)]
        elif name == "react":
            import slack_chat_react as module
        elif name == "delegate":
            flags = ["delegate", "--to", "riley", "--body", "please check", *flags]
            module = self.outbound
        else:
            import slack_chat_reply_current as module
            flags += ["--body", "here it is"]
        return module.main([*flags, *argv])

    def refused(self, capsys, command: str, *argv: str) -> str:
        """The one line the command says when it refuses; nothing was sent."""
        capsys.readouterr()
        try:
            code = self.run(command, *argv)
            said = capsys.readouterr().err.removeprefix("error: ")
        except SystemExit as stop:
            code, said = 1, str(stop)
        assert (code, self.sent, self.posts) == (1, [], []), said
        said = said.strip()
        assert "\n" not in said and SECRET not in said
        return said


@pytest.fixture
def session(city, monkeypatch, tmp_path):  # noqa: F811
    monkeypatch.setenv("GC_SESSION_NAME", "ollie-dm")
    monkeypatch.setenv("GC_SESSION_ID", "ci-wisp-made-up")
    import slack_intake_common as common
    s = Session(city, monkeypatch, tmp_path)

    def gc(method, url, body=None, **_k):
        if method == "POST":
            conv = body.get("conversation") or body
            if "/extmsg/outbound" in url and conv["conversation_id"] != BOUND:
                return {"Receipt": {"Delivered": False, "FailureKind": "auth"}}  # gc holds no binding for it
            s.sent.append((conv["conversation_id"], body.get("reply_to_message_id") or body.get("thread_ts") or ""))
            return {"Receipt": {"Delivered": True, "MessageID": "1700000000.009000"}, "delivered": True,
                    "message_id": "1700000000.009000"}
        query = dict(urllib.parse.parse_qsl(urllib.parse.urlsplit(url).query))
        if "/events?" in url:
            number, unit = re.fullmatch(r"(\d+)([mh])", query["since"]).groups()
            window = int(number) * {"m": 1, "h": 60}[unit]
            items = [e for m, e in sorted(s.events, key=lambda e: -e[0]) if m < window]
            return {"items": items[:int(query["limit"])], "total": len(items)}  # gc cuts the newest off
        if "/sessions" in url:
            return {"items": [{"id": "ci-wisp-made-up", "session_name": "ollie-dm"}]}
        if "/extmsg/transcript" in url:
            room = query["conversation_id"]
            return {"items": [{"Kind": "inbound", "ProviderMessageID": TS[room], "ReplyToMessageID": "",
                               "Text": SECRET, "Conversation": {"ConversationID": room, "Kind": "room"}}]}
        if "/extmsg/bindings" in url:
            return {"items": [{"Status": "active", "Conversation": {
                "scope_id": "test-city", "provider": "slack", "account_id": "T0AAAAAAA",
                "conversation_id": BOUND, "kind": "room"}}]}
        if "/mention-only/deliveries" in url and s.log_fails:
            raise common.GCAPIError(f"GET {url} {s.log_fails}")
        if "/mention-only/deliveries" in url:
            return {"items": s.records if query["session_id"] == "ollie-dm" else []}
        if "/mention-only" in url:
            return {"channels": {}}
        raise AssertionError(url)

    monkeypatch.setattr(common, "_request", gc)
    monkeypatch.setattr(common, "look_up_binding", lambda _sid: {
        "scope_id": "test-city", "provider": "slack", "account_id": "T0AAAAAAA",
        "conversation_id": BOUND, "kind": "room"})
    monkeypatch.setattr(common, "react_via_adapter", lambda **k: (
        s.sent.append((k["conversation_id"], k["message_id"])), {"delivered": True})[1])
    return s


GUESSING = ["upload --thread-current", "react", "react --current", "reply-current", "reply-current --thread-current"]


def shown(room: str, command: str) -> str:
    """What names a company line: a reply takes its reference, the others its room."""
    return REF[room] if command.startswith(("reply", "delegate")) else room


# --- the two orders of events in which the latest line was the wrong one ------

@pytest.mark.parametrize("command", GUESSING)
def test_a_line_gc_took_behind_a_running_turn_does_not_draw_the_command(session, capsys, command) -> None:
    # gc refuses the public line, a private one arrives, then gc takes the public
    # one behind the running turn. The session is still answering the private one.
    session.lane(minutes=5, posted=2)
    session.turn(DM, kind="dm", minutes=4)
    said = session.refused(capsys, command)
    assert LANE in said and shown(DM, command) in said


@pytest.mark.parametrize("command", GUESSING)
def test_a_line_taken_back_does_not_uncover_an_older_room(session, capsys, command) -> None:
    # The session answers a direct message. gc refuses a newer line of another
    # channel, and the command must not fall back to the room of the oldest line.
    session.bound(minutes=10)
    session.turn(DM, kind="dm", minutes=5)
    session.turn(SEAT, minutes=4, pointer=False)
    said = session.refused(capsys, command)
    assert BOUND in said and shown(DM, command) in said


@pytest.mark.parametrize("command", [*GUESSING, "upload"])
@pytest.mark.parametrize("road", ["bound", "lane"])
def test_a_long_answer_is_not_sent_to_the_room_that_wrote_in_between(session, capsys, command, road) -> None:
    # 35 minutes of work on the line of one room, and a line of another room in
    # minute 33.
    session.turn(SEAT, minutes=35)
    getattr(session, road)(minutes=2)
    said = session.refused(capsys, command)
    assert shown(SEAT, command) in said and {"bound": BOUND, "lane": LANE}[road] in said


# --- the refusal ----------------------------------------------------------------

@pytest.mark.parametrize("command, rooms", [
    ("upload --thread-current", [f"--conversation-id {BOUND} --thread-ts {TS[BOUND]}",
                                 f"--conversation-id {LANE} --thread-ts {TS[LANE]}",
                                 f"--conversation-id {DM} --kind dm"]),
    ("upload", [f"--conversation-id {BOUND} --thread-ts {TS[BOUND]}",
                f"--conversation-id {LANE} --thread-ts {TS[LANE]}", f"--conversation-id {DM} --kind dm"]),
    ("react", [f"--conversation-id {room} --message-id {TS[room]}" for room in (BOUND, LANE, DM)]),
    *((reply, [f"--conversation-id {BOUND} --turn-ts {TS[BOUND]}", f"--conversation-id {LANE} --turn-ts {TS[LANE]} --via adapter",
               f"--turn-ref {REF[DM]}"]) for reply in ("reply-current", "reply-current --thread-current", "reply-current --no-thread")),
])
def test_the_refusal_names_each_room_in_the_form_the_command_takes(session, capsys, command, rooms) -> None:
    session.bound(minutes=9)
    session.lane(minutes=6)
    session.turn(DM, kind="dm", minutes=3)
    said = session.refused(capsys, command)
    assert "nothing was sent" in said
    places = [said.index(room) for room in rooms]
    assert places == sorted(places, reverse=True), "newest first"
    # What it says works in each room, also in one that gc holds no binding for.
    again = command.replace(" --thread-current", "") if command.startswith("upload") else command
    threaded = not command.startswith("reply") or "--thread-current" in command
    for room, flags in zip((BOUND, LANE), rooms):
        session.sent.clear()
        assert session.run(again, *flags.split()) == 0
        assert session.sent == [(room, TS[room] if threaded else "")]


def test_the_refusal_of_a_reply_with_a_kind_says_to_leave_it_out(session, capsys) -> None:
    session.lane(minutes=6)
    session.turn(DM, kind="dm", minutes=3)
    assert "without --kind and with" in session.refused(capsys, "reply-current --kind dm")


def test_the_refusal_threads_no_direct_message(session, capsys) -> None:
    session.lane(minutes=6)
    session.turn(DM, kind="dm", minutes=3)
    assert f"--conversation-id {DM} --kind dm (heard " in session.refused(capsys, "upload --thread-current")
    session.turn(DM, kind="dm", minutes=2, thread_root_ts="1700000000.000300")
    assert f"{DM} --kind dm --thread-ts 1700000000.000300 (" in session.refused(capsys, "upload --thread-current")


@pytest.mark.parametrize("command", [*GUESSING, f"reply-current --reply-to {TS[SEAT]}"])
def test_the_refusal_names_rooms_that_only_the_seats_app_heard(session, capsys, command) -> None:
    session.turn("C0FOURTH", minutes=4)
    session.turn(SEAT, minutes=3)
    said = session.refused(capsys, command)
    assert "nothing was sent" in said and shown(SEAT, command) in said and shown("C0FOURTH", command) in said


def test_the_refusal_anchors_at_the_root_of_a_thread(session, capsys) -> None:
    session.lane(minutes=6, thread_ts="1700000000.000100")
    session.turn(SEAT, minutes=3, thread_root_ts="1700000000.000200")
    said = session.refused(capsys, "upload --thread-current")
    assert f"{LANE} --thread-ts 1700000000.000100" in said and f"{SEAT} --thread-ts 1700000000.000200" in said


def test_the_refusal_names_three_rooms_and_counts_the_rest(session, capsys) -> None:
    rooms = ["C0FIFTH", "C0FOURTH", SEAT, LANE, BOUND]
    for minutes, room in enumerate(rooms, 1):
        session.lane(room, minutes=minutes)
    said = session.refused(capsys, "react")
    assert [room in said for room in rooms] == [True] * 3 + [False] * 2
    assert "2 more" in said


def test_a_delegation_without_its_reference_names_no_guessed_turn(session, capsys) -> None:
    session.turn("C0FOURTH", kind="ambient", minutes=5)
    session.turn(SEAT, minutes=3)
    said = session.refused(capsys, "delegate")
    assert f"--turn-ref {REF['C0FOURTH']}" in said and f"--turn-ref {REF[SEAT]}" in said


# --- which lines count ------------------------------------------------------------

@pytest.mark.parametrize("command", GUESSING)
def test_a_line_that_is_still_being_tried_counts(session, capsys, command) -> None:
    session.bound(minutes=6)
    session.lane(minutes=3, provisional=True)
    assert LANE in session.refused(capsys, command)


@pytest.mark.parametrize("command", [*GUESSING, "upload"])
def test_a_command_stops_when_the_lanes_records_cannot_be_read(session, capsys, command) -> None:
    session.bound(minutes=6)
    session.log_fails = "failed: timed out"
    assert "cannot tell" in session.refused(capsys, command)
    session.log_fails = "-> 404: no such route"  # an adapter without the lane
    assert session.run(command) == 0
    assert [room for room, _ in session.sent] == [BOUND]


@pytest.mark.parametrize("command", GUESSING)
def test_a_line_counts_from_its_last_try(session, capsys, command) -> None:
    session.turn(SEAT, minutes=300, tried=2, pointer=False)
    session.bound(minutes=5)
    assert shown(SEAT, command) in session.refused(capsys, command)


@pytest.mark.parametrize("command", ["upload --thread-current", "react"])
@pytest.mark.parametrize("name, on_file", [("packs/ollie-dm", "packs/ollie-dm"), ("ollie__dm", "ollie.dm")])
def test_a_line_is_found_under_every_name_of_the_session(session, capsys, monkeypatch, command, name, on_file) -> None:
    session.bound(minutes=5)
    session.turn(SEAT, minutes=2, pointer=False, session=on_file)
    monkeypatch.setenv("GC_SESSION_NAME", name)
    assert SEAT in session.refused(capsys, command)


@pytest.mark.parametrize("caller", ["another session, for the seat", "the seat, without its name"])
@pytest.mark.parametrize("command", ["upload --thread-current", "react"])
def test_the_rule_holds_whoever_runs_the_command(session, capsys, monkeypatch, command, caller) -> None:
    session.bound(minutes=5)
    session.turn(SEAT, minutes=2)
    if caller == "the seat, without its name":
        monkeypatch.delenv("GC_SESSION_NAME")
        assert SEAT in session.refused(capsys, command)
    else:
        monkeypatch.setenv("GC_SESSION_NAME", "riley-room")
        monkeypatch.setenv("GC_SESSION_ID", "ci-wisp-another")
        assert SEAT in session.refused(capsys, command, "--session", "ci-wisp-made-up")


@pytest.mark.parametrize("command", ["upload --thread-current", "react", "reply-current"])
def test_a_line_of_somebody_else_does_not_count(session, command) -> None:
    session.bound("spaces/AAAA", minutes=6, provider="gchat")
    session.bound(minutes=5)
    session.bound(LANE, minutes=4, session="riley-room")
    session.turn(SEAT, minutes=3, session="riley-room")
    session.turn("C0FOURTH", minutes=3, pointer=False, city="another-city")
    assert session.run(command) == 0
    assert [room for room, _ in session.sent] == [BOUND]


# --- one room alone, a room that is named, and time -------------------------------

@pytest.mark.parametrize("command, anchored", [("upload --thread-current", True), ("upload", False), ("react", True),
                                               ("reply-current", False), ("reply-current --thread-current", True)])
@pytest.mark.parametrize("road, room", [("bound", BOUND), ("lane", LANE)])
def test_one_room_alone_works_as_before(session, capsys, command, anchored, road, room) -> None:
    getattr(session, road)(minutes=5)
    getattr(session, road)(minutes=2)
    if (command, road) == ("upload", "lane"):
        # It goes to the room the session is bound to: that is a second one.
        said = session.refused(capsys, command)
        assert BOUND in said and LANE in said
        return
    assert session.run(command) == 0
    assert session.sent == [(room, TS[room] if anchored else "")]


@pytest.mark.parametrize("command", GUESSING)
def test_an_older_room_is_not_taken_for_the_one_that_was_heard(session, capsys, command) -> None:
    # One room alone, and the command would go to another one by itself.
    session.bound(minutes=250)
    session.turn(SEAT, minutes=3, pointer=False)
    said = session.refused(capsys, command)
    assert BOUND in said and shown(SEAT, command) in said


def test_a_reply_is_not_sent_for_an_older_private_turn(session, capsys) -> None:
    session.turn(DM, kind="dm", minutes=300)
    session.bound(minutes=3)
    said = session.refused(capsys, "reply-current")
    assert BOUND in said and REF[DM] in said


def test_a_reply_to_the_one_company_turn_still_asks_for_its_reference(session, capsys) -> None:
    session.turn(SEAT, minutes=2)
    assert f"--turn-ref {REF[SEAT]}" in session.refused(capsys, "reply-current")


@pytest.mark.parametrize("command", [
    f"upload --conversation-id {LANE} --thread-ts 1700000000.000500",
    f"react --conversation-id {LANE} --message-id 1700000000.000500",
    f"reply-current --conversation-id {LANE} --reply-to 1700000000.000500"])
def test_a_command_that_names_its_room_is_not_touched(session, monkeypatch, command) -> None:
    import slack_intake_common as common
    monkeypatch.setattr(common, "session_is_mention_only_in", lambda *_a: True)
    session.bound(minutes=4)
    session.lane(minutes=3)
    session.turn(SEAT, minutes=2)
    assert session.run(command) == 0
    assert session.sent == [(LANE, "1700000000.000500")]


def test_a_reply_with_its_turn_reference_is_not_touched(session) -> None:
    session.bound(minutes=2)
    session.turn(SEAT, minutes=3)
    session.turn(DM, kind="dm", minutes=1)
    assert session.run(f"reply-current --turn-ref {REF[SEAT]}") == 0
    assert [(p["token"], p["channel"], p["thread_ts"]) for p in session.posts] == [(SEAT_TOKEN, SEAT, TS[SEAT])]


def test_a_reply_that_names_the_line_by_its_ts_is_not_touched(session, monkeypatch) -> None:
    import slack_intake_common as common
    monkeypatch.setattr(common, "session_is_mention_only_in", lambda *_a: True)
    session.lane(minutes=5)
    session.turn(SEAT, minutes=2)
    assert session.run(f"reply-current --turn-ts {TS[LANE]} --thread-current") == 0
    assert session.sent == [(LANE, TS[LANE])]


@pytest.mark.parametrize("command", GUESSING)
def test_the_other_room_counts_for_four_hours(session, capsys, command) -> None:
    session.turn(SEAT, minutes=239.5, pointer=False)
    session.lane(minutes=1)
    assert shown(SEAT, command) in session.refused(capsys, command)


@pytest.mark.parametrize("command", GUESSING)
def test_a_line_of_hours_ago_counts_beside_a_new_one_of_another_road(session, capsys, command) -> None:
    session.bound(minutes=200)
    session.lane(minutes=1)
    said = session.refused(capsys, command)
    assert BOUND in said and LANE in said


def test_the_newest_lines_count_when_gc_cuts_a_long_scan_off(session, capsys) -> None:
    session.bound(minutes=90)
    for _ in range(500):
        session.bound(minutes=60, session="riley-room")
    session.bound("C0FOURTH", minutes=2)
    said = session.refused(capsys, "upload")
    assert BOUND in said and "C0FOURTH" in said


@pytest.mark.parametrize("command", GUESSING)
def test_the_other_room_is_over_after_four_hours(session, command) -> None:
    session.turn(SEAT, minutes=240.5, pointer=False)
    session.lane(minutes=1)
    assert session.run(command) == 0
    assert [room for room, _ in session.sent] == [LANE]


@pytest.mark.parametrize("command", GUESSING)
def test_after_four_quiet_hours_the_four_before_the_last_line_count(session, capsys, command) -> None:
    session.bound(minutes=300)
    session.turn(SEAT, minutes=541, pointer=False)
    assert session.run(command) == 0
    assert [room for room, _ in session.sent] == [BOUND]
    # Two rooms before a long answer are still two, whichever was the last.
    session.sent.clear()
    for minutes in (539, 250):
        session.turn(SEAT, minutes=minutes, pointer=False)
        assert shown(SEAT, command) in session.refused(capsys, command)


@pytest.mark.parametrize("command", ["upload --thread-current", "react"])
def test_a_line_that_was_only_tried_does_not_end_the_answer_before_it(session, capsys, command) -> None:
    # The session answers a line of five hours ago. gc has one of another room
    # that no turn was given yet.
    session.turn(DM, kind="dm", minutes=300)
    session.lane(minutes=2, provisional=True)
    assert DM in session.refused(capsys, command)
