"""gc windows-hands count: numbers of the window in front, and never a word of it. The forms are drawn by fake_pc.py, which test_the_stand_in_* hold against
what the real program answered."""
import json
import re
import unittest
from unittest import mock

import test_tool
from test_tool import HERE, later

import careful
import road
import tool
from fake_pc import has

FORM = [has("pane", "Details", inside=[has("button", "Save")]),
        has("edit", "Last name", "Zebra", "focused"),
        has("edit", "First name", "Quince"),
        has("edit", "Phone"),
        has("edit", "PIN", "", "password"),
        has("combo box", "State", "MA", "state:collapsed"),
        has("button", "Save")]


def recorded(name):
    return json.loads((HERE / "recorded" / (name + ".json")).read_text(encoding="utf-8"))["text"]


class Case(test_tool.Case):
    def count(self, *words, form=None):
        if form is not None:
            self.pc.form = form
        return self.run_tool("count", *words)

    def answer(self, *words, form=None):
        code, said = self.count(*["--field=" + w for w in words], form=form)
        self.assertEqual(code, 0, said)
        return said.strip().split("; ")[-1]


class TheStandIn(unittest.TestCase):
    """It has to write a form as the real program did, or every test below proves nothing."""

    def lines(self, text):
        text = careful.plain(text)
        own = text.partition("\nUI Tree:\ndesktop\n")[2].partition("\n├── window")[0]
        return [re.sub(r"(\[#\d+\] )?\(\d+,\d+\)", "[#N] (X,Y)", line) for line in own.split("\n")]

    def stands_as(self, name, title, form):
        pc = test_tool.FakePC()
        self.addCleanup(pc.close)
        pc.front, pc.form = title, form
        self.assertEqual(self.lines(recorded(name)), self.lines(pc.look(False)["content"][0]["text"]))

    def test_the_stand_in_writes_a_page_as_the_real_program_did(self):
        self.stands_as("look_page_with_fields", "field test", [
            has("region", "field test", inside=[has("button", n) for n in ("Minimize", "Maximize", "Close")]),
            has("document", "field test", "file:///D:/example/field.html", "focused", words=()),
            has("edit", "Name", "visible-word", words=()), has("edit", "Password", "", "password"), has("text", "Name"), has("text", "Password")])

    def test_the_stand_in_writes_a_text_field_as_the_real_program_did(self):
        text = ("<!doctype html><title>field test</title><p>our own test page</p><label>Name <input value=visible-word></label> "
                "<label>Password <input type=password value=made-up-word></label>")
        seen = text.split()[2:][::-1]  # it writes the last word first, and the two first ones were out of sight
        self.stands_as("look_notepad_no_picture", "field - Notepad", [
            *[has("button", n) for n in ("Column left", "Page left", "Column right")], has("scroll bar", "Horizontal"),
            has("document", "Text Editor", text, "focused", words=seen), has("menu bar", "System", inside=[has("menu item", "System")]),
            *[has("button", n) for n in ("Minimize", "Maximize", "Close")],
            has("menu bar", "Application", inside=[has("menu item", n) for n in ("File", "Edit", "Format", "View", "Help")])])

    def test_the_stand_in_moves_up_what_a_nameless_thing_holds_and_leaves_out_what_holds_nothing(self):
        """By the source, tree/service.py and tree/views.py. The order is that of the tree items and the tree in look_save_window."""
        pc = test_tool.FakePC()
        self.addCleanup(pc.close)
        pc.form = [has("pane", "", inside=[has("edit", "Phone")]), has("pane", "Empty"), has("tree", "Rows", "", "v:0.0%", inside=[has("tree item", "One")])]
        self.assertEqual(self.lines(pc.look(False)["content"][0]["text"])[1:], ['│   ├── [#N] (X,Y) edit "Phone"  [action: fill]', '│   ├── [#N] (X,Y) tree item "One"  [action: click]',
                                                                          '│   └── [#N] (X,Y) tree "Rows"  [action: click]  [v:0.0%]'])

    def test_the_stand_in_answers_without_a_picture_in_the_real_form(self):
        pc = test_tool.FakePC()
        self.addCleanup(pc.close)
        said = pc.look(False)["content"]
        self.assertEqual([c["type"] for c in said], ["text"])
        for text in (said[0]["text"], recorded("look_notepad_no_picture")):
            self.assertTrue(json.loads(text)[0].startswith("\n    Cursor Position"))
            self.assertNotIn("Scale", text)


class WhatRealAnswersCountTo(Case):
    """The numbers were counted in the recordings by hand and with grep."""

    def real(self, name, title, *words):
        self.assertEqual(self.set_up(window=title)[0], 0)
        self.assertEqual(self.go_on()[0], 0)
        self.pc.recorded = recorded(name)
        code, said = self.count(*words)
        self.assertEqual(code, 0, said)
        return said

    def test_a_page_with_two_fields(self):
        self.assertEqual(self.real("look_page_with_fields", "field test", "--field", "visible-word"),
                         "window in front: 9 elements; 9 with a name; 2 with a value; kinds: button 3, document 1, edit 2, region 1, text 2; 3 names occur once; "
                         "cursor: yes; look: whole; dialogs of its own are counted with it; other windows listed above it: 0; field 1: as a name 0, as a value 1 (edit 1); every-field\n")

    def test_notepad(self):
        self.assertEqual(self.real("look_notepad_no_picture", "field", "--field", "own"),
                         "window in front: 26 elements; 26 with a name; 1 with a value; kinds: button 6, document 1, menu bar 2, menu item 6, scroll bar 1, word 10; "
                         "22 names occur once; cursor: yes; look: whole; dialogs of its own are counted with it; other windows listed above it: 0; field 1: as a name 1 (word 1), as a value 0; unclear\n")

    def test_a_window_to_save_a_file(self):
        """Names and values with quotes in them, a name that three kinds share, lines without a number."""
        self.assertEqual(self.real("look_save_window", "*Untitled", "--field", "*.txt", "--form-empty"),
                         "window in front: 72 elements; 72 with a name; 8 with a value; kinds: button 29, combo box 3, document 1, edit 6, list item 1, menu bar 3, "
                         "menu item 7, pane 2, scroll bar 3, split button 6, tool bar 4, tree 1, tree item 5, word 1; 45 names occur once; cursor: yes; look: whole; dialogs of its own are counted with it; other windows listed above it: 1; "
                         "field 1: as a name 1 (word 1), as a value 2 (combo box 1, edit 1); edit fields that show a value in the empty form: 4; unclear\n")


class WhatItSays(Case):
    def setUp(self):
        super().setUp()
        self.ready()

    def test_one_line_of_numbers(self):
        self.assertEqual(self.count(form=FORM), (0, (
            "window in front: 10 elements; 10 with a name; 3 with a value; kinds: button 2, combo box 1, edit 4, pane 1, word 2; 8 names occur once; "
            "cursor: yes; look: whole; dialogs of its own are counted with it; other windows listed above it: 0; not-asked\n")))

    def test_no_picture_is_asked_for_and_none_is_written(self):
        self.count(form=FORM)
        self.assertEqual([a for t, a in self.pc.calls if t == "Snapshot"], [{"use_vision": False}])
        self.assertEqual(self.pc.acts(), [])  # nothing is clicked, typed or pressed either
        self.assertFalse((self.folder / "pictures").exists())

    def test_where_a_typed_word_stands(self):
        code, said = self.count("--field", "Zebra", "--field", "Quinc", "--field=MA", "--field", "Save", form=FORM)
        self.assertIn("field 1: as a name 1 (word 1), as a value 1 (edit 1); field 2: as a name 0, as a value 0; "
                      "field 3: as a name 0, as a value 1 (combo box 1); field 4: as a name 2 (button 2), as a value 0; ", said)
        for word in ("Zebra", "Quinc", "MA", "Save"):
            self.assertNotIn(word, said)

    def test_a_form_that_a_person_calls_empty(self):
        shown = "edit fields that show a value in the empty form: "
        self.assertNotIn(shown, self.count(form=FORM)[1])
        self.assertIn(shown + "2; not-asked", self.count("--form-empty", form=FORM)[1])
        self.assertIn(shown + "0; not-asked", self.count("--form-empty", form=[has("edit", "Phone"), has("combo box", "State", "MA")])[1])

    def test_whether_an_element_carries_the_mark_of_the_cursor(self):
        self.assertIn("cursor: yes; ", self.count(form=[has("edit", "Phone", "", "focused")])[1])
        self.assertIn("cursor: no; ", self.count(form=[has("edit", "Phone", "[focused]")])[1])

    def test_a_value_with_the_programs_own_marks_in_it(self):
        """A person can type anything. What stands in a value is not taken for a mark, and a mark not for a part of the value."""
        for value in ('5"  [focused]', 'a "b" c', '"]', "[value:]", "two\nlines", "vertical\x0btab", "\u2028"):
            form = [has("edit", "Note", "x" + value, "selected:all", "shortcut:Alt+N", words=())]
            said = self.count("--field", "x" + value.replace("\n", "\\n"), form=form)[1] if value.isprintable() or "\n" in value else self.count(form=form)[1]
            self.assertIn("1 elements; 1 with a name; 1 with a value; kinds: edit 1; 1 names occur once; cursor: no;", said, repr(value))
            if value.isprintable() or "\n" in value:
                self.assertIn("as a value 1 (edit 1)", said, repr(value))

    def test_a_field_without_a_name_is_not_in_the_answer_and_its_words_are(self):
        said = self.count("--field", "Nettle", form=[has("edit", "", "Nettle"), has("button", "Save")])[1]
        self.assertIn("kinds: button 1, word 1; ", said)
        self.assertIn("field 1: as a name 1 (word 1), as a value 0; unclear\n", said)

    def test_a_kind_of_the_programs_own_is_not_said(self):
        """A program can call its fields what it likes, and Windows in another language has other words for them."""
        said = self.count(form=[has("patient card", "x", "y"), has("Bearbeiten", "z")])[1]
        self.assertIn("2 elements; 2 with a name; 1 with a value; kinds: other 2;", said)

    def test_an_empty_window_is_counted(self):
        self.assertEqual(self.count("--field", "Zebra", form=[])[1],
                         "window in front: 0 elements; 0 with a name; 0 with a value; kinds: -; 0 names occur once; cursor: no; look: whole; dialogs of its own are counted with it; other windows listed above it: 0; "
                         "field 1: as a name 0, as a value 0; none\n")

    def test_a_dialog_on_top_is_said(self):
        """The reader's own steps: Windows gives a dialog's fields with those of the window that opened it. In many programs the form itself is such a dialog,
        so it is counted, and the line says so, also when the dialog is not in the program's table of windows."""
        self.assertIn("; dialogs of its own are counted with it; other windows listed above it: 0; ", self.count(form=FORM)[1])
        self.pc.behind, self.pc.behind_depth = "New record", 0
        self.assertIn(": 0; ", self.count(form=FORM)[1].partition("listed above it")[2])  # minimized: it lies on top of nothing
        self.pc.behind_status = "Normal"
        said = self.count(form=FORM)[1]
        self.assertIn("; dialogs of its own are counted with it; other windows listed above it: 1; ", said)
        self.assertNotIn("New record", said)

    def test_the_mark_of_the_made_up_data_is_not_asked_for(self):
        """A program that gives Windows no text cannot show it, and to find that out is what the count is for."""
        self.pc.seen = "other words"
        self.assertEqual(self.count()[0], 0)
        self.assertEqual(self.run_tool("look")[0], tool.STOPPED)


class TheAnswer(Case):
    def setUp(self):
        super().setUp()
        self.ready()

    def test_every_field(self):
        self.assertEqual(self.answer("Zebra", "Quince", form=FORM), "every-field")
        self.assertEqual(self.answer("Quince"), "every-field")  # the cursor is in another field

    def test_cursor_only(self):
        form = [has("edit", "Last name", "Zebra", "focused"), has("edit", "First name")]
        self.assertEqual(self.answer("Zebra", "Quince", form=form), "cursor-only")
        self.assertEqual(self.answer("Zebra", "Quince Jam", form=form + [has("button", "Jam")]), "cursor-only")  # a part of it is not it

    def test_one_word_says_nothing_about_the_other_fields(self):
        """The reader's own steps: they may really be empty."""
        self.assertEqual(self.answer("Zebra", form=[has("edit", "Last name", "Zebra", "focused"), has("edit", "First name")]), "unclear")

    def test_a_word_that_windows_gives_in_another_way_is_not_hidden(self):
        """The reader's own steps: a field without a name, one of several lines, a list to choose from, a kind with another name, a cell whose name is its text.
        And the words of a text come in other pieces than a person sees: a whole line from a console, "visible", "-", "word" from a web page."""
        zebra = has("edit", "Last name", "Zebra", "focused")
        for other in (has("edit", "", "Quince Jam"), has("document", "First name", "Quince Jam"), has("combo box", "First name", "Quince Jam"),
                      has("Bearbeiten", "Born", "01.02.1980"), has("data item", "Quince Jam"), has("text", "Name: Quince Jam"),
                      has("edit", "", "x", words=["Quince Jam"]), has("edit", "", "x", words=["Jam,", "Quince"])):
            self.assertEqual(self.answer("Zebra", "Quince Jam", form=[zebra, other]), "unclear", other)  # and not cursor-only
            self.assertEqual(self.answer("Quince Jam", form=[other]), "unclear", other)  # and not none
        for text in ("Heading\nQuince", "Heading\r\nQuince\nend"):  # its lines come in one
            self.assertEqual(self.answer("Quince", form=[has("document", "Note", text, words=())]), "unclear")
        self.assertEqual(self.answer("notes", form=[has("document", "Path", "C:\\notes", words=())]), "unclear")  # a backslash that is no line break
        self.assertEqual(self.answer("Smith-Jones", form=[has("edit", "", "x", words=["Jones", "-", "Smith"])]), "unclear")
        self.assertEqual(self.answer("***", form=[has("edit", "", "***")]), "unclear")
        for word in ("***", "Quince"):  # one without letters, and one that only looks like what is there
            self.assertEqual(self.answer(word, form=[has("edit", "", "Quinces +++")]), "none", word)

    def test_a_value_that_looks_like_the_programs_marks_is_no_match(self):
        """The reader's own steps: nobody can say then where the value ends."""
        for typed in ('Draft"]  [selected:"copy', 'Draft"]  [shortcut:x', 'Draft"]  [range:1'):
            self.assertEqual(self.answer("Draft", form=[has("edit", "Note", typed, words=())]), "unclear", typed)
        form = [has("edit", "Note", "Draft", "focused", 'selected:"Dra"', words=()), has("edit", "Town", "", "focused", 'selected:"x"'), has("button", "Go", "", 'shortcut:Ctrl+"')]
        self.assertIn("1 with a value; ", self.count(form=form)[1])
        self.assertEqual(self.answer("Draft", form=[has("edit", "Note", "Draft", 'selected:"raf"', words=())]), "every-field")  # a real selection
        self.assertEqual(self.answer("Draft", form=[has("edit", "Note", 'Draft"]  [range:1', 'selected:"Dra"', words=())]), "unclear")
        two_ways = [has("edit", "Note", "Draft", 'shortcut:Ctrl+"', words=())]
        for word in ("Draft", 'Draft"]  [shortcut:Ctrl+'):  # neither reading is a match
            self.assertEqual(self.answer(word, form=two_ways), "unclear", word)
        self.assertIn("1 with a value; ", self.count(form=two_ways)[1])

    def test_a_name_that_looks_like_the_programs_marks_is_not_counted(self):
        """The reader's own steps: nobody can say then where the name ends."""
        code, said = self.count(form=[has("button", 'Go"  [action: click]  [shortcut:x')])
        self.assertEqual(code, tool.FAILED, said)
        self.assertIn("NOT COUNTED: ", said)
        for value in ('Draft"  [action: pending', 'Draft"  [action: fill]', 'Draft"  [action: fill] x'):  # there the name can end in one place only
            self.assertIn("1 with a value; ", self.count(form=[has("edit", "Note", value, words=())])[1], value)

    def test_none(self):
        for form in ([has("edit", "Last name", "", "focused"), has("text", "Last name")], [has("edit", "PIN", "", "password")], []):
            self.assertEqual(self.answer("Zebra", form=form), "none", form)

    def test_not_asked(self):
        self.assertEqual(self.answer(form=FORM), "not-asked")

    def test_none_of_the_three_is_not_called_one_of_them(self):
        two = [has("edit", "Last name", "Zebra", "focused"), has("edit", "Town", "Salem")]
        for words, form in ((("Zebra",), two),  # others show a value, and nobody has named one of them
                            (("Zebra", "Quince"), [has("edit", "Last name", "Zebra"), has("edit", "First name")]),
                            (("0101",), [has("edit", "Born", "01/01/", "focused")]),  # the program writes it its own way
                            (("Zebra",), [has("Bearbeiten", "Name", "Zebra")])):  # it may be a field, in another language
            self.assertEqual(self.answer(*words, form=form), "unclear", form)


class ALookThatIsNotWhole(Case):
    def setUp(self):
        super().setUp()
        self.ready()

    def test_a_look_that_was_cut_off(self):
        """After 500 elements the program stops, and it begins at the end of the window: the fields at its top are missing."""
        many = [has("button", "Row %d" % i) for i in range(600)]
        code, said = self.count("--field", "Zebra", form=[has("edit", "Last name", "Zebra")] + many)
        self.assertEqual(code, 0)
        self.assertIn("window in front: 500 elements; ", said)
        self.assertIn("look: cut-off; ", said)
        self.assertTrue(said.endswith("; unclear\n"), said)
        self.assertEqual(self.answer("Zebra", form=many + [has("edit", "Last name", "Zebra")]), "every-field")  # what is there is there

    def test_a_look_that_was_cut_off_inside_of_something(self):
        code, said = self.count(form=[has("edit", "Last name", "Zebra"), has("pane", "Rows", inside=[has("button", "Row %d" % i) for i in range(600)])])
        self.assertIn("window in front: 501 elements; ", said)  # the pane itself does not count for the program
        self.assertIn("look: cut-off; ", said)

    def test_a_window_that_did_not_answer_is_no_empty_window(self):
        self.pc.in_time = False
        code, said = self.count(form=FORM)
        self.assertEqual(code, tool.FAILED)
        self.assertTrue(said.startswith("NOT COUNTED: "), said)

    def test_a_window_behind_does_not_answer_for_the_one_in_front(self):
        """The reader's own steps: the window in front is busy, and another one with its title is open."""
        self.pc.in_time, self.pc.behind = False, self.pc.front
        code, said = self.count("--field", "Zebra", form=FORM)
        self.assertEqual(code, tool.FAILED, said)
        self.assertIn("did not answer", said)

    def test_a_window_that_is_gone_from_the_tree_is_no_empty_window(self):
        """One that closes while the program looks is left out without a word about it."""
        self.pc.in_time = False
        self.pc.recorded = self.pc.look(True)["content"][0]["text"].partition("\n\n... [incomplete")[0]
        self.assertNotIn("handle", self.pc.recorded)
        self.assertEqual(self.count("--field", "Zebra")[0], tool.FAILED)

    def test_an_empty_window_of_its_title_does_not_answer_for_the_one_in_front(self):
        """By the source, desktop/service.py: the program also walks windows that it does not list as opened. It names the handle that did not answer."""
        self.pc.in_time = False
        busy = self.pc.look(True)["content"][0]["text"]
        self.pc.recorded = busy.replace("├── window", '├── window "%s"\n├── window' % self.pc.front, 1)
        code, said = self.count("--field", "Zebra")
        self.assertEqual(code, tool.FAILED, said)
        self.pc.recorded = self.pc.recorded.replace("(handle 70000)", "(handle 170000)")  # another window did not answer
        self.assertEqual(self.count("--field", "Zebra")[0], 0)

    def test_two_windows_of_the_same_title(self):
        self.pc.behind = self.pc.front
        code, said = self.count(form=FORM)
        self.assertEqual(code, tool.FAILED)
        self.assertIn("same title", said)

    def test_a_line_that_nobody_understands(self):
        self.set_up(window="field test")
        self.go_on()
        for a, b in (('  [value:"visible-word"]', '  [worth:"visible-word"]'), ('edit "Name"  [action: fill]', "edit Name"), ("│   ├── text", "│   ├─ text")):
            self.pc.recorded = recorded("look_page_with_fields").replace(a, b)
            self.assertNotEqual(self.pc.recorded, recorded("look_page_with_fields"))
            code, said = self.count()
            self.assertEqual(code, tool.FAILED, b)
            self.assertIn("NOT COUNTED: ", said)


class NoWordOfTheScreen(Case):
    MARK = "Quillfeather"

    def everything(self):
        """All that the command wrote, less what the person at the set-up and the test itself put there."""
        return "\n".join(p.name + "\n" + p.read_text(encoding="utf-8", errors="replace") for p in sorted(self.folder.rglob("*")) if p.is_file())

    def scenes(self):
        m = self.MARK
        full = [has("pane", m + " 1", inside=[has("button", m + " 2")]), has("edit", m, m, "focused"), has("edit", m + " 3", m + " 4", words=[m]),
                has("combo box", m + " 5", m + " 6", "state:collapsed"), has("document", m + " 7", m + "\n" + m), has("text", m), has(m, m, m)]
        pc = self.pc
        yield "a form", {"reason": m}, 0
        yield "a cut look", {"limit": 3}, 0
        yield "no answer in time", {"in_time": False}, tool.FAILED
        yield "the same title twice", {"behind": pc.front}, tool.FAILED
        yield "another window", {"front": m}, tool.WRONG_WINDOW
        yield "a window over everything", {"depth": 0}, tool.STOPPED
        yield "a refusal in the program's own words", {"refuses": "no such window: " + m}, tool.NOT_SAFE
        yield "an answer that is none", {"garbage": "{ " + m}, tool.NOT_SAFE
        yield "a form nobody understands", {"recorded": "\n".join(careful.plain(self.look_text(full)).replace("  [action", " [action").split("\r"))}, tool.FAILED
        yield "a reason of the program's own", {"state": "unavailable", "reason": m, "recorded": self.look_text(full)}, tool.STOPPED

    def look_text(self, form):
        self.pc.form = form
        return self.pc.look(False)["content"][0]["text"]

    def test_no_name_no_value_and_no_title(self):
        m = self.MARK
        self.pc.front = "Demo Clinic - " + m
        self.pc.behind = m + " behind"
        scenes = list(self.scenes())
        for what, how, code in scenes:
            with self.subTest(what):
                self.pc.state = "ready"
                self.ready()  # lifts the stop of the scene before
                with mock.patch.multiple(self.pc, **how):
                    got, said = self.count("--field", m, "--form-empty")
                self.assertEqual(got, code, said)
                self.assertNotIn(m, said)
                self.assertNotIn(m, self.everything())

    def test_a_stop_from_before_is_not_read_out(self):
        """The stop of a look can hold the title of the window that lay over the screen. The count says only where it stands."""
        self.pc.front, self.pc.depth = "Demo Clinic - " + self.MARK, 0
        self.ready()
        self.assertIn(self.MARK, self.run_tool("look")[1])
        self.pc.calls.clear()
        code, said = self.count("--field", self.MARK)
        self.assertEqual((code, self.pc.calls), (tool.STOPPED, []))
        self.assertNotIn(self.MARK, said)
        self.assertIn("gc windows-hands state", said)

    def test_a_stop_that_comes_while_it_waits_is_not_read_out(self):
        """The reader's own steps: after a go on it waits for the person's hands, and somebody says stop meanwhile."""
        self.ready()
        self.pc.now("user")
        c = tool.caller(str(self.folder), tool.no_call)
        with mock.patch.object(careful.time, "sleep", lambda s: c.stop(self.MARK + " said stop.")):
            code, said = self.count()
        self.assertEqual(code, tool.STOPPED)
        self.assertNotIn(self.MARK, said)
        self.assertIn("gc windows-hands state", said)

    def test_a_word_that_older_pythons_take_for_the_end_of_the_options(self):
        """There --field=-- comes out as an empty list."""
        self.ready()
        code, said = self.count("--field=--", form=FORM)
        self.assertIn(code, (0, "refused"), said)

    def test_a_command_line_that_is_wrong_is_not_repeated(self):
        """The word of a field stands on the screen too."""
        self.ready()
        m = self.MARK
        for words in ((m,), ("--field", "x", m), ("--fields=" + m,), ("--f=" + m,), ("--form-empty=" + m,), ("--field", m, "--field"), ("--field", m, "--field", m),
                      ("--field", " "), ("--field=",), ("--field", m + "\n"), ("--field", " " + m), ("--field", m + "\n" + m), ("--field", m, "--" + m)):
            code, said = self.count(*words)
            self.assertIn(code, ("refused", 2), words)
            self.assertIn("REFUSED", said)
            self.assertNotIn(m, said)
        self.assertEqual(self.pc.calls, [])


class TheWords(unittest.TestCase):
    def test_who_asks_for_numbers_gets_no_picture(self):
        """The reader's own steps: the skill's way out of another window in front is `do front`, and that ends with a picture."""
        skill = (HERE.parent / "skills" / "windows-hands" / "SKILL.md").read_text(encoding="utf-8")
        own = skill.partition("## Numbers only")[2].partition("\n## ")[0]
        self.assertIn("Never `look` or `do front` for it", own)
        self.assertIn("leave the words of the fields out of `--words`", own)
        self.assertIn("`empty`", own)

    def test_the_sheet_says_what_works_without_the_mark(self):
        import sheet
        s = {"host": "192.168.1.40", "user": "hands", "port": 8000, "from_mac": "192.168.1.20", "windows": ["Demo"], "demo": "DEMO DATA",
             "alone_and_made_up": {"who": "Sam", "words": "made up", "at": "now"}}
        self.assertIn("Its count needs only the window", sheet.for_the_pc(s, "key"))


class TheStopRulesOfALook(Case):
    def both(self, what, word):
        """Each from a fresh go on: a look and a count say the same and leave the same stop."""
        lines = []
        for verb in ("look", "count"):
            self.pc.state = "ready"
            self.ready()
            what()
            code, said = self.run_tool(verb)
            self.assertEqual(code, tool.STOPPED, said)
            self.assertIn(word, said)
            lines.append(tool.stop_note(str(self.folder))[1])
            self.pc.calls.clear()
            self.assertEqual(self.run_tool(verb)[0], tool.STOPPED)  # and it stays
            self.assertEqual(self.pc.calls, [])
        self.assertEqual(lines[0], lines[1])

    def test_a_person_at_the_pc(self):
        self.both(lambda: self.pc.now("user"), "Somebody is working at the PC")

    def test_a_question_for_more_rights(self):
        self.both(lambda: self.pc.now("unavailable"), "does not let me work")

    def test_a_locked_screen(self):
        self.both(lambda: setattr(self.pc, "front", careful.LOCK_WINDOW), "The PC is locked")

    def test_no_window_in_front(self):
        self.both(lambda: setattr(self.pc, "recorded", recorded("look_signin_no_picture")), "No window is in front")

    def test_a_look_that_failed(self):
        self.both(lambda: setattr(self.pc, "recorded", '["Error capturing desktop state: it broke. Please try again."]'), "I cannot see the screen")

    def test_a_question_for_more_rights_that_comes_with_the_look(self):
        """With a picture the look itself fails then ("screen grab failed"). Without one it can succeed, so the program is asked once more behind it."""
        self.ready()
        self.pc.form, self.pc.behind_a_look = FORM, lambda: self.pc.now("unavailable")
        code, said = self.count()
        self.assertEqual(code, tool.STOPPED, said)
        self.assertNotIn("elements", said)
        self.assertIn("does not let me work", tool.stop_note(str(self.folder))[1])

    def test_a_person_who_was_there_since_the_last_count(self):
        """The reader's own steps. A look leaves this to the next step, and a count has none."""
        self.ready()
        self.assertEqual(self.count()[0], 0)
        self.assertEqual(self.count()[0], 0)  # our own looks are nobody
        self.pc.now("user")
        self.pc.now("ready")
        self.assertEqual(self.run_tool("look")[0], 0)
        self.pc.calls.clear()
        code, said = self.count(form=FORM)
        self.assertEqual(code, tool.STOPPED, said)
        self.assertNotIn("Snapshot", [t for t, _ in self.pc.calls])  # and what the person left there is not looked at
        self.assertIn("Somebody seems to have been at the PC", said)
        self.assertNotIn("elements", said)
        self.go_on()
        self.assertEqual(self.count()[0], 0)

    def test_a_stop_that_comes_with_the_look_keeps_its_words(self):
        """The reader's own steps: a stop gives the PC back, and that looks like somebody else at the PC."""
        self.ready()
        c = tool.caller(str(self.folder), tool.no_call)
        self.pc.behind_a_look = lambda: (c.stop("Kim said stop."), self.pc.now("ready"))
        code, said = self.count()
        self.assertEqual(code, tool.STOPPED, said)
        self.assertNotIn("Kim", said)
        self.assertIn("Kim said stop", tool.stop_note(str(self.folder))[1])

    def test_a_person_who_comes_with_the_look(self):
        self.ready()
        self.pc.form, self.pc.behind_a_look = FORM, lambda: self.pc.now("user")
        code, said = self.count()
        self.assertEqual(code, tool.STOPPED, said)
        self.assertIn("Somebody is working at the PC", said)
        self.assertNotIn("elements", said)

    def test_a_window_over_everything_stops_too(self):
        self.pc.depth = 0
        self.ready()
        code, said = self.count()
        self.assertEqual(code, tool.STOPPED)
        self.assertIn("One window lies over the whole screen", said)
        self.assertEqual(self.run_tool("look")[0], tool.STOPPED)

    def test_before_a_person_has_asked(self):
        self.set_up()
        self.assertEqual(self.count()[0], tool.STOPPED)
        self.assertEqual(self.pc.calls, [])

    def test_another_window_than_the_agreed_ones(self):
        self.ready()
        self.pc.front = "Notepad"
        code, said = self.count()
        self.assertEqual(code, tool.WRONG_WINDOW)
        self.assertNotIn("elements", said)
        self.assertIsNone(tool.stop_note(str(self.folder)))

    def test_a_program_that_is_not_set_as_it_has_to_be(self):
        self.ready()
        self.pc.tools.append("PowerShell")
        self.assertEqual(self.count()[0], tool.NOT_SAFE)
        self.assertNotIn("Snapshot", [t for t, _ in self.pc.calls])

    def test_the_pc_is_given_back(self):
        self.ready()
        self.count()
        self.assertEqual(self.pc.state, "ready")

    def test_not_beside_a_do(self):
        self.ready()
        with tool.alone(str(self.folder)):
            code, said = self.count()
        self.assertEqual((code, self.pc.calls), (tool.NOT_SAFE, []))
        self.assertIn("is running on this PC", said)

    def test_a_pc_that_is_off(self):
        self.ready()
        with mock.patch.object(road.Road, "open", side_effect=road.NoRoad("off")):
            self.assertEqual(self.count()[0], tool.NOT_SAFE)

    def test_a_count_leaves_the_note_of_a_wrong_typing(self):
        """As a look does: the very next do may still empty what went wrong."""
        self.ready()
        note = {"at": [50, 50], "held": "x"}
        tool.write_json(str(self.folder), tool.WRONG_FIELD, note)
        self.count()
        self.assertEqual(tool.read_json(str(self.folder), tool.WRONG_FIELD, None), note)
        self.assertEqual(self.run_tool("go-on", "--who", "Sam", "--words", "go", "--when", later(1))[0], 0)


if __name__ == "__main__":
    unittest.main()
