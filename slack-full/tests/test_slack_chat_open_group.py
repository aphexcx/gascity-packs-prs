"""The command hands the adapter message coordinates, never an asserted author."""

import io
import json
from pathlib import Path

import pytest


@pytest.fixture
def command(monkeypatch):
    monkeypatch.syspath_prepend(str(Path(__file__).resolve().parents[1] / "scripts"))
    import slack_chat_open_group as command

    monkeypatch.setenv("GC_SESSION_ID", "s-current")
    monkeypatch.setattr(command.common, "adapter_publish_url", lambda: "http://adapter/publish")
    return command


ARGS = ["--asked-in", "C1", "--asked-message", "100.000001", "--people", "U2, U3"]


def test_open_group_calling_session_and_message(command, monkeypatch, capsys):
    def request(req, timeout):
        assert req.full_url == "http://adapter/open-group"
        assert req.get_method() == "POST"
        assert json.loads(req.data) == {
            "session_id": "s-current", "asked_in": "C1", "asked_message": "100.000001",
            "people": ["U2", "U3"],
        }
        return io.BytesIO(b'{"ok":true,"conversation_id":"G1","permalink":"https://slack/link","existing":true}')

    monkeypatch.setattr(command.common.urllib.request, "urlopen", request)
    assert command.main(ARGS) == 0
    result = json.loads(capsys.readouterr().out)
    assert result["existing"] and result["conversation_id"] == "G1"
    assert result["permalink"] == "https://slack/link"


def test_open_group_thread_root(command, monkeypatch, capsys):
    def request(req, timeout):
        assert json.loads(req.data)["thread_root"] == "99.000001"
        return io.BytesIO(b'{"ok":true,"conversation_id":"G1","permalink":"https://slack/link"}')

    monkeypatch.setattr(command.common.urllib.request, "urlopen", request)
    assert command.main([*ARGS, "--thread-root", "99.000001"]) == 0


def test_open_group_no_asker_override(command):
    with pytest.raises(SystemExit, match="2"):
        command.main([*ARGS, "--asker", "UOTHER"])


def test_open_group_passes_on_refusal(command, monkeypatch, capsys):
    def request(req, timeout):
        return io.BytesIO(b'{"ok":false,"message":"I could not read that message."}')

    monkeypatch.setattr(command.common.urllib.request, "urlopen", request)
    assert command.main(ARGS) == 1
    assert capsys.readouterr().err.strip() == "I could not read that message."
