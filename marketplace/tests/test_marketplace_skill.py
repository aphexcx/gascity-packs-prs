"""The marketplace skill against its tickets (gp-96ms, its round 3 gp-yk9e, and
its round 4 gp-oic0).

The skill is the only text that tells a mayor what it may send off the box to
the marketplace and what it may install on the owner's yes. Its ruled lines are
pinned here word for word, each in its own section: a change to one of them is
a ruling's change, not an edit. Every block of the skill and the README, every
address and every command-like span they hold is inventoried here, and the
skill's three reads are run against a local server with a curl settings file
that would add a header and retries if curl read it.

Round 4: a listing's words never reach a shell (what the offer may show is
read from the skill's own sentence and run through bash; every hostile value
ends not shown or in the skill's own words; the file forms the skill names are
checked in the channel packs themselves), and a city that does not read clean
after the import is never told "installed" (the skill's own configuration read
is run in throwaway cities with gc, which also shows that gc's removal of an
import does not put a city back). The gc tests skip where gc is not on PATH.

Round 5: no line of gc's output and no path reaches a reply; no word that
reads as an address is shown; a city with a legacy packs table is refused
before any gc command (a gc stand-in records zero calls); an install that
does not read clean is put back by the skill's own copy blocks (gc in a
throwaway city: a second service, and an import that breaks command
discovery, both end put back with the reply command working); each reply
goes into a new file of its own; the dollar rule needs the digits to end
the word.
"""
from __future__ import annotations

import http.server
import json
import os
from pathlib import Path
import re
import shlex
import shutil
import string
import subprocess
import textwrap
import threading
import tomllib

import pytest

PACK = Path(__file__).resolve().parents[1]
REPO = PACK.parent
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
# The configuration read, before the import and again after it (order B1).
CONFIG_READ = 'gc config show --validate 2>&1; echo "exit $?"'
# Round 5 (orders E and F): the legacy check, the copies and the put back.
LEGACY_CHECK = (r'''grep -nE "^[[:space:]]*(\[{1,2}[[:space:]]*)?[\"']?packs[\"']?'''
                r'''[[:space:]]*[].=]" city.toml; echo "exit $?"''')
KEEP_MAKE = 'mktemp -d "${GC_DIR:-$PWD}/marketplace-install.XXXXXX"'
KEEP_COPY = ("mkdir '<keep>/before' && for f in city.toml pack.toml packs.lock; do "
             "if [ -e \"$f\" ]; then cp -p \"$f\" '<keep>/before/'; fi; done; "
             "ls -A '<keep>/before'")
PUT_BACK = ("for f in city.toml pack.toml packs.lock; do if [ -e '<keep>/before/'\"$f\" ]; "
            "then cp -p '<keep>/before/'\"$f\" \"$f\"; elif [ -e \"$f\" ]; then "
            "mkdir -p '<keep>/made' && mv \"$f\" '<keep>/made/'; fi; done")
PUT_BACK_CHECK = ("for f in city.toml pack.toml packs.lock; do if [ -e '<keep>/before/'\"$f\" ]; "
                  "then cmp -s \"$f\" '<keep>/before/'\"$f\" && echo \"same: $f\" || "
                  "echo \"differs: $f\"; elif [ -e \"$f\" ]; then echo \"still there: $f\"; "
                  "else echo \"absent as before: $f\"; fi; done")
# Section 6's blocks, in order.
SECTION6 = [LEGACY_CHECK, IMPORTS, CONFIG_READ, KEEP_MAKE, KEEP_COPY, INSTALL, CONFIG_READ,
            PUT_BACK, PUT_BACK_CHECK, CONFIG_READ]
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
    *[("sh", block + "\n") for block in SECTION6],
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
               "pin.commit", "pin.ref", "pin.source", "pack.toml", "packs.lock",
               "marketplace-install.XXXXXX", "example.com", "www.example.com"}
README_NAMES = {"dynasty.computer", "github.com", "catalog.txt", "city.toml",
                "pin.commit", "pin.ref", "pin.source", "pack.toml", "packs.lock",
                "SKILL.md", "test_marketplace_skill.py"}
# Inline spans that hold a space, a slash or a colon: commands, addresses and
# the few phrases the skill quotes. Anything else of that shape is new.
SKILL_SPANS = {"gc import add", "invoice reminders", "appointment booking page",
               "<your search words>", SOURCE_SHAPE, "Added import",
               "status 200 exit 0", "exit 0", "$12 per month", "12 dollars per month",
               "exit 1", "same:", "absent as before:"}
README_SPANS = {f"GET {CATALOG}", SOURCE_SHAPE, IMPORTS, "gc config show --validate",
                "tests/test_marketplace_skill.py", "gc lint marketplace"}

# Order A1: the one sentence that says which characters of a publisher and a
# price may be shown. The tests below read the shown set from it.
A1_SENTENCE = (
    "Show its publisher only when every character in it is a letter `a`-`z` "
    "or `A`-`Z`, a digit `0`-`9`, a space, `.`, `,` or `-`, and its price only "
    "when it passes the same check after the dollar rule below.")
# Order D1: no word that reads as an address.
D1_SENTENCE = ("Nor show a publisher or price that holds a word that reads as an "
               "address: letters or digits, a dot, then a letter, like `example.com` "
               "or `www.example.com`.")
# Order A2: the dollar rule's worked example, as the skill gives it.
DOLLAR_EXAMPLE = "`$12 per month` is shown as `12 dollars per month`"
# Order A3: each channel pack whose reply command takes the reply from a file,
# the reply command's help that says so, and the flag. Slack Mini's
# post-message has none (its help and script are read below).
FILE_FORMS = {
    "Google Chat": ("gchat/commands/reply-current/help.md", "--body-file"),
    "Slack": ("slack-full/commands/reply-current/help.md", "--body-file"),
    "Slack Channel": ("slack-channel/commands/reply-current/help.md", "--body-file"),
    "Discord": ("discord/commands/reply-current/help.md", "--body-file"),
    "WhatsApp": ("whatsapp/commands/publish/help.md", "--text-file"),
    "WeCom": ("wecom/commands/publish/help.md", "--text-file"),
}
FILE_FORM_SENTENCE = (
    "Google Chat, Slack, Slack Channel and Discord take it with `--body-file`; "
    "WhatsApp and WeCom with `--text-file`.")
NO_FILE_FORM = ("slack-mini/commands/post-message.sh", "slack-mini/commands/post-message/help.md")
# Order A4: per field, the eight characters the ruling names.
HOSTILE = {
    "dollar": "$HOME",
    "dollar-paren": "$(touch PWNED)",
    "backtick": "`touch PWNED`",
    "single-quote": "' ; touch PWNED ; '",
    "double-quote": '" ; touch PWNED ; "',
    "backslash": "Works \\",
    "semicolon": "Works; touch PWNED",
    "newline": "Works\ntouch PWNED",
}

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
     "Of a listing's own text you show only its name, its publisher, its price "
     "and its skill names, each only as this section allows. Never paste its "
     "description, and show nothing of its keys, its pin or any other field."),
    ("5. Offer at most three", "Show its name only when it passed check 4."),
    ("5. Offer at most three", A1_SENTENCE),
    ("5. Offer at most three", D1_SENTENCE),
    ("5. Offer at most three",
     "Any other name, publisher or price is not shown: say so in plain words, "
     "for example that its publisher is not shown."),
    ("5. Offer at most three",
     "The dollar rule: when `pricing` is `paid` and its `price` starts with `$` "
     "and a number, digits with any commas or dots between them, that ends its "
     "word (a space, a comma or the end comes next), write the number followed "
     "by the word dollars in place of the `$` and the number: " + DOLLAR_EXAMPLE
     + ". A price whose number does not end its word, like `$12k`, is not shown."),
    ("5. Offer at most three",
     "A paid listing with no `price`, or a listing whose `pricing` is neither "
     "`free` nor `paid`, has its price not shown."),
    ("5. Offer at most three",
     "Never guess a price: a price you cannot show whole is not shown, and you "
     "say so."),
    ("5. Offer at most three", "Send the offer as the section Sending a reply says."),
    ("5. Offer at most three",
     "Ask whether to install only a listing that passed all four checks. For "
     "any other gc pack, say in one line when you offer it why this box "
     "cannot install it, and do not ask."),
    ("5. Offer at most three",
     "When nothing fits, say so in one line and go on with the owner's ask."),
    ("6. On the owner's yes",
     "Install only a listing that passed all four checks of section 4. Run "
     "each command below from the city's own directory, the folder that holds "
     "its `city.toml`."),
    ("6. On the owner's yes", "Read the city's `city.toml` as data, before any gc command:"),
    ("6. On the owner's yes",
     "Go on only when the one line it prints is exactly `exit 1`: the city has "
     "no legacy packs table. Anything else, a line it found or any other exit, "
     "means install nothing and run no gc command: tell the owner in one "
     "sentence that this city uses an older pack setup the marketplace cannot "
     "install into yet."),
    ("6. On the owner's yes",
     "It prints the folder's path. Write that path in place of `<keep>` in "
     "each command below, inside its single quotes."),
    ("6. On the owner's yes",
     "When either command fails, install nothing, and tell the owner in one "
     "line that the listing cannot be installed now."),
    ("6. On the owner's yes", "The copies stay in their folder."),
    ("6. On the owner's yes",
     "In every other case (gc refused the import, or the read after is not "
     "clean, or it did not run) put the city back as it was before you tell "
     "the owner anything. gc's own removal of an import does not put a city "
     "back, so never use it. Copy each saved file back, and move a file the "
     "import made into the folder, never delete it:"),
    ("6. On the owner's yes",
     "The city is put back only when each of the three lines says `same:` or "
     "`absent as before:` and the read once more prints exactly the lines of "
     "the read before. Then tell the owner that the listing was not installed "
     "and the city is as it was."),
    ("6. On the owner's yes",
     "When the city is not put back, tell the owner plainly that the install "
     "did not come out clean and the city could not be put back, and that "
     "nothing more is to be approved until a person has looked. Then stop: "
     "install nothing more in this conversation."),
    ("6. On the owner's yes",
     "Either way, say what went wrong in one plain sentence of your own: the "
     "listing's name and the kind of fault, such as a name used twice, a file "
     "that does not parse or a file that is missing, or that gc reported a "
     "fault you cannot put in one sentence. Never a path, a hash or a user "
     "name. Add that gc's full words are kept on this box."),
    ("6. On the owner's yes", "Never copy a line of gc's output into a reply."),
    ("6. On the owner's yes",
     "When gc fails here, install nothing, and tell the owner in one line "
     "that the listing cannot be installed now. When the first word of a "
     "line it prints is exactly the listing's `name`, the city already has "
     "an import by that name: install nothing, and tell the owner in one "
     "line that nothing was installed because the city already has it."),
    ("6. On the owner's yes",
     "Keep every line it prints: it is the read before. When its last line is "
     "not exactly `exit 0`, the city does not read clean now: install nothing, "
     "and tell the owner in one line that nothing was installed because the "
     "city's configuration does not read clean."),
    ("6. On the owner's yes",
     "The install came out clean only when gc said `Added import`, the read "
     "after ends with exactly `exit 0`, and the read after prints no line that "
     "the read before did not print. Only then tell the owner that it was "
     "installed, and at which commit: the listing's name and the full "
     "`pin.commit`."),
    ("6. On the owner's yes",
     "A line the read before printed too is the city's own: never blame it on "
     "the listing."),
    ("Sending a reply",
     "Every reply this skill makes, the offer and every answer after it, goes "
     "by the reply command's file form wherever the channel has one, never "
     "typed on a command line."),
    ("Sending a reply",
     "Write the reply into a file with your file tool, never with a shell "
     "command (no `echo`, `printf`, `cat` or here-document), and pass the file "
     "to the reply command."),
    ("Sending a reply",
     "Each reply goes into a new file of its own, in a folder of your own, "
     "named with the time and the conversation; never reuse a file, and never "
     "send a file you did not write in that same step."),
    ("Sending a reply", FILE_FORM_SENTENCE),
    ("Sending a reply",
     "Where the channel's reply command has no file form (Slack Mini's "
     "post-message today), the checks of section 5 are what keep a listing's "
     "words safe."),
    ("Sending a reply",
     "There, write no quote mark of either kind, no `$`, no backtick and no "
     "backslash anywhere in the reply, your own words included."),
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
    ("Never",
     "Never paste a listing's description, or any line of gc's output, into a "
     "reply."),
    ("Never",
     "Never type a reply that carries a listing's words or gc's on a command "
     "line where the channel has a file form."),
    ("Never",
     "Never tell the owner a listing was installed unless the install came out "
     "clean."),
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
    ("What it installs",
     "It says the pack is installed only when gc added the import and the "
     "city's configuration reads clean afterwards, with no warning or error "
     "that it did not print before."),
    ("What it installs",
     "Otherwise it puts the city back: it copies the saved files back, moves a "
     "file the import made into its folder (it deletes nothing), checks each "
     "file byte for byte and reads the configuration once more."),
    ("What it installs",
     "gc's own removal of an import does not put a city back, so it is never used."),
    ("What it installs",
     "Either way the mayor says what went wrong in one plain sentence of its own "
     "and never copies gc's output, a path or a user name into a reply; gc's "
     "full words stay on the box."),
    ("What it installs",
     "it first reads the city's `city.toml` as data and installs nothing into "
     "a city that still has a legacy packs table (`[packs]`), so no gc command "
     "runs there."),
    ("What it installs",
     "The mayor shows a listing's publisher and price only when every "
     "character in them is an ASCII letter, a digit, a space, a dot, a comma "
     "or a dash, with no word that reads as an address such as a domain (a "
     "price that starts with a dollar sign is said in dollars), "
     "and its name only when it passed the name check; anything else is not "
     "shown, and the owner is told so."),
    ("What it installs",
     "Every reply that carries a listing's words goes by the channel's file "
     "form where the reply command has one, never typed on a command line, "
     "each reply in a new file of its own."),
    ("Add it to a city",
     "From the city's own directory, the folder that holds its `city.toml`:"),
]
# Lines of earlier rounds that the round 3 ruling retired: the box-side
# manifest read, the code wait, and the other kinds named at the offer.
RETIRED = ["raw.githubusercontent", "the word `imports`", "brings no other pack",
           "waits for Dynasty's word", "never installs a listing that carries code",
           "does not install that kind yet",
           # Round 4: the plain-text rule that only took out markup (A1), and
           # the report of an install on gc's word alone (B1).
           "Everything you write from a listing is plain text", "all as plain text",
           "tell the owner what was installed and at which commit",
           # Round 5: gc's words in a reply (C1) and the undo-nothing branch (F4).
           "so undo nothing", "quote the lines of the read after", "Quote gc's words only",
           "and quote none of gc's words", "partly made", "quotes gc's new lines",
           "undoes nothing"]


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
    # Round 4 (B1): the configuration is read before the import and after it;
    # round 5 (E, F): the legacy check comes before any gc command, and the
    # put back ends with one more read.
    assert gc_commands == [IMPORTS, CONFIG_READ, INSTALL, CONFIG_READ, CONFIG_READ]
    yes = sections(text)["6. On the owner's yes"]
    assert [fold(b) for b in code_blocks(yes, "sh")] == SECTION6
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


# ---- Round 4, order A: a listing's words never reach a shell ---------------


def shown_set() -> set[str]:
    """The characters a publisher or a price may hold to be shown: the A1
    sentence, which must stand in section 5 as written, read token by token."""
    offer = fold(sections(read(SKILL))["5. Offer at most three"])
    assert fold(A1_SENTENCE) in offer, "the A1 sentence is not in section 5"
    sentence = fold(A1_SENTENCE)
    chars: set[str] = set()
    for lo, hi in re.findall(r"`(.)`-`(.)`", sentence):
        chars |= {chr(c) for c in range(ord(lo), ord(hi) + 1)}
    chars |= set(re.findall(r"`(.)`", re.sub(r"`.`-`.`", "", sentence)))
    if "a space" in sentence:
        chars.add(" ")
    return chars


DOLLAR = re.compile(r"\$([0-9](?:[0-9.,]*[0-9])?)(?=[ ,]|$)")
ADDRESS = re.compile(r"[A-Za-z0-9]\.[A-Za-z]")


def shown(field: str, text: str, allowed: set[str]) -> str | None:
    """What section 5 lets the offer show of one field, or None (not shown):
    the name only when it passed check 4; the publisher and the price only
    when every character is in the A1 set, the price after the dollar rule."""
    if field == "name":
        return text if re.fullmatch(r"[a-z0-9-]+", text) else None
    if field == "price" and (m := DOLLAR.match(text)):
        text = f"{m[1]} dollars{text[m.end():]}"
    if ADDRESS.search(text):
        return None
    return text if text and set(text) <= allowed else None


def _bash_prints(tmp_path: Path, line: str) -> str:
    script = tmp_path / "line.sh"
    script.write_text(line + "\n", encoding="utf-8")
    done = subprocess.run(["bash", "--noprofile", "--norc", str(script)], cwd=tmp_path,
                          env={"PATH": "/usr/bin:/bin", "HOME": str(tmp_path)},
                          capture_output=True, text=True, timeout=30)
    return done.stdout


def _survives_shell_lines(tmp_path: Path, text: str) -> bool:
    """The text comes out of a double-quoted and a single-quoted bash
    argument exactly as it went in."""
    return all(_bash_prints(tmp_path, f"printf '%s' {q}{text}{q}") == text for q in ('"', "'"))


def test_the_shown_set_is_letters_digits_space_dot_comma_dash_and_survives_a_shell_line(
        tmp_path: Path) -> None:
    allowed = shown_set()
    assert allowed == set(string.ascii_letters + string.digits + " .,-")
    assert _survives_shell_lines(tmp_path, "".join(sorted(allowed)))
    for kind, value in HOSTILE.items():
        assert not set(value) <= allowed, kind


@pytest.mark.parametrize("kind", list(HOSTILE))
@pytest.mark.parametrize("field,forms", [
    ("name", ("example-pack{}", "{}example-pack")),
    ("publisher", ("Example Works {}", "{} Example Works")),
    ("price", ("$12 per month {}", "{} $12 per month")),
])
def test_each_hostile_value_ends_not_shown(field: str, forms: tuple, kind: str) -> None:
    allowed = shown_set()
    for form in forms:
        value = form.format(HOSTILE[kind])
        assert shown(field, value, allowed) is None, (field, value)


PRICES = [
    ("$12 per month", "12 dollars per month"),
    ("$1,200 a year", "1,200 dollars a year"),
    ("$9.99 monthly", "9.99 dollars monthly"),
    ("$12, billed yearly", "12 dollars, billed yearly"),
    ("$12k per year", None),
    ("$12 per month at example.com", None),
    ("12 EUR per month", "12 EUR per month"),
    ("$12/month", None),
    ("$12 per month, $100 per year", None),
    ("12 € per month", None),
    ("US$12", None),
    ("$$12", None),
    ("$", None),
    ("", None),
]


def test_the_dollar_rule_shows_a_price_whole_or_not_at_all(tmp_path: Path) -> None:
    allowed = shown_set()
    offer = fold(sections(read(SKILL))["5. Offer at most three"])
    assert fold(DOLLAR_EXAMPLE) in offer
    given, said = re.findall(r"`([^`]+)`", DOLLAR_EXAMPLE)
    assert shown("price", given, allowed) == said
    for price, expected in PRICES:
        assert shown("price", price, allowed) == expected, price
        if expected is not None:
            assert _survives_shell_lines(tmp_path, expected), expected


def test_the_file_forms_the_skill_names_are_the_channels_own() -> None:
    reply = fold(sections(read(SKILL))["Sending a reply"])
    assert fold(FILE_FORM_SENTENCE) in reply
    for channel, (path, flag) in FILE_FORMS.items():
        assert channel in FILE_FORM_SENTENCE and flag in FILE_FORM_SENTENCE, channel
        assert flag in (REPO / path).read_text(encoding="utf-8"), (channel, path)
    # The reply command without a file form is named, and still has none.
    assert "Slack Mini's post-message" in reply
    for path in NO_FILE_FORM:
        assert "-file" not in (REPO / path).read_text(encoding="utf-8"), path


# ---- Round 4, order B: never "installed" for a city that does not read clean


def came_out_clean(said: str, before: list[str], after: list[str]) -> bool:
    """Section 6's rule: gc said `Added import`, the read after ends with
    exactly `exit 0`, and it prints no line that the read before did not."""
    return "Added import" in said and after[-1:] == ["exit 0"] and not set(after) - set(before)


needs_gc = pytest.mark.skipif(
    shutil.which("gc") is None or shutil.which("git") is None,
    reason="gc or git is not on PATH (CI runs the Python suites before it installs gc)")

RUNTIME_PACK = ('[pack]\nname = "{name}"\nversion = "0.0.1"\nschema = 2\n\n'
                '[runtimes.rt-one]\ncommand = "./rt.sh"\n')
SERVICE_PACK = ('[pack]\nname = "{name}"\nversion = "0.0.1"\nschema = 2\n\n'
                '[[service]]\nname = "svc-one"\nkind = "proxy_process"\n\n'
                '[service.publication]\nvisibility = "private"\n\n'
                '[service.process]\ncommand = ["./run.sh"]\nhealth_path = "/healthz"\n')


@pytest.fixture
def gc_world(tmp_path: Path) -> dict:
    """A city written by hand as an owner would, and a local git source of two
    packs, svc and svc2, that declare the same service name. Its own HOME and
    no GC_ variable, so gc touches no real city and no shared pack cache."""
    home = tmp_path / "home"
    home.mkdir()
    env = {k: v for k, v in os.environ.items() if not k.startswith(("GC_", "BEADS_"))}
    env.update(HOME=str(home), GIT_ALLOW_PROTOCOL="file", GIT_TERMINAL_PROMPT="0",
               GIT_CONFIG_NOSYSTEM="1")
    src = tmp_path / "src"
    for name in ("svc", "svc2"):
        (src / name).mkdir(parents=True)
        (src / name / "pack.toml").write_text(SERVICE_PACK.format(name=name))
        (src / name / "run.sh").write_text("#!/bin/sh\necho svc\n")
    for name in ("rt1", "rt2"):  # one runtime name in two packs
        (src / name).mkdir(parents=True)
        (src / name / "pack.toml").write_text(RUNTIME_PACK.format(name=name))
        (src / name / "rt.sh").write_text("#!/bin/sh\nexit 0\n")
    (src / "plain").mkdir()
    (src / "plain" / "pack.toml").write_text('[pack]\nname = "plain"\nversion = "0.0.1"\nschema = 2\n')
    reply = src / "chan" / "commands" / "reply"  # a stand-in for a channel's reply command
    reply.mkdir(parents=True)
    (src / "chan" / "pack.toml").write_text('[pack]\nname = "chan"\nversion = "0.0.1"\nschema = 2\n')
    (reply / "command.toml").write_text('description = "Stand-in reply"\nrun = "run.sh"\n')
    (reply / "run.sh").write_text('#!/bin/sh\necho "sent: $*"\n')
    for script in src.rglob("*.sh"):
        script.chmod(0o755)
    git = ["git", "-C", str(src)]
    subprocess.run(git + ["init", "-q"], env=env, check=True)
    subprocess.run(git + ["add", "."], env=env, check=True)
    subprocess.run(git + ["-c", "user.name=Probe", "-c", "user.email=probe@example.invalid",
                          "commit", "-qm", "two packs, one service"], env=env, check=True)
    sha = subprocess.run(git + ["rev-parse", "HEAD"], env=env, check=True,
                         capture_output=True, text=True).stdout.strip()
    city = tmp_path / "city"
    city.mkdir()
    (city / "city.toml").write_text('[workspace]\nname = "probe"\nprovider = "claude"\n\n'
                                    '[providers]\n[providers.claude]\nbase = "builtin:claude"\n')
    (city / "pack.toml").write_text('[pack]\nname = "probe"\nschema = 2\n')
    mayor = tmp_path / "mayor"  # the mayor's own working folder
    mayor.mkdir()
    return {"env": env, "city": city, "src": src, "sha": sha, "mayor": mayor}


def _yes_block(command: str) -> str:
    blocks = [fold(b) for b in code_blocks(sections(read(SKILL))["6. On the owner's yes"], "sh")]
    assert command in blocks, f"{command!r} is not a block of section 6"
    return command


def _read_config(world: dict) -> list[str]:
    """The skill's own configuration read, run from the city's directory."""
    done = subprocess.run(["bash", "--noprofile", "--norc", "-c", _yes_block(CONFIG_READ)],
                          cwd=world["city"], env=world["env"], capture_output=True, text=True,
                          timeout=120)
    return done.stdout.splitlines()


def _install(world: dict, name: str) -> str:
    """The skill's own import verb, with a local source in place of GitHub."""
    fill = {"<pin.source>": f"file://{world['src']}//{name}", "<name>": name,
            "sha:<pin.commit>": f"sha:{world['sha']}"}
    argv = [fill.get(a, a) for a in argv_of(_yes_block(INSTALL))]
    assert argv[:3] == ["gc", "import", "add"] and len(argv) == 8, argv
    done = subprocess.run(argv, cwd=world["city"], env=world["env"], capture_output=True,
                          text=True, timeout=120)
    return done.stdout + done.stderr


@needs_gc
def test_two_packs_with_one_service_never_come_out_clean(gc_world: dict) -> None:
    before = _read_config(gc_world)
    assert before[-1:] == ["exit 0"], before
    said = _install(gc_world, "svc")
    after = _read_config(gc_world)
    # Control: one pack alone comes out clean, so the rule can say installed.
    assert came_out_clean(said, before, after), (said, after)
    # The round 3 gate's sequence: a second reviewed pack with the same service.
    said = _install(gc_world, "svc2")
    after_second = _read_config(gc_world)
    assert "Added import" in said, said
    assert not came_out_clean(said, after, after_second), after_second
    assert any("duplicate name" in line for line in set(after_second) - set(after)), after_second


@needs_gc
def test_gc_removal_does_not_put_a_city_back_so_the_skill_puts_back_by_copies(
        gc_world: dict) -> None:
    yes = fold(sections(read(SKILL))["6. On the owner's yes"])
    assert "does not put a city back, so never use it" in yes
    assert "gc import remove" not in read(SKILL)
    city = gc_world["city"]

    def files() -> dict[str, bytes]:
        return {str(p.relative_to(city)): p.read_bytes() for p in city.rglob("*") if p.is_file()}

    before = files()
    assert "Added import" in _install(gc_world, "svc")
    removed = subprocess.run(["gc", "import", "remove", "svc"], cwd=city, env=gc_world["env"],
                             capture_output=True, text=True, timeout=120)
    assert removed.returncode == 0, removed.stdout + removed.stderr
    after = files()
    changed = sorted(k for k in before.keys() | after.keys() if before.get(k) != after.get(k))
    # Had gc's removal put every file back byte for byte, it could undo an
    # install; it does not, so the skill puts back by its own copies (F4).
    assert changed, "gc import remove put every city file back byte for byte"


# ---- Round 5 ----------------------------------------------------------------


ADDRESS_ROWS = [
    ("publisher", "example.com", None),
    ("publisher", "www.example.com", None),
    ("publisher", "Example Works example.com", None),
    ("publisher", "Example Works www.example.com", None),
    ("price", "$12 per month example.com", None),
    ("price", "$12 per month www.example.com", None),
    ("publisher", "Example Works Inc.", "Example Works Inc."),
    ("publisher", "Example Works 2.0", "Example Works 2.0"),
]


def test_a_word_that_reads_as_an_address_is_not_shown() -> None:
    # Order D: the sentence stands beside A1, and a bare domain, with and
    # without www, in the publisher and in the price ends not shown.
    offer = fold(sections(read(SKILL))["5. Offer at most three"])
    assert fold(D1_SENTENCE) in offer
    assert offer.index(fold(A1_SENTENCE)) < offer.index(fold(D1_SENTENCE))
    allowed = shown_set()
    for field, value, expected in ADDRESS_ROWS:
        assert shown(field, value, allowed) == expected, (field, value)


def test_each_reply_goes_into_a_new_file_of_its_own() -> None:
    # Order G.
    reply = fold(sections(read(SKILL))["Sending a reply"])
    assert ("Each reply goes into a new file of its own, in a folder of your own, named "
            "with the time and the conversation; never reuse a file, and never send a file "
            "you did not write in that same step.") in reply


def test_no_reply_carries_gc_output() -> None:
    # Order C1: nothing tells the mayor to quote gc, and the one-sentence
    # fault rule names no path, hash or user name.
    text = fold(outside_blocks(read(SKILL)))
    assert not re.search(r"\bquote\b[^.]*\bgc\b", text, re.IGNORECASE), "a quote of gc remains"
    yes = fold(sections(read(SKILL))["6. On the owner's yes"])
    assert "Never a path, a hash or a user name." in yes
    assert "Never copy a line of gc's output into a reply." in yes


LEGACY_TABLES = {
    "header": '[packs]\nlocal = "x"\n',
    "named header": '[packs.local]\nsource = "x"\n',
    "spaced header": '[ packs . local ]\nsource = "x"\n',
    "quoted header": '["packs".local]\nsource = "x"\n',
    "array header": '[[packs]]\nsource = "x"\n',
    "dotted key": 'packs.local.source = "x"\n',
    "inline table": 'packs = { local = "x" }\n',
}
NOT_LEGACY = {
    "imports": '[imports.local]\nsource = "x"\n',
    "a longer key": '[daemon]\npacks_dir = "x"\n',
    "a comment": '# [packs] went away\n',
}


def _gc_stand_in(tmp_path: Path) -> tuple[dict, Path]:
    """A gc on PATH that records each call and does nothing else."""
    bin_dir = tmp_path / "bin"
    bin_dir.mkdir()
    log = tmp_path / "gc-calls.log"
    (bin_dir / "gc").write_text(f'#!/bin/sh\nprintf "%s\\n" "$*" >> "{log}"\n')
    (bin_dir / "gc").chmod(0o755)
    return {"PATH": f"{bin_dir}:/usr/bin:/bin", "HOME": str(tmp_path)}, log


def _first_steps(city: Path, env: dict) -> str:
    """Section 6's steps 1 and 2 by the skill's own blocks: the legacy check,
    then, only when its one line is `exit 1`, the first gc command."""
    blocks = [fold(b) for b in code_blocks(sections(read(SKILL))["6. On the owner's yes"], "sh")]
    assert blocks[:2] == [LEGACY_CHECK, IMPORTS]
    check = subprocess.run(["bash", "--noprofile", "--norc", "-c", blocks[0]], cwd=city, env=env,
                           capture_output=True, text=True, timeout=30)
    if check.stdout.splitlines() != ["exit 1"]:
        return "refused"
    subprocess.run(["bash", "--noprofile", "--norc", "-c", blocks[1]], cwd=city, env=env,
                   capture_output=True, text=True, timeout=30)
    return "went on"


@pytest.mark.parametrize("kind", list(LEGACY_TABLES) + ["no city.toml"])
def test_a_city_with_a_legacy_packs_table_is_refused_before_any_gc_call(
        kind: str, tmp_path: Path) -> None:
    # Order E: refused, and the gc stand-in records zero calls.
    env, log = _gc_stand_in(tmp_path)
    city = tmp_path / "city"
    city.mkdir()
    if kind != "no city.toml":
        (city / "city.toml").write_text('[workspace]\nname = "probe"\n\n' + LEGACY_TABLES[kind])
    assert _first_steps(city, env) == "refused"
    assert not log.exists()


@pytest.mark.parametrize("kind", list(NOT_LEGACY))
def test_a_city_without_one_goes_on_to_gc(kind: str, tmp_path: Path) -> None:
    # The control: the same stand-in records the first gc command.
    env, log = _gc_stand_in(tmp_path)
    city = tmp_path / "city"
    city.mkdir()
    (city / "city.toml").write_text('[workspace]\nname = "probe"\n\n' + NOT_LEGACY[kind])
    assert _first_steps(city, env) == "went on"
    assert log.read_text().splitlines() == ["import list"]


def _sh(world: dict, command: str, keep: str = "", env: dict | None = None) -> list[str]:
    done = subprocess.run(["bash", "--noprofile", "--norc", "-c", command.replace("<keep>", keep)],
                          cwd=world["city"], env=env or world["env"], capture_output=True,
                          text=True, timeout=120)
    return (done.stdout + done.stderr).splitlines()


def _reply(world: dict) -> list[str]:
    """The stand-in channel's reply command, found through the city's config."""
    return _sh(world, "gc chan reply hello")


def _yes(world: dict, name: str, between=None) -> dict:
    """Section 6 from the read before to the reply, by the skill's own blocks
    and its ruled decisions. `between` runs right after the import."""
    blocks = [fold(b) for b in code_blocks(sections(read(SKILL))["6. On the owner's yes"], "sh")]
    assert blocks == SECTION6
    before = _read_config(world)
    assert before[-1:] == ["exit 0"], before
    keep = _sh(world, KEEP_MAKE, env={**world["env"], "GC_DIR": str(world["mayor"])})[-1]
    assert Path(keep).parent == world["mayor"], keep
    copied = _sh(world, KEEP_COPY, keep)
    said = _install(world, name)
    seen = between() if between else None
    after = _read_config(world) if "Added import" in said else []
    if came_out_clean(said, before, after):
        return {"result": "installed", "keep": Path(keep), "copied": copied, "seen": seen}
    _sh(world, PUT_BACK, keep)
    check = _sh(world, PUT_BACK_CHECK, keep)
    once_more = _read_config(world)
    put_back = (len(check) == 3 and all(line.startswith(("same: ", "absent as before: "))
                                        for line in check) and once_more == before)
    return {"result": "put back" if put_back else "not put back", "keep": Path(keep),
            "check": check, "before": before, "once_more": once_more, "seen": seen}


@needs_gc
def test_a_second_service_is_put_back_and_the_reply_goes_out(gc_world: dict) -> None:
    # Order F5 (i): the city's own earlier pack holds the service.
    assert "Added import" in _install(gc_world, "chan")
    assert "Added import" in _install(gc_world, "svc")
    got = _yes(gc_world, "svc2")
    assert got["result"] == "put back", got
    assert got["check"] == ["same: city.toml", "same: pack.toml", "same: packs.lock"]
    assert _reply(gc_world) == ["sent: hello"]


@needs_gc
def test_an_import_that_breaks_command_discovery_is_put_back_and_the_reply_goes_out(
        gc_world: dict) -> None:
    # Order F5 (ii): the round 4 gate's finding 3, two packs with one runtime.
    assert "Added import" in _install(gc_world, "chan")
    assert "Added import" in _install(gc_world, "rt1")
    assert _reply(gc_world) == ["sent: hello"]
    got = _yes(gc_world, "rt2", between=lambda: _reply(gc_world))
    assert "sent: hello" not in got["seen"], got["seen"]  # the import hid the command
    assert got["result"] == "put back", got
    assert _reply(gc_world) == ["sent: hello"]


@needs_gc
def test_a_clean_install_keeps_the_copies_and_changes_nothing_more(gc_world: dict) -> None:
    # Order F5 (iii).
    assert "Added import" in _install(gc_world, "chan")
    city = gc_world["city"]
    files = {name: (city / name).read_bytes() for name in ("city.toml", "pack.toml", "packs.lock")}
    got = _yes(gc_world, "plain")
    assert got["result"] == "installed", got
    kept = got["keep"] / "before"
    assert {p.name: p.read_bytes() for p in kept.iterdir()} == files
    assert not (got["keep"] / "made").exists()
    assert any(line.startswith("plain\t") for line in _sh(gc_world, IMPORTS))
    assert _reply(gc_world) == ["sent: hello"]
