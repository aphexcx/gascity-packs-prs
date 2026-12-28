"""A seat's own app in a channel (gp-rhakg): the answer, reads and reactions.

The adapter wakes a seat's one session for a line its own app heard in any
channel. ``gc slack reply-current`` answers in that line's thread on the seat's
token, and ``gc slack read`` reads on it wherever the seat's app sits.
"""

from __future__ import annotations

import argparse
import json
import os
import pathlib
import sys

import pytest

PACK_DIR = pathlib.Path(__file__).resolve().parent.parent
SCRIPTS_DIR = PACK_DIR / "scripts"
for _p in (str(SCRIPTS_DIR), str(PACK_DIR / "tests")):
    if _p not in sys.path:
        sys.path.insert(0, _p)

from test_slack_chat_read import ScriptedSlackAPI  # noqa: E402

CHANNEL = "C0SEATOPEN"
TURN_REF = "gct-0123456789abcdef0123"
SEAT_TOKEN = "xoxb-made-up-ollie"
SWITCHBOARD_TOKEN = "xoxb-made-up-switchboard"


@pytest.fixture
def city(monkeypatch: pytest.MonkeyPatch, tmp_path: pathlib.Path, empty_gc_reads):
    """A city with one seat, ollie, bound to session ``ollie-dm``."""
    for var in list(os.environ):
        if var.startswith("SLACK_COMPANY_") or var in ("GC_SESSION_ID", "GC_SESSION_NAME", "GC_ALIAS"):
            monkeypatch.delenv(var, raising=False)
    monkeypatch.setenv("GC_CITY_NAME", "test-city")
    monkeypatch.setenv("GC_CITY_PATH", str(tmp_path))
    # No adapter settings file, no adapter, no Slack: nothing real can answer.
    monkeypatch.setenv("GC_SLACK_ADAPTER_ENV", str(tmp_path / "no-adapter-env"))
    monkeypatch.setenv("LISTEN_INTERNAL", "127.0.0.1:9")
    monkeypatch.setenv("SLACK_WORKSPACE_ID", "T0AAAAAAA")
    monkeypatch.setenv("SLACK_BOT_TOKEN", SWITCHBOARD_TOKEN)
    monkeypatch.setenv("SLACK_API_BASE_URL", "https://slack.invalid/api")
    for name in ("slack_company_outbound", "slack_chat_reply_current", "slack_chat_read",
                 "slack_chat_react", "slack_chat_upload", "slack_intake_common"):
        sys.modules.pop(name, None)
    slackdir = tmp_path / ".gc" / "slack"
    slackdir.mkdir(parents=True)
    (slackdir / "company_directory.json").write_text(json.dumps({
        "schema_version": 1,
        "agents": [
            {"name": "ollie", "app_id": "A0AAAAAA1", "bot_user_id": "U0AAAAAA1"},
            {"name": "riley", "app_id": "A0AAAAAA2", "bot_user_id": "U0AAAAAA2"},
        ],
        "rooms": [{"name": "team", "team_id": "T0AAAAAAA", "channel_id": "C0AAAAAAA",
                   "members": ["ollie", "riley"], "ambient_wake": [], "mention_wake": ["ollie", "riley"]}],
    }))
    (slackdir / "company_bindings.json").write_text(json.dumps({
        "schema_version": 1,
        "bindings": [{"room": "team", "agent": "riley", "session": "riley-room"}]}))
    bind(tmp_path, [{"agent": "ollie", "session": "ollie-dm"}])

    import slack_company_admin as admin
    monkeypatch.setattr(admin, "_internal_request",
                        lambda method, path: (200, {"bot_user_ids": ["U0AAAAAA1", "U0AAAAAA2"]}))
    import slack_company_outbound as outbound
    monkeypatch.setattr(outbound, "_sleep", lambda *_a, **_k: None)
    secrets = outbound.secrets_dir()
    secrets.mkdir(mode=0o700)
    for agent, token in (("ollie", SEAT_TOKEN), ("riley", "xoxb-made-up-riley")):
        path = secrets / f"bot-token-{agent}.txt"
        path.write_text(token)
        path.chmod(0o600)
    return outbound


def bind(tmp_path: pathlib.Path, rows: list[dict]) -> None:
    (tmp_path / ".gc" / "slack" / "dm_bindings.json").write_text(
        json.dumps({"schema_version": 1, "dm_bindings": rows}))


def write_turn(outbound, **overrides) -> dict:
    """What the adapter writes for a seat-channel wake: record and pointer."""
    turn = {
        "schema_version": 1, "turn_ref": TURN_REF, "session": "ollie-dm", "receipt_id": "in-seat",
        "team_id": "T0AAAAAAA", "channel_id": CHANNEL, "ts": "1700000000.006000", "room": "",
        "kind": "seat_channel", "thread_root_ts": "1700000000.006000", "agent": "ollie",
        "owner_app_id": "A0AAAAAA1", "delivered_at": "2026-12-22T12:00:00Z",
    }
    turn.update(overrides)
    for folder, name in (("by-ref", TURN_REF), ("seat_channel", outbound.sanitize_component(turn["session"]))):
        path = outbound.turns_dir() / folder
        path.mkdir(parents=True, exist_ok=True)
        (path / f"{name}.json").write_text(json.dumps(turn))
    return turn


def record_posts(monkeypatch, outbound, ts="1700000000.006100") -> list[dict]:
    posts: list[dict] = []

    def post(method, token, payload, *, api_base, timeout):
        posts.append({"method": method, "token": token, **payload})
        return 200, {}, {"ok": True, "ts": ts}

    monkeypatch.setattr(outbound, "_slack_web_post", post)
    return posts


def reply(monkeypatch, *argv: str, session: str = "ollie-dm") -> int:
    monkeypatch.setenv("GC_SESSION_NAME", session)
    monkeypatch.setenv("GC_SESSION_ID", "ci-wisp-made-up")
    import slack_chat_reply_current
    return slack_chat_reply_current.main(list(argv))


# --- item 4: the answer -----------------------------------------------------

@pytest.mark.parametrize("root", ["1700000000.006000", "1700000000.005900"])
def test_answer_goes_into_the_lines_thread_on_the_seats_token(city, monkeypatch, capsys, root) -> None:
    write_turn(city, thread_root_ts=root)
    posts = record_posts(monkeypatch, city)
    assert reply(monkeypatch, "--turn-ref", TURN_REF, "--body", "here it is") == 0
    [post] = posts
    assert (post["token"], post["channel"], post["thread_ts"]) == (SEAT_TOKEN, CHANNEL, root)
    assert post["text"] == "here it is"
    receipt = json.loads(capsys.readouterr().out)
    assert receipt["delivered"] is True


def test_answer_from_a_session_the_seat_is_not_bound_to_is_refused(city, monkeypatch, tmp_path) -> None:
    write_turn(city)
    posts = record_posts(monkeypatch, city)
    bind(tmp_path, [{"agent": "ollie", "session": "someone-else"}])
    with pytest.raises(SystemExit, match="spoof guard"):
        reply(monkeypatch, "--turn-ref", TURN_REF, "--body", "x")
    assert posts == []


def test_another_session_cannot_use_the_turn(city, monkeypatch) -> None:
    write_turn(city)
    posts = record_posts(monkeypatch, city)
    with pytest.raises(SystemExit, match="belongs to session"):
        reply(monkeypatch, "--turn-ref", TURN_REF, "--body", "x", session="riley-room")
    assert posts == []


def test_answer_without_the_seats_token_is_refused(city, monkeypatch) -> None:
    write_turn(city)
    posts = record_posts(monkeypatch, city)
    (city.secrets_dir() / "bot-token-ollie.txt").unlink()
    with pytest.raises(SystemExit, match="no bot token for agent 'ollie'"):
        reply(monkeypatch, "--turn-ref", TURN_REF, "--body", "x")
    assert posts == []


def test_answer_of_unknown_outcome_is_found_by_the_seats_own_receipt(city, monkeypatch) -> None:
    write_turn(city)

    def lost(*_a, **_k):
        raise city.TransientPostError("timeout")

    monkeypatch.setattr(city, "_slack_web_post", lost)
    assert reply(monkeypatch, "--turn-ref", TURN_REF, "--body", "x") == 1
    [intent] = city.list_intents()
    assert intent["status"] == "posting"
    city.ingress_dir().mkdir(parents=True, exist_ok=True)
    (city.ingress_dir() / "in-echo.json").write_text(json.dumps({
        "id": "in-echo", "kind": "seat_channel", "owner_app_id": "A0AAAAAA1",
        "origin": {"team_id": "T0AAAAAAA", "channel_id": CHANNEL, "ts": "1700000000.006200", "app_id": "A0AAAAAA1"},
        "event": {"type": "message", "bot_id": "B0OLLIE", "app_id": "A0AAAAAA1",
                  "metadata": {"event_type": "gc_dm_reply", "event_payload": {"nonce": intent["nonce"]}}},
    }))
    assert city.reconcile_posting_intents() == 1
    assert city.list_intents()[0]["posted_ts"] == "1700000000.006200"


def test_a_turn_reference_is_asked_for_when_it_is_left_out(city, monkeypatch) -> None:
    write_turn(city)
    posts = record_posts(monkeypatch, city)
    with pytest.raises(SystemExit, match=TURN_REF):
        reply(monkeypatch, "--body", "x")
    assert posts == []


def test_a_private_turn_wins_a_tie_against_a_channel_turn(city) -> None:
    turn = write_turn(city)
    assert city.resolve_reply_pointer_source("ollie-dm") == "seat_channel"
    dm = city.turns_dir() / "dm"
    dm.mkdir()
    (dm / "ollie-dm.json").write_text(json.dumps({**turn, "kind": "dm", "channel_id": "D0OLLIEDM"}))
    assert city.resolve_reply_pointer_source("ollie-dm") == "dm"


def test_no_delegation_from_a_seat_channel_turn(city, monkeypatch) -> None:
    write_turn(city)
    posts = record_posts(monkeypatch, city)
    with pytest.raises(city.OutboundError, match="not a room turn"):
        city.run_delegate(to="riley", body="x", origin_ts="", session_name="ollie-dm", turn_ref=TURN_REF)
    assert posts == []


def test_upload_knows_a_seat_channel_turn(city, monkeypatch) -> None:
    write_turn(city)
    monkeypatch.setenv("GC_SESSION_NAME", "ollie-dm")
    import slack_chat_upload
    import slack_intake_common as common
    monkeypatch.setattr(common, "mention_only_deliveries_via_adapter", lambda _sid: [])
    assert slack_chat_upload._company_turn_not_older_than(
        "ci-wisp-made-up", "C0OTHER", "1700000000.000001") == "seat_channel"


def test_the_same_words_answer_two_lines_of_one_thread(city, monkeypatch, capsys) -> None:
    posts = record_posts(monkeypatch, city)
    for ts, ref in (("1700000000.006001", TURN_REF), ("1700000000.006002", "gct-fedcba98765432100000")):
        turn = write_turn(city, ts=ts, thread_root_ts="1700000000.006000", turn_ref=ref)
        (city.turns_dir() / "by-ref" / f"{ref}.json").write_text(json.dumps(turn))
        assert reply(monkeypatch, "--turn-ref", ref, "--body", "Yes.") == 0
    assert [(p["thread_ts"], p["text"]) for p in posts] == [("1700000000.006000", "Yes.")] * 2


# --- item 3: reading and reacting -------------------------------------------

@pytest.fixture
def slack(monkeypatch):
    api = ScriptedSlackAPI()
    monkeypatch.setenv("SLACK_API_BASE_URL", api.url)
    yield api
    api.close()


def read(monkeypatch, session: str, *argv: str, names: bool = False) -> int:
    # conftest replaces urlopen for gc; the reads go to a real local server here.
    import urllib.request
    monkeypatch.setattr(urllib.request, "urlopen", urllib.request.build_opener().open)
    if session:
        monkeypatch.setenv("GC_SESSION_NAME", session)
    import slack_chat_read
    return slack_chat_read.main(["--conversation-id", CHANNEL, *([] if names else ["--no-names"]), *argv])


def readers(api: ScriptedSlackAPI) -> list[str]:
    names = {f"Bearer {SEAT_TOKEN}": "ollie", f"Bearer {SWITCHBOARD_TOKEN}": "switchboard",
             "Bearer xoxb-made-up-riley": "riley"}
    return [names[c["auth"]] for c in api.calls("/conversations.history")]


HISTORY = {"ok": True, "messages": [{"type": "message", "ts": "1700000000.000001", "user": "U1", "text": "found"}]}


@pytest.mark.parametrize("session,want", [
    ("ollie-dm", "ollie"), ("riley-room", "riley"), ("some-worker", "switchboard"), ("", "switchboard")])
def test_read_uses_the_sessions_own_app(city, slack, monkeypatch, capsys, session, want) -> None:
    slack.handlers["/conversations.history"] = lambda _q, _h: (200, HISTORY)
    assert read(monkeypatch, session) == 0
    assert readers(slack) == [want]
    assert "found" in capsys.readouterr().out


@pytest.mark.parametrize("error", ["not_in_channel", "channel_not_found", "missing_scope"])
def test_read_where_the_seats_app_does_not_sit(city, slack, monkeypatch, capsys, error) -> None:
    slack.handlers["/conversations.history"] = lambda _q, headers: (
        200, {"ok": False, "error": error} if SEAT_TOKEN in headers["Authorization"] else HISTORY)
    assert read(monkeypatch, "ollie-dm") == 0
    assert readers(slack) == ["ollie", "switchboard"]
    out = capsys.readouterr()
    assert "found" in out.out
    assert "ollie" in out.err and error in out.err


def test_read_by_a_seat_without_a_token_is_refused(city, slack, monkeypatch) -> None:
    slack.handlers["/conversations.history"] = lambda _q, _h: (200, HISTORY)
    (city.secrets_dir() / "bot-token-ollie.txt").unlink()
    with pytest.raises(SystemExit, match="ollie"):
        read(monkeypatch, "ollie-dm")
    assert slack.requests == []


def test_read_by_a_session_two_seats_claim_stays_on_the_switchboard(city, slack, monkeypatch, tmp_path) -> None:
    # As the adapter decides for posts: no seat can be named.
    bind(tmp_path, [{"agent": "ollie", "session": "riley-room"}])
    slack.handlers["/conversations.history"] = lambda _q, _h: (200, HISTORY)
    assert read(monkeypatch, "riley-room") == 0
    assert readers(slack) == ["switchboard"]


def test_react_says_why_the_adapter_refused(city, monkeypatch) -> None:
    import slack_chat_react
    import slack_intake_common as common
    monkeypatch.setenv("GC_SESSION_ID", "ci-wisp-made-up")
    monkeypatch.setattr(common, "react_via_adapter", lambda **_k: {
        "delivered": False, "failure_kind": "auth", "error": 'the Slack app of seat "ollie" has no usable bot token'})
    with pytest.raises(SystemExit, match="no usable bot token"):
        slack_chat_react.main(["--conversation-id", CHANNEL, "--message-id", "1700000000.000001"])


def test_author_names_are_read_with_the_switchboards_app(city, slack, monkeypatch, capsys) -> None:
    # Names are people, not the channel, and a direct-message app may not read them.
    slack.handlers["/conversations.history"] = lambda _q, _h: (200, HISTORY)
    slack.handlers["/users.info"] = lambda _q, headers: (
        200, {"ok": True, "user": {"profile": {"display_name": "Ana"}}} if SWITCHBOARD_TOKEN in headers["Authorization"]
        else {"ok": False, "error": "missing_scope"})
    assert read(monkeypatch, "ollie-dm", names=True) == 0
    assert readers(slack) == ["ollie"]
    assert "Ana (U1)" in capsys.readouterr().out


def test_download_falls_back_where_the_seats_app_may_not_fetch_files(city, slack, monkeypatch, tmp_path) -> None:
    shared = {**HISTORY["messages"][0], "files": [
        {"id": "F1", "name": "a.txt", "url_private": f"{slack.url}/files-pri/a.txt"}]}
    slack.handlers["/conversations.history"] = lambda _q, _h: (200, {"ok": True, "messages": [shared]})
    slack.handlers["/files-pri/a.txt"] = lambda _q, headers: (
        (200, b"bytes") if SWITCHBOARD_TOKEN in headers["Authorization"] else (302, b""))
    import slack_chat_read
    monkeypatch.setattr(slack_chat_read, "_is_slack_file_url", lambda _url: True)
    assert read(monkeypatch, "ollie-dm", "--download", "--download-dir", str(tmp_path / "in")) == 0
    assert [p.read_bytes() for p in (tmp_path / "in").rglob("*a.txt")] == [b"bytes"]


# --- the newest turn decides where an upload or a default reaction goes -------

OLD_CHANNEL = "C0ORDINARY"
OLD_TS = "1700000000.001000"


@pytest.fixture
def ordinary(city, monkeypatch):
    """ollie-dm is also bound to an ordinary channel and last heard it at 12:00:00.

    Everything that leaves for Slack lands in ``sent`` as (command, channel, ts).
    """
    monkeypatch.setenv("GC_SESSION_NAME", "ollie-dm")
    monkeypatch.setenv("GC_SESSION_ID", "ci-wisp-made-up")
    import slack_intake_common as common
    state = {"heard": "2026-12-22T12:00:00Z", "deliveries": [], "sent": []}

    def gc(method, url, body=None, **_k):
        if "/events?" in url:
            if not state["heard"]:
                return {"items": [], "total": 0}
            event = {"type": "extmsg.inbound", "ts": state["heard"], "payload": {
                "provider": "slack", "conversation_id": OLD_CHANNEL, "target_session": "ollie-dm"}}
            return {"items": [event], "total": 1}
        if "/sessions" in url:
            return {"items": [{"id": "ci-wisp-made-up", "session_name": "ollie-dm"}]}
        if "/extmsg/transcript" in url:
            return {"items": [{"Kind": "inbound", "ProviderMessageID": OLD_TS, "ReplyToMessageID": ""}]}
        if "/mention-only/deliveries" in url:
            return {"items": state["deliveries"]}
        assert method == "POST", url
        conv = body.get("conversation") or body
        state["sent"].append(("upload", conv["conversation_id"], body.get("reply_to_message_id") or body.get("thread_ts")))
        return {"delivered": True}

    monkeypatch.setattr(common, "_request", gc)
    monkeypatch.setattr(common, "look_up_binding", lambda _sid: {
        "scope_id": "test-city", "provider": "slack", "account_id": "T0AAAAAAA",
        "conversation_id": OLD_CHANNEL, "kind": "room"})
    monkeypatch.setattr(common, "react_via_adapter", lambda **k: (
        state["sent"].append(("react", k["conversation_id"], k["message_id"])), {"delivered": True})[1])
    return state


def upload_or_react(command: str, tmp_path: pathlib.Path, *argv: str) -> int:
    if command == "react":
        import slack_chat_react
        return slack_chat_react.main(list(argv))
    import slack_chat_upload
    report = tmp_path / "report.pdf"
    report.write_bytes(b"made up")
    return slack_chat_upload.main(["--file", str(report), "--thread-current", *argv])


MENTION_ONLY_DELIVERY = {"session_id": "ollie-dm", "channel_id": OLD_CHANNEL, "ts": OLD_TS,
                         "thread_ts": "", "reason": "mention", "received_at": "2026-12-22T12:00:00.4Z"}


@pytest.mark.parametrize("command", ["upload", "react"])
@pytest.mark.parametrize("heard_by", ["gc", "mention-only lane"])
@pytest.mark.parametrize("delivered_at", ["2026-12-22T12:00:05Z", "2026-12-22T12:00:00Z"])
def test_a_newer_seat_channel_turn_is_never_answered_in_the_old_channel(
        city, ordinary, tmp_path, command, heard_by, delivered_at) -> None:
    # The seat's own app brought the line, so the lane that would have recorded
    # the new destination stood down. A turn of the same second counts as newer.
    write_turn(city, delivered_at=delivered_at)
    if heard_by != "gc":
        ordinary.update(heard="", deliveries=[MENTION_ONLY_DELIVERY])
    with pytest.raises(SystemExit) as refused:
        upload_or_react(command, tmp_path)
    assert ordinary["sent"] == []
    for named in (CHANNEL, "1700000000.006000", OLD_CHANNEL, OLD_TS):
        assert named in str(refused.value)


@pytest.mark.parametrize("command", ["upload", "react"])
@pytest.mark.parametrize("session", ["packs/ollie-dm", "ollie-" + "x" * 64])
def test_a_newer_turn_is_found_under_a_name_that_is_no_file_name(
        city, ordinary, monkeypatch, tmp_path, command, session) -> None:
    # The adapter names the file of such a session by its hash.
    write_turn(city, session=session, delivered_at="2026-12-22T12:00:05Z")
    monkeypatch.setenv("GC_SESSION_NAME", session)
    with pytest.raises(SystemExit) as refused:
        upload_or_react(command, tmp_path)
    assert ordinary["sent"] == []
    assert CHANNEL in str(refused.value)


@pytest.mark.parametrize("command", ["upload", "react"])
@pytest.mark.parametrize("heard_by", ["gc", "mention-only lane"])
@pytest.mark.parametrize("caller", ["another session, for the seat", "the seat, without its name"])
def test_the_newer_turn_counts_whoever_runs_the_command(
        city, ordinary, monkeypatch, tmp_path, command, heard_by, caller) -> None:
    write_turn(city, delivered_at="2026-12-22T12:00:05Z")
    if heard_by != "gc":
        ordinary.update(heard="", deliveries=[MENTION_ONLY_DELIVERY])
    argv = []
    if caller == "the seat, without its name":
        monkeypatch.delenv("GC_SESSION_NAME")
    else:
        monkeypatch.setenv("GC_SESSION_NAME", "riley-room")
        monkeypatch.setenv("GC_SESSION_ID", "ci-wisp-another")
        argv = ["--session", "ci-wisp-made-up"]
    with pytest.raises(SystemExit):
        upload_or_react(command, tmp_path, *argv)
    assert ordinary["sent"] == []


@pytest.mark.parametrize("command", ["upload", "react"])
@pytest.mark.parametrize("heard_by", ["gc", "mention-only lane"])
@pytest.mark.parametrize("turn", ["none", "older"])
def test_without_a_newer_turn_upload_and_react_go_where_they_went(
        city, ordinary, tmp_path, command, heard_by, turn) -> None:
    if turn == "older":
        write_turn(city, delivered_at="2026-12-22T11:59:59Z")
    if heard_by != "gc":
        ordinary.update(heard="", deliveries=[MENTION_ONLY_DELIVERY])
    assert upload_or_react(command, tmp_path) == 0
    assert ordinary["sent"] == [(command, OLD_CHANNEL, OLD_TS)]


def test_a_reaction_to_a_delivery_gc_still_holds_goes_by_the_time_alone(city, ordinary, tmp_path) -> None:
    write_turn(city, delivered_at="2026-12-22T11:59:59Z")
    ordinary.update(heard="", deliveries=[{**MENTION_ONLY_DELIVERY, "provisional": True}])
    assert upload_or_react("react", tmp_path) == 0
    assert ordinary["sent"] == [("react", OLD_CHANNEL, OLD_TS)]


# gc refused the lane's first post of it: it came at 12:00:00 and the session has
# it since 12:00:05.
REFUSED_FIRST = {**MENTION_ONLY_DELIVERY, "posted_at": "2026-12-22T12:00:05.2Z"}


@pytest.mark.parametrize("command", ["upload", "react"])
def test_a_delivery_gc_refused_first_counts_from_its_last_post(city, ordinary, tmp_path, command) -> None:
    write_turn(city, delivered_at="2026-12-22T12:00:02Z")
    ordinary.update(heard="", deliveries=[REFUSED_FIRST])
    assert upload_or_react(command, tmp_path) == 0
    assert ordinary["sent"] == [(command, OLD_CHANNEL, OLD_TS)]


def test_a_reply_goes_by_the_last_post_of_a_delivery_gc_refused_first(city, ordinary) -> None:
    import slack_chat_reply_current as reply_current
    write_turn(city, delivered_at="2026-12-22T12:00:02Z")
    ordinary.update(deliveries=[REFUSED_FIRST])
    args = argparse.Namespace(session="", turn_ts="")
    assert reply_current._mention_only_delivery_superseding_company(
        args, "ollie-dm", city, "seat_channel") == REFUSED_FIRST


def test_the_latest_inbound_goes_by_the_last_post_of_a_delivery_gc_refused_first(city, ordinary) -> None:
    import slack_intake_common as common
    between = {**MENTION_ONLY_DELIVERY, "ts": "1700000000.005999", "received_at": "2026-12-22T12:00:03Z"}
    ordinary.update(heard="2026-12-22T12:00:02Z", deliveries=[between, REFUSED_FIRST])
    latest = common.find_latest_inbound_for_session("ci-wisp-made-up")
    assert latest["payload"].get("message_id") == OLD_TS


@pytest.mark.parametrize("command", ["upload", "react"])
def test_another_sessions_seat_turn_does_not_stop_this_one(city, ordinary, tmp_path, command) -> None:
    write_turn(city, session="riley-room")
    assert upload_or_react(command, tmp_path) == 0
    assert ordinary["sent"] == [(command, OLD_CHANNEL, OLD_TS)]


# --- a binding the directory no longer backs names no seat ---------------------

def bind_rooms(tmp_path: pathlib.Path, *rows: dict) -> None:
    (tmp_path / ".gc" / "slack" / "company_bindings.json").write_text(
        json.dumps({"schema_version": 1, "bindings": list(rows)}))


def reimport(tmp_path: pathlib.Path, *, without_room: str = "", without_agent: str = "") -> None:
    """What `gc slack import-company-directory` leaves: a new directory, old bindings."""
    path = tmp_path / ".gc" / "slack" / "company_directory.json"
    directory = json.loads(path.read_text())
    directory["rooms"] = [r for r in directory["rooms"] if r["name"] != without_room]
    directory["agents"] = [a for a in directory["agents"] if a["name"] != without_agent]
    path.write_text(json.dumps(directory))


def test_read_by_the_session_of_a_removed_room_gets_no_seat_token(city, slack, monkeypatch, tmp_path) -> None:
    slack.handlers["/conversations.history"] = lambda _q, _h: (200, HISTORY)
    assert read(monkeypatch, "riley-room") == 0
    assert readers(slack) == ["riley"]  # the room binding is what makes it a seat
    reimport(tmp_path, without_room="team")
    assert read(monkeypatch, "riley-room") == 0
    assert readers(slack) == ["riley", "switchboard"]


@pytest.mark.parametrize("leftover", ["room", "dm"])
def test_a_removed_agents_leftover_row_does_not_make_a_seat_ambiguous(
        city, slack, monkeypatch, tmp_path, leftover) -> None:
    slack.handlers["/conversations.history"] = lambda _q, _h: (200, HISTORY)
    if leftover == "room":
        bind_rooms(tmp_path, {"room": "team", "agent": "riley", "session": "ollie-dm"})
    else:
        bind(tmp_path, [{"agent": "ollie", "session": "ollie-dm"}, {"agent": "riley", "session": "ollie-dm"}])
    reimport(tmp_path, without_agent="riley")
    assert read(monkeypatch, "ollie-dm") == 0
    assert readers(slack) == ["ollie"]


# --- the seat of one city is not its namesake in another -----------------------

def in_city(monkeypatch, tmp_path: pathlib.Path, name: str, *, adapter_here: bool) -> None:
    """The calling session's city, and whether the adapter's registries are its own.

    A session of another city reads them where the adapter's city keeps them.
    """
    monkeypatch.setenv("GC_CITY_NAME", name)
    if not adapter_here:
        slackdir = tmp_path / ".gc" / "slack"
        for var, leaf in (("DIRECTORY_PATH", "company_directory.json"), ("BINDINGS_PATH", "company_bindings.json"),
                          ("DM_BINDINGS_PATH", "dm_bindings.json"), ("TURNS_DIR", "company-current-turn"),
                          ("SECRETS_DIR", "secrets"), ("INTENTS_DIR", "company-delegation-intents"),
                          ("DELEGATIONS_DIR", "company-delegations"), ("LOCKS_DIR", "locks"),
                          ("INGRESS_DIR", "chat-ingress")):
            monkeypatch.setenv(f"SLACK_COMPANY_{var}", str(slackdir / leaf))
        other = tmp_path / "another-city"
        other.mkdir()
        monkeypatch.setenv("GC_CITY_PATH", str(other))


# The adapter runs in test-city. "" is a turn or a binding that names no city:
# the adapter's own.
@pytest.mark.parametrize("caller,delivered_in,bound_in", [
    ("test-city", "", "other-city"),          # the gate's sequence
    ("test-city", "test-city", "other-city"),
    ("other-city", "other-city", ""),         # the same, the other way round
    ("other-city", "other-city", "test-city"),
    ("other-city", "", "test-city"),          # a namesake that never had the turn
])
def test_a_namesake_in_another_city_cannot_answer_as_the_seat(
        city, monkeypatch, tmp_path, caller, delivered_in, bound_in) -> None:
    write_turn(city, **({"city": delivered_in} if delivered_in else {}))
    bind(tmp_path, [{"agent": "ollie", "session": "ollie-dm", **({"city": bound_in} if bound_in else {})}])
    in_city(monkeypatch, tmp_path, caller, adapter_here=caller == "test-city")
    posts = record_posts(monkeypatch, city)
    with pytest.raises(SystemExit, match="city") as refused:
        reply(monkeypatch, "--turn-ref", TURN_REF, "--body", "x")
    assert posts == []
    assert "\n" not in str(refused.value)


@pytest.mark.parametrize("caller,delivered_in,bound_in", [
    ("test-city", "", ""),
    ("", "", ""),                             # a binding without a city asks for none
    ("test-city", "test-city", "test-city"),
    ("test-city", "", "test-city"),           # the row was written again, with its city
    ("test-city", "test-city", ""),
    ("other-city", "other-city", "other-city"),
])
def test_the_seats_own_session_answers_whatever_its_city(
        city, monkeypatch, tmp_path, caller, delivered_in, bound_in) -> None:
    write_turn(city, **({"city": delivered_in} if delivered_in else {}))
    bind(tmp_path, [{"agent": "ollie", "session": "ollie-dm", **({"city": bound_in} if bound_in else {})}])
    in_city(monkeypatch, tmp_path, caller, adapter_here=caller != "other-city")
    posts = record_posts(monkeypatch, city)
    assert reply(monkeypatch, "--turn-ref", TURN_REF, "--body", "x") == 0
    assert [p["token"] for p in posts] == [SEAT_TOKEN]


# --- no value of a sender takes a download out of its folder -------------------

HOSTILE = [
    ("name", "../../../../victim.txt"),
    ("name", "{outer}/victim.txt"),
    ("name", ".."),
    ("ts", "../../victim"),
    ("ts", "{outer}/victim"),
    ("conversation", "../elsewhere"),
    ("conversation", "{outer}/elsewhere"),
    ("conversation", ".."),
]


@pytest.mark.parametrize("attempt", ["first", "retry"])
@pytest.mark.parametrize("field,value", HOSTILE)
def test_a_download_changes_no_file_outside_its_store(city, slack, monkeypatch, tmp_path, attempt, field, value) -> None:
    outer = tmp_path / "outer"
    store = outer / "store"
    victims = [outer / "victim.txt", outer / "victim-a.txt", outer / "elsewhere" / "1700000000.000001-a.txt",
               outer / "1700000000.000001-a.txt"]
    for victim in victims:
        victim.parent.mkdir(parents=True, exist_ok=True)
        victim.write_bytes(b"not yours")
    sent = {"name": "a.txt", "ts": "1700000000.000001", "conversation": CHANNEL, field: value.format(outer=outer)}
    shared = {**HISTORY["messages"][0], "ts": sent["ts"], "files": [
        {"id": "F1", "name": sent["name"], "url_private": f"{slack.url}/files-pri/a"}]}
    slack.handlers["/conversations.history"] = lambda _q, _h: (200, {"ok": True, "messages": [shared]})
    asked = []

    def download(_q, headers):
        asked.append(headers["Authorization"])
        return (200, b"bytes") if attempt == "first" or SWITCHBOARD_TOKEN in asked[-1] else (302, b"")

    slack.handlers["/files-pri/a"] = download
    import urllib.request
    monkeypatch.setattr(urllib.request, "urlopen", urllib.request.build_opener().open)
    monkeypatch.setenv("GC_SESSION_NAME", "ollie-dm")
    import slack_chat_read
    monkeypatch.setattr(slack_chat_read, "_is_slack_file_url", lambda _url: True)
    before = {p: p.read_bytes() for p in outer.rglob("*") if p.is_file()}
    assert slack_chat_read.main(["--conversation-id", sent["conversation"], "--no-names",
                                 "--download", "--download-dir", str(store)]) == 0
    assert len(asked) == (1 if attempt == "first" else 2)
    after = {p: p.read_bytes() for p in outer.rglob("*") if p.is_file()}
    written = [p for p in after if p.resolve().is_relative_to(store.resolve())]
    assert [after.pop(p) for p in written] == [b"bytes"]
    assert after == before
