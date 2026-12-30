"""slack_tail.py knows no user id of its own: ME_ID comes from the caller."""
import json
import os
from pathlib import Path
import subprocess
import sys

import pytest

SCRIPT = Path(__file__).resolve().parents[1] / "scripts" / "slack_tail.py"
MESSAGES = [
    {"ts": "1700000000.000100", "user": "Peer", "text": "for <@U0EXAMPLE1>"},
    {"ts": "1700000001.000100", "user": "Peer", "text": "for nobody"},
]


def tail(tmp_path, messages=MESSAGES, **env):
    """Run the script beside a fake gc; return the result and whether gc ran."""
    ran = tmp_path / "gc-ran"
    fake_gc = tmp_path / "gc"
    fake_gc.write_text("#!/usr/bin/env python3\n"
                       f"open({str(ran)!r}, 'w').close()\n"
                       f"print({json.dumps({'messages': messages})!r})\n")
    fake_gc.chmod(0o700)
    base = {k: v for k, v in os.environ.items()
            if k not in ("ME_ID", "ALLOW", "WITHHOLD", "TOKENS", "GC_CITY_PATH", "ME_HANDLE")}
    result = subprocess.run(
        [sys.executable, str(SCRIPT), "C0EXAMPLE1"], capture_output=True, text=True,
        env={**base, "PATH": str(tmp_path) + os.pathsep + os.environ["PATH"],
             "TEST_FAKE_GC": str(fake_gc), **env})
    return result, ran.exists()


@pytest.mark.parametrize("filter_by", ["ALLOW", "WITHHOLD"])
@pytest.mark.parametrize("me", [{}, {"ME_ID": ""}, {"ME_ID": "  "}],
                         ids=["unset", "empty", "blank"])
def test_a_mention_test_without_me_id_stops_before_it_reads(tmp_path, filter_by, me):
    result, gc_ran = tail(tmp_path, **{filter_by: "peer" if filter_by == "WITHHOLD" else "other"}, **me)
    assert result.returncode == 2
    assert result.stdout == ""
    assert result.stderr.count("\n") == 1
    assert "set ME_ID" in result.stderr
    assert not gc_ran


def test_the_callers_me_id_marks_the_mention(tmp_path):
    result, _ = tail(tmp_path, WITHHOLD="peer", ME_ID="U0EXAMPLE1")
    assert result.returncode == 0, result.stderr
    first, second = result.stdout.splitlines()[1:]
    assert "mention=yes" in first
    assert "mention=no" in second


@pytest.mark.parametrize("handle, mark", [
    ("@example-bot", "yes"), ("@Example-Bot", "yes"), ("@another-bot", "no"),
    (None, "no"), ("", "no"), ("  ", "no")])
def test_the_bots_name_written_as_text_counts_when_it_is_set(tmp_path, handle, mark):
    text = [{"ts": "1700000000.000100", "user": "Peer", "text": "ask @example-bot"}]
    env = {} if handle is None else {"ME_HANDLE": handle}
    result, _ = tail(tmp_path, text, WITHHOLD="peer", ME_ID="U0EXAMPLE1", **env)
    assert result.returncode == 0, result.stderr
    assert f"mention={mark}" in result.stdout.splitlines()[1]


def test_a_plain_read_needs_no_me_id(tmp_path):
    result, gc_ran = tail(tmp_path)
    assert result.returncode == 0, result.stderr
    assert gc_ran
    assert "for nobody" in result.stdout
