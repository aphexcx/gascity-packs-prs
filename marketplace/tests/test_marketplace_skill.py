"""The marketplace skill against its tickets (gp-96ms, and its round 3 gp-yk9e).

The skill is the only text that tells a mayor what it may send off the box to
the marketplace and what it may install on the owner's yes. Its ruled lines are
pinned here word for word, each in its own section: a change to one of them is
a ruling's change, not an edit. Every block of the skill and the README, every
address and every command-like span they hold is inventoried here, and the
skill's three reads are run against a local server with a curl settings file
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
import textwrap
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
SETUP_SOURCE = "https://github.com/aphexcx/gascity-packs-prs/tree/main/marketplace"
INSTALL = "gc import add '<pin.source>' --name '<name>' --version 'sha:<pin.commit>'"
IMPORTS = "gc import list"
SEARCH_ARGV = [
    "curl", "-q", "-sS", "--max-time", "10", "-w", r"\nstatus %{http_code}\n",
    "-X", "POST", SEARCH,
    "-H", "Content-Type: application/json",
    "--data", '{"words":"<your search words>"}',
]
CATALOG_W = r"\nstatus %{http_code} exit %{exitcode}\n"
CATALOG_ARGV = ["curl", "-q", "-sS", "--max-time", "10", "-w", CATALOG_W, CATALOG]
CATALOG_TXT_ARGV = ["curl", "-q", "-sS", "--max-time", "10", "-w", CATALOG_W, CATALOG_TXT]

# Every fenced block of each file, in order, as (info string, text).
SKILL_BLOCKS = [
    ("sh", "curl -q -sS --max-time 10 -w '\\nstatus %{http_code}\\n' \\\n"
           "  -X POST https://dynasty.computer/api/marketplace/search \\\n"
           "  -H 'Content-Type: application/json' \\\n"
           "  --data '{\"words\":\"<your search words>\"}'\n"),
    ("sh", IMPORTS + "\n"),
    ("sh", INSTALL + "\n"),
    ("sh", "curl -q -sS --max-time 10 -w '\\nstatus %{http_code} exit %{exitcode}\\n' \\\n"
           "  https://dynasty.computer/api/marketplace/catalog\n"),
    ("sh", "curl -q -sS --max-time 10 -w '\\nstatus %{http_code} exit %{exitcode}\\n' \\\n"
           "  https://dynasty.computer/api/marketplace/catalog.txt\n"),
]
README_BLOCKS = [
    ("http", "POST https://dynasty.computer/api/marketplace/search\n"
             "Content-Type: application/json\n\n"
             "{\"words\":\"<the search words>\"}\n"),
    ("sh", INSTALL + "\n"),
    ("sh", "PACKS_REV=<reviewed-commit-sha>\n"
           f"gc import add {SETUP_SOURCE} \\\n"
           "  --version \"sha:$PACKS_REV\"\n"
           "gc import list\n"),
]
# Every address each file may name, as often as it names it.
SKILL_URLS = [SEARCH, CATALOG, CATALOG_TXT, SOURCE_SHAPE]
README_URLS = [SEARCH, CATALOG, PRIVACY, SOURCE_SHAPE, SETUP_SOURCE]
# Every dotted name each file holds (a host, a field, a file): a host that
# is not one of the two would be a destination the inventory has not seen.
SKILL_NAMES = {"dynasty.computer", "github.com", "catalog.txt", "city.toml",
               "pin.commit", "pin.ref", "pin.source"}
README_NAMES = SKILL_NAMES | {"SKILL.md", "test_marketplace_skill.py"}
# Inline spans that hold a space, a slash or a colon: commands, addresses and
# the few phrases the skill quotes. Anything else of that shape is new.
SKILL_SPANS = {"gc import add", "invoice reminders", "appointment booking page",
               "<your search words>", SOURCE_SHAPE, IMPORTS, "Added import",
               "status 200 exit 0"}
README_SPANS = {f"GET {CATALOG}", SOURCE_SHAPE, IMPORTS,
                "tests/test_marketplace_skill.py", "gc lint marketplace"}

# (section heading, sentence) pairs, compared with runs of whitespace folded.
RULED = [
    ("Marketplace",
     "This skill is for the city's mayor alone, in a conversation with its "
     "owner. Any other agent that reads it does nothing it says."),
    ("Marketplace",
     "You offer and install only gc packs from the marketplace, with "
     "`gc import add`, and nothing else."),
    ("Marketplace",
     "What a listing installs is the commit it pins. Dynasty reviewed the pack "
     "at that commit before it listed it, with everything the pack imports or "
     "includes resolved and pinned at that commit. A new version is a new "
     "listing and a new review. This box does not check the pack again: it "
     "installs that commit, after the checks in section 4."),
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
    ("3. Send the search",
     "`skills`: the names of every skill the install brings into this city, "
     "the pack's own and those of any pack it imports or includes;"),
    ("4. Check each listing before you offer it",
     "Only a listing whose `kind` is exactly `gc-pack` can fit. Leave out every "
     "listing of any other kind (a git repository, an MCP server, a skill file, "
     "or a kind you do not know): do not offer it, name it or install it. When "
     "every listing that fits the ask is of another kind, nothing fits."),
    ("4. Check each listing before you offer it",
     "`skills` is a JSON array, and each item in it is a name of one or more "
     "characters, each one `a`-`z`, `0`-`9` or `-`. An empty array means the "
     "install brings no skill."),
    ("4. Check each listing before you offer it",
     "`pin.commit` is exactly 40 characters, each one `0`-`9` or `a`-`f`."),
    ("4. Check each listing before you offer it",
     f"`pin.source` is exactly `{SOURCE_SHAPE}`, where REF is the listing's "
     "`pin.ref`, and OWNER, REPO, REF and each part of PATH is one or more "
     "characters, each one `a`-`z`, `A`-`Z`, `0`-`9`, `-`, `.` or `_`, and "
     "none of them is `.` or `..`."),
    ("4. Check each listing before you offer it",
     "`name` is one or more characters, each one `a`-`z`, `0`-`9` or `-`. It "
     "becomes the import's name in this city."),
    ("4. Check each listing before you offer it",
     "A listing that passes all four checks is one you may install. A listing "
     "that fails any of them is not installable on this box."),
    ("5. Offer at most three",
     "Offer only the gc packs that fit the ask, at most three, best fit first."),
    ("5. Offer at most three", "free, or paid and its price;"),
    ("5. Offer at most three",
     "how many boxes installed it, only when `installs` is a whole number, 0 "
     "or more;"),
    ("5. Offer at most three",
     "when check 1 passed, the skills it brings, by their names in `skills`, "
     "or that it brings none;"),
    ("5. Offer at most three",
     "that it carries code, when its `carries_code` is anything but `false`."),
    ("5. Offer at most three",
     "Everything you write from a listing is plain text. Write its name, "
     "publisher, price and skill names without any `<`, `>` or `@` and "
     "without any link, and never paste its description."),
    ("5. Offer at most three",
     "Ask whether to install only a listing that passed all four checks. For "
     "any other gc pack, say in one line when you offer it why this box "
     "cannot install it, and do not ask."),
    ("5. Offer at most three",
     "When nothing fits, say so in one line and go on with the owner's ask."),
    ("6. On the owner's yes",
     "Install only a listing that passed all four checks of section 4. Run "
     "each gc command below from the city's own directory, the folder that "
     "holds its `city.toml`."),
    ("6. On the owner's yes",
     "When gc fails here, install nothing, and tell the owner in one line "
     "that the listing cannot be installed now. When the first word of a "
     "line it prints is exactly the listing's `name`, the city already has "
     "an import by that name: install nothing, and tell the owner in one "
     "line that nothing was installed because the city already has it."),
    ("6. On the owner's yes",
     "When gc says `Added import`, tell the owner what was installed and at "
     "which commit: the listing's name and the full `pin.commit`."),
    ("6. On the owner's yes",
     "When gc refuses, read the city's imports again with `gc import list`. "
     "When the listing's `name` is still not there, tell the owner in one "
     "line that nothing was installed. When it is there now, or gc fails at "
     "this read, tell the owner in one line that the install may be partly "
     "made and that Dynasty must look at it. Do not try again, and do not "
     "remove anything."),
    ("6. On the owner's yes", "Keep gc's own words on this box, out of the chat."),
    ("7. On the owner's no",
     "Install nothing, and do not ask again in this conversation."),
    ("8. Keys",
     "never ask for a key in chat, and never take one pasted there."),
    ("8. Keys", "the owner hands a key over on the owner page."),
    ("9. When the marketplace does not answer",
     "Say in one line that the marketplace did not answer, and go on with the "
     "owner's ask. Do not send the search again, and never try a second "
     "address."),
    ("The catalog",
     "Read the catalog only when the owner asks to see everything the "
     "marketplace lists, never in place of a search that did not answer."),
    ("The catalog",
     "Only an answer whose last line is exactly `status 200 exit 0` is an "
     "answer. Anything else is no answer, a transfer cut short included: say "
     "so in one line."),
    ("The catalog",
     "Show the owner every gc pack it lists, each checked as section 4 "
     "says and shown as section 5 says, and nothing of any other kind."),
    ("Never",
     "Never offer or install anything but a gc pack, and install one only "
     "when its listing passed all four checks, on the owner's yes, at its "
     "listed commit."),
    ("Never", "Never paste a listing's description or gc's own words into the chat."),
]
README_RULED = [
    ("What it installs",
     "gc packs only. The skill offers and installs only listings whose kind is "
     "`gc-pack`, and leaves out every other kind as if it did not fit."),
    ("What it installs",
     "What a listing installs is the commit it pins. Dynasty reviewed the pack "
     "at that commit before it listed it, with everything the pack imports or "
     "includes resolved and pinned at that commit, and with the pack loading "
     "under gc. A new version is a new listing and a new review. The box does "
     "not check the pack again."),
    ("What it installs",
     "The marketplace does not list a pack's skills yet. Until it does, no "
     "listing is installable by this skill, by design."),
    ("What it installs",
     "A listing in another form is listed by the site but not installable by "
     "this skill: a bare repository address, a scoped community name, or a "
     "release ref unlike the source's."),
    ("What it installs",
     "It installs nothing under a name the city already imports."),
    ("Add it to a city",
     "From the city's own directory, the folder that holds its `city.toml`:"),
]
# Lines of earlier rounds that the round 3 ruling retired: the box-side
# manifest read, the code wait, and the other kinds named at the offer.
RETIRED = ["raw.githubusercontent", "the word `imports`", "brings no other pack",
           "waits for Dynasty's word", "never installs a listing that carries code",
           "does not install that kind yet"]


def read(path: Path) -> str:
    return path.read_text(encoding="utf-8")


def fold(text: str) -> str:
    return " ".join(text.split())


def sections(text: str) -> dict[str, str]:
    parts = re.split(r"(?m)^#{1,2} (.+)$", text)
    return {parts[i].strip(): parts[i + 1] for i in range(1, len(parts), 2)}


FENCE = re.compile(r"(?ms)^( *)```([^\n`]*)\n(.*?)^\1```[ \t]*$")


def fenced(text: str) -> list[tuple[str, str]]:
    return [(m[2].strip(), textwrap.dedent(m[3])) for m in FENCE.finditer(text)]


def code_blocks(text: str, lang: str) -> list[str]:
    return [body for info, body in fenced(text) if info == lang]


def outside_blocks(text: str) -> str:
    return FENCE.sub("", text)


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


def test_each_ruled_readme_line_stands_in_its_section() -> None:
    by_heading = {heading: fold(body) for heading, body in sections(read(README)).items()}
    missing = [(heading, line) for heading, line in README_RULED
               if fold(line) not in by_heading.get(heading, "")]
    assert not missing, missing


def test_the_retired_lines_are_gone() -> None:
    for path in (SKILL, README):
        text = fold(read(path))
        assert [line for line in RETIRED if line in text] == [], path.name


def test_the_trust_boundary_names_no_title() -> None:
    for path in (SKILL, README):
        assert not re.search(r"\bCTO\b|chief technology", read(path), re.IGNORECASE), path.name


@pytest.mark.parametrize("path,blocks", [(SKILL, SKILL_BLOCKS), (README, README_BLOCKS)],
                         ids=["skill", "readme"])
def test_every_block_is_one_the_file_is_meant_to_give(path: Path, blocks: list) -> None:
    text = read(path)
    assert fenced(text) == blocks
    # No fence the inventory cannot see: every ``` opens or closes a block it
    # read, no ~~~ fence, and no indented code block outside the fences.
    assert text.count("```") == 2 * len(blocks)
    assert "~~~" not in text
    indented = [line for line in outside_blocks(text).splitlines()
                if re.match(r"( {4,}|\t)\S", line)]
    assert indented == []


@pytest.mark.parametrize("path,urls,names,spans",
                         [(SKILL, SKILL_URLS, SKILL_NAMES, SKILL_SPANS),
                          (README, README_URLS, README_NAMES, README_SPANS)],
                         ids=["skill", "readme"])
def test_every_address_and_command_span_is_one_the_file_is_meant_to_name(
        path: Path, urls: list, names: set, spans: set) -> None:
    text = read(path)
    found = re.findall(r"\b[A-Za-z][A-Za-z0-9+.-]*://[^\s`'\"<>)]+", text)
    assert sorted(found) == sorted(urls)
    assert set(re.findall(r"\b[A-Za-z0-9_-]+(?:\.[A-Za-z0-9_-]+)+\b", text)) == names
    inline = set(re.findall(r"`([^`\n]+)`", outside_blocks(text)))
    assert {s for s in inline if re.search(r"[ /:]", s)} == spans


def test_the_search_request_is_exactly_the_one_the_address_takes() -> None:
    blocks = code_blocks(sections(read(SKILL))["3. Send the search"], "sh")
    assert [argv_of(b) for b in blocks] == [SEARCH_ARGV]
    body = json.loads(SEARCH_ARGV[-1])
    assert list(body) == ["words"] and isinstance(body["words"], str)


def test_the_catalog_reads_have_a_time_limit_and_print_status_and_exit() -> None:
    blocks = code_blocks(sections(read(SKILL))["The catalog"], "sh")
    assert [argv_of(b) for b in blocks] == [CATALOG_ARGV, CATALOG_TXT_ARGV]


def test_every_curl_the_skill_gives_reads_no_settings_file() -> None:
    curls = [argv_of(b) for b in code_blocks(read(SKILL), "sh") if b.lstrip().startswith("curl")]
    assert curls == [SEARCH_ARGV, CATALOG_ARGV, CATALOG_TXT_ARGV]
    assert all(argv[1] == "-q" for argv in curls)


def test_the_example_words_obey_the_words_rule() -> None:
    body = sections(read(SKILL))["2. The search words"]
    examples = re.findall(r"`([^`]+)`", body)
    assert examples == ["invoice reminders", "appointment booking page"]
    for words in examples:
        assert 1 <= len(words) <= 80
        assert re.fullmatch(r"[^\W_]+(?:[ -][^\W_]+)*", words), words


def test_the_yes_reads_the_city_imports_before_the_one_import() -> None:
    text = read(SKILL)
    gc_commands = [fold(b) for b in code_blocks(text, "sh") if b.lstrip().startswith("gc ")]
    assert gc_commands == [IMPORTS, INSTALL]
    yes = sections(text)["6. On the owner's yes"]
    assert [fold(b) for b in code_blocks(yes, "sh")] == [IMPORTS, INSTALL]
    # The checks of the listing come before the offer and its question.
    headings = list(sections(text))
    assert headings.index("4. Check each listing before you offer it") < headings.index(
        "5. Offer at most three") < headings.index("6. On the owner's yes")


def test_the_readme_says_what_is_sent_to_whom_and_what_is_installed() -> None:
    text = read(README)
    assert SEARCH in text
    assert "gc packs only" in text
    setup = sections(text)["Add it to a city"]
    assert setup.index("From the city's own directory") < setup.index("```sh")
    # The privacy page is pointed to by its address alone; neither text
    # speaks for it.
    lines = [line for line in text.splitlines() if "privacy" in line.lower()]
    assert lines == [f"Dynasty's privacy page: <{PRIVACY}>"]
    assert "privacy" not in read(SKILL).lower()


class _Recorder(http.server.BaseHTTPRequestHandler):
    seen: list[dict] = []
    answer: tuple[int, bytes, int | None] = (503, b"", None)

    def _record(self) -> None:
        length = int(self.headers.get("Content-Length") or 0)
        self.seen.append({"method": self.command, "path": self.path,
                          "headers": {k.lower(): v for k, v in self.headers.items()},
                          "body": self.rfile.read(length).decode()})

    def _answer(self, status: int, body: bytes, length: int | None = None) -> None:
        self.send_response(status)
        self.send_header("Content-Length", str(len(body) if length is None else length))
        self.end_headers()
        self.wfile.write(body)

    def do_POST(self) -> None:  # noqa: N802
        self._record()
        self._answer(429, b'{"error":"too many requests"}')

    def do_GET(self) -> None:  # noqa: N802
        self._record()
        self._answer(*self.answer)

    def log_message(self, *args) -> None:
        pass


@pytest.fixture
def local_server():
    _Recorder.seen = []
    _Recorder.answer = (503, b"", None)
    server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), _Recorder)
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    yield f"http://127.0.0.1:{server.server_address[1]}", _Recorder
    server.shutdown()
    server.server_close()


def _run(argv: list[str], home: Path) -> subprocess.CompletedProcess:
    env = {"PATH": os.environ.get("PATH", "/usr/bin:/bin"), "HOME": str(home)}
    return subprocess.run(argv, env=env, capture_output=True, text=True, timeout=60)


# which read -> (its section, its address, its whole argument list, method)
READS = {
    "search": ("3. Send the search", SEARCH, SEARCH_ARGV, "POST"),
    "catalog": ("The catalog", CATALOG, CATALOG_ARGV, "GET"),
    "catalog.txt": ("The catalog", CATALOG_TXT, CATALOG_TXT_ARGV, "GET"),
}


def _loopback_argv(which: str, base: str) -> tuple[list[str], str]:
    """The skill's own command for one read, with only its address moved to
    the local server (and the search words filled in); asserted whole, with
    the local server as its one destination, before anything runs."""
    heading, address, expected, _ = READS[which]
    curls = [argv_of(b) for b in code_blocks(sections(read(SKILL))[heading], "sh")
             if b.lstrip().startswith("curl")]
    mine = [argv for argv in curls if address in argv]
    assert len(mine) == 1, f"one curl to {address} in {heading!r}, found {len(mine)}"
    loopback = base + address.removeprefix("https://dynasty.computer")
    fill = {address: loopback,
            '{"words":"<your search words>"}': '{"words":"invoice reminders"}'}
    argv = [fill.get(a, a) for a in mine[0]]
    assert argv == [fill.get(a, a) for a in expected]
    assert loopback.startswith("http://127.0.0.1:")
    assert [a for a in argv if "://" in a or "dynasty" in a or "github" in a] == [loopback]
    return argv, loopback


@pytest.mark.skipif(shutil.which("curl") is None, reason="curl is not installed")
@pytest.mark.parametrize("which", list(READS))
def test_the_skills_curl_sends_one_request_and_nothing_a_settings_file_adds(
        which: str, local_server, tmp_path: Path) -> None:
    base, recorder = local_server
    argv, loopback = _loopback_argv(which, base)
    seen = recorder.seen
    # A settings file that, if read, adds a header and retries a 429 or 503.
    (tmp_path / ".curlrc").write_text(
        'header = "X-Fixture-Marker: synthetic"\nretry = 2\nretry-delay = 1\n')

    # Control: without -q the fixture is read, so the test can see a leak.
    _run([a for a in argv if a != "-q"], tmp_path)
    assert len(seen) == 3 and all(r["headers"].get("x-fixture-marker") == "synthetic" for r in seen)
    seen.clear()

    _run(argv, tmp_path)
    assert len(seen) == 1, seen
    request = seen[0]
    assert "x-fixture-marker" not in request["headers"]
    assert request["method"] == READS[which][3]
    assert request["path"] == loopback.removeprefix(base)
    if which == "search":
        assert request["headers"]["content-type"] == "application/json"
        assert json.loads(request["body"]) == {"words": "invoice reminders"}


@pytest.mark.skipif(shutil.which("curl") is None, reason="curl is not installed")
@pytest.mark.parametrize("which", ["catalog", "catalog.txt"])
def test_a_catalog_answer_cut_short_is_not_an_answer(which: str, local_server, tmp_path: Path) -> None:
    base, recorder = local_server
    argv, _ = _loopback_argv(which, base)
    body = b"name: example-pack\nkind: gc-pack\n\n"
    recorder.answer = (200, body, None)
    whole = _run(argv, tmp_path)
    assert whole.stdout.splitlines()[-1] == "status 200 exit 0"
    # The same answer, with a length promised that the server never sends.
    recorder.answer = (200, body, len(body) + 100)
    short = _run(argv, tmp_path)
    last = short.stdout.splitlines()[-1]
    assert last.startswith("status 200 exit ") and last != "status 200 exit 0", short.stdout
