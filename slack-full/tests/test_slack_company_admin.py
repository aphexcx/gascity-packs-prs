"""Tests for the slack-pack company-rooms operator verbs (company rooms 3c).

Hermetic: the internal-listener HTTP layer is mocked (the adapter endpoints do
not exist until 3b), and Python-owned state lives under ``tmp_path``. Covers the
UDS/TCP connection factory, ``company-status`` rendering from mixed on-disk +
endpoint state, and the ``company-redrive`` client (targets/include_failed
passthrough, 404 surfacing, 409 single-flight retry, 422 empty-selection
reason, and 2xx per-target unresolvable warnings).
"""

from __future__ import annotations

import json
import pathlib
import re
import shlex
import sys

import pytest

PACK_DIR = pathlib.Path(__file__).resolve().parent.parent
SCRIPTS_DIR = PACK_DIR / "scripts"
FIXTURES = PACK_DIR / "tests" / "fixtures" / "company"
sys.path.insert(0, str(SCRIPTS_DIR))


@pytest.fixture(autouse=True)
def _isolate_env(monkeypatch: pytest.MonkeyPatch, tmp_path: pathlib.Path) -> None:
    monkeypatch.setenv("GC_CITY_NAME", "test-city")
    monkeypatch.setenv("GC_CITY_PATH", str(tmp_path))
    monkeypatch.setenv("SLACK_WORKSPACE_ID", "T0AAAAAAA")
    for var in (
        "SLACK_COMPANY_SECRETS_DIR", "SLACK_COMPANY_INTENTS_DIR",
        "SLACK_COMPANY_DELEGATIONS_DIR", "SLACK_COMPANY_TURNS_DIR",
        "SLACK_COMPANY_LOCKS_DIR", "SLACK_COMPANY_INGRESS_DIR",
        "GC_SERVICE_SOCKET", "LISTEN_INTERNAL", "GC_API_BASE_URL", "GC_API_SOCKET",
    ):
        monkeypatch.delenv(var, raising=False)


def _mod():
    sys.modules.pop("slack_company_admin", None)
    sys.modules.pop("slack_company_outbound", None)
    import slack_company_admin  # type: ignore
    return slack_company_admin


def test_inbound_redrive_queues_channel(monkeypatch, capsys) -> None:
    mod = _mod()
    calls = _mock_conn(mod, monkeypatch, [
        (200, {"replay_count": 1, "skipped_for_age": 2,
               "oldest_skipped_at": "2026-10-01T00:00:00Z"}),
        (202, {"status": "queued"}),
    ])
    assert mod.main(["inbound-redrive", "--conversation-id", "C123"]) == 0
    assert calls[0]["url"] == "/internal/inbound/redrive"
    assert calls[0]["body"] == {"conversation_id": "C123", "preview": True}
    assert calls[1]["body"] == {"conversation_id": "C123"}
    out = capsys.readouterr().out
    assert '"skipped_for_age": 2' in out
    assert "2026-10-01T00:00:00Z" in out
    assert "queued" in out


def test_inbound_redrive_include_older_prints_before_queue(monkeypatch, capsys) -> None:
    mod = _mod()
    calls = []

    def request(method, path, payload):
        calls.append(payload)
        if payload.get("preview"):
            assert payload["include_older"] is True
            return 200, {"replay_count": 2, "skipped_for_age": 0}
        assert '"replay_count": 2' in capsys.readouterr().out
        assert payload == {"conversation_id": "C123", "include_older": True}
        return 202, {"status": "queued"}

    monkeypatch.setattr(mod, "_internal_request", request)
    assert mod.main(["inbound-redrive", "--conversation-id", "C123",
                     "--include-older"]) == 0
    assert len(calls) == 2


def test_inbound_redrive_preview_failure_never_queues(monkeypatch, capsys) -> None:
    mod = _mod()
    calls = _mock_conn(mod, monkeypatch, [(500, {"error": "unavailable"})])
    assert mod.main(["inbound-redrive", "--conversation-id", "C123",
                     "--include-older"]) == 1
    assert len(calls) == 1
    assert calls[0]["body"]["preview"] is True


def test_inbound_acknowledge_records_message(monkeypatch, capsys) -> None:
    mod = _mod()
    calls = _mock_conn(mod, monkeypatch, [(200, {"acknowledged": 2})])
    assert mod.main(["inbound-redrive", "--conversation-id", "C123",
                     "--acknowledge", "100.1"]) == 0
    assert calls[0]["body"] == {"conversation_id": "C123", "acknowledge": "100.1"}
    assert '"acknowledged": 2' in capsys.readouterr().out


def test_inbound_redrive_failure_is_not_delivery(monkeypatch, capsys) -> None:
    mod = _mod()
    _mock_conn(mod, monkeypatch, [(500, {"error": "history unreadable"})])
    assert mod.main(["inbound-redrive", "--conversation-id", "C123"]) == 1
    assert "500" in capsys.readouterr().err


# --- fake internal-listener connection -------------------------------------

class _FakeResp:
    def __init__(self, status: int, body) -> None:
        self.status = status
        self._body = body

    def read(self) -> bytes:
        if self._body is None:
            return b""
        return json.dumps(self._body).encode("utf-8")


class _FakeConn:
    """Records requests and replays a shared queue of (status, body) responses."""

    def __init__(self, responses: list, calls: list) -> None:
        self._responses = responses
        self._calls = calls

    def request(self, method, url, body=None, headers=None) -> None:
        self._calls.append({
            "method": method, "url": url,
            "body": json.loads(body) if body else None,
            "headers": headers or {},
        })

    def getresponse(self) -> _FakeResp:
        status, body = self._responses.pop(0)
        return _FakeResp(status, body)

    def close(self) -> None:
        pass


def _mock_conn(mod, monkeypatch, responses: list) -> list:
    calls: list = []
    # One shared response queue across connections: each _internal_request opens
    # a fresh connection, so retries must advance the SAME queue.
    queue = list(responses)
    monkeypatch.setattr(mod, "internal_connection",
                        lambda *a, **k: _FakeConn(queue, calls))
    return calls


# --------------------------------------------------------------------------
# 1. Connection factory — UDS vs TCP construction (GC_SERVICE_SOCKET wins).
# --------------------------------------------------------------------------

def test_internal_connection_uses_uds_when_socket_set(monkeypatch) -> None:
    mod = _mod()
    monkeypatch.setenv("GC_SERVICE_SOCKET", "/run/gc/slack.sock")
    conn = mod.internal_connection()
    assert isinstance(conn, mod._UnixHTTPConnection)
    assert conn._unix_socket_path == "/run/gc/slack.sock"


def test_internal_connection_uses_tcp_listen_internal(monkeypatch) -> None:
    mod = _mod()
    monkeypatch.setenv("LISTEN_INTERNAL", "127.0.0.1:9999")
    conn = mod.internal_connection()
    assert not isinstance(conn, mod._UnixHTTPConnection)
    assert conn.host == "127.0.0.1" and conn.port == 9999


def test_internal_connection_default_tcp(monkeypatch) -> None:
    mod = _mod()
    conn = mod.internal_connection()
    assert conn.host == "127.0.0.1" and conn.port == 8766


def test_internal_connection_socket_wins_over_tcp(monkeypatch) -> None:
    mod = _mod()
    monkeypatch.setenv("LISTEN_INTERNAL", "127.0.0.1:9999")
    monkeypatch.setenv("GC_SERVICE_SOCKET", "/run/gc/slack.sock")
    conn = mod.internal_connection()
    assert isinstance(conn, mod._UnixHTTPConnection)


_ADMIN_COMMANDS = [
    (["inbound-redrive", "--conversation-id", "CFAKE", "--acknowledge", "420.01"],
     "POST", "/internal/inbound/redrive"),
    (["company-status"], "GET", "/internal/company/receipts"),
    (["company-redrive", "--receipt", "fake"], "POST", "/internal/company/redrive"),
    (["company-redact", "--receipt", "fake"], "POST", "/internal/company/redact"),
]


@pytest.mark.parametrize("socket_only", [True, False])
@pytest.mark.parametrize("args,method,path", _ADMIN_COMMANDS)
def test_supervised_city_admin(monkeypatch, capsys, args, method, path, socket_only):
    mod = _mod()
    if socket_only:
        monkeypatch.setenv("GC_API_SOCKET", "/fake/city.sock")
    else:
        monkeypatch.setenv("GC_API_BASE_URL", "http://localhost:9876/api/")
    calls = []

    def connect(host, port=None, **kwargs):
        if socket_only:
            assert (host, port) == ("/fake/city.sock", None)
        else:
            assert (host, port) == ("localhost", 9876)
        return _FakeConn([(200, {"acknowledged": 1})], calls)

    monkeypatch.setattr(mod, "_UnixHTTPConnection", connect)
    monkeypatch.setattr(mod.http.client, "HTTPConnection", connect)
    assert mod.main(args) == 0
    # company-status also reads each seat's reply-command check.
    assert len(calls) == (2 if args[0] == "company-status" else 1)
    assert calls[0]["method"] == method
    prefix = "" if socket_only else "/api"
    assert calls[0]["url"] == prefix + "/v0/city/test-city/svc/slack" + path
    if args[0] == "company-status":
        assert calls[1]["url"] == prefix + "/v0/city/test-city/svc/slack/reply-check"
    assert calls[0]["headers"]["X-GC-Request"]
    if args[0] == "inbound-redrive":
        assert calls[0]["body"] == {"conversation_id": "CFAKE", "acknowledge": "420.01"}
    assert not capsys.readouterr().err


@pytest.mark.parametrize("args,method,path", _ADMIN_COMMANDS)
def test_unreachable_admin_is_actionable(monkeypatch, capsys, args, method, path):
    mod = _mod()
    monkeypatch.setenv("GC_API_BASE_URL", "http://localhost:9876")

    class Offline(_FakeConn):
        def request(self, *args, **kwargs):
            raise ConnectionRefusedError("offline")

    monkeypatch.setattr(mod.http.client, "HTTPConnection", lambda *a, **kw: Offline([], []))
    rc = mod.main(args)
    out = capsys.readouterr()
    if args[0] == "company-status":
        assert rc == 0
        diagnostic = json.loads(out.out)["receipts_error"]
    else:
        assert rc == 1
        diagnostic = out.err
    assert len(diagnostic.splitlines()) == 1
    assert "gc slack status" in diagnostic
    assert "Traceback" not in diagnostic


def test_acknowledge_over_city_socket(monkeypatch, tmp_path, capsys):
    import socketserver
    import threading
    from http.server import BaseHTTPRequestHandler

    mod = _mod()
    monkeypatch.chdir(tmp_path)
    monkeypatch.setenv("GC_API_SOCKET", "city.sock")
    received = []

    class CityProxy(BaseHTTPRequestHandler):
        def do_POST(self):
            received.append((self.path, self.headers.get("X-GC-Request"),
                             json.loads(self.rfile.read(int(self.headers["Content-Length"])))))
            self.send_response(200)
            self.end_headers()
            self.wfile.write(b'{"acknowledged":1}')

        def log_message(self, *args):
            pass

    args = ["inbound-redrive", "--conversation-id", "CFAKE", "--acknowledge", "420.01"]
    with socketserver.UnixStreamServer("city.sock", CityProxy) as proxy:
        proxy.timeout = 2
        thread = threading.Thread(target=proxy.handle_request)
        thread.start()
        try:
            assert mod.main(args) == 0
        finally:
            thread.join()
    assert json.loads(capsys.readouterr().out) == {"acknowledged": 1}
    assert received == [("/v0/city/test-city/svc/slack/internal/inbound/redrive",
                         "gc-slack-admin", {"conversation_id": "CFAKE", "acknowledge": "420.01"})]
    assert mod.main(args) == 1
    error = capsys.readouterr().err
    assert len(error.splitlines()) == 1 and "gc slack status" in error


def test_dead_letter_commands_in_supervised_city(monkeypatch):
    # The immediate notice and the repeated local alarm share this formatter.
    # Exercise its actual command lines, including the unread-thread variant.
    adapter = PACK_DIR / "adapter"
    alarm = (adapter / "dead_letter_alarm.go").read_text()
    assert "deadLetterRecoveryGuidance(" in (adapter / "inbound_dead_letter.go").read_text()
    assert alarm.count("deadLetterRecoveryGuidance(") >= 2
    commands = re.findall(r'gc slack ([\w% .-]+)', alarm)
    mod = _mod()
    monkeypatch.setenv("GC_API_BASE_URL", "http://localhost:9876")
    calls = []
    responses = [(200, {}), (200, {}), (202, {}), (200, {})]
    monkeypatch.setattr(mod.http.client, "HTTPConnection",
                        lambda *a, **kw: _FakeConn(responses, calls))
    seen = set()
    for command in commands:
        args = shlex.split(command.replace("%s", "CFAKE", 1).replace("%s", "420.01"))
        wrapper = (PACK_DIR / "commands" / (args[0] + ".sh")).read_text()
        if args[0] == "status":
            assert "slack_chat_status.py" in wrapper
            assert args[1:] in ([], ["--json"])
            assert '"--json"' in (SCRIPTS_DIR / "slack_chat_status.py").read_text()
        else:
            assert "slack_company_admin.py" in wrapper
            assert mod.main(args) == 0
        seen.add(command)
    assert seen == {"status", "status --json", "inbound-redrive --conversation-id %s",
                    "inbound-redrive --conversation-id %s --acknowledge %s"}
    assert len(calls) == 4
    assert all(c["url"] == "/v0/city/test-city/svc/slack/internal/inbound/redrive" for c in calls)


# --------------------------------------------------------------------------
# 2. company-status — rendering from mixed on-disk + endpoint state.
# --------------------------------------------------------------------------

def _install_claimed(mod, fixture_name: str) -> str:
    # Prune evicts terminal records keyed on result_claimed_at (fallback
    # created_at); the golden fixtures freeze both to their authoring date,
    # which ages past the retention floor. Re-stamp both to now.
    data = json.loads((FIXTURES / fixture_name).read_text())
    _fresh = mod.outbound._rfc3339(mod.outbound._now())
    data["created_at"] = _fresh
    if data.get("result_claimed_at"):
        data["result_claimed_at"] = _fresh
    key = mod.outbound.delegation_filename(data["team_id"], data["channel_id"], data["ts"])
    ddir = mod.outbound.delegations_dir()
    ddir.mkdir(parents=True, exist_ok=True)
    (ddir / key).write_text(json.dumps(data))
    return key


def _write_stale_posting_intent(mod) -> None:
    ob = mod.outbound
    intent = ob.build_intent(
        nonce="gcs-stale00000000000", retry_seq=0, source_agent="ollie",
        source_app_id="A0AAAAAA1", source_bot_user_id="U0AAAAAA1", target_agent="riley",
        target_bot_user_id="U0AAAAAA2", team_id="T0AAAAAAA", channel_id="C0AAAAAAA",
        room="orchestrator-team", human_root_ts="1700000000.000100",
        requester_session="ollie-main", body_hex="66" * 32)
    intent["status"] = "posting"
    from datetime import timedelta
    intent["retry_deadline"] = ob._rfc3339(ob._now() - timedelta(minutes=10))
    ob.write_intent(intent)


def test_company_status_renders_groups_snapshots_stale_and_receipts(
        monkeypatch, capsys) -> None:
    mod = _mod()
    _install_claimed(mod, "claimed_delegation_not_ready.json")
    _write_stale_posting_intent(mod)
    receipts_body = {"receipts": [{
        "id": "in-abc", "status": "failed", "reason": "correlation_pending",
        "targets": [{"session": "ollie-main", "kind": "peer_result",
                     "status": "failed", "attempts": 3, "detail": "attempts_exhausted"}],
        "ack_state": "eyes",
    }]}
    calls = _mock_conn(mod, monkeypatch, [(200, receipts_body), (200, {"company": {}})])

    rc = mod.cmd_company_status([])
    assert rc == 0
    out = json.loads(capsys.readouterr().out)

    assert len(out["groups"]) == 1
    grp = out["groups"][0]
    assert grp["group"] == [
        "T0AAAAAAA", "C0AAAAAAA", "1700000000.000100", "U0AAAAAA1", "ollie-main"]
    snap = grp["delegations"][0]["synthesis"]
    assert snap["synthesis_state_available"] is True
    assert snap["synthesis_ready"] is False
    assert snap["compatible_delegation_count"] == 2

    assert len(out["stale_posting_intents"]) == 1
    assert out["stale_posting_intents"][0]["nonce"] == "gcs-stale00000000000"

    assert out["receipts"][0]["id"] == "in-abc"
    # The Python-owned reads and the endpoint read are one command.
    assert calls[0]["method"] == "GET"
    assert calls[0]["url"].startswith("/internal/company/receipts")


def _receipt(mod, name: str, *, minutes: int, **fields) -> None:
    ob = mod.outbound
    from datetime import timedelta
    at = ob._rfc3339(ob._now() - timedelta(minutes=minutes))
    ob.ingress_dir().mkdir(parents=True, exist_ok=True)
    (ob.ingress_dir() / f"in-{name}.json").write_text(json.dumps({
        "id": f"in-{name}", "received_at": at, "status": "routing",
        "event": {"text": "a secret"}, **fields}))


def test_company_status_open_lists_what_is_not_done(monkeypatch, capsys) -> None:
    mod = _mod()
    monkeypatch.setattr(mod, "_internal_request", lambda *a, **k: pytest.fail("the adapter was asked"))
    posted, planned = "2026-12-24T08:00:00Z", "2026-12-24T08:00:30Z"

    def target(**fields):
        return {"targets": {"s ollie": {"session": "ollie", "status": "pending", **fields}}}
    _receipt(mod, "a", minutes=90, **target(retry_at=planned, detail="gc said a secret"))
    _receipt(mod, "b", minutes=80, **target(retry_at=planned, detail="waiting_behind_an_older_line"))
    _receipt(mod, "c", minutes=70, **target(posted_at=posted, retry_at=planned))
    _receipt(mod, "d", minutes=60, **target(posted_at=posted, refused_at=posted, retry_at=planned))
    _receipt(mod, "e", minutes=50, **target(posted_at=posted, may_be_in_pane=True, retry_at=planned))
    _receipt(mod, "f", minutes=40, **target(posted_at=posted, request_id="r1"))
    _receipt(mod, "g", minutes=30, **target())
    _receipt(mod, "h", minutes=20, status="received")
    _receipt(mod, "i", minutes=15, status="delivered", mention_only_pending=[
        {"session_id": "m1", "not_there": True}, {"session_id": "m2"}])
    _receipt(mod, "j", minutes=12, status="delivered", mention_only_lane={"app_id": "A1"})
    # Done with, or too old for any adapter to take up again.
    _receipt(mod, "k", minutes=5, status="delivered", targets={
        "s ollie": {"session": "ollie", "status": "delivered", "posted_at": posted}})
    _receipt(mod, "l", minutes=25 * 60, status="failed", mention_only_pending=[{"session_id": "m1"}])

    assert mod.main(["company-status", "--open"]) == 0
    printed = capsys.readouterr().out
    assert "secret" not in printed
    out = json.loads(printed)
    assert out["count"] == len(out["open"]) == 11
    assert [(o["receipt"], o["road"], o["session"], o["state"], o["age_minutes"]) for o in out["open"]] == [
        ("in-a", "company", "ollie", "refused, tried again", 90),
        ("in-b", "company", "ollie", "waits behind an older line", 80),
        ("in-c", "company", "ollie", "nobody knows whether it landed", 70),
        ("in-d", "company", "ollie", "refused, looked for first", 60),
        ("in-e", "company", "ollie", "may stand in the input line", 50),
        ("in-f", "company", "ollie", "accepted, no result yet", 40),
        ("in-g", "company", "ollie", "not posted yet", 30),
        ("in-h", "company", "", "no session chosen yet", 20),
        ("in-i", "mention-only", "m1", "refused or waiting, tried again", 15),
        ("in-i", "mention-only", "m2", "nobody knows whether it landed", 15),
        ("in-j", "mention-only", "", "no session chosen yet", 12),
    ]


def test_company_status_open_says_where_a_typed_line_is(monkeypatch, capsys) -> None:
    """gc typed it and no turn was seen to be given it: the receipt says more
    than that nobody knows."""
    mod = _mod()
    at = "2026-12-24T08:00:00Z"
    typed = {"session": "ollie", "status": "pending", "posted_at": at, "typed_at": at, "retry_at": at}
    for n, (name, fields) in enumerate({
        "a": {"detail": "typed_not_read_yet", "at_session": True},
        "b": {"detail": "typed_not_read_yet"},
        "c": {"detail": "waits_in_gcs_queue"},
        "d": {"detail": "typed_and_the_transcript_is_silent", "at_session": True},
        "dd": {"detail": "waits_for_the_next_tool_call", "at_session": True},
        "de": {"detail": "given_to_a_conversation_on_its_way_out"},
    }.items()):
        _receipt(mod, name, minutes=90 - n, targets={"s ollie": {**typed, **fields}})
    _receipt(mod, "e", minutes=10, status="delivered", mention_only_pending=[
        {"session_id": "m1", "typed_at": at, "typed_into": "one"}])
    assert mod.main(["company-status", "--open"]) == 0
    assert [o["state"] for o in json.loads(capsys.readouterr().out)["open"]] == [
        "typed into a live session, not read yet",
        "typed, no live session is known to have it",
        "waits in gc's own queue",
        "typed into a live session that writes no transcript",
        "waits for the session's next tool call",
        "given to a conversation on its way out",
        "typed, not read yet",
    ]


def test_company_status_open_never_says_nothing_when_it_cannot_tell(monkeypatch, capsys) -> None:
    mod = _mod()
    assert mod.main(["company-status", "--open"]) == 1  # no receipts folder at all
    assert "error" in capsys.readouterr().err
    mod.outbound.ingress_dir().mkdir(parents=True)
    assert mod.main(["company-status", "--open"]) == 0
    folder = mod.outbound.ingress_dir()
    empty = {"folder": str(folder), "count": 0, "open": [], "set_aside": 0}
    assert json.loads(capsys.readouterr().out) == empty
    # The adapter renames a receipt that it cannot read.
    (folder / "in-w.json-0a1b2c.corrupt").write_text("{")
    assert mod.main(["company-status", "--open"]) == 0
    assert json.loads(capsys.readouterr().out) == {**empty, "set_aside": 1}
    (mod.outbound.ingress_dir() / "in-x.json").write_text("{")
    assert mod.main(["company-status", "--open"]) == 1
    assert "in-x.json" in capsys.readouterr().err
    # A link to nothing is there, and its receipt cannot be read.
    (folder / "in-x.json").unlink()
    (folder / "in-y.json").symlink_to(folder / "gone")
    assert mod.main(["company-status", "--open"]) == 1
    assert "in-y.json" in capsys.readouterr().err


def test_company_status_scopes_receipt_query_with_origin(monkeypatch, capsys) -> None:
    mod = _mod()
    calls = _mock_conn(mod, monkeypatch, [(200, {"receipts": []}), (200, {"company": {}})])
    rc = mod.cmd_company_status(["--origin", "T0AAAAAAA:C0AAAAAAA:1700000000.000500"])
    assert rc == 0
    assert "origin=T0AAAAAAA" in calls[0]["url"]


def test_company_status_filters_by_receipt_id(monkeypatch, capsys) -> None:
    mod = _mod()
    body = {"receipts": [{"id": "in-abc"}, {"id": "in-def"}]}
    _mock_conn(mod, monkeypatch, [(200, body), (200, {"company": {}})])
    rc = mod.cmd_company_status(["--receipt", "in-def"])
    assert rc == 0
    out = json.loads(capsys.readouterr().out)
    assert [r["id"] for r in out["receipts"]] == ["in-def"]


def test_company_status_surfaces_endpoint_unreachable(monkeypatch, capsys) -> None:
    mod = _mod()

    class _BoomConn:
        def request(self, *a, **k):
            raise ConnectionRefusedError("connection refused")

        def getresponse(self):  # pragma: no cover - never reached
            raise AssertionError

        def close(self):
            pass

    monkeypatch.setattr(mod, "internal_connection", lambda *a, **k: _BoomConn())
    rc = mod.cmd_company_status([])
    assert rc == 0
    out = json.loads(capsys.readouterr().out)
    assert out["receipts"] == []
    assert "unreachable" in out["receipts_error"]


# --------------------------------------------------------------------------
# 3. company-redrive — client behavior.
# --------------------------------------------------------------------------

def test_redrive_passes_targets_and_include_failed(monkeypatch, capsys) -> None:
    mod = _mod()
    calls = _mock_conn(mod, monkeypatch, [(200, {"redriven": ["ollie-main"]})])
    rc = mod.cmd_company_redrive([
        "--origin", "T0AAAAAAA:C0AAAAAAA:1700000000.000500",
        "--target", "ollie-main", "--target", "seth-main", "--include-failed"])
    assert rc == 0
    assert calls[0]["method"] == "POST"
    assert calls[0]["url"] == "/internal/company/redrive"
    body = calls[0]["body"]
    assert body["targets"] == ["ollie-main", "seth-main"]
    assert body["include_failed"] is True
    assert body["origin"] == {"team_id": "T0AAAAAAA", "channel_id": "C0AAAAAAA",
                              "ts": "1700000000.000500"}


def test_redrive_by_receipt_id(monkeypatch, capsys) -> None:
    mod = _mod()
    calls = _mock_conn(mod, monkeypatch, [(200, {"ok": True})])
    rc = mod.cmd_company_redrive(["--receipt", "in-abc"])
    assert rc == 0
    body = calls[0]["body"]
    assert body["receipt"] == "in-abc"
    assert body["targets"] == [] and body["include_failed"] is False
    assert "origin" not in body


def test_redrive_requires_a_selector(monkeypatch) -> None:
    mod = _mod()
    _mock_conn(mod, monkeypatch, [])
    with pytest.raises(SystemExit):  # argparse mutually-exclusive required group
        mod.cmd_company_redrive(["--target", "ollie-main"])


def test_redrive_404_surfaced(monkeypatch, capsys) -> None:
    mod = _mod()
    _mock_conn(mod, monkeypatch, [(404, {"error": "gone"})])
    rc = mod.cmd_company_redrive(["--receipt", "in-old"])
    assert rc == 1
    assert "gone" in capsys.readouterr().err.lower() or "swept" in capsys.readouterr().err


def test_redrive_409_retries_then_succeeds(monkeypatch, capsys) -> None:
    mod = _mod()
    monkeypatch.setattr(mod, "_sleep", lambda *_a, **_k: None)
    calls = _mock_conn(mod, monkeypatch,
                       [(409, None), (409, None), (200, {"ok": True})])
    rc = mod.cmd_company_redrive(["--receipt", "in-abc"])
    assert rc == 0
    assert len(calls) == 3  # two 409s then the successful retry


def test_redrive_409_exhausts_retries(monkeypatch, capsys) -> None:
    mod = _mod()
    monkeypatch.setattr(mod, "_sleep", lambda *_a, **_k: None)
    responses = [(409, None)] * (mod._REDRIVE_MAX_RETRIES + 1)
    calls = _mock_conn(mod, monkeypatch, responses)
    rc = mod.cmd_company_redrive(["--receipt", "in-abc"])
    assert rc == 1
    assert len(calls) == mod._REDRIVE_MAX_RETRIES + 1
    assert "409" in capsys.readouterr().err


def test_redrive_422_empty_selection_surfaced(monkeypatch, capsys) -> None:
    """Empty effective selection: the endpoint returns 422 with a machine-
    readable reason instead of a success-shaped no-op — surface it, exit 1."""
    mod = _mod()
    _mock_conn(mod, monkeypatch, [(422, {
        "error": "no eligible targets to redrive", "reason": "empty_selection"})])
    rc = mod.cmd_company_redrive(["--receipt", "in-abc"])
    assert rc == 1
    err = capsys.readouterr().err
    assert "empty_selection" in err


def test_redrive_200_warns_on_unresolvable_targets(monkeypatch, capsys) -> None:
    """Mixed reset + unresolvable: the reset lands (exit 0), but still-unbound
    targets are surfaced per-target as a warning on stderr."""
    mod = _mod()
    body = {
        "receipt": "in-abc", "leg": "targets", "status": "routing",
        "reset_targets": ["ollie-main"],
        "unresolvable": [
            {"agent": "riley", "reason": "no company binding for riley"}],
    }
    _mock_conn(mod, monkeypatch, [(200, body)])
    rc = mod.cmd_company_redrive(["--receipt", "in-abc", "--include-failed"])
    assert rc == 0  # partial success: the bound reset applied
    cap = capsys.readouterr()
    out = json.loads(cap.out)
    assert out["reset_targets"] == ["ollie-main"]
    assert "riley" in cap.err
    assert "unresolvable" in cap.err.lower()


# --------------------------------------------------------------------------
# 4. company-redact — client behavior.
# --------------------------------------------------------------------------

def test_redact_by_receipt_id(monkeypatch, capsys) -> None:
    mod = _mod()
    calls = _mock_conn(mod, monkeypatch, [(200, {"receipt": "in-abc", "redacted": True})])
    rc = mod.cmd_company_redact(["--receipt", "in-abc"])
    assert rc == 0
    assert calls[0]["method"] == "POST"
    assert calls[0]["url"] == "/internal/company/redact"
    assert calls[0]["body"] == {"receipt": "in-abc"}
    out = json.loads(capsys.readouterr().out)
    assert out["redacted"] is True


def test_redact_by_origin(monkeypatch, capsys) -> None:
    mod = _mod()
    calls = _mock_conn(mod, monkeypatch, [(200, {"redacted": True})])
    rc = mod.cmd_company_redact(["--origin", "T0AAAAAAA:C0AAAAAAA:1700000000.000500"])
    assert rc == 0
    assert calls[0]["body"]["origin"] == {
        "team_id": "T0AAAAAAA", "channel_id": "C0AAAAAAA", "ts": "1700000000.000500"}


def test_redact_requires_a_selector(monkeypatch) -> None:
    mod = _mod()
    _mock_conn(mod, monkeypatch, [])
    with pytest.raises(SystemExit):  # argparse mutually-exclusive required group
        mod.cmd_company_redact([])


def test_redact_404_surfaced(monkeypatch, capsys) -> None:
    mod = _mod()
    _mock_conn(mod, monkeypatch, [(404, {"error": "gone"})])
    rc = mod.cmd_company_redact(["--receipt", "in-old"])
    assert rc == 1
    assert "swept" in capsys.readouterr().err


def test_redact_409_single_flight_retries_then_succeeds(monkeypatch, capsys) -> None:
    mod = _mod()
    monkeypatch.setattr(mod, "_sleep", lambda *_a, **_k: None)
    calls = _mock_conn(mod, monkeypatch, [
        (409, {"error": "receipt single-flight held elsewhere"}),
        (200, {"redacted": True})])
    rc = mod.cmd_company_redact(["--receipt", "in-abc"])
    assert rc == 0
    assert len(calls) == 2  # one held 409 then the successful retry


def test_redact_409_legacy_embedded_no_retry(monkeypatch, capsys) -> None:
    """A legacy embedded receipt (no separable body) is a non-retryable 409."""
    mod = _mod()
    monkeypatch.setattr(mod, "_sleep", lambda *_a, **_k: None)
    calls = _mock_conn(mod, monkeypatch, [
        (409, {"error": "receipt in-abc is a legacy embedded receipt with no separable body to redact"})])
    rc = mod.cmd_company_redact(["--receipt", "in-abc"])
    assert rc == 1
    assert len(calls) == 1  # no retry on the legacy case
    assert "legacy" in capsys.readouterr().err


def test_company_status_shows_each_seats_reply_command_check(monkeypatch, capsys) -> None:
    """A seat whose prompt lacks the slack-v0 reply command is listed: its
    reminders carry the whole Reply command instead of the turn ref alone."""
    mod = _mod()
    calls = _mock_conn(mod, monkeypatch, [
        (200, {"receipts": []}),
        (200, {"registered": "full", "channel": {},
               "company": {"seat-a": {"has_command": True}, "seat-b": {"has_command": False}}}),
    ])
    assert mod.cmd_company_status([]) == 0
    out = json.loads(capsys.readouterr().out)
    assert out["reply_command"] == {"seat-a": {"has_command": True}, "seat-b": {"has_command": False}}
    assert calls[1]["url"] == "/reply-check"


# Copies owed to named seats.
# --------------------------------------------------------------------------

def _seat_receipts(mod) -> None:
    ops = {"record": "ci-1", "name": "ops", "handle": True, "word": 2}
    _receipt(mod, "a", minutes=30, status="no_delivery", kind="seats", seat_rows=[
        {"session": "ci-1", "names": [ops], "held": "typed", "detail": "typed_not_read_yet"}],
        seat_asked=[{"at": 4, "words": 1}], seat_open="gc did not say whose the name is",
        seat_rows_done=[{"session": "ci-2", "names": [ops], "held": "typed", "end": "delivered"}])
    _receipt(mod, "b", minutes=20, status="delivered", seat_rows_done=[
        {"session": "ci-3", "names": [ops], "end": "set_aside", "why": "handed_over", "to": "ci-4"},
        {"names": None, "word": {"at": -2, "words": 1}, "end": "set_aside", "why": "a_day", "detail": "gc did not say"}])
    _receipt(mod, "c", minutes=10, status="delivered")


def test_seat_copies_lists_what_is_owed(monkeypatch, capsys) -> None:
    mod = _mod()
    monkeypatch.setattr(mod, "_internal_request", lambda *a, **k: pytest.fail("the adapter was asked"))
    _seat_receipts(mod)
    assert mod.main(["seat-copies"]) == 0
    out = json.loads(capsys.readouterr().out)
    assert out["count"] == 2
    assert [(o["receipt"], o.get("names"), o.get("session"), o.get("question"), o["state"], o["age_minutes"]) for o in out["copies"]] == [
        ("in-a", ["@ops"], "ci-1", None, "typed", 30), ("in-a", None, None, "w4", "asked", 30)]


def test_seat_copies_lists_what_was_set_aside_and_why(monkeypatch, capsys) -> None:
    mod = _mod()
    _seat_receipts(mod)
    assert mod.main(["seat-copies", "--set-aside"]) == 0
    out = json.loads(capsys.readouterr().out)
    assert [(o["receipt"], o.get("session"), o.get("question"), o["state"], o["why"], o.get("to")) for o in out["copies"]] == [
        ("in-b", "ci-3", None, "set_aside", "handed_over", "ci-4"), ("in-b", None, "m2", "set_aside", "a_day", None)]


def test_seat_copies_never_says_nothing_when_it_cannot_tell(monkeypatch, capsys) -> None:
    mod = _mod()
    assert mod.main(["seat-copies"]) == 1
    mod.outbound.ingress_dir().mkdir(parents=True)
    (mod.outbound.ingress_dir() / "in-x.json").write_text("{")
    assert mod.main(["seat-copies"]) == 1
    assert "in-x.json" in capsys.readouterr().err


def test_seat_copies_ends_one_by_command(monkeypatch, capsys) -> None:
    mod = _mod()
    calls = _mock_conn(mod, monkeypatch, [(200, {"receipt": "in-a", "set_aside": 1}), (404, {"error": "the line owes no such copy"})])
    assert mod.main(["seat-copies", "--end", "in-a", "--session", "ci-1"]) == 0
    assert calls[0]["method"] == "POST" and calls[0]["url"] == "/internal/company/seat-copy"
    assert calls[0]["body"] == {"receipt": "in-a", "session": "ci-1"}
    assert mod.main(["seat-copies", "--end", "in-a", "--question", "w4"]) == 1
    assert calls[1]["body"] == {"receipt": "in-a", "question": "w4"}
    assert "no such copy" in capsys.readouterr().err
    for wrong in (["--end", "in-a"], ["--session", "ci-1"], ["--end", "in-a", "--session", "a", "--question", "w4"], ["--end", "in-a", "--name", "ops"]):
        with pytest.raises(SystemExit):
            mod.main(["seat-copies", *wrong])


def test_seat_copies_says_how_to_name_each_word(monkeypatch, capsys) -> None:
    """The listing has a selector for each word that is asked, and the command takes it as it
    stands there: none of them can be read as an option. A session behind it takes one
    registration away. The adapter spells it the same (SeatWord.selector)."""
    mod = _mod()
    _receipt(mod, "q", minutes=5, status="no_delivery", kind="seats", seat_rows=[{"session": "ci-1", "names": [], "held": "typed"}],
             seat_asked=[{"at": 0, "words": 1}, {"at": 7, "words": 2}, {"at": -1, "words": 1}])
    assert mod.main(["seat-copies"]) == 0
    questions = [o["question"] for o in json.loads(capsys.readouterr().out)["copies"] if o["state"] == "asked"]
    assert questions == ["w0", "w7", "m1"]
    calls = _mock_conn(mod, monkeypatch, [(200, {"receipt": "in-q", "set_aside": 1})] * 3 + [(200, {"receipt": "in-q", "noted": 1})])
    for question in [*questions, "m1:rig/planner"]:
        assert mod.main(["seat-copies", "--end", "in-q", "--question", question]) == 0
    assert [c["body"]["question"] for c in calls] == [*questions, "m1:rig/planner"]


def test_seat_copies_of_an_older_adapter(capsys) -> None:
    """An adapter before this one wrote its questions by name. The name is not read: every word
    of the line counts as asked, and has no place before the adapter has read the line again."""
    mod = _mod()
    _receipt(mod, "o", minutes=5, status="no_delivery", kind="seats", seat_rows=[{"names": [{"record": "rig/planner", "name": "Quill", "word": 2}]}])
    assert mod.main(["seat-copies"]) == 0
    raw = capsys.readouterr().out
    copies = json.loads(raw)["copies"]
    assert [(c["state"], c.get("question")) for c in copies] == [("asked", None)] and "Quill" not in raw and "planner" not in raw

def test_company_status_open_has_the_copies_of_named_seats(monkeypatch, capsys) -> None:
    mod = _mod()
    _seat_receipts(mod)
    assert mod.main(["company-status", "--open"]) == 0
    assert [(o["receipt"], o["road"], o["session"], o["state"]) for o in json.loads(capsys.readouterr().out)["open"]] == [
        ("in-a", "named seat", "ci-1", "typed, not read yet"), ("in-a", "named seat", "", "word w4: gc did not say whose the name is")]
