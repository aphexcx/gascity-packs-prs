"""The marketplace skill against its ticket (gp-96ms).

The skill is the only text that tells a mayor what it may send off the box to
the marketplace and what it may install on the owner's yes. Its ruled lines are
pinned here word for word, each in its own section: a change to one of them is
a ruling's change, not an edit. The addresses and the request are written once
in the skill, as the site's search address takes them.
"""
from __future__ import annotations

import json
from pathlib import Path
import re
import shlex
import tomllib

PACK = Path(__file__).resolve().parents[1]
SKILL = PACK / "skills" / "marketplace" / "SKILL.md"
README = PACK / "README.md"

SEARCH = "https://dynasty.computer/api/marketplace/search"
CATALOG = "https://dynasty.computer/api/marketplace/catalog"
CATALOG_TXT = "https://dynasty.computer/api/marketplace/catalog.txt"
PRIVACY = "https://dynasty.computer/privacy"
INSTALL = "gc import add '<pin.source>' --version 'sha:<pin.commit>'"

# (section heading, sentence) pairs, compared with runs of whitespace folded.
RULED = [
    ("1. Search first",
     "When the owner asks for something that would have to be built or "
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
    ("4. Offer at most three",
     "Offer only the listings that fit the ask, at most three, best fit first."),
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
     "Check `pin.commit`: exactly 40 characters, each one `0`-`9` or `a`-`f`."),
    ("5. On the owner's yes",
     "Check `pin.source`: it starts with `https://` and has no space, no line "
     "break and no quote mark."),
    ("6. On the owner's no",
     "Install nothing, and do not ask again in this conversation."),
    ("7. Keys",
     "never ask for a key in chat, and never take one pasted there."),
    ("7. Keys", "the owner hands a key over on the owner page."),
    ("8. When the marketplace does not answer",
     "Say in one line that the marketplace did not answer, and go on with the "
     "owner's ask. Do not send the search again, and never try a second "
     "address."),
]


def read(path: Path) -> str:
    return path.read_text(encoding="utf-8")


def fold(text: str) -> str:
    return " ".join(text.split())


def sections(text: str) -> dict[str, str]:
    parts = re.split(r"(?m)^## (.+)$", text)
    return {parts[i].strip(): parts[i + 1] for i in range(1, len(parts), 2)}


def code_blocks(text: str, lang: str) -> list[str]:
    return re.findall(rf"(?ms)^ *```{lang}\n(.*?)^ *```$", text)


def test_the_pack_has_one_skill_with_front_matter() -> None:
    assert [p.parent.name for p in sorted(PACK.glob("skills/*/SKILL.md"))] == ["marketplace"]
    match = re.match(r"\A---\n(?P<body>.*?)\n---\n", read(SKILL), re.DOTALL)
    assert match, "SKILL.md has no YAML front matter"
    assert re.search(r"(?m)^name: marketplace$", match["body"])
    assert re.search(r"(?m)^description:\s*\S+", match["body"])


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


def test_the_three_addresses_are_written_once_and_no_other() -> None:
    text = read(SKILL)
    urls = re.findall(r"https://[^\s`'\"<>)]+", text)
    assert sorted(urls) == sorted([SEARCH, CATALOG, CATALOG_TXT])


def test_the_search_request_is_the_one_the_address_takes() -> None:
    blocks = code_blocks(sections(read(SKILL))["3. Send the search"], "sh")
    assert len(blocks) == 1
    argv = shlex.split(blocks[0].replace("\\\n", " "))
    assert argv[0] == "curl"
    assert argv[argv.index("-X") + 1] == "POST"
    assert argv.count(SEARCH) == 1
    assert argv[argv.index("-H") + 1] == "Content-Type: application/json"
    assert argv.count("-H") == 1
    body = json.loads(argv[argv.index("--data") + 1])
    assert list(body) == ["words"] and isinstance(body["words"], str)
    assert "--max-time" in argv
    # One request: no redirect to another address, no second try.
    assert not {"-L", "--location", "--retry"} & set(argv)


def test_the_example_words_obey_the_words_rule() -> None:
    body = sections(read(SKILL))["2. The search words"]
    examples = re.findall(r"`([^`]+)`", body)
    assert examples == ["invoice reminders", "appointment booking page"]
    for words in examples:
        assert 1 <= len(words) <= 80
        assert re.fullmatch(r"[^\W_]+(?:[ -][^\W_]+)*", words), words


def test_the_only_command_that_installs_is_the_import_at_the_listed_commit() -> None:
    text = read(SKILL)
    blocks = code_blocks(sections(text)["5. On the owner's yes"], "sh")
    assert [fold(b) for b in blocks] == [INSTALL]
    gc_commands = [fold(b) for b in code_blocks(text, "sh") if b.lstrip().startswith("gc ")]
    assert gc_commands == [INSTALL]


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
