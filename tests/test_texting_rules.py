"""The texting rules: one catalog of reactions in the three channel texts.

The Google Chat skill, the WhatsApp skill and the Slack prompt fragment each
carry the same tables of reactions and the same four rules about them
(gp-adh3). The tables are the catalog, reactions.json, row for row and word
for word (gp-bis1; the catalog's own tests are tests/test_reaction_catalog.py).
A change to one text that is not made in the other two, or in the catalog,
fails here.
"""

import json
import re
import unicodedata
from pathlib import Path

import pytest


REPO = Path(__file__).resolve().parents[1]

TEXTS = {
    "gchat": REPO / "gchat" / "skills" / "google-chat" / "SKILL.md",
    "slack": REPO / "slack-full" / "template-fragments" / "slack-v0.template.md",
    "whatsapp": REPO / "whatsapp" / "skills" / "whatsapp" / "SKILL.md",
}

# The catalog's source. Its copies in the other packs equal it byte for byte
# (tests/test_reaction_catalog.py).
CATALOG = REPO / "gchat" / "reactions.json"

INTRO = "These reactions have fixed meanings, the same on Slack, Google Chat and WhatsApp."

# The sentence before each table: the first holds the rows an adapter may
# place, the second the rows that claim a finished fact.
TABLE_LEADS = (
    "Each one in the first table can be true the moment a message arrives, "
    "so the adapter may place it, and so may you on a channel where you can "
    "react:",
    "Each one in the second table states a finished fact, so it is yours to "
    "place, and only once the fact is true:",
)

TABLE_HEADER = "| Reaction | Slack name | What the owner reads it as |"

RULE_LEADS = [
    "- **A reaction comes first.**",
    "- **A reaction alone.**",
    "- **The second table is yours, and never a promise.**",
    "- **Fixed means fixed.**",
]


def read(name: str) -> str:
    return TEXTS[name].read_text(encoding="utf-8")


def normalized(text: str) -> str:
    return " ".join(text.split())


def catalog() -> list[dict]:
    return json.loads(CATALOG.read_text(encoding="utf-8"))["reactions"]


def table_line(row: dict) -> str:
    """A catalog row as a text's table shows it."""
    return f'| {row["emoji"]} | `{row["slack_name"]}` | "{row["meaning"]}" |'


def tables(text: str) -> list[list[str]]:
    """Each table under TABLE_HEADER, header first, exactly as the file has it."""
    lines = text.splitlines()
    found = []
    for start in (i for i, line in enumerate(lines) if line == TABLE_HEADER):
        rows = []
        for line in lines[start:]:
            if not line.startswith("|"):
                break
            rows.append(line)
        found.append(rows)
    return found


# Characters that belong to the symbol before them: the emoji presentation
# selector, the keycap mark, the five skin tones and the tag characters. A
# zero-width joiner also takes the character after it.
JOINS = frozenset({"️", "⃣", *map(chr, range(0x1F3FB, 0x1F400)), *map(chr, range(0xE0020, 0xE0080))})
ZWJ = "‍"


def reactions_shown(text: str) -> list[str]:
    """Every emoji the text shows, whole: a pictographic symbol (or any
    character the presentation selector makes an emoji), with the
    characters that belong to it, so 👍🏽 is not read as 👍."""
    shown, i = [], 0
    while i < len(text):
        ch = text[i]
        if not ((unicodedata.category(ch) == "So" and ord(ch) >= 0x2190) or text[i + 1 : i + 2] == "️"):
            i += 1
            continue
        j = i + 1
        while j < len(text):
            if text[j] in JOINS:
                j += 1
            elif text[j] == ZWJ and j + 1 < len(text):
                j += 2
            else:
                break
        shown.append(text[i:j])
        i = j
    return shown


def outside_the_tables(text: str) -> str:
    return "".join(line + "\n" for line in text.splitlines() if not line.startswith("|"))


# The reactions a text shows outside its two tables, in order. Each was read
# for its meaning; one added later is read the same way and named here.
OUTSIDE_THE_TABLES = {
    # an inbound reaction's line, rule 3's two examples, the react example
    "gchat": ["👍", "✅", "⏰", "👀"],
    # rule 3's two examples
    "slack": ["✅", "⏰"],
    "whatsapp": ["👀", "✅", "⏰"],
}

# Backticked words outside the tables that are Slack emoji names but not
# reactions: Google Chat's `thread` is a field of a message.
NOT_REACTIONS = {"gchat": {"thread"}, "slack": set(), "whatsapp": set()}

SLACK_EMOJI_NAMES = REPO / "slack-full" / "adapter" / "slack_emoji_names.go"


def slack_names() -> set[str]:
    return {
        line[2:-2]
        for line in SLACK_EMOJI_NAMES.read_text(encoding="utf-8").splitlines()
        if line.startswith('\t"') and line.endswith('",')
    }


NUMBER = (
    r"(\d+|two|three|four|five|six|seven|eight|nine|ten|eleven|twelve|"
    r"thirteen|fourteen|fifteen|sixteen|seventeen|eighteen|nineteen|twenty)"
)
# A count of the reactions, or of a table's rows: it goes stale with the catalog.
COUNTS = re.compile(rf"\b{NUMBER}\s+(reactions|rows)\b|\bthe\s+((first|last)\s+)?{NUMBER}\b", re.IGNORECASE)


def reactions_span(text: str) -> str:
    """The text from the paragraph that holds the intro to the end of the last rule."""
    lines = text.splitlines()
    opening = " ".join(INTRO.split()[:3])
    first = next(i for i, line in enumerate(lines) if opening in line)
    while first > 0 and lines[first - 1].strip():
        first -= 1
    last = next(i for i, line in enumerate(lines) if line.startswith(RULE_LEADS[-1]))
    while last + 1 < len(lines) and lines[last + 1].startswith("  "):
        last += 1
    return "\n".join(lines[first : last + 1]) + "\n"


# The other bullets of the section the rules sit in, before the rules and
# after them. Google Chat keeps its rules inside "When to speak"; Slack and
# WhatsApp give them a "Reactions" section of their own. A bullet that is
# not named here is a rule, wherever in the section it is put.
OTHER_BULLETS = {
    "gchat": (
        ("- **DM or @mention:**", "- **Anything else in a space**"),
        ("- Reply once per message.", "- **Nobody reads your terminal.**"),
    ),
    "slack": ((), ()),
    "whatsapp": ((), ()),
}


BULLET = re.compile(r"([-*+]|\d+[.)]) ")

# A Markdown heading: one to six hashes, then a space or the end of the line.
HEADING = re.compile(r"#{1,6}( |$)")


def section_blocks(text: str) -> list[tuple[str, list[str]]]:
    """The section the rules sit in, as bullets with their lines, and other lines.

    The section runs from the heading above the first rule to the next
    heading, outside code blocks, so a bullet after a blank line or after a
    paragraph is still in it. Any list marker counts as a bullet (-, *, +,
    1.). A bullet's lines are the indented lines after it, across blank
    lines, and an unindented line straight after one of its lines, which
    Markdown reads as part of the same item. Every other non-blank line is
    its own ("other", [line]) block.
    """
    lines = text.splitlines()
    starts = [i for i, line in enumerate(lines) if line.startswith(RULE_LEADS[0])]
    assert len(starts) == 1, f"expected the first rule once, found {len(starts)}"
    first = starts[0]
    headings, fence = [], False
    for i, line in enumerate(lines):
        if line.startswith("```"):
            fence = not fence
        elif not fence and HEADING.match(line):
            headings.append(i)
    top = max((i for i in headings if i < first), default=-1)
    bottom = min((i for i in headings if i > first), default=len(lines))
    blocks: list[tuple[str, list[str]]] = []
    fence, inside_item, after_blank = False, False, False
    for line in lines[top + 1 : bottom]:
        if line.startswith("```"):
            fence, inside_item = not fence, False
            blocks.append(("other", [line]))
        elif fence:
            blocks[-1][1].append(line)
        elif not line.strip():
            after_blank = True
            continue
        elif BULLET.match(line):
            blocks.append(("bullet", [line]))
            inside_item = True
        elif inside_item and (line.startswith("  ") or not after_blank):
            blocks[-1][1].append(line)
        else:
            blocks.append(("other", [line]))
            inside_item = False
        after_blank = False
    return blocks


def section_items(text: str) -> list[list[str]]:
    """Each bullet of the section the rules sit in, with its lines."""
    return [lines for kind, lines in section_blocks(text) if kind == "bullet"]


def is_other_bullet(name: str, item: list[str]) -> bool:
    before, after = OTHER_BULLETS[name]
    return item[0].startswith(before + after)


def rules(name: str, text: str) -> list[list[str]]:
    """The rules of one text: every bullet of their section but the text's other bullets."""
    return [item for item in section_items(text) if not is_other_bullet(name, item)]


def bullet_problems(name: str, text: str) -> list[str]:
    """The section's bullets, against the text's other bullets around the four leads.

    The rules are also one list: nothing but rule bullets stands between the
    first rule and the last.
    """
    before, after = OTHER_BULLETS[name]
    expected = [*before, *RULE_LEADS, *after]
    found = [item[0] for item in section_items(text)]
    if len(found) != len(expected) or not all(
        line.startswith(lead) for line, lead in zip(found, expected)
    ):
        return [f"{name}: the section's bullets are {found}"]
    blocks = section_blocks(text)
    is_rule = [kind == "bullet" and not is_other_bullet(name, lines) for kind, lines in blocks]
    first, last = is_rule.index(True), len(is_rule) - 1 - is_rule[::-1].index(True)
    between = [blocks[i][1] for i in range(first, last + 1) if not is_rule[i]]
    if between:
        return [f"{name}: lines among the rules: {between}"]
    return []


def rule_problems(name: str, text: str) -> list[str]:
    """What is wrong with the rules of one text: its bullets, and Google Chat's rules."""
    problems = bullet_problems(name, text)
    if rules(name, text) != rules("gchat", read("gchat")):
        problems.append(f"{name}: the rules differ from gchat")
    return problems


FIFTH_RULE = "- **A fifth rule.** Nobody agreed to this one."

FIFTH_RULE_PLACES = (
    "after a blank line at the end of the list",
    "at the end of the section",
    "before the first rule",
)


def with_a_fifth_rule(text: str, place: str) -> str:
    """The text with one more rule bullet, put in the section the rules sit in.

    It finds its places on its own, without the helpers the checks use.
    """
    lines = text.splitlines()
    first = next(i for i, line in enumerate(lines) if line.startswith(RULE_LEADS[0]))
    end = next(i for i, line in enumerate(lines) if line.startswith(RULE_LEADS[-1]))
    while end + 1 < len(lines) and lines[end + 1].startswith("  "):
        end += 1
    fence, section_end = False, len(lines)
    for i, line in enumerate(lines):
        if line.startswith("```"):
            fence = not fence
        elif not fence and i > first and HEADING.match(line):
            section_end = i
            break
    if place == "after a blank line at the end of the list":
        lines[end + 1 : end + 1] = ["", FIFTH_RULE]
    elif place == "at the end of the section":
        lines[section_end:section_end] = [FIFTH_RULE, ""]
    elif place == "before the first rule":
        lines[first:first] = [FIFTH_RULE]
    else:
        raise ValueError(place)
    return "\n".join(lines) + "\n"


# The react commands of the three texts, and the flags that name one message.
REACT_COMMANDS = {
    "gc slack react": ("--conversation-id", "--message-id"),
    "gc gchat react": ("--message",),
    "gc whatsapp react": ("--to", "--message"),
}

# The one sentence form that names a react command without running it.
REACT_REFERENCES = tuple(f"When `{command}` fails," for command in REACT_COMMANDS)


def react_units(text: str) -> list[tuple[bool, str]]:
    """The text as (in_code, unit) pairs: each command of a code block, its
    backslash-continued lines joined, and each prose paragraph on one line."""
    units: list[tuple[bool, str]] = []
    fence, paragraph, command = False, [], ""
    for line in text.splitlines() + [""]:
        if line.startswith("```"):
            if paragraph:
                units.append((False, " ".join(paragraph)))
                paragraph = []
            fence = not fence
        elif fence:
            command += line.rstrip("\\").strip() + " "
            if not line.endswith("\\"):
                units.append((True, command.strip()))
                command = ""
        elif line.strip():
            paragraph.append(line.strip())
        elif paragraph:
            units.append((False, " ".join(paragraph)))
            paragraph = []
    return units


def react_uses(text: str) -> list[str]:
    """Every place a text writes a react command, with what follows it.

    In a code block that is the rest of its command; in prose, the rest of
    the code span or, outside one, the rest of the paragraph. The command
    named inside one of REACT_REFERENCES is a reference, not a use.
    """
    uses = []
    for in_code, unit in react_units(text):
        references = [
            (m.start(), m.end())
            for ref in REACT_REFERENCES
            for m in re.finditer(re.escape(ref), unit)
        ]
        for command in REACT_COMMANDS:
            for m in re.finditer(re.escape(command), unit):
                if any(a <= m.start() < b for a, b in references):
                    continue
                rest = unit[m.start() :]
                if not in_code and unit[: m.start()].count("`") % 2 == 1:
                    rest = rest.split("`", 1)[0]
                uses.append(rest)
    return uses


@pytest.mark.parametrize("name", sorted(TEXTS))
def test_each_text_carries_the_whole_catalog_in_its_two_tables(name: str) -> None:
    """The first table is every row an adapter may place, the second every
    claim, each in the catalog's order, word for word (gp-bis1)."""
    found = tables(read(name))
    assert len(found) == 2, f"{name}: expected two tables, found {len(found)}"
    rows = catalog()
    for table, may_place in zip(found, (True, False)):
        assert table[1] == "| --- | --- | --- |", table
        assert table[2:] == [table_line(row) for row in rows if row["adapter_may_place"] is may_place]


def test_the_tables_are_the_same_in_every_text() -> None:
    gchat = tables(read("gchat"))
    for name in ("slack", "whatsapp"):
        assert tables(read(name)) == gchat, f"{name} differs from gchat"


@pytest.mark.parametrize("name", sorted(TEXTS))
def test_every_reaction_a_text_shows_is_a_catalog_row(name: str) -> None:
    """A reaction in a rule, an example or a table is one of the catalog's,
    in the catalog's own form (with the emoji presentation selector or without)."""
    emoji = {row["emoji"] for row in catalog()}
    stray = sorted(set(reactions_shown(read(name))) - emoji)
    assert not stray, f"{name} shows reactions that are not catalog rows: {stray}"


@pytest.mark.parametrize("name", sorted(TEXTS))
def test_the_intro_and_the_two_table_leads_come_in_order(name: str) -> None:
    text = read(name)
    flat = normalized(text)
    marks = [flat.index(INTRO), *(flat.index(lead) for lead in TABLE_LEADS)]
    assert marks == sorted(marks)
    lines = text.splitlines()
    headers = [i for i, line in enumerate(lines) if line == TABLE_HEADER]
    first_rule = next(i for i, line in enumerate(lines) if line.startswith(RULE_LEADS[0]))
    for lead, header in zip(TABLE_LEADS, headers):
        # The lead is the paragraph straight above its table.
        above = []
        for line in reversed(lines[: header - 1]):
            if not line.strip():
                break
            above.insert(0, line)
        assert lines[header - 1] == "" and normalized("\n".join(above)).endswith(lead), (name, lead)
    assert headers[-1] < first_rule


@pytest.mark.parametrize("name", sorted(TEXTS))
def test_outside_the_tables_a_text_shows_only_the_reactions_named_here(name: str) -> None:
    """A catalog reaction in prose could be given another meaning there
    ("put 🎉 on a request once the work is done"); each one is named here
    after a read (the gp-bis1 self-review, m3)."""
    assert reactions_shown(outside_the_tables(read(name))) == OUTSIDE_THE_TABLES[name]


@pytest.mark.parametrize("name", sorted(TEXTS))
def test_outside_the_tables_no_slack_name_is_named(name: str) -> None:
    """A Slack name in prose (`fire` when the work is urgent) is a reaction by
    another route; outside the tables only the words named here may be one."""
    known = slack_names()
    assert len(known) > 1000, "the adapter's table did not parse"
    spans = set(re.findall(r"`([^`\n]+)`", outside_the_tables(read(name))))
    assert sorted((spans & known) - NOT_REACTIONS[name]) == []


@pytest.mark.parametrize("name", sorted(TEXTS))
def test_no_text_counts_the_reactions(name: str) -> None:
    """The texts stop saying five (gp-bis1): a count goes stale with the catalog."""
    span = reactions_span(read(name))
    assert INTRO in normalized(span) and RULE_LEADS[-1] in span
    found = [m.group(0) for m in COUNTS.finditer(span)]
    assert not found, f"{name} counts: {found}"


@pytest.mark.parametrize(
    ("probe", "counts"),
    [
        ("Five reactions have fixed meanings.\n", True),
        ("The catalog has 18 reactions.\n", True),
        ("The first table's eleven rows.\n", True),
        ("The adapter may place one of the first three.\n", True),
        ("Use the five only for their meanings.\n", True),
        ("The adapter recovers up to 28 days of history.\n", False),
        ("When the message has not reached you for two minutes.\n", False),
        ("Files up to 200 MB.\n", False),
    ],
)
def test_the_count_check_finds_a_count(probe: str, counts: bool) -> None:
    assert bool(COUNTS.search(probe)) is counts, probe


@pytest.mark.parametrize(
    ("probe", "stray"),
    [
        ("React with 🙏 when they thank you.\n", ["🙏"]),
        ("React with ❤ when they thank you.\n", ["❤"]),
        ("React with ❤️ when they thank you.\n", []),
        ("Agree with 👍🏽.\n", ["👍🏽"]),
        ("Mark an urgent one ‼️.\n", ["‼️"]),
        ("A family: 👨‍👩‍👧.\n", ["👨‍👩‍👧"]),
        ("Copyright ™ and © are not reactions.\n", []),
    ],
)
def test_the_scan_finds_a_reaction_outside_the_catalog(probe: str, stray: list[str]) -> None:
    emoji = {row["emoji"] for row in catalog()}
    assert sorted(set(reactions_shown(probe)) - emoji) == stray


@pytest.mark.parametrize("name", sorted(TEXTS))
def test_each_text_carries_the_four_rules_and_no_other(name: str) -> None:
    text = read(name)
    assert INTRO in normalized(text)
    assert bullet_problems(name, text) == []
    assert [item[0][: len(lead)] for item, lead in zip(rules(name, text), RULE_LEADS)] == RULE_LEADS


def test_the_rules_are_the_same_in_every_text() -> None:
    gchat = rules("gchat", read("gchat"))
    assert len(gchat) == len(RULE_LEADS)
    for name in ("slack", "whatsapp"):
        assert rules(name, read(name)) == gchat, f"{name} differs from gchat"


@pytest.mark.parametrize("place", FIFTH_RULE_PLACES)
@pytest.mark.parametrize("name", sorted(TEXTS))
def test_a_fifth_rule_anywhere_in_the_section_fails(name: str, place: str) -> None:
    """A rule added anywhere in the section the rules sit in fails (gp-1v3u).

    The round-1 read added a fifth rule after a blank line, and every test
    passed: Markdown reads that bullet as one more item of the same list.
    """
    assert bullet_problems(name, read(name)) == []
    probe = with_a_fifth_rule(read(name), place)
    assert FIFTH_RULE in probe.splitlines()
    assert rule_problems(name, probe), f"a fifth rule {place} in {name} passes"


def names_its_message(use: str) -> bool:
    command = next(c for c in REACT_COMMANDS if use.startswith(c))
    return all(
        f"{flag} " in use or f"{flag}=" in use for flag in REACT_COMMANDS[command]
    )


@pytest.mark.parametrize("name", sorted(TEXTS))
def test_every_react_command_names_its_message(name: str) -> None:
    """A reaction lands on the message the mayor answers, or is not placed (gp-1v3u).

    gc slack react with no ids reacts to the latest inbound it can find for
    the session. That lookup never sees a company room, DM or group DM turn,
    and on any turn it can pick a newer message. The reaction then lands on
    another message, the receipt says delivered, and the rule "no text
    follows" leaves the person with nothing. No kind of turn is safe for
    that form, so every example and instruction names the message.
    """
    uses = react_uses(read(name))
    bare = [use for use in uses if not names_its_message(use)]
    assert not bare, f"{name}: a react command that does not name its message: {bare}"


@pytest.mark.parametrize(
    "probe",
    [
        "```\ngc slack react [--emoji NAME] [--session SID]\n```\n",
        "React first: `gc slack react --emoji eyes`.\n",
        "Run `gc slack react` on the message.\n",
        "React with gc slack react --emoji mag before you start.\n",
        "```\ngc slack react --conversation-id Cxxx --emoji eyes\n```\n",
        "React with `gc gchat react --emoji 👀`.\n",
        "React first with `gc slack\nreact --emoji eyes`.\n",
        "React first with gc slack\nreact --emoji eyes.\n",
        "Run `gc gchat react` first. When `gc gchat react` fails, say it in words.\n",
    ],
)
def test_the_react_check_catches_a_form_that_names_no_message(probe: str) -> None:
    uses = react_uses(probe)
    assert uses, probe
    assert not all(names_its_message(use) for use in uses), probe


@pytest.mark.parametrize(
    "fine",
    [
        "When `gc slack react` fails, the reaction was not placed.\n",
        "When `gc gchat\nreact` fails, the reaction was not placed.\n",
        "```\ngc slack react --conversation-id Cxxx \\\n  --message-id 1234.5678 --emoji eyes\n```\n",
        "Run `gc slack react --conversation-id=Cxxx --message-id=1234.5678 --emoji eyes`.\n",
        "React with `gc gchat react --message spaces/A/messages/B --emoji 👀`.\n",
    ],
)
def test_the_react_check_passes_a_form_that_names_its_message(fine: str) -> None:
    assert all(names_its_message(use) for use in react_uses(fine)), fine


LINES_AMONG_THE_RULES = (
    "an unindented line straight after rule 2",
    "a paragraph between rules 2 and 3",
    "a starred bullet at the end of the section",
    "a numbered bullet after a blank line at the end of the list",
)


def with_a_line_among_the_rules(text: str, place: str) -> str:
    lines = text.splitlines()
    second = next(i for i, line in enumerate(lines) if line.startswith(RULE_LEADS[1]))
    third = next(i for i, line in enumerate(lines) if line.startswith(RULE_LEADS[2]))
    end = next(i for i, line in enumerate(lines) if line.startswith(RULE_LEADS[-1]))
    while end + 1 < len(lines) and lines[end + 1].startswith("  "):
        end += 1
    section_end = next(
        (i for i in range(end + 1, len(lines)) if HEADING.match(lines[i])), len(lines)
    )
    if place == "an unindented line straight after rule 2":
        lines[third:third] = ["Except in a DM, where a line of text follows."]
    elif place == "a paragraph between rules 2 and 3":
        lines[third:third] = ["", "Except in a DM, where a line of text follows.", ""]
    elif place == "a starred bullet at the end of the section":
        lines[section_end:section_end] = ["* **A fifth rule.** Nobody agreed to this one.", ""]
    elif place == "a numbered bullet after a blank line at the end of the list":
        lines[end + 1 : end + 1] = ["", "1. **A fifth rule.** Nobody agreed to this one."]
    else:
        raise ValueError(place)
    return "\n".join(lines) + "\n"


@pytest.mark.parametrize("place", LINES_AMONG_THE_RULES)
@pytest.mark.parametrize("name", sorted(TEXTS))
def test_a_line_slipped_among_the_rules_fails(name: str, place: str) -> None:
    """Lines Markdown reads into the rules, or that split them, fail (gp-1v3u self-review)."""
    assert bullet_problems(name, read(name)) == []
    probe = with_a_line_among_the_rules(read(name), place)
    assert probe != read(name)
    assert rule_problems(name, probe), f"{place} in {name} passes"


def test_whatsapp_explains_message_ids_removal_and_the_window() -> None:
    """A hand reaction targets one message and still needs an open window."""
    flat = normalized(read("whatsapp"))
    assert '"Message id:"' in flat
    assert '--emoji ""' in flat
    assert 'A reaction needs the open 24-hour window' in flat


@pytest.mark.parametrize(
    ("name", "failure"),
    [
        ("gchat", "When `gc gchat react` fails,"),
        ("whatsapp", "When `gc whatsapp react` fails,"),
        ("slack", 'The command prints a receipt. When it shows `"delivered": false`,'),
    ],
)
def test_a_reaction_that_is_not_placed_is_said_in_words(name: str, failure: str) -> None:
    """The rules make a reaction the whole answer, so a failed one must not be silent.

    gc slack react exits 0 with "delivered": false when Slack refuses the
    reaction (a company DM the switchboard token cannot see, a message that
    is gone); gc gchat react exits non-zero with the HTTP error.
    """
    flat = normalized(read(name))
    assert f"{failure} the reaction was not placed, so say the same thing in words." in flat


def test_google_chat_skill_has_the_table_and_no_free_choice() -> None:
    text = read("gchat")
    flat = normalized(text)
    assert TABLE_HEADER in text
    assert "whatever emoji fits" not in flat
    assert "--emoji 👀" in text


def test_whatsapp_skill_explains_the_react_command() -> None:
    flat = normalized(read("whatsapp"))
    assert "You cannot place a reaction on WhatsApp yet." not in flat
    assert 'gc whatsapp react --to <conversation_id> --message <message_id> --emoji 👀' in flat
    assert "The adapter may place one from the first table when a message arrives." in flat
    assert "the user" not in flat.lower()


def test_the_older_short_reply_lines_stay() -> None:
    """Afik dropped the length rule (11/12); this bead removes none either.

    A founder's ruling may remove these lines later; change this test with it.
    """
    gchat = normalized(read("gchat"))
    assert "Keep replies short and plain; Chat is conversation, not a report." in gchat
    whatsapp = read("whatsapp")
    assert (
        'Answer at once with a reaction, and with words such as "on it" only when\n'
        'the reaction is refused. The owner sees the blue ticks and "typing…" as\n'
        "soon as the message reaches you, so silence after that reads as being\n"
        "ignored. Answer in the language they write in.\n"
    ) in whatsapp
    assert "## Write for a phone\n\n- Short: a few lines, one question at a time.\n" in whatsapp


def skill_section(name: str, heading: str) -> str:
    """One section of a text: from its heading, found once, to the next
    heading of the same level or above, outside code blocks."""
    lines = read(name).splitlines()
    starts = [i for i, line in enumerate(lines) if line == heading]
    assert len(starts) == 1, f"expected {heading!r} once in {name}, found {len(starts)}"
    level = len(heading) - len(heading.lstrip("#"))
    end, fence = len(lines), False
    for i in range(starts[0] + 1, len(lines)):
        line = lines[i]
        if line.startswith("```"):
            fence = not fence
        elif not fence and HEADING.match(line) and len(line) - len(line.lstrip("#")) <= level:
            end = i
            break
    return "\n".join(lines[starts[0] + 1 : end]) + "\n"


# The rule on the update template, in the words a founder picked (gp-a6ba).
# The old sentence, read alone, forbade the nudges the window-keeper asks for.
TEMPLATE_RULE = "A template is never a nudge, a reminder or a check-in."
OLD_TEMPLATE_RULE = "Never a nudge, never a reminder, never a check-in."

# The last two lines of the rule, byte for byte: the sentence stands on the
# line that ends the definition of an actual update, with nothing added.
TEMPLATE_RULE_LINES = (
    "\nactual update is a finished task, a report that is ready, or a failure they\n"
    "must know about. A template is never a nudge, a reminder or a check-in.\n"
)


def test_whatsapp_the_rule_on_the_update_template_is_the_templates() -> None:
    window = skill_section("whatsapp", "## The 24-hour window")
    skill = normalized(read("whatsapp"))
    problems = []
    if normalized(window).count(TEMPLATE_RULE) != 1:
        problems.append(f"the 24-hour window carries {TEMPLATE_RULE!r} {normalized(window).count(TEMPLATE_RULE)} times")
    if skill.count(TEMPLATE_RULE) != 1:
        problems.append(f"the skill carries {TEMPLATE_RULE!r} {skill.count(TEMPLATE_RULE)} times")
    if window.count(TEMPLATE_RULE_LINES) != 1:
        problems.append(f"the 24-hour window does not end the rule with {TEMPLATE_RULE_LINES!r} once")
    if OLD_TEMPLATE_RULE.lower() in skill.lower():
        problems.append(f"the skill still carries {OLD_TEMPLATE_RULE!r}")
    assert not problems, "; ".join(problems)


# The keeper's nudge instructions as they stood when the rule above changed.
# That change leaves them as they are (gp-a6ba).
KEEPER_NUDGE = """\
**The nudge**, as the window nears its close:

```
[window-keeper] <conversation_id>: window closes in <N> minutes, nobody from the business has written since <time>. One short line asking anyone in the group to reply.
```

When the window would close after the business's hours, the nudges come
before close of business instead and read `window closes at <time>, after
your hours; last chance before close of business in <N> minutes.` Send
one short line asking them to reply. Never repeat the update, and never add a
nudge of your own: the keeper raises at most four a window. A nudge refused
with `window_closed` stays unsent; it never becomes a template.

Once the window has closed the keeper raises no nudge. The daily update
still comes, and it says the window is closed.

At most one update and four nudges a window.
"""


def test_whatsapp_the_window_keeper_still_sends_its_nudges() -> None:
    """The rule on the template took nothing from the keeper.

    A later change to these lines is a change to the keeper: change this
    test with it.
    """
    keeper = skill_section("whatsapp", "## The window-keeper")
    assert keeper.count(KEEPER_NUDGE) == 1, "the window-keeper section's nudge instructions changed"
    assert "Whatever you send is for the owner: the update, the nudge, or nothing." in normalized(keeper)
