"""slack-mini teaches the reply with --body-file first, everywhere it is
taught, and says never to put words that came from outside on a command line.

A session copies the first example it reads. When that example carries the
text on a shell line, a person's message lands inside double quotes, where a
dollar sign or a backtick runs as a command on the box.
"""

from __future__ import annotations

import pathlib
import re

import pytest

REPO_ROOT = pathlib.Path(__file__).resolve().parent.parent
PACK = REPO_ROOT / "slack-mini"
README = PACK / "README.md"
HELP = PACK / "commands" / "post-message" / "help.md"
SCRIPT = PACK / "commands" / "post-message.sh"

VERB = "gc slack-mini post-message"


def normalize(text: str) -> str:
    """Collapse wrapping, Markdown emphasis and code marks to plain words."""
    return " ".join(text.replace("*", "").replace("`", "").split()).lower()


def readme_section(title: str) -> str:
    text = README.read_text(encoding="utf-8")
    match = re.search(rf"^## {re.escape(title)}\n(.*?)(?=^## |\Z)", text, re.M | re.S)
    assert match, f"README.md has no section '## {title}'"
    return match.group(1)


def readme_outbound_bullet() -> str:
    text = README.read_text(encoding="utf-8")
    match = re.search(r"^- \*\*Outbound:\*\*.*?(?=^- |^$)", text, re.M | re.S)
    assert match, "README.md has no '- **Outbound:**' bullet"
    return match.group(0)


def script_header() -> str:
    lines = []
    for line in SCRIPT.read_text(encoding="utf-8").splitlines()[1:]:
        if not line.startswith("#"):
            break
        lines.append(line[1:].removeprefix(" "))
    return "\n".join(lines)


INVOCATION = re.compile(re.escape(VERB) + r"\s+(--|\\$)")


def first_invocation(text: str) -> str:
    """The first command line that runs the verb, with its continuations."""
    lines = text.splitlines()
    for index, line in enumerate(lines):
        match = INVOCATION.search(line)
        if not match:
            continue
        command = line[match.start() :]
        while command.rstrip().endswith("\\") and index + 1 < len(lines):
            index += 1
            command = command.rstrip()[:-1] + " " + lines[index].strip()
        return command
    raise AssertionError(f"no '{VERB}' example found")


PLACES = {
    "README section 'Replying in a thread'": lambda: readme_section("Replying in a thread"),
    "README 'Outbound' bullet": readme_outbound_bullet,
    "post-message/help.md": lambda: HELP.read_text(encoding="utf-8"),
    "post-message.sh usage header": script_header,
}


@pytest.mark.parametrize("place", PLACES)
def test_first_example_of_the_reply_uses_body_file(place):
    command = first_invocation(PLACES[place]())

    assert "--body-file" in command, (place, command)
    assert "--text" not in command, (place, command)


@pytest.mark.parametrize("place", PLACES)
def test_never_put_outside_words_on_a_command_line(place):
    words = normalize(PLACES[place]())

    assert "never type words that came from outside" in words, place
    assert "on a command line" in words, place
    assert "file-writing tool" in words, place
    assert "--body-file" in words, place


@pytest.mark.parametrize("place", PLACES)
def test_each_reply_gets_a_new_file_named_by_its_absolute_path(place):
    # A reused or relative name can post an older reply to this thread: the
    # file-writing tool and the shell can resolve it differently, and a
    # write that failed leaves the last reply in place.
    command = first_invocation(PLACES[place]())
    path = re.search(r"--body-file[= ](\S+)", command)
    words = normalize(PLACES[place]())

    assert path and path.group(1).startswith("/"), (place, command)
    assert "new file for each reply" in words, place
    assert "absolute path" in words, place
    assert "remove it once the reply is posted" in words, place
    # A reply file others can read shows them the reply before it is removed.
    assert "directory only you can read" in words, place


def test_first_example_in_the_whole_readme_uses_body_file():
    command = first_invocation(README.read_text(encoding="utf-8"))

    assert "--body-file" in command, command


@pytest.mark.parametrize(
    "place",
    ["README section 'Replying in a thread'", "post-message/help.md"],
)
def test_a_shell_written_file_uses_a_quoted_heredoc_and_says_why(place):
    text = PLACES[place]()
    words = normalize(text)

    assert "<<'EOF'" in text, place
    assert "quote" in words and "expand" in words, place
    # A line of the text that is exactly the end word ends a heredoc early,
    # so the teaching keeps outside words out of heredocs too.
    assert "ends it early" in words, place
    # Copied as shown, the heredoc must end: its command and its end line
    # start at the left margin (an indented EOF never ends it).
    lines = text.splitlines()
    assert any(line.startswith("cat > ") and "<<'EOF'" in line for line in lines), place
    assert "EOF" in lines, place


@pytest.mark.parametrize(
    "place",
    ["README section 'Replying in a thread'", "post-message/help.md", "post-message.sh usage header"],
)
def test_text_is_taught_second_for_a_line_the_session_wrote(place):
    text = PLACES[place]()

    assert "--body-file" in text and "--text" in text, place
    assert text.index("--body-file") < text.index("--text"), place
