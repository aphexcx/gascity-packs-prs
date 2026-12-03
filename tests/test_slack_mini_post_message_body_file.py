"""slack-mini post-message: a reply's text read from a file reaches the
adapter byte for byte and never passes through a shell line or a process's
argument list or environment; --text and the request it sends are unchanged.

Each test runs the real command with sh, the real jq and the real curl
against a local HTTP server standing in for the adapter. Every program the
command runs is reached through a logging shim on an otherwise empty PATH,
so a test can read every argument list and environment the command passed.
"""

from __future__ import annotations

import json
import os
import pathlib
import shlex
import shutil
import subprocess
import threading
from dataclasses import dataclass, field
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

import pytest

REPO_ROOT = pathlib.Path(__file__).resolve().parent.parent
COMMAND = REPO_ROOT / "slack-mini" / "commands" / "post-message.sh"
SH = shutil.which("sh")

# Every external program the command may run. A program missing from this
# list is missing from the command's PATH, so the run fails loudly.
TOOLS = ("jq", "head", "curl", "sed", "tail", "cat", "dirname")

ARGV_LOG_VAR = "SLACK_MINI_TEST_ARGV_LOG"

SHIM = """#!/bin/sh
printf '%s\\n' "$0" "$@" >> "${SLACK_MINI_TEST_ARGV_LOG:?}"
export -p >> "${SLACK_MINI_TEST_ARGV_LOG:?}"
exec REAL "$@"
"""

# A marker that appears in the awkward text and nowhere else.
MARKER = "argv-marker-7f3a"

# Every character a shell treats specially, both quote marks, a backslash,
# a newline inside and a trailing newline, a carriage return, a tab and
# non-ASCII characters. The first line starts with a dash, as an echo
# option would.
AWKWARD_TEXT = (
    "-n Paid: $12 per month, ${HOME} and $(echo hi)\n"
    "a backtick `touch pwned-backtick` and $(touch pwned-dollar-paren)\n"
    "She said \"don't\"; a backslash \\ and \\n stay as typed\r\n"
    "\ttab * ? [a] ; | & && || > < ! # ~ %s %d \\0\n"
    "café — ☕ " + MARKER + "\n"
)


@dataclass
class Request:
    method: str
    path: str
    headers: dict[str, str]
    body: bytes


@dataclass
class Adapter:
    url: str
    base: str
    requests: list[Request] = field(default_factory=list)
    status: int = 200
    payload: bytes = b'{"ok":true,"ts":"1700000000.0002","channel":"C0123"}'


@pytest.fixture
def adapter():
    state = Adapter(url="", base="")

    class Handler(BaseHTTPRequestHandler):
        def do_POST(self):  # noqa: N802 - the http.server hook name
            length = int(self.headers.get("Content-Length", "0"))
            body = self.rfile.read(length)
            state.requests.append(
                Request(
                    method="POST",
                    path=self.path,
                    headers={key.lower(): value for key, value in self.headers.items()},
                    body=body,
                )
            )
            self.send_response(state.status)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(state.payload)))
            self.end_headers()
            self.wfile.write(state.payload)

        def log_message(self, *args):  # keep pytest output quiet
            pass

    server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    thread = threading.Thread(target=server.serve_forever, kwargs={"poll_interval": 0.05}, daemon=True)
    thread.start()
    host, port = server.server_address[:2]
    state.base = f"http://{host}:{port}"
    state.url = f"{state.base}/post-message"
    try:
        yield state
    finally:
        server.shutdown()
        server.server_close()
        thread.join(timeout=5)


@pytest.fixture
def tools(tmp_path):
    directory = tmp_path / "tools"
    directory.mkdir()
    for name in TOOLS:
        real = shutil.which(name)
        if real is None:
            continue
        shim = directory / name
        shim.write_text(SHIM.replace("REAL", shlex.quote(real)))
        shim.chmod(0o755)
    return directory


@pytest.fixture
def work(tmp_path):
    directory = tmp_path / "work"
    directory.mkdir()
    return directory


def run_post(
    tools, work, adapter, *args, env=None, stdin=subprocess.DEVNULL, shell=None, shell_args=()
):
    environment = {
        "PATH": str(tools),
        "HOME": str(work),
        "GC_CITY_NAME": "example-city",
        "SLACK_MINI_ADAPTER_URL": adapter.url,
        ARGV_LOG_VAR: str(tools.parent / "argv.log"),
    }
    if env:
        environment.update(env)
    environment = {key: value for key, value in environment.items() if value is not None}
    return subprocess.run(
        [shell or SH, *shell_args, str(COMMAND), *args],
        env=environment,
        cwd=work,
        stdin=stdin,
        capture_output=True,
        text=True,
        timeout=60,
    )


def argv_log(tools) -> bytes:
    log = tools.parent / "argv.log"
    return log.read_bytes() if log.exists() else b""


def sent_json(adapter) -> dict:
    assert len(adapter.requests) == 1, adapter.requests
    return json.loads(adapter.requests[0].body.decode("utf-8"))


def write_bytes(path: pathlib.Path, data: bytes) -> pathlib.Path:
    path.write_bytes(data)
    return path


# T1, byte for byte ---------------------------------------------------------


@pytest.mark.parametrize("form", ["separate", "equals"])
def test_body_file_text_arrives_byte_for_byte_and_never_reaches_a_shell_or_argv(
    tools, work, adapter, form
):
    expected = AWKWARD_TEXT.encode("utf-8")
    body = write_bytes(work / "reply.txt", expected)
    flag = ["--body-file", str(body)] if form == "separate" else [f"--body-file={body}"]

    result = run_post(tools, work, adapter, "--channel", "C0123", *flag)

    assert result.returncode == 0, result.stderr
    sent = sent_json(adapter)
    assert sent == {"channel": "C0123", "text": AWKWARD_TEXT}
    assert sent["text"].encode("utf-8") == expected
    request = adapter.requests[0]
    assert request.path == "/post-message"
    assert request.headers["content-type"] == "application/json"
    assert request.headers["x-gc-request"] == "gc-slack-mini"
    # Nothing in the text ran, and no program received it as an argument.
    assert not (work / "pwned-backtick").exists()
    assert not (work / "pwned-dollar-paren").exists()
    log = argv_log(tools)
    assert b"jq" in log and b"curl" in log, log
    assert MARKER.encode() not in log


def test_body_file_with_thread_ts_and_an_awkward_path(tools, work, adapter):
    expected = AWKWARD_TEXT.encode("utf-8")
    body = write_bytes(work / "reply 'q' \"d\" $(touch pwned-path) `x`.txt", expected)

    result = run_post(
        tools,
        work,
        adapter,
        "--channel",
        "C0123",
        "--thread-ts",
        "1700000000.0001",
        "--body-file",
        str(body),
    )

    assert result.returncode == 0, result.stderr
    assert sent_json(adapter) == {
        "channel": "C0123",
        "text": AWKWARD_TEXT,
        "thread_ts": "1700000000.0001",
    }
    assert not (work / "pwned-path").exists()
    assert MARKER.encode() not in argv_log(tools)


def test_body_file_keeps_every_trailing_newline_and_a_nul_byte(tools, work, adapter):
    expected = b"line one\n\nline three\x00after nul\n\n\n"
    body = write_bytes(work / "reply.txt", expected)

    result = run_post(tools, work, adapter, "--channel", "C0123", "--body-file", str(body))

    assert result.returncode == 0, result.stderr
    assert sent_json(adapter)["text"].encode("utf-8") == expected


def text_of_utf16_length(units: int, wide: bool) -> str:
    """A text whose UTF-16 length is exactly `units`."""
    if wide == "past-U+FFFF":
        # Every character past U+FFFF counts as two.
        count = (units - 1) // 2
        text = "\U0001d11e" * count + "a" * (units - 2 * count - 1) + "\n"
    elif wide == "three-byte":
        # The most UTF-8 bytes one UTF-16 unit takes: 40,000 of them are
        # 120,000 bytes, the most the command reads before it refuses.
        text = "☕" * units
    else:
        line = "$12 `x` $(y) \"q\" 'q' \\ " + MARKER + "\n"
        text = (line * (units // len(line) + 1))[: units - 1] + "\n"
    assert len(text.encode("utf-16-le")) // 2 == units
    return text


@pytest.mark.parametrize("units", [40_000, 40_001])
@pytest.mark.parametrize("wide", ["basic-plane", "past-U+FFFF", "three-byte"])
def test_body_file_at_or_past_slacks_length_limit(tools, work, adapter, units, wide):
    # Slack cuts a text past 40,000 characters short and still answers ok,
    # so the command refuses it rather than lose its end. Counted in UTF-16,
    # 40,000 itself arrives whole and in no argument list; past it, refused.
    text = text_of_utf16_length(units, wide)
    body = write_bytes(work / "long.txt", text.encode("utf-8"))

    result = run_post(tools, work, adapter, "--channel", "C0123", "--body-file", str(body))

    if units <= 40_000:
        assert result.returncode == 0, result.stderr
        assert sent_json(adapter)["text"] == text
        assert MARKER.encode() not in argv_log(tools)
    else:
        assert_refused(result, adapter, "longer than Slack's 40000 characters", str(body))


def test_a_file_far_past_the_limit_is_refused_after_a_bounded_read(tools, work, adapter):
    # 8 MiB: the command reads at most 120,001 bytes of it and refuses.
    body = write_bytes(work / "a-log-chosen-by-mistake.txt", b"log line\n" * (8 * 1024 * 1024 // 9))

    result = run_post(tools, work, adapter, "--channel", "C0123", "--body-file", str(body))

    assert_refused(result, adapter, "longer than Slack's 40000 characters", str(body))
    log = argv_log(tools)
    assert b"/head\n-c\n120001\n" in log, log


def test_a_read_error_after_part_of_the_file_sends_nothing(tools, work, adapter):
    # The reader passes the first bytes on and then fails, as a disk or a
    # network mount can. Those bytes are valid text, but not the reply.
    real_head = shlex.quote(shutil.which("head"))
    (tools / "head").write_text(f"#!/bin/sh\n{real_head} -c 10\nexit 1\n")
    body = write_bytes(work / "reply.txt", b"first part, then the read fails\n")

    result = run_post(tools, work, adapter, "--channel", "C0123", "--body-file", str(body))

    assert_refused(result, adapter, "could not be read to its end", str(body))


def test_a_jq_that_cannot_read_the_body_is_named(tools, work, adapter):
    # jq older than 1.6 has no --rawfile: it fails after a clean read.
    (tools / "jq").write_text("#!/bin/sh\ncat > /dev/null\nexit 2\n")
    body = write_bytes(work / "reply.txt", b"build is green\n")

    result = run_post(tools, work, adapter, "--channel", "C0123", "--body-file", str(body))

    assert_refused(result, adapter, "could not be read by jq (1.6 or later)", str(body))


# Shell state the caller hands down: a name it exported, allexport and xtrace
# (as flags, or as SHELLOPTS for a Bash-backed sh). None of it may carry the
# reply into a program's environment or onto stderr.
INHERITED_NAMES = (
    "channel", "text", "text_set", "body_file", "body_file_set", "thread_ts",
    "api_base", "city", "url", "request", "tool", "capture", "newline", "body", "response",
    "http_code", "payload",
)
SHELLS = [name for name in ("sh", "bash") if shutil.which(name)]


@pytest.mark.parametrize("how", ["exported-names", "SHELLOPTS", "flags"])
@pytest.mark.parametrize("shell", SHELLS)
def test_inherited_shell_state_never_carries_the_text_out(tools, work, adapter, shell, how):
    env = {name: "inherited" for name in INHERITED_NAMES}
    shell_args = ()
    if how == "SHELLOPTS":
        env["SHELLOPTS"] = "allexport:xtrace"
    elif how == "flags":
        shell_args = ("-a", "-x")
    body = write_bytes(work / "reply.txt", AWKWARD_TEXT.encode("utf-8"))

    result = run_post(
        tools,
        work,
        adapter,
        "--channel",
        "C0123",
        "--body-file",
        str(body),
        env=env,
        shell=SH if shell == "sh" else shutil.which(shell),
        shell_args=shell_args,
    )

    assert result.returncode == 0, result.stderr
    assert sent_json(adapter) == {"channel": "C0123", "text": AWKWARD_TEXT}
    log = argv_log(tools)
    assert b"export" in log, log
    assert MARKER.encode() not in log
    assert MARKER not in result.stderr


# The command reads the path once. A path that names standard input is read
# through its one open, so a second read (of the same stream, or from its
# end) can never decide what is checked or what is sent.


def test_a_file_named_dash_is_that_file_not_standard_input(tools, work, adapter):
    expected = AWKWARD_TEXT.encode("utf-8")
    write_bytes(work / "-", expected)

    with open(write_bytes(work / "decoy.txt", b"standard input\n"), "rb") as stdin:
        result = run_post(
            tools, work, adapter, "--channel", "C0123", "--body-file", "-", stdin=stdin
        )

    assert result.returncode == 0, result.stderr
    assert sent_json(adapter)["text"].encode("utf-8") == expected


@pytest.mark.parametrize("path", ["/dev/stdin", "/dev/fd/0"])
def test_standard_input_path_is_read_once_byte_for_byte(tools, work, adapter, path):
    expected = AWKWARD_TEXT.encode("utf-8")
    source = write_bytes(work / "reply.txt", expected)

    with open(source, "rb") as stdin:
        result = run_post(
            tools, work, adapter, "--channel", "C0123", "--body-file", path, stdin=stdin
        )

    assert result.returncode == 0, result.stderr
    assert sent_json(adapter)["text"].encode("utf-8") == expected


@pytest.mark.parametrize("path", ["-", "/dev/stdin", "/dev/fd/0"])
def test_standard_input_path_that_is_not_utf8_is_refused(tools, work, adapter, path):
    source = write_bytes(work / ("-" if path == "-" else "latin.txt"), b"price \xff tag\n")

    with open(source, "rb") as stdin:
        result = run_post(
            tools, work, adapter, "--channel", "C0123", "--body-file", path, stdin=stdin
        )

    assert_refused(result, adapter, "is not UTF-8 text", path)


# T2, refusals ---------------------------------------------------------------


def assert_refused(result, adapter, *names):
    assert result.returncode == 2, (result.returncode, result.stdout, result.stderr)
    assert adapter.requests == []
    for name in names:
        assert name in result.stderr, (name, result.stderr)


@pytest.mark.parametrize("text_first", [True, False])
def test_both_text_and_body_file_is_refused(tools, work, adapter, text_first):
    body = write_bytes(work / "reply.txt", b"from the file\n")
    text = ["--text", "from the line"]
    path = ["--body-file", str(body)]
    args = [*text, *path] if text_first else [*path, *text]

    result = run_post(tools, work, adapter, "--channel", "C0123", *args)

    assert_refused(result, adapter, "--text", "--body-file")


def test_neither_text_nor_body_file_names_both_flags(tools, work, adapter):
    result = run_post(tools, work, adapter, "--channel", "C0123")

    assert_refused(result, adapter, "--text", "--body-file", "required")


@pytest.mark.parametrize("args", [["--body-file"], ["--body-file="]])
def test_body_file_without_a_value_is_refused(tools, work, adapter, args):
    result = run_post(tools, work, adapter, "--channel", "C0123", *args)

    assert_refused(result, adapter, "--body-file", "requires a value")


def test_missing_body_file_is_refused_by_path(tools, work, adapter):
    missing = work / "no such reply.txt"

    result = run_post(tools, work, adapter, "--channel", "C0123", "--body-file", str(missing))

    assert_refused(result, adapter, "not found", str(missing))


def test_directory_as_body_file_is_refused_by_path(tools, work, adapter):
    directory = work / "replies"
    directory.mkdir()

    result = run_post(tools, work, adapter, "--channel", "C0123", "--body-file", str(directory))

    assert_refused(result, adapter, "is not a regular file", str(directory))


def test_empty_body_file_is_refused_by_path(tools, work, adapter):
    empty = write_bytes(work / "empty.txt", b"")

    result = run_post(tools, work, adapter, "--channel", "C0123", "--body-file", str(empty))

    assert_refused(result, adapter, "is empty", str(empty))


@pytest.mark.skipif(hasattr(os, "geteuid") and os.geteuid() == 0, reason="root reads any file")
def test_unreadable_body_file_is_refused_by_path(tools, work, adapter):
    unreadable = write_bytes(work / "unreadable.txt", b"secret\n")
    unreadable.chmod(0)
    try:
        result = run_post(
            tools, work, adapter, "--channel", "C0123", "--body-file", str(unreadable)
        )
    finally:
        unreadable.chmod(0o600)

    assert_refused(result, adapter, "is not readable", str(unreadable))


@pytest.mark.parametrize(
    "data",
    [
        b"price \xff tag\n",  # a byte that is never UTF-8
        b"half \xed\xa0\x80 pair\n",  # a UTF-16 surrogate: three bytes jq would turn into three others
        # U+FFFD itself: jq's mark for bytes it replaced, so the command cannot
        # tell this text from a replaced one and refuses both.
        "a replacement mark � here\n".encode("utf-8"),
    ],
    ids=["invalid-byte", "surrogate", "replacement-mark"],
)
def test_body_file_that_is_not_utf8_is_refused_not_altered(tools, work, adapter, data):
    body = write_bytes(work / "latin.txt", data)

    result = run_post(tools, work, adapter, "--channel", "C0123", "--body-file", str(body))

    assert_refused(result, adapter, "is not UTF-8 text", str(body))


@pytest.mark.parametrize("tool", ["jq", "head", "cat"])
def test_body_file_without_a_tool_names_the_tool(tools, work, adapter, tool):
    (tools / tool).unlink(missing_ok=True)
    body = write_bytes(work / "reply.txt", b"build is green\n")

    result = run_post(tools, work, adapter, "--channel", "C0123", "--body-file", str(body))

    assert result.returncode == 127
    assert result.stderr == f"gc slack-mini post-message: {tool} is not on PATH\n"
    assert adapter.requests == []


# T3, nothing else changes ---------------------------------------------------


def test_text_sends_the_same_body_as_before(tools, work, adapter):
    result = run_post(tools, work, adapter, "--channel", "C0123", "--text", "build is green")

    assert result.returncode == 0, result.stderr
    request = adapter.requests[0]
    assert len(adapter.requests) == 1
    assert request.body == b'{\n  "channel": "C0123",\n  "text": "build is green"\n}'
    assert request.path == "/post-message"
    assert request.headers["content-type"] == "application/json"
    assert request.headers["x-gc-request"] == "gc-slack-mini"
    assert result.stdout == adapter.payload.decode() + "\n"


def test_text_equals_form_with_thread_ts_sends_the_same_body_as_before(tools, work, adapter):
    result = run_post(
        tools,
        work,
        adapter,
        "--channel=C0123",
        "--thread-ts=1700000000.0001",
        "--text=on it",
    )

    assert result.returncode == 0, result.stderr
    assert adapter.requests[0].body == (
        b'{\n  "channel": "C0123",\n  "text": "on it",\n  "thread_ts": "1700000000.0001"\n}'
    )


def test_default_url_is_the_city_service_route(tools, work, adapter):
    result = run_post(
        tools,
        work,
        adapter,
        "--channel",
        "C0123",
        "--text",
        "build is green",
        env={"SLACK_MINI_ADAPTER_URL": None, "GC_API_BASE_URL": adapter.base + "/"},
    )

    assert result.returncode == 0, result.stderr
    assert adapter.requests[0].path == "/v0/city/example-city/svc/slack-mini/post-message"


@pytest.mark.parametrize("form", ["text", "body-file"])
def test_adapter_error_exits_1_and_prints_its_payload(tools, work, adapter, form):
    adapter.status = 502
    adapter.payload = b'{"ok":false,"error":"channel_not_found"}'
    body = write_bytes(work / "reply.txt", b"build is green\n")
    args = ["--text", "build is green"] if form == "text" else ["--body-file", str(body)]

    result = run_post(tools, work, adapter, "--channel", "C0123", *args)

    assert result.returncode == 1
    assert result.stdout == '{"ok":false,"error":"channel_not_found"}\n'
    assert "adapter returned HTTP 502" in result.stderr


@pytest.mark.parametrize(
    "args, code, message",
    [
        (["--text", "x"], 2, "--channel is required"),
        (["--channel", "C0123", "--text", ""], 2, "--text is required"),
        (["--channel", "C0123", "--text"], 2, "--text requires a value"),
        (["--channel", "C0123", "--text", "x", "--bogus"], 2, "unknown argument: --bogus"),
    ],
)
def test_existing_usage_errors_are_unchanged(tools, work, adapter, args, code, message):
    result = run_post(tools, work, adapter, *args)

    assert result.returncode == code
    assert result.stderr == f"gc slack-mini post-message: {message}\n"
    assert adapter.requests == []


def test_missing_city_name_still_exits_1(tools, work, adapter):
    result = run_post(
        tools, work, adapter, "--channel", "C0123", "--text", "x", env={"GC_CITY_NAME": None}
    )

    assert result.returncode == 1
    assert result.stderr == "gc slack-mini post-message: GC_CITY_NAME is not set\n"
    assert adapter.requests == []
