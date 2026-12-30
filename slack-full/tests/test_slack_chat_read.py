"""Tests for ``gc slack read`` — native channel/thread history via bot token.

The script talks straight to the Slack Web API (conversations.history,
conversations.replies, users.info) with the adapter's bot token. Tests
run ``main()`` in-process against a scripted local HTTP server standing
in for slack.com, so pagination, rate-limit retries, auth headers, and
error mapping are exercised over the real urllib transport.
"""

from __future__ import annotations

import http.server
import json
import os
import pathlib
import socketserver
import subprocess
import sys
import threading
import urllib.parse
from typing import Any, Callable

import pytest

PACK_DIR = pathlib.Path(__file__).resolve().parent.parent
SCRIPTS_DIR = PACK_DIR / "scripts"
sys.path.insert(0, str(SCRIPTS_DIR))

Responder = Callable[[dict[str, str], dict[str, str]],
                     tuple[int, Any] | tuple[int, Any, int]]


class ScriptedSlackAPI:
    """Local HTTP server whose per-path behavior is a test-supplied callable.

    A responder receives (query-params, request-headers) and returns
    (status, payload) or (status, payload, cut_after_bytes); dict payloads
    are JSON-encoded, bytes pass through. A cut sends the full Content-Length
    but closes after the requested bytes. Every request is recorded.
    """

    def __init__(self) -> None:
        self.handlers: dict[str, Responder] = {}
        self.requests: list[dict[str, Any]] = []
        self._lock = threading.Lock()
        outer = self

        class _Handler(http.server.BaseHTTPRequestHandler):
            def do_GET(self) -> None:  # noqa: N802 — stdlib API name
                parsed = urllib.parse.urlsplit(self.path)
                query = dict(urllib.parse.parse_qsl(parsed.query))
                with outer._lock:
                    outer.requests.append({
                        "path": parsed.path,
                        "query": query,
                        "auth": self.headers.get("Authorization", ""),
                    })
                responder = outer.handlers.get(parsed.path)
                if responder is None:
                    self.send_response(404)
                    self.end_headers()
                    return
                response = responder(query, dict(self.headers))
                status, payload = response[:2]
                cut_after_bytes = response[2] if len(response) == 3 else None
                body = payload if isinstance(payload, bytes) else json.dumps(payload).encode()
                self.send_response(status)
                if status == 429:
                    self.send_header("Retry-After", "1")
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body if cut_after_bytes is None else body[:cut_after_bytes])
                if cut_after_bytes is not None:
                    self.wfile.flush()
                    self.close_connection = True

            def do_POST(self) -> None:  # noqa: N802 — stdlib API name
                """The adapter's side: a responder gets the JSON body as its query."""
                body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
                with outer._lock:
                    outer.requests.append({"path": self.path, "body": body,
                                           "headers": dict(self.headers)})
                status, payload = outer.handlers[self.path](body, dict(self.headers))
                answer = payload if isinstance(payload, bytes) else json.dumps(payload).encode()
                self.send_response(status)
                if status == 429:
                    self.send_header("Retry-After", "7")
                self.send_header("Content-Length", str(len(answer)))
                self.end_headers()
                self.wfile.write(answer)

            def log_message(self, *args: Any, **kwargs: Any) -> None:
                return

        self._server = socketserver.TCPServer(("127.0.0.1", 0), _Handler)
        self._thread = threading.Thread(
            target=self._server.serve_forever, daemon=True, name="scripted-slack-api")
        self._thread.start()

    @property
    def url(self) -> str:
        host, port = self._server.server_address
        return f"http://{host}:{port}"

    def close(self) -> None:
        self._server.shutdown()
        self._server.server_close()

    def calls(self, path: str) -> list[dict[str, Any]]:
        with self._lock:
            return [r for r in self.requests if r["path"] == path]


@pytest.fixture()
def slack_api():
    api = ScriptedSlackAPI()
    yield api
    api.close()


@pytest.fixture(autouse=True)
def _isolate_env(monkeypatch: pytest.MonkeyPatch, tmp_path: pathlib.Path) -> None:
    # Point the adapter-env loader at a nonexistent file so importing
    # slack_intake_common on a dev box never slurps the REAL bot token
    # into the test environment.
    monkeypatch.setenv("GC_SLACK_ADAPTER_ENV", str(tmp_path / "no-adapter-env"))
    monkeypatch.setenv("SLACK_BOT_TOKEN", "xoxb-test-token")
    monkeypatch.setenv("GC_CITY_NAME", "test-city")
    monkeypatch.setenv("GC_CITY_PATH", str(tmp_path))


def _import_module(monkeypatch: pytest.MonkeyPatch, base_url: str):
    monkeypatch.setenv("SLACK_API_BASE_URL", base_url)
    for name in ("slack_chat_read", "slack_intake_common"):
        sys.modules.pop(name, None)
    import slack_chat_read  # type: ignore
    return slack_chat_read


def _msg(ts: str, user: str, text: str, **extra: Any) -> dict[str, Any]:
    return {"type": "message", "ts": ts, "user": user, "text": text, **extra}


def _static(payload: Any, status: int = 200) -> Responder:
    return lambda query, headers: (status, payload)


def _users_info(names: dict[str, str]) -> Responder:
    def responder(query: dict[str, str], headers: dict[str, str]) -> tuple[int, Any]:
        uid = query.get("user", "")
        if uid not in names:
            return 200, {"ok": False, "error": "user_not_found"}
        return 200, {"ok": True, "user": {"name": uid.lower(),
                                          "profile": {"display_name": names[uid]}}}
    return responder


# --- channel history ------------------------------------------------------

def test_history_renders_chronological_with_names(slack_api, monkeypatch, capsys):
    mod = _import_module(monkeypatch, slack_api.url)
    # Slack returns newest-first; the renderer must flip to oldest-first.
    slack_api.handlers["/conversations.history"] = _static({
        "ok": True,
        "messages": [
            _msg("200.0002", "U2", "second", reply_count=3),
            _msg("100.0001", "U1", "first\nsecond line"),
        ],
        "has_more": False,
    })
    slack_api.handlers["/users.info"] = _users_info({"U1": "Example", "U2": "Example Reader Two"})

    assert mod.main(["--conversation-id", "C0TEST"]) == 0
    out = capsys.readouterr().out

    assert out.index("first") < out.index("second line") < out.index("Example Reader Two")
    assert "Example (U1)" in out
    assert "  second line" in out  # multi-line text stays indented under its header
    # Thread hint points at the parent ts with a runnable command.
    assert "--thread-ts 200.0002" in out
    # The read carried the bot token.
    assert slack_api.calls("/conversations.history")[0]["auth"] == "Bearer xoxb-test-token"


def test_history_paginates_with_cursor(slack_api, monkeypatch, capsys):
    mod = _import_module(monkeypatch, slack_api.url)
    pages = [
        {"ok": True, "messages": [_msg("300.0", "U1", "newest")],
         "has_more": True, "response_metadata": {"next_cursor": "CUR1"}},
        {"ok": True, "messages": [_msg("200.0", "U1", "older")], "has_more": False},
    ]

    def history(query: dict[str, str], headers: dict[str, str]) -> tuple[int, Any]:
        return 200, (pages[1] if query.get("cursor") == "CUR1" else pages[0])

    slack_api.handlers["/conversations.history"] = history

    assert mod.main(["--conversation-id", "C0TEST", "--limit", "5",
                     "--no-names", "--json"]) == 0
    data = json.loads(capsys.readouterr().out)
    assert [m["text"] for m in data["messages"]] == ["older", "newest"]
    assert data["has_more"] is False
    calls = slack_api.calls("/conversations.history")
    assert len(calls) == 2
    assert calls[1]["query"]["cursor"] == "CUR1"


def test_history_limit_stops_early_and_reports_more(slack_api, monkeypatch, capsys):
    mod = _import_module(monkeypatch, slack_api.url)
    slack_api.handlers["/conversations.history"] = _static({
        "ok": True,
        "messages": [_msg("300.0", "U1", "newest"), _msg("200.0", "U1", "older")],
        "has_more": True,
        "response_metadata": {"next_cursor": "CUR1"},
    })

    assert mod.main(["--conversation-id", "C0TEST", "--limit", "2",
                     "--no-names", "--json"]) == 0
    data = json.loads(capsys.readouterr().out)
    assert data["count"] == 2
    assert data["has_more"] is True
    # limit satisfied on page one — no second fetch.
    assert len(slack_api.calls("/conversations.history")) == 1


def test_history_passes_window_bounds(slack_api, monkeypatch, capsys):
    mod = _import_module(monkeypatch, slack_api.url)
    slack_api.handlers["/conversations.history"] = _static(
        {"ok": True, "messages": [], "has_more": False})

    assert mod.main(["--conversation-id", "C0TEST", "--oldest", "100.0",
                     "--newest", "900.0", "--no-names", "--json"]) == 0
    query = slack_api.calls("/conversations.history")[0]["query"]
    assert query["oldest"] == "100.0"
    assert query["latest"] == "900.0"


# --- thread replies -------------------------------------------------------

def test_thread_mode_uses_replies_endpoint(slack_api, monkeypatch, capsys):
    mod = _import_module(monkeypatch, slack_api.url)
    slack_api.handlers["/conversations.replies"] = _static({
        "ok": True,
        "messages": [
            _msg("100.0", "U1", "parent", thread_ts="100.0", reply_count=1),
            _msg("150.0", "U2", "reply", thread_ts="100.0"),
        ],
        "has_more": False,
    })

    assert mod.main(["--conversation-id", "C0TEST", "--thread-ts", "100.0",
                     "--no-names", "--json"]) == 0
    data = json.loads(capsys.readouterr().out)
    assert data["mode"] == "replies"
    assert data["thread_ts"] == "100.0"
    assert [m["text"] for m in data["messages"]] == ["parent", "reply"]
    query = slack_api.calls("/conversations.replies")[0]["query"]
    assert query["ts"] == "100.0"
    assert query["channel"] == "C0TEST"


@pytest.mark.parametrize("thread", [False, True])
def test_read_keeps_human_own_and_peer_authors(slack_api, monkeypatch, capsys, thread):
    mod = _import_module(monkeypatch, slack_api.url)
    messages = [
        _msg("100.0", "U_HUMAN", "synthetic human"),
        _msg("101.0", "U_OWN", "synthetic own", bot_id="B_OWN"),
        _msg("102.0", "U_PEER", "synthetic peer", bot_id="B_PEER"),
    ]
    method = "/conversations.replies" if thread else "/conversations.history"
    slack_api.handlers[method] = _static({"ok": True, "messages": messages if thread else messages[::-1]})
    args = ["--conversation-id", "C_TEST", "--no-names", "--json"]
    if thread:
        args += ["--thread-ts", "100.0"]
    assert mod.main(args) == 0
    result = json.loads(capsys.readouterr().out)
    assert [m["text"] for m in result["messages"]] == [m["text"] for m in messages]


@pytest.mark.parametrize("limit", [1, 50])
def test_thread_read_retains_newest_n_across_all_pages(slack_api, monkeypatch, capsys, limit):
    mod = _import_module(monkeypatch, slack_api.url)
    messages = [_msg(f"{100 + i}.0", "U_TEST", f"synthetic {i}", bot_id="B_PEER" if i % 2 else "") for i in range(437)]

    def replies(query, headers):
        start = int(query.get("cursor", "0"))
        end = min(start + int(query["limit"]), len(messages))
        return 200, {"ok": True, "messages": messages[start:end], "has_more": end < len(messages),
                     "response_metadata": {"next_cursor": str(end) if end < len(messages) else ""}}

    slack_api.handlers["/conversations.replies"] = replies
    args = ["--conversation-id", "C_TEST", "--thread-ts", "100.0", "--no-names", "--json"]
    if limit != 50:
        args += ["--limit", str(limit)]
    assert mod.main(args) == 0
    result = json.loads(capsys.readouterr().out)
    assert [m["text"] for m in result["messages"]] == [m["text"] for m in messages[-limit:]]
    assert result["has_more"] is True
    calls = slack_api.calls("/conversations.replies")
    assert len(calls) == 3
    assert [call["query"]["limit"] for call in calls] == ["200", "200", "200"]


def test_thread_read_retries_cut_page_at_smaller_limit(slack_api, monkeypatch, capsys):
    mod = _import_module(monkeypatch, slack_api.url)
    sleeps: list[float] = []
    monkeypatch.setattr(mod, "_sleep", sleeps.append)
    messages = [_msg(f"{100 + i}.0", "U1", f"message {i}") for i in range(60)]

    def replies(query: dict[str, str], headers: dict[str, str]):
        start = int(query.get("cursor", "0"))
        page_limit = int(query["limit"])
        end = min(start + page_limit, len(messages))
        payload = {
            "ok": True, "messages": messages[start:end],
            "has_more": end < len(messages),
            "response_metadata": {"next_cursor": str(end) if end < len(messages) else ""},
        }
        if page_limit > 50:
            return 200, payload, 64
        return 200, payload

    slack_api.handlers["/conversations.replies"] = replies

    assert mod.main(["--conversation-id", "C0TEST", "--thread-ts", "100.0",
                     "--limit", "200", "--no-names", "--json"]) == 0
    captured = capsys.readouterr()
    data = json.loads(captured.out)
    assert data["count"] == 60
    assert [m["text"] for m in data["messages"]] == [f"message {i}" for i in range(60)]
    assert data["has_more"] is False
    queries = [call["query"] for call in slack_api.calls("/conversations.replies")]
    assert [(q["limit"], q.get("cursor", "")) for q in queries] == [
        ("200", ""), ("100", ""), ("50", ""), ("50", "50"),
    ]
    assert captured.err.splitlines() == [
        "conversations.replies: page cut at 64 bytes; retrying with limit 100",
        "conversations.replies: page cut at 64 bytes; retrying with limit 50",
    ]
    assert sleeps == [0, 0]


def test_persistent_cut_exits_with_one_line(slack_api, monkeypatch):
    monkeypatch.setenv("SLACK_API_BASE_URL", slack_api.url)
    slack_api.handlers["/conversations.replies"] = lambda query, headers: (
        200, {"ok": True, "messages": [_msg("100.0", "U1", "parent")],
              "has_more": False}, 16,
    )

    result = subprocess.run(
        [sys.executable, str(SCRIPTS_DIR / "slack_chat_read.py"),
         "--conversation-id", "C0TEST", "--thread-ts", "100.0",
         "--limit", "200", "--no-names", "--json"],
        env=os.environ.copy(), capture_output=True, text=True, timeout=10,
    )

    assert result.returncode == 1
    assert result.stdout == ""
    assert "Traceback" not in result.stderr
    lines = result.stderr.splitlines()
    assert lines[:3] == [
        f"conversations.replies: page cut at 16 bytes; retrying with limit {limit}"
        for limit in (100, 50, 20)
    ]
    assert len(lines) == 4  # Three fallback notices, then one terminal error.
    assert lines[-1].startswith("gc slack read:")
    assert "response cut short" in lines[-1]
    assert "--limit 20" in lines[-1]
    assert [call["query"]["limit"] for call in slack_api.calls("/conversations.replies")] == [
        "200", "100", "50", "20",
    ]


# --- rate limits ----------------------------------------------------------

def test_rate_limited_request_retries_after_wait(slack_api, monkeypatch, capsys):
    mod = _import_module(monkeypatch, slack_api.url)
    sleeps: list[float] = []
    monkeypatch.setattr(mod, "_sleep", sleeps.append)
    state = {"n": 0}

    def history(query: dict[str, str], headers: dict[str, str]) -> tuple[int, Any]:
        state["n"] += 1
        if state["n"] == 1:
            return 429, {"ok": False, "error": "ratelimited"}
        return 200, {"ok": True, "messages": [_msg("1.0", "U1", "hi")], "has_more": False}

    slack_api.handlers["/conversations.history"] = history

    assert mod.main(["--conversation-id", "C0TEST", "--no-names", "--json"]) == 0
    data = json.loads(capsys.readouterr().out)
    assert data["count"] == 1
    assert sleeps == [1.0]  # honored the mock's Retry-After: 1
    assert state["n"] == 2


def test_rate_limit_exhaustion_is_actionable(slack_api, monkeypatch):
    mod = _import_module(monkeypatch, slack_api.url)
    monkeypatch.setattr(mod, "_sleep", lambda s: None)
    slack_api.handlers["/conversations.history"] = _static(
        {"ok": False, "error": "ratelimited"}, status=429)

    with pytest.raises(SystemExit) as excinfo:
        mod.main(["--conversation-id", "C0TEST", "--no-names"])
    assert "rate limit" in str(excinfo.value)


# --- error mapping --------------------------------------------------------

@pytest.mark.parametrize("error,needle", [
    ("not_in_channel", "invite it"),
    ("channel_not_found", "not found"),
    ("missing_scope", "channels:history"),
    ("invalid_auth", "bot token"),
])
def test_slack_errors_map_to_clear_messages(slack_api, monkeypatch, error, needle):
    mod = _import_module(monkeypatch, slack_api.url)
    slack_api.handlers["/conversations.history"] = _static({"ok": False, "error": error})

    with pytest.raises(SystemExit) as excinfo:
        mod.main(["--conversation-id", "C0TEST", "--no-names"])
    assert needle in str(excinfo.value)
    assert "C0TEST" in str(excinfo.value) or error not in ("not_in_channel", "channel_not_found")


def test_missing_token_is_actionable(slack_api, monkeypatch):
    mod = _import_module(monkeypatch, slack_api.url)
    monkeypatch.delenv("SLACK_BOT_TOKEN")
    with pytest.raises(SystemExit) as excinfo:
        mod.main(["--conversation-id", "C0TEST"])
    assert "SLACK_BOT_TOKEN" in str(excinfo.value)


# --- attachments ----------------------------------------------------------

def _file_message(api_url: str) -> dict[str, Any]:
    return _msg("100.0", "U1", "see attached", files=[{
        "id": "F0AAA",
        "name": "trace.log",
        "mimetype": "text/plain",
        "size": 5,
        "url_private": f"{api_url}/files-pri/T0/F0AAA/trace.log",
    }])


def test_attachment_pointers_without_download(slack_api, monkeypatch, capsys):
    mod = _import_module(monkeypatch, slack_api.url)
    slack_api.handlers["/conversations.history"] = _static(
        {"ok": True, "messages": [_file_message(slack_api.url)], "has_more": False})

    assert mod.main(["--conversation-id", "C0TEST", "--no-names"]) == 0
    out = capsys.readouterr().out
    assert "[file] trace.log (text/plain, 5 bytes, id F0AAA)" in out
    assert "--download" in out
    assert not slack_api.calls("/files-pri/T0/F0AAA/trace.log")


def test_download_spools_to_inbound_store_layout(slack_api, monkeypatch, capsys, tmp_path):
    mod = _import_module(monkeypatch, slack_api.url)
    # The mock serves over http://127.0.0.1 which the Slack-host gate
    # rightly refuses; tests bypass the gate, not the transport.
    monkeypatch.setattr(mod, "_is_slack_file_url", lambda url: True)
    slack_api.handlers["/conversations.history"] = _static(
        {"ok": True, "messages": [_file_message(slack_api.url)], "has_more": False})
    slack_api.handlers["/files-pri/T0/F0AAA/trace.log"] = _static(b"bytes")
    store = tmp_path / "inbound"

    assert mod.main(["--conversation-id", "C0TEST", "--no-names", "--json",
                     "--download", "--download-dir", str(store)]) == 0
    dest = store / "C0TEST" / "100.0-trace.log"
    assert dest.read_bytes() == b"bytes"
    assert (dest.parent.stat().st_mode & 0o777) == 0o700
    data = json.loads(capsys.readouterr().out)
    assert data["messages"][0]["files"][0]["local_path"] == str(dest)
    # Download carried the bot token to the (mock) Slack CDN.
    assert slack_api.calls("/files-pri/T0/F0AAA/trace.log")[0]["auth"] == "Bearer xoxb-test-token"


def test_download_refuses_non_slack_hosts(slack_api, monkeypatch, capsys, tmp_path):
    mod = _import_module(monkeypatch, slack_api.url)
    slack_api.handlers["/conversations.history"] = _static(
        {"ok": True, "messages": [_file_message(slack_api.url)], "has_more": False})

    assert mod.main(["--conversation-id", "C0TEST", "--no-names", "--json",
                     "--download", "--download-dir", str(tmp_path / "inbound")]) == 0
    err = capsys.readouterr().err
    assert "refusing non-Slack file host" in err
    # Token never sent to the non-Slack host.
    assert not slack_api.calls("/files-pri/T0/F0AAA/trace.log")


def test_slack_file_url_gate():
    for name in ("slack_chat_read",):
        sys.modules.pop(name, None)
    import slack_chat_read as mod  # type: ignore

    assert mod._is_slack_file_url("https://files.slack.com/files-pri/T0/F0/x.png")
    assert mod._is_slack_file_url("https://slack-files.com/x")
    assert not mod._is_slack_file_url("http://files.slack.com/x")  # not https
    assert not mod._is_slack_file_url("https://files.slack.com:8443/x")  # odd port
    assert not mod._is_slack_file_url("https://evil.com/files.slack.com/x")
    assert not mod._is_slack_file_url("https://notslack.com/x")
    assert not mod._is_slack_file_url("//files.slack.com/x")  # protocol-relative


# --- adapter env loading --------------------------------------------------

def test_adapter_env_export_prefix_is_stripped(monkeypatch, tmp_path):
    """The live env file writes `export KEY=value`; the loader must strip
    the shell prefix or nothing loads (and bot-token reads break)."""
    env_file = tmp_path / "adapter-env"
    env_file.write_text(
        "# comment\n"
        "export SLACK_BOT_TOKEN='xoxb-from-file'\n"
        "SLACK_WORKSPACE_ID=T0PLAIN\n",
        encoding="utf-8",
    )
    monkeypatch.setenv("GC_SLACK_ADAPTER_ENV", str(env_file))
    monkeypatch.delenv("SLACK_BOT_TOKEN", raising=False)
    monkeypatch.delenv("SLACK_WORKSPACE_ID", raising=False)
    for name in ("slack_chat_read", "slack_intake_common"):
        sys.modules.pop(name, None)
    import slack_intake_common  # noqa: F401  # type: ignore

    import os
    assert os.environ["SLACK_BOT_TOKEN"] == "xoxb-from-file"
    assert os.environ["SLACK_WORKSPACE_ID"] == "T0PLAIN"


def test_adapter_env_honors_xdg_empty_override_and_missing_home(monkeypatch, tmp_path):
    """Default adapter env resolution matches adapter/run.sh."""
    import os

    fake_home = tmp_path / "home"
    home_env = fake_home / ".config" / "gc-slack-adapter" / "env"
    home_env.parent.mkdir(parents=True)
    home_env.write_text(
        "SLACK_BOT_TOKEN=xoxb-home\nSLACK_WORKSPACE_ID=T0HOME\n",
        encoding="utf-8",
    )
    xdg_dir = tmp_path / "xdg"
    xdg_env = xdg_dir / "gc-slack-adapter" / "env"
    xdg_env.parent.mkdir(parents=True)
    xdg_env.write_text(
        "SLACK_BOT_TOKEN=xoxb-xdg\nSLACK_WORKSPACE_ID=T0XDG\n",
        encoding="utf-8",
    )
    passwd_home = tmp_path / "passwd-home"
    passwd_env = passwd_home / ".config" / "gc-slack-adapter" / "env"
    passwd_env.parent.mkdir(parents=True)
    passwd_env.write_text(
        "SLACK_BOT_TOKEN=xoxb-passwd\nSLACK_WORKSPACE_ID=T0PASSWD\n",
        encoding="utf-8",
    )
    monkeypatch.setattr(pathlib.Path, "home", classmethod(lambda cls: passwd_home))

    # 1. XDG_CONFIG_HOME overrides HOME/.config, including when GC_SLACK_ADAPTER_ENV is empty.
    monkeypatch.setenv("HOME", str(fake_home))
    monkeypatch.setenv("XDG_CONFIG_HOME", str(xdg_dir))
    monkeypatch.setenv("GC_SLACK_ADAPTER_ENV", "")
    monkeypatch.delenv("SLACK_BOT_TOKEN", raising=False)
    monkeypatch.delenv("SLACK_WORKSPACE_ID", raising=False)
    sys.modules.pop("slack_intake_common", None)
    import slack_intake_common as common  # type: ignore

    assert os.environ["SLACK_BOT_TOKEN"] == "xoxb-xdg"
    assert os.environ["SLACK_WORKSPACE_ID"] == "T0XDG"

    # 2. Empty XDG_CONFIG_HOME falls back to HOME/.config dynamically (without re-import).
    monkeypatch.setenv("XDG_CONFIG_HOME", "")
    monkeypatch.delenv("SLACK_BOT_TOKEN", raising=False)
    monkeypatch.delenv("SLACK_WORKSPACE_ID", raising=False)
    common._maybe_load_adapter_env()
    assert os.environ["SLACK_BOT_TOKEN"] == "xoxb-home"
    assert os.environ["SLACK_WORKSPACE_ID"] == "T0HOME"

    # 3. Neither XDG_CONFIG_HOME nor HOME set -> no default path (never reads passwd home).
    monkeypatch.delenv("HOME", raising=False)
    monkeypatch.delenv("XDG_CONFIG_HOME", raising=False)
    monkeypatch.delenv("GC_SLACK_ADAPTER_ENV", raising=False)
    monkeypatch.delenv("SLACK_BOT_TOKEN", raising=False)
    monkeypatch.delenv("SLACK_WORKSPACE_ID", raising=False)
    common._maybe_load_adapter_env()
    assert "SLACK_BOT_TOKEN" not in os.environ
    assert "SLACK_WORKSPACE_ID" not in os.environ


def test_adapter_env_parses_inline_comments_and_quotes_like_shell(monkeypatch, tmp_path):
    """Inline comments and shell quoting match bash source in adapter/run.sh."""
    import os

    env_file = tmp_path / "adapter-env"
    env_file.write_text(
        "# leading comment\n"
        "SLACK_WORKSPACE_ID=T0OLD # overridden later in same file\n"
        "export\tSLACK_WORKSPACE_ID=T0AAAAAAA # prod workspace = main\n"
        'export SLACK_BOT_TOKEN="xoxb-quoted" # bot token\n'
        "SLACK_SIGNING_SECRET='sec # ret' # literal hash inside quotes\n"
        "GC_API_BASE_URL=http://127.0.0.1:8372#frag # unquoted adjacent hash stays\n"
        "TEST_SHELL_QUOTE='a'\\''b' # oauth shellQuote form\n"
        "TEST_EMPTY= # empty with comment\n"
        "TEST_PRESERVED=from-file\n",
        encoding="utf-8",
    )
    monkeypatch.setenv("GC_SLACK_ADAPTER_ENV", str(env_file))
    for key in (
        "SLACK_WORKSPACE_ID", "SLACK_BOT_TOKEN", "SLACK_SIGNING_SECRET",
        "GC_API_BASE_URL", "TEST_SHELL_QUOTE", "TEST_EMPTY",
    ):
        monkeypatch.setenv(key, "")
        monkeypatch.delenv(key, raising=False)
    monkeypatch.setenv("TEST_PRESERVED", "from-caller")

    sys.modules.pop("slack_intake_common", None)
    import slack_intake_common  # noqa: F401  # type: ignore

    assert os.environ["SLACK_WORKSPACE_ID"] == "T0AAAAAAA"
    assert os.environ["SLACK_BOT_TOKEN"] == "xoxb-quoted"
    assert os.environ["SLACK_SIGNING_SECRET"] == "sec # ret"
    assert os.environ["GC_API_BASE_URL"] == "http://127.0.0.1:8372#frag"
    assert os.environ["TEST_SHELL_QUOTE"] == "a'b"
    assert os.environ["TEST_EMPTY"] == ""
    assert os.environ["TEST_PRESERVED"] == "from-caller"


def _load_adapter_env(monkeypatch, env_file, content, *unset):
    """Import the loader against env_file, with the ``unset`` names absent."""
    env_file.write_bytes(content.encode("utf-8"))
    monkeypatch.setenv("GC_SLACK_ADAPTER_ENV", str(env_file))
    for key in unset:
        # Set first: undoing a delenv of an absent name restores nothing.
        monkeypatch.setenv(key, "")
        monkeypatch.delenv(key)
    sys.modules.pop("slack_intake_common", None)
    import slack_intake_common  # noqa: F401  # type: ignore


_OTHER = "GC_API_BASE_URL=http://127.0.0.1:9"
_NOT_PLAIN = {
    # a. branches
    "if": f"if false; then\n{_OTHER}\nfi",
    "if-one-line": f"if false; then {_OTHER}; fi",
    "elif-else": f"if false; then\n:\nelif false; then\n{_OTHER}\nelse\n:\nfi",
    "case": f"case x in\ny)\n{_OTHER}\n;;\nesac",
    "and": f"false && {_OTHER}",
    "or": f"true || {_OTHER}",
    "and-after-value": f"TEST_A=x && {_OTHER}",
    "or-after-value": f"TEST_A=x||{_OTHER}",
    # b. loops
    "for": f"for x in; do\n{_OTHER}\ndone",
    "while": f"while false; do\n{_OTHER}\ndone",
    "until": f"until true; do\n{_OTHER}\ndone",
    # c. functions and groups
    "function-uncalled": f"other() {{\n{_OTHER}\n}}",
    "function-called": f"other() {{\n{_OTHER}\n}}\nother",
    "function-keyword": f"function other {{\n{_OTHER}\n}}",
    "brace-group": f"{{\n{_OTHER}\n}}",
    "paren-group": f"(\n{_OTHER}\n)",
    "array": "TEST_A=(x)",
    "open-paren": "TEST_A=(x",
    "close-paren": "TEST_A=x)",
    "brace-expansion": "export TEST_A={x,y}",
    "open-brace": "TEST_A={x",
    "close-brace": "TEST_A=x}",
    # d. command substitution
    "command": "TEST_A=$(printf x)",
    "command-double-quoted": 'TEST_A="$(printf x)"',
    "backticks": "TEST_A=`pwd`",
    "backticks-double-quoted": 'TEST_A="`printf x`"',
    # e. heredocs
    "heredoc": f"cat >/dev/null <<EOF\n{_OTHER}\nEOF",
    "heredoc-quoted": f": <<'EOF'\n{_OTHER}\nEOF",
    "heredoc-after-value": f"TEST_A=x<<EOF\n{_OTHER}\nEOF",
    # f. expansions
    "variable": "TEST_A=$HOME",
    "variable-braces": "TEST_A=${HOME}",
    "variable-double-quoted": 'TEST_A="$HOME/x"',
    "variable-braces-double-quoted": 'TEST_A="${HOME}/x"',
    "variable-after-quotes": "TEST_A='x'$HOME",
    "ansi-c-quotes": r"TEST_A=$'x\ty'",
    "tilde": "TEST_A=~/x",
    "tilde-after-colon": "TEST_A=/x:~/y",
    # g. other commands
    "export-name": "export TEST_A",
    "export-two": f"export TEST_A=x {_OTHER}",
    "unset": "unset TEST_A",
    "set": "set -u",
    "source": "source /dev/null",
    "dot": ". /dev/null",
    "bare-word": "true",
    "append": "TEST_A+=x",
    "semicolon": "TEST_A=x; export TEST_A",
    "semicolon-joined": f"TEST_A=x;{_OTHER}",
    "background": "TEST_A=x&",
    "pipe": "TEST_A=x|cat",
    "redirect-in": "TEST_A=x</dev/null",
    "redirect-out": "TEST_A=x>/dev/null",
    # h. not one whole word on one line
    "unclosed-double": 'TEST_A="x',
    "unclosed-single": "TEST_A='x",
    "quote-over-lines": f"TEST_A='x\n{_OTHER}\n'",
    "second-word": "TEST_A=x true",
    "second-word-quoted": "TEST_A='x' 'y'",
    "continued": f"TEST_A=x\\\n{_OTHER}",
    "continued-after-space": f"TEST_A=x \\\n{_OTHER}",
    "continued-double-quoted": 'TEST_A="x\\\ny"',
    # Bash reads none of these the way an editor shows them.
    "carriage-return": "TEST_A=x\r",
    "carriage-return-alone": "\r",
    "byte-order-mark": "\ufeffTEST_A=x",
    "null-byte": "TEST_A=x\0y",
}


@pytest.mark.parametrize("form", _NOT_PLAIN.values(), ids=_NOT_PLAIN)
def test_adapter_env_that_is_not_plain_is_not_used_at_all(monkeypatch, tmp_path, form):
    """run.sh sources the file, so one line only bash can read spoils all of it."""
    names = {"SLACK_WORKSPACE_ID", "SLACK_SIGNING_SECRET", "GC_API_BASE_URL", "TEST_A"}
    _load_adapter_env(
        monkeypatch, tmp_path / "adapter-env",
        f"SLACK_WORKSPACE_ID=T0BEFORE\n{form}\nSLACK_SIGNING_SECRET=after\n", *names)

    assert names & os.environ.keys() == set()
    # The caller's own value stands (set by the module's fixture).
    assert os.environ["SLACK_BOT_TOKEN"] == "xoxb-test-token"


def test_adapter_env_that_is_not_plain_is_not_replaced_by_the_default_file(
        monkeypatch, tmp_path):
    default = tmp_path / "xdg" / "gc-slack-adapter" / "env"
    default.parent.mkdir(parents=True)
    default.write_text("SLACK_WORKSPACE_ID=T0DEFAULT\n", encoding="utf-8")
    monkeypatch.setenv("XDG_CONFIG_HOME", str(tmp_path / "xdg"))
    _load_adapter_env(
        monkeypatch, tmp_path / "adapter-env",
        "SLACK_WORKSPACE_ID=T0NAMED\nunset TEST_A\n", "SLACK_WORKSPACE_ID")

    assert "SLACK_WORKSPACE_ID" not in os.environ


def _run_loader_twice(env_file):
    """Load as every command does, then again as ``_switchboard_token()`` does."""
    env = {key: value for key, value in os.environ.items()
           if key not in {"SLACK_WORKSPACE_ID", "SLACK_BOT_TOKEN",
                          "SLACK_SIGNING_SECRET", "GC_API_BASE_URL"}}
    env["GC_SLACK_ADAPTER_ENV"] = str(env_file)
    result = subprocess.run(
        [sys.executable, "-c",
         "import slack_company_directory as directory; directory._switchboard_token()"],
        cwd=SCRIPTS_DIR, env=env, capture_output=True, text=True, timeout=30)
    assert result.returncode == 0
    assert result.stdout == ""
    return result.stderr


@pytest.mark.parametrize("name", ["adapter-env", "adapter\nenv"], ids=["plain", "newline"])
def test_adapter_env_that_is_not_plain_is_named_once_on_stderr(tmp_path, name):
    env_file = tmp_path / name
    env_file.write_text(
        "SLACK_SIGNING_SECRET=made-up-plain\n"
        "SLACK_BOT_TOKEN=$(printf made-up-shell)\n",
        encoding="utf-8")

    stderr = _run_loader_twice(env_file)

    path = str(env_file).replace("\n", "\\n")
    assert stderr.splitlines() == [
        f"slack settings file '{path}' was not used: "
        "it has a line that is not a comment or a plain NAME=value"]
    for inside in ("made-up", "SLACK_SIGNING_SECRET", "SLACK_BOT_TOKEN", "printf"):
        assert inside not in stderr


@pytest.mark.parametrize("content", [None, "# comment\nexport SLACK_WORKSPACE_ID=T0PLAIN\n"],
                         ids=["no-file", "plain-file"])
def test_adapter_env_that_is_not_refused_is_not_mentioned(tmp_path, content):
    env_file = tmp_path / "adapter-env"
    if content is not None:
        env_file.write_text(content, encoding="utf-8")

    assert _run_loader_twice(env_file) == ""


@pytest.mark.parametrize("char", ["\r", "\v", "\f", "\x1c", "\x85", "\u2028"])
def test_adapter_env_comment_ends_only_at_a_newline(monkeypatch, tmp_path, char):
    """Bash runs a comment to the newline, so nothing after ``char`` is a setting."""
    _load_adapter_env(
        monkeypatch, tmp_path / "adapter-env",
        f"SLACK_WORKSPACE_ID=T0PLAIN\n# was:{char}{_OTHER}\n",
        "SLACK_WORKSPACE_ID", "GC_API_BASE_URL")

    assert os.environ["SLACK_WORKSPACE_ID"] == "T0PLAIN"
    assert "GC_API_BASE_URL" not in os.environ


def test_adapter_env_reads_the_file_the_installer_writes(monkeypatch, tmp_path):
    """The exact shape of writeInstallEnv and shellQuote in adapter/oauth.go."""
    _load_adapter_env(
        monkeypatch, tmp_path / "install.env",
        "# Written by slack-pack OAuth install flow (gc-cby.9).\n"
        "# Source this file before starting the adapter:\n"
        "#   set -a; source /city/.gc/slack/install.env; set +a\n"
        "SLACK_BOT_TOKEN='xoxb-in'\\''ner'\n"
        "SLACK_WORKSPACE_ID='T0INSTALL'\n"
        "SLACK_APP_ID='A0INSTALL'\n",
        "SLACK_BOT_TOKEN", "SLACK_WORKSPACE_ID", "SLACK_APP_ID")

    assert os.environ["SLACK_BOT_TOKEN"] == "xoxb-in'ner"
    assert os.environ["SLACK_WORKSPACE_ID"] == "T0INSTALL"
    assert os.environ["SLACK_APP_ID"] == "A0INSTALL"


@pytest.mark.parametrize("raw,value", [
    ("'$HOME ${HOME} $(id) `id` ; & | < > ( ) { } ~ \\'",
     "$HOME ${HOME} $(id) `id` ; & | < > ( ) { } ~ \\"),
    (r"\$HOME\$\(id\)\`id\`\;\&\|\<\>\{\}\ x\~", "$HOME$(id)`id`;&|<>{} x~"),
    (r"\~/x", "~/x"),
    (r'"\$HOME \$(id) \`id\` ; & | < > ( ) { } ~ \\"',
     "$HOME $(id) `id` ; & | < > ( ) { } ~ \\"),
    ("x~y", "x~y"),
    ("'if' # then; $(id)", "if"),
], ids=["single-quoted", "escaped", "escaped-tilde", "double-quoted", "tilde-inside",
        "comment"])
def test_adapter_env_special_characters_as_plain_text_still_load(
        monkeypatch, tmp_path, raw, value):
    _load_adapter_env(
        monkeypatch, tmp_path / "adapter-env", f"export TEST_A={raw}\n", "TEST_A")

    assert os.environ["TEST_A"] == value


def test_adapter_env_stat_permission_error_is_ignored(monkeypatch, tmp_path):
    """A sandboxed seat that cannot stat the adapter env degrades cleanly."""
    import os

    env_file = tmp_path / "denied-env"
    env_file.write_text("SLACK_BOT_TOKEN=xoxb-denied\n", encoding="utf-8")
    monkeypatch.setenv("GC_SLACK_ADAPTER_ENV", str(env_file))
    monkeypatch.setenv("SLACK_BOT_TOKEN", "")
    monkeypatch.delenv("SLACK_BOT_TOKEN", raising=False)
    orig_is_file = pathlib.Path.is_file
    orig_exists = pathlib.Path.exists

    def deny_is_file(self):
        if self == env_file:
            raise PermissionError("sandbox denied")
        return orig_is_file(self)

    def deny_exists(self):
        if self == env_file:
            raise PermissionError("sandbox denied")
        return orig_exists(self)

    monkeypatch.setattr(pathlib.Path, "is_file", deny_is_file)
    monkeypatch.setattr(pathlib.Path, "exists", deny_exists)
    sys.modules.pop("slack_intake_common", None)
    import slack_intake_common  # noqa: F401  # type: ignore

    assert "SLACK_BOT_TOKEN" not in os.environ


def test_history_continues_after_empty_cursor_page(monkeypatch, capsys):
    mod = _import_module(monkeypatch, 'http://unused.invalid')
    calls = []
    def get(method, params, token):
        calls.append(params)
        if len(calls) == 1:
            return {"messages": [], "response_metadata": {"next_cursor": "NEXT"}}
        return {"messages": [_msg("100.0", "U1", "found after empty page")]}
    monkeypatch.setattr(mod, 'slack_get', get)
    messages, more = mod.fetch_history('C1', limit=10, oldest='', newest='', token='test')
    assert [m['text'] for m in messages] == ['found after empty page']
    assert calls[1]['cursor'] == 'NEXT'
    assert more is False


def test_history_repeated_cursor_reports_incomplete(monkeypatch, capsys):
    mod = _import_module(monkeypatch, 'http://unused.invalid')
    calls = []
    def get(method, params, token):
        calls.append(params)
        assert len(calls) <= 2, 'cursor cycle must terminate'
        return {"messages": [], "response_metadata": {"next_cursor": "REPEAT"}}
    monkeypatch.setattr(mod, 'slack_get', get)
    messages, more = mod.fetch_history('C1', limit=10, oldest='', newest='', token='test')
    assert messages == []
    assert len(calls) == 2
    assert more is True
    assert 'repeated cursor' in capsys.readouterr().err


def test_history_missing_cursor_preserves_has_more(monkeypatch):
    mod = _import_module(monkeypatch, 'http://unused.invalid')
    monkeypatch.setattr(mod, 'slack_get', lambda *args: {"messages": [], "has_more": True})
    assert mod.fetch_history('C1', limit=10, oldest='', newest='', token='test') == ([], True)


# --- --as: a seat's own app, through the adapter ---------------------------

SEAT_READ = "/v0/city/test-city/svc/slack/internal/seat-read"


@pytest.fixture()
def seat_session(slack_api, monkeypatch):
    """A session of gc in front of an adapter, without any Slack token."""
    monkeypatch.delenv("SLACK_BOT_TOKEN")
    monkeypatch.delenv("SLACK_ADAPTER_PUBLISH_URL", raising=False)
    monkeypatch.setenv("GC_API_BASE_URL", slack_api.url)
    monkeypatch.setenv("GC_SESSION_ID", "gc-desk")
    monkeypatch.setenv("GC_INSTANCE_TOKEN", "instance-example")
    mod = _import_module(monkeypatch, slack_api.url)
    waits: list[float] = []
    monkeypatch.setattr(mod, "_sleep", waits.append)
    return mod, waits


def _answers(*answers: tuple[int, Any]) -> Responder:
    left = list(answers)
    return lambda body, headers: left.pop(0)


def test_as_asks_the_adapter_and_needs_no_token(slack_api, seat_session, capsys):
    mod, _ = seat_session
    slack_api.handlers[SEAT_READ] = _answers(
        (200, {"ok": True, "messages": [
            _msg("100.1", "U1", "hello", reply_count=2,
                 files=[{"id": "F1", "name": "a.png", "mimetype": "image/png"}])]}),
        (200, {"ok": True, "user": {"profile": {"display_name": "Example"}}}))

    assert mod.main(["--conversation-id", "D0TEST", "--as", "desk", "--limit", "3",
                     "--oldest", "50.0", "--newest", "200.0"]) == 0

    out = capsys.readouterr().out
    assert "Example (U1)" in out
    assert "gc slack read --as desk --conversation-id D0TEST --thread-ts 100.1" in out
    assert "a.png" in out and "--download" not in out  # which --as refuses
    who = {"seat": "desk", "session_id": "gc-desk", "instance_token": "instance-example"}
    assert [r["body"] for r in slack_api.requests] == [
        {**who, "method": "conversations.history",
         "params": {"channel": "D0TEST", "limit": "3", "oldest": "50.0", "latest": "200.0"}},
        {**who, "method": "users.info", "params": {"user": "U1"}},
    ]
    for request in slack_api.requests:
        assert request["headers"].get("X-Gc-Request") and "Authorization" not in request["headers"]


def test_as_waits_pages_and_takes_smaller_pages(slack_api, seat_session, capsys):
    mod, waits = seat_session
    slack_api.handlers[SEAT_READ] = _answers(
        (429, {"ok": False, "error": "ratelimited"}),
        (200, {"ok": True, "messages": [_msg("100.1", "U1", "one")],
               "response_metadata": {"next_cursor": "CUR1"}}),
        (200, {"ok": False, "error": "response_cut", "detail": "it ended early", "read": 1234}),
        (200, {"ok": True, "messages": [_msg("200.1", "U1", "two")]}))

    assert mod.main(["--conversation-id", "D0TEST", "--thread-ts", "100.1", "--as", "desk",
                     "--no-names", "--json"]) == 0

    captured = capsys.readouterr()
    assert [m["text"] for m in json.loads(captured.out)["messages"]] == ["one", "two"]
    assert captured.err == "conversations.replies: page cut at 1234 bytes; retrying with limit 100\n"
    assert waits == [7.0, 0]
    assert [(r["body"]["params"]["limit"], r["body"]["params"].get("cursor"))
            for r in slack_api.requests] == [("200", None), ("200", None), ("200", "CUR1"), ("100", "CUR1")]


@pytest.mark.parametrize("status, answer, says", [
    (200, {"ok": False, "error": "seat_read_refused", "detail": "this session is another one"},
     "gc slack read: --as desk refused: this session is another one"),
    (200, {"ok": False, "error": "channel_not_found"},
     "gc slack read: channel D0TEST not found or not visible to desk's app "
     "(wrong id, or a private channel desk's app was never invited to)"),
    (200, {"ok": False, "error": "invalid_auth"},
     "gc slack read: Slack rejected desk's app token (invalid_auth)"),
    (404, {"error": "not found"},
     "gc slack read: the Slack adapter does not know this request (HTTP 404): it may be older "
     "than this command and need a restart"),
    (503, b"starting\n",  # as an adapter that starts answers
     "gc slack read: conversations.history -> HTTP 503: starting (asked through the Slack adapter)"),
])
def test_as_says_why_in_one_line(slack_api, seat_session, status, answer, says):
    mod, _ = seat_session
    slack_api.handlers[SEAT_READ] = _answers((status, answer))
    with pytest.raises(SystemExit) as stopped:
        mod.main(["--conversation-id", "D0TEST", "--as", "desk"])
    assert stopped.value.code == says


@pytest.mark.parametrize("args, unset, says", [
    (["--as", "desk", "--download"], "", "--download does not work with --as"),
    (["--as", " "], "", "--as needs the name of a seat"),
    (["--as", "desk"], "GC_SESSION_ID", "only in a session that gc started"),
    (["--as", "desk"], "GC_INSTANCE_TOKEN", "only in a session that gc started"),
])
def test_as_stops_before_it_asks_anybody(slack_api, seat_session, monkeypatch, args, unset, says):
    mod, _ = seat_session
    if unset:
        monkeypatch.delenv(unset)
    with pytest.raises(SystemExit) as stopped:
        mod.main(["--conversation-id", "D0TEST", *args])
    assert says in stopped.value.code and "\n" not in stopped.value.code
    assert slack_api.requests == []


def test_a_seat_app_shows_no_instance_token(seat_session):
    mod, _ = seat_session
    assert "instance-example" not in repr(mod.seat_app("desk"))
