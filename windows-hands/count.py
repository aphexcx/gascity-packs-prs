"""gc windows-hands count: what Windows hands over as text of the window in front, in numbers only.
Names, values and titles are compared and counted in here and never handed on: what comes out is numbers and the fixed words of this file. A kind counts
as a word of the screen too, because a program can call its fields what it likes, so only the kinds listed here are said.
The lines it reads are those of Windows-MCP 0.9.1 (its tree/views.py)."""
import re
from collections import Counter, namedtuple

import careful

KINDS = frozenset(("button", "calendar", "check box", "combo box", "custom", "data grid", "data item", "dialog", "document", "edit", "group", "header", "header item",
                   "image", "link", "list", "list item", "menu", "menu bar", "menu item", "option", "pane", "progress bar", "radio button", "region", "scroll bar",
                   "separator", "slider", "spinner", "split button", "status bar", "tab", "tab item", "table", "text", "thumb", "title bar", "toggle switch",
                   "tool bar", "tool tip", "tree", "tree item", "window", "word"))
OTHER = "other"
SELECTION = 100  # so many letters of a selected text are shown
BRANCH = re.compile(r"(?:│   |    )+[├└]── (.*)", re.S)
PLACED = re.compile(r'(?:\[#\d+\] )?\((?:-?\d+,-?\d+|\?)\) ([^"]+) "(.*?)"  \[action: [a-z]+\](.*)', re.S)
BARE = re.compile(r'([^"]+) "(.*)"', re.S)  # what only holds others: no place, no marks
ACTION = re.compile(r'"  \[action: [a-z]+\]')
MARKS = re.compile(r'(  \[focused\])?(?:  \[password\])?(?:  \[value:"(.*?)"\])?(?:  \[range:[^\]]*\])?(?:  \[selected:(?:all|"(.*)")\])?(?:  \[selected\])?'
                   r"(?:  \[toggle:[a-z]+\])?(?:  \[state:[a-z ]+\])?(?:  \[shortcut:.*\])?(?:  \[v:[^\]]*\])?(?:  \[h:[^\]]*\])?", re.S)

Element = namedtuple("Element", "kind name value cursor sure")  # sure: the value ends there and nowhere else


class NotCounted(Exception):
    """There is a look, but no number of it would be true. The words are fixed ones."""


def element(line):
    m = BRANCH.fullmatch(line)
    placed = m and PLACED.fullmatch(m.group(1))
    bare = m and not placed and BARE.fullmatch(m.group(1))
    marks = placed and MARKS.fullmatch(placed.group(3))
    if not (marks or bare) or placed and any(MARKS.fullmatch(placed.group(3), again.end()) for again in ACTION.finditer(placed.group(3))):
        raise NotCounted("the program on the PC answers in a form that this command does not know.")  # or the name can end in two places
    value, sure = marks.group(2) if marks else None, True
    if value is not None:  # a person can type what looks like a mark. Then the value may go on, and it is no match for any word
        behind, chosen = placed.group(3)[marks.end(2) + 2:], marks.group(3)
        if chosen and chosen[:SELECTION] in value:  # a real selection is a part of the value
            behind = placed.group(3)[marks.end(2) + 2:marks.start(3)] + placed.group(3)[marks.end(3) + 2:]
        if '"]' in behind:
            value, sure = placed.group(3)[marks.start(2):placed.group(3).rindex('"]')], False
    kind = (placed or bare).group(1).lower()
    return Element(kind if kind in KINDS else OTHER, (placed or bare).group(2), value, bool(marks and marks.group(1)), sure)


def in_front(text):
    """(the elements of the window in front, whether the program stopped before it had seen all, how many of the listed windows lie above it)"""
    front = careful.front_window(text)
    head, _, rest = text.partition("\nUI Tree:\ndesktop\n")
    tree, _, notes = rest.partition("\n\n")
    others = re.findall(r"^(.*?) +(\d+) +([A-Za-z]+) +\d+ +\d+ +\d+ *$", head.partition("Opened Windows:")[2], re.M)
    behind = [title.strip() for title, _, _ in others]
    branches, own, ours = [], [], False
    for line in tree.split("\n"):  # and not splitlines(): a value can hold other line breaks, and they stay in it
        if line[:1] in ("├", "└"):  # a window of its own
            m = re.fullmatch(r'[├└]── window "(.*)"', line, re.S)
            branches.append(m.group(1).strip() if m else None)
            ours = branches[-1] == front.name
        elif ours:
            own.append(line)
    handle = re.search(r"Focused Window:\n[^\n]*\n[- ]+\n[^\n]* (\d+) *\n", head).group(1)
    if front.name not in branches or re.search(r"\bhandle %s\b" % handle, notes):  # the notes name the windows that did not answer
        raise NotCounted("the window in front did not answer the program on the PC. That is no empty window: try again.")
    if (branches + behind).count(front.name) > 1:
        raise NotCounted("two windows have the same title, and nobody can say which one the elements belong to. Close one of them.")
    cut = any(note.startswith("... [truncated: ") for note in notes.split("\n"))
    return [element(line) for line in own], cut, sum(int(depth) < front.depth and status != "Minimized" for _, depth, status in others)


def by_kind(elements):
    return ", ".join("%s %d" % (k, n) for k, n in sorted(Counter(e.kind for e in elements).items()))


def answer(elements, cut, words):
    """What the words say about the fields of the kind edit. "unclear" is all that none of the other three is surely true of: a false "none" would close a
    road that is open."""
    if not words:
        return "not-asked"
    shown = [e for e in elements if e.kind == "edit" and e.value]
    stands = [[e for e in shown if e.value == w and e.sure] for w in words]
    if all(stands) and any(not e.cursor for found in stands for e in found):
        return "every-field"
    # A text without a field of its own comes in other pieces than a person sees: a whole line, or cut at each hyphen. So letters and digits are compared.
    # A line break is written as a backslash and a letter.
    seen = {t for e in elements for s in (e.name, e.value or "") for t in [s] + re.findall(r"\w+", s) + re.findall(r"\w+", re.sub(r"\\[rn]", " ", s))}
    elsewhere = any(not found and seen.issuperset(re.findall(r"\w+", w) or [w]) for w, found in zip(words, stands))
    if cut or elsewhere or any(e.kind == OTHER and e.value for e in elements):
        return "unclear"  # a field was not looked at, the word is there in another way, or a kind has another name here
    if not shown:
        return "none"
    return "cursor-only" if any(stands) and not all(stands) and all(e.cursor for e in shown) else "unclear"


def line(text, words, form_empty):
    """text: a whole look. words: what a person typed into fields, a whole name or value each, letter by letter."""
    elements, cut, above = in_front(text)
    names = Counter(e.name for e in elements)

    def how_many(these):
        return "%d (%s)" % (len(these), by_kind(these)) if these else "0"

    parts = ["window in front: %d elements" % len(elements), "%d with a name" % sum(bool(e.name) for e in elements),
             "%d with a value" % sum(bool(e.value) for e in elements), "kinds: " + (by_kind(elements) or "-"),
             "%d names occur once" % sum(n == 1 for name, n in names.items() if name), "cursor: " + ("yes" if any(e.cursor for e in elements) else "no"),
             "look: " + ("cut-off" if cut else "whole"), "dialogs of its own are counted with it",
             "other windows listed above it: %d" % above]
    for i, w in enumerate(words, 1):
        parts.append("field %d: as a name %s, as a value %s" % (i, how_many([e for e in elements if e.name == w]), how_many([e for e in elements if e.value == w and e.sure])))
    if form_empty:
        parts.append("edit fields that show a value in the empty form: %d" % sum(e.kind == "edit" and bool(e.value) for e in elements))
    return "; ".join(parts + [answer(elements, cut, words)])
