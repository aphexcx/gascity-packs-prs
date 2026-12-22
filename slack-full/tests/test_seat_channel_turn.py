"""A seat's own app in a channel (gp-rhakg): the answer, reads and reactions.

The adapter wakes a seat's one session for a line its own app heard in any
channel. ``gc slack reply-current`` answers in that line's thread on the seat's
token, and ``gc slack read`` reads on it wherever the seat's app sits.
"""

from __future__ import annotations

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
    for folder, name in (("by-ref", TURN_REF), ("seat_channel", turn["session"])):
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
