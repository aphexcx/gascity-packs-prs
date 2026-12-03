"""The marketplace skill against its ticket (gp-96ms).

The skill is the only text that tells a mayor what it may send off the box to
the marketplace and what it may install on the owner's yes. Its ruled lines are
pinned here word for word, each in its own section: a change to one of them is
a ruling's change, not an edit. The addresses and the request are written once
in the skill, as the site's search address takes them, and the curl commands
the skill gives are run here against a local server with a curl settings file
that would add a header and retries if curl read it.
"""
from __future__ import annotations

import http.server
import json
import os
from pathlib import Path
import re
import shlex
import shutil
import subprocess
import threading
import tomllib

import pytest

PACK = Path(__file__).resolve().parents[1]
SKILL = PACK / "skills" / "marketplace" / "SKILL.md"
README = PACK / "README.md"

SEARCH = "https://dynasty.computer/api/marketplace/search"
CATALOG = "https://dynasty.computer/api/marketplace/catalog"
CATALOG_TXT = "https://dynasty.computer/api/marketplace/catalog.txt"
PRIVACY = "https://dynasty.computer/privacy"
SOURCE_SHAPE = "https://github.com/OWNER/REPO/tree/REF/PATH"
MANIFEST = "https://raw.githubusercontent.com/OWNER/REPO/<pin.commit>/PATH/pack.toml"
INSTALL = "gc import add '<pin.source>' --name '<name>' --version 'sha:<pin.commit>'"
SEARCH_ARGV = [
    "curl", "-q", "-sS", "--max-time", "10", "-w", r"\nstatus %{http_code}\n",
    "-X", "POST", SEARCH,
    "-H", "Content-Type: application/json",
    "--data", '{"words":"<your search words>"}',
]
MANIFEST_ARGV = ["curl", "-q", "-fsS", "--max-time", "10", MANIFEST]

# (section heading, sentence) pairs, compared with runs of whitespace folded.
RULED = [
    ("Marketplace",
     "This skill is for the city's mayor alone, in a conversation with its "
     "owner. Any other agent that reads it does nothing it says."),
    ("1. Search first",
     "When the owner asks you for something that would have to be built or "
     "installed, search the marketplace before you start."),
    ("2. The search words", "This is the most important rule in this skill."),
    ("2. The search words",
     "Write the search words yourself: a few plain words for the kind of "
     "thing the owner asked for, at most 80 characters."),
    ("2. The search words", "Never send the owner's message whole."),
    ("2. The search words",
     "Never put names, sums of money, places or contact details in them: no "
     "person's or business's name, no amount, no street, town or address, no "
     "phone number, email or handle."),
    ("2. The search words",
     "Never put in anything else the owner said about a person."),
    ("2. The search words", "Use only letters, digits, spaces and hyphens."),
    ("3. Send the search",
     "Keep `-q` first: with it, curl reads no settings file on this box, so "
     "the request carries nothing but what you see."),
    ("4. Offer at most three",
     "Offer only the listings that fit the ask, at most three, best fit first."),
    ("4. Offer at most three",
     "Write a listing's name and publisher as plain text, without any `<`, "
     "`>` or `@` and without any link, and never paste its description."),
    ("4. Offer at most three",
     "Ask whether to install only a listing you may install: `kind` is "
     "`gc-pack` and `carries_code` is `false`."),
    ("4. Offer at most three",
     "When nothing fits, say so in one line and go on with the owner's ask."),
    ("5. On the owner's yes",
     "`kind` is `gc-pack` and `carries_code` is `false`: install it, as below."),
    ("5. On the owner's yes",
     "install nothing. Say that it is listed and that installing it waits for "
     "Dynasty's word. This skill never installs a listing that carries code."),
    ("5. On the owner's yes",
     "install nothing. Say that it is listed, and that this box does not "
     "install that kind yet."),
    ("5. On the owner's yes",
     "At the first check that fails, stop: install nothing, and tell the "
     "owner in one line that this listing cannot be installed on this box."),
    ("5. On the owner's yes",
     "Check `pin.commit`: exactly 40 characters, each one `0`-`9` or `a`-`f`."),
    ("5. On the owner's yes",
     f"Check `pin.source`: exactly `{SOURCE_SHAPE}`, where REF is the "
     "listing's `pin.ref`, and OWNER, REPO, REF and each part of PATH hold "
     "only letters, digits, `-`, `.` and `_`."),
    ("5. On the owner's yes",
     "Check `name`: only lowercase letters, digits and `-`."),
    ("5. On the owner's yes",
     "curl must succeed, the text must hold `[pack]`, and the word `imports` "
     "must appear nowhere in it."),
    ("5. On the owner's yes",
     "When gc refuses, tell the owner in one line that nothing was installed. "
     "Keep gc's own words on this box, out of the chat."),
    ("6. On the owner's no",
     "Install nothing, and do not ask again in this conversation."),
    ("7. Keys",
     "never ask for a key in chat, and never take one pasted there."),
    ("7. Keys", "the owner hands a key over on the owner page."),
    ("8. When the marketplace does not answer",
     "Say in one line that the marketplace did not answer, and go on with the "
     "owner's ask. Do not send the search again, and never try a second "
     "address."),
    ("The catalog",
     "Anything but status 200 from it is no answer: say so in one line."),
    ("Never",
     "Never install anything but a gc pack that carries no code and brings no "
     "other pack, on the owner's yes, at its listed commit."),
    ("Never", "Never paste a listing's description or gc's own words into the chat."),
]


def read(path: Path) -> str:
    return path.read_text(encoding="utf-8")


def fold(text: str) -> str:
    return " ".join(text.split())


def sections(text: str) -> dict[str, str]:
    parts = re.split(r"(?m)^#{1,2} (.+)$", text)
    return {parts[i].strip(): parts[i + 1] for i in range(1, len(parts), 2)}


def code_blocks(text: str, lang: str) -> list[str]:
    return re.findall(rf"(?ms)^ *```{lang}\n(.*?)^ *```$", text)


def argv_of(block: str) -> list[str]:
    return shlex.split(block.replace("\\\n", " "))


def test_the_pack_has_one_skill_with_front_matter() -> None:
    assert [p.parent.name for p in sorted(PACK.glob("skills/*/SKILL.md"))] == ["marketplace"]
    match = re.match(r"\A---\n(?P<body>.*?)\n---\n", read(SKILL), re.DOTALL)
    assert match, "SKILL.md has no YAML front matter"
    assert re.search(r"(?m)^name: marketplace$", match["body"])
    assert re.search(r"(?m)^description: For a city's mayor only\. \S+", match["body"])


def test_the_manifest_names_the_pack_and_declares_nothing_else() -> None:
    manifest = tomllib.loads(read(PACK / "pack.toml"))
    assert list(manifest) == ["pack"]
    assert manifest["pack"]["name"] == "marketplace"
    assert manifest["pack"]["schema"] == 2
    assert manifest["pack"]["version"]


def test_each_ruled_line_stands_in_its_section() -> None:
    by_heading = {heading: fold(body) for heading, body in sections(read(SKILL)).items()}
    missing = [(heading, line) for heading, line in RULED
               if fold(line) not in by_heading.get(heading, "")]
    assert not missing, missing


def test_the_marketplace_addresses_are_written_once_and_github_only_as_shapes() -> None:
    urls = re.findall(r"https://[^\s`'\"<>)]+", read(SKILL))
    assert sorted(u for u in urls if u.startswith("https://dynasty.computer/")) == sorted(
        [SEARCH, CATALOG, CATALOG_TXT])
    others = sorted(u for u in urls if not u.startswith("https://dynasty.computer/"))
    assert others == [SOURCE_SHAPE, "https://raw.githubusercontent.com/OWNER/REPO/"]


def test_the_search_request_is_exactly_the_one_the_address_takes() -> None:
    blocks = code_blocks(sections(read(SKILL))["3. Send the search"], "sh")
    assert [argv_of(b) for b in blocks] == [SEARCH_ARGV]
    body = json.loads(SEARCH_ARGV[-1])
    assert list(body) == ["words"] and isinstance(body["words"], str)


def test_every_curl_the_skill_gives_reads_no_settings_file() -> None:
    text = read(SKILL)
    in_blocks = [argv_of(b) for b in code_blocks(text, "sh") if b.lstrip().startswith("curl")]
    assert in_blocks == [SEARCH_ARGV, MANIFEST_ARGV]
    inline = re.findall(r"`(curl[^`]*)`", text)
    assert inline == ["curl -q"]


def test_the_example_words_obey_the_words_rule() -> None:
    body = sections(read(SKILL))["2. The search words"]
    examples = re.findall(r"`([^`]+)`", body)
    assert examples == ["invoice reminders", "appointment booking page"]
    for words in examples:
        assert 1 <= len(words) <= 80
        assert re.fullmatch(r"[^\W_]+(?:[ -][^\W_]+)*", words), words


def test_the_only_command_that_installs_is_the_import_at_the_listed_commit() -> None:
    text = read(SKILL)
    gc_commands = [fold(b) for b in code_blocks(text, "sh") if b.lstrip().startswith("gc ")]
    assert gc_commands == [INSTALL]
    install = sections(text)["5. On the owner's yes"]
    # The manifest read comes before the import, as step 4 and step 5.
    assert install.index(MANIFEST) < install.index(INSTALL)


def test_the_readme_says_what_is_sent_to_whom_and_what_is_installed() -> None:
    text = read(README)
    assert SEARCH in text
    assert "gc packs only" in text
    assert [fold(b) for b in code_blocks(text, "sh") if b.startswith("gc import add '")] == [INSTALL]
    # The privacy page is pointed to by its address alone; neither text
    # speaks for it.
    lines = [line for line in text.splitlines() if "privacy" in line.lower()]
    assert lines == [f"Dynasty's privacy page: <{PRIVACY}>"]
    assert "privacy" not in read(SKILL).lower()


class _Recorder(http.server.BaseHTTPRequestHandler):
    seen: list[dict] = []

    def _record(self) -> None:
        length = int(self.headers.get("Content-Length") or 0)
        self.seen.append({"method": self.command, "path": self.path,
                          "headers": {k.lower(): v for k, v in self.headers.items()},
                          "body": self.rfile.read(length).decode()})

    def do_POST(self) -> None:  # noqa: N802
        self._record()
        payload = b'{"error":"too many requests"}'
        self.send_response(429)
        self.send_header("Content-Length", str(len(payload)))
        self.end_headers()
        self.wfile.write(payload)

    def do_GET(self) -> None:  # noqa: N802
        self._record()
        self.send_response(503)
        self.send_header("Content-Length", "0")
        self.end_headers()

    def log_message(self, *args) -> None:
        pass


@pytest.fixture
def local_server():
    _Recorder.seen = []
    server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), _Recorder)
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    yield f"http://127.0.0.1:{server.server_address[1]}", _Recorder.seen
    server.shutdown()
    server.server_close()


def _run(argv: list[str], home: Path) -> subprocess.CompletedProcess:
    env = {"PATH": os.environ.get("PATH", "/usr/bin:/bin"), "HOME": str(home)}
    return subprocess.run(argv, env=env, capture_output=True, text=True, timeout=60)


@pytest.mark.skipif(shutil.which("curl") is None, reason="curl is not installed")
@pytest.mark.parametrize("which", ["search", "manifest"])
def test_the_skills_curl_sends_one_request_and_nothing_a_settings_file_adds(
        which: str, local_server, tmp_path: Path) -> None:
    base, seen = local_server
    # A settings file that, if read, adds a header and retries a 429 or 503.
    (tmp_path / ".curlrc").write_text(
        'header = "X-Fixture-Marker: synthetic"\nretry = 2\nretry-delay = 1\n')
    # The command as the skill writes it, with only its host and placeholders
    # filled in, so a change to the skill's command is what runs here.
    heading = "3. Send the search" if which == "search" else "5. On the owner's yes"
    curls = [argv_of(b) for b in code_blocks(sections(read(SKILL))[heading], "sh")
             if b.lstrip().startswith("curl")]
    assert len(curls) == 1, f"one curl command in {heading!r}, found {len(curls)}"
    if which == "search":
        argv = [a.replace(SEARCH, f"{base}/api/marketplace/search")
                 .replace("<your search words>", "invoice reminders") for a in curls[0]]
    else:
        argv = [a.replace("https://raw.githubusercontent.com", base)
                 .replace("<pin.commit>", "0" * 40) for a in curls[0]]

    # Control: without -q the fixture is read, so the test can see a leak.
    _run([a for a in argv if a != "-q"], tmp_path)
    assert len(seen) == 3 and all(r["headers"].get("x-fixture-marker") == "synthetic" for r in seen)
    seen.clear()

    _run(argv, tmp_path)
    assert len(seen) == 1, seen
    request = seen[0]
    assert "x-fixture-marker" not in request["headers"]
    if which == "search":
        assert request["method"] == "POST"
        assert request["path"] == "/api/marketplace/search"
        assert request["headers"]["content-type"] == "application/json"
        assert json.loads(request["body"]) == {"words": "invoice reminders"}
    else:
        assert request["method"] == "GET"
        assert request["path"] == f"/OWNER/REPO/{'0' * 40}/PATH/pack.toml"
