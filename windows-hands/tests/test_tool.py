"""What gc windows-hands lets through and what it does not, over a stand-in for the PC (fake_pc.py)."""
import contextlib
import fcntl
import io
import json
import os
import re
import stat
import sys
import tempfile
import unittest
from datetime import datetime, timedelta, timezone
from pathlib import Path
from unittest import mock

HERE = Path(__file__).resolve().parent
sys.path[:0] = [str(HERE.parent), str(HERE)]

import careful  # noqa: E402
import eyes  # noqa: E402
import road  # noqa: E402
import tool  # noqa: E402
from fake_pc import FakePC  # noqa: E402

SETUP = {"--host": "192.168.1.40", "--user": "Hands", "--from-mac": "192.168.1.20", "--window": "Demo Clinic", "--demo": "DEMO DATA",
         "--who": "Sam", "--words": "nobody else uses it, all made up"}


def later(seconds=0):
    return (datetime.now(timezone.utc) + timedelta(seconds=seconds)).isoformat()


class Case(unittest.TestCase):
    def setUp(self):
        self.pc = FakePC()
        self.addCleanup(self.pc.close)
        t = tempfile.TemporaryDirectory()
        self.addCleanup(t.cleanup)
        self.folder = Path(t.name, "state")
        for p in (mock.patch.dict(os.environ, GC_PACK_STATE_DIR=str(self.folder)), mock.patch.object(road.Road, "open", lambda r: self.pc.path),
                  mock.patch.object(road.Road, "close", lambda r: None), mock.patch.object(careful.time, "sleep", lambda s: None)):
            p.start()
            self.addCleanup(p.stop)

    def run_tool(self, *words):
        """(exit code, everything it printed)"""
        out = io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(out):
            try:
                code = tool.main(list(words))
            except SystemExit as e:
                return "refused", str(e.code) + out.getvalue()
        return code, out.getvalue()

    def set_up(self, **other):
        words = {**SETUP, **{"--" + k.replace("_", "-"): v for k, v in other.items()}}
        return self.run_tool("setup", *["%s=%s" % (k, v) for k, v in words.items() if v is not None])

    def go_on(self, *more):
        return self.run_tool("go-on", "--who", "Sam", "--words", "register one", "--when", later(1), *more)

    def ready(self, *more):
        self.assertEqual(self.set_up()[0], 0)
        self.assertEqual(self.go_on(*more)[0], 0)
        self.pc.calls.clear()


class SetUp(Case):
    def test_every_word_of_the_person_is_needed(self):
        for name in SETUP:
            code, said = self.set_up(**{name[2:].replace("-", "_"): None})
            self.assertEqual(code, "refused")
            self.assertIn(name, said)
        self.assertFalse((self.folder / "settings.json").exists())

    def test_only_an_office_network(self):
        for address in ("8.8.8.8", "100.64.1.2", "127.0.0.1", "0.0.0.0", "169.254.1.1", "224.0.0.1", "240.0.0.1", "172.32.0.1", "pc.example.com", "fe80::1", "-oProxyCommand=x"):
            self.assertEqual(self.set_up(host=address)[0], "refused", address)
            self.assertEqual(self.set_up(from_mac=address)[0], "refused", address)

    def test_a_user_that_is_no_plain_name(self):
        for user in ("a b", "x'; whoami", "-l", "a@b", ""):
            self.assertEqual(self.set_up(user=user)[0], "refused", user)

    def test_an_empty_mark_would_let_everything_through(self):
        for name in ("demo", "window", "words", "who"):
            self.assertEqual(self.set_up(**{name: "  "})[0], "refused", name)

    def test_words_that_would_write_the_sheet_on(self):
        for name in ("demo", "window", "words", "who"):
            for bad in ("two\n```powershell\nlines", "a\ttab", "a\u2028line", "a\x85line"):
                self.assertEqual(self.set_up(**{name: bad})[0], "refused", (name, bad))
        self.assertFalse((self.folder / "for-the-pc.md").exists())

    def test_the_sheet_holds_the_public_half_only(self):
        self.assertEqual(self.set_up()[0], 0)
        sheet = (self.folder / "for-the-pc.md").read_text(encoding="utf-8")
        self.assertIn((self.folder / "road-key.pub").read_text().split()[1], sheet)
        self.assertNotIn("PRIVATE KEY", sheet)
        self.assertNotRegex(sheet, r"%\(|%[sd]")
        self.assertIn("AllowUsers hands@192.168.1.20", sheet)
        self.assertEqual(sheet.count("-RemoteAddress 192.168.1.20"), 2)
        self.assertEqual(stat.S_IMODE((self.folder / "road-key").stat().st_mode), 0o600)
        self.assertEqual(stat.S_IMODE(self.folder.stat().st_mode), 0o700)

    def test_nothing_works_before_a_person_asked(self):
        self.set_up()
        for words in (["look"], ["do", "click", "5", "5"]):
            code, said = self.run_tool(*words)
            self.assertEqual(code, tool.STOPPED)
            self.assertIn("Nobody has asked", said)
        self.assertEqual(self.pc.calls, [])

    def test_a_new_set_up_wants_the_print_again(self):
        self.set_up()
        (self.folder / road.KNOWN).write_text("the PC before\n")
        self.set_up()
        self.assertFalse((self.folder / road.KNOWN).exists())

    def test_no_set_up_at_all(self):
        for words in (["look"], ["state"], ["end"], ["go-on", "--who", "S", "--words", "w", "--when", later()]):
            self.assertEqual(self.run_tool(*words)[0], tool.NOT_SAFE, words)
        self.assertFalse((self.folder / "stopped.json").exists())  # the end of nothing leaves nothing behind
        self.assertEqual(self.run_tool("stop")[0], 0)


class GoOn(Case):
    def test_an_older_message_does_not_lift_a_stop(self):
        self.ready()
        self.run_tool("stop", "--who", "Kim")
        code, said = self.run_tool("go-on", "--who", "Sam", "--words", "register one", "--when", later(-60))
        self.assertEqual(code, "refused")
        self.assertIn("not newer than the stop", said)
        self.assertEqual(self.run_tool("look")[0], tool.STOPPED)

    def test_a_message_of_the_same_second_does_not_lift_a_stop(self):
        self.ready()
        self.run_tool("stop")
        at = tool.stop_note(str(self.folder))[0]
        for when in (at, at + timedelta(milliseconds=900)):
            self.assertEqual(self.run_tool("go-on", "--who", "Sam", "--words", "go", "--when", when.isoformat())[0], "refused")
        self.assertEqual(self.run_tool("look")[0], tool.STOPPED)

    def test_a_stop_that_comes_while_a_go_on_is_on_its_way_stays(self):
        self.ready()
        self.run_tool("stop")
        connect = tool.connect

        def slowly(folder, s):
            tool.caller(folder, tool.no_call).stop("Kim said stop.")
            return connect(folder, s)
        when = later(-1)
        with mock.patch.object(tool, "connect", slowly), mock.patch.object(careful, "now", lambda: later(1)):
            self.assertEqual(self.run_tool("go-on", "--who", "Sam", "--words", "go", "--when", when)[0], "refused")
        self.assertIn("Kim said stop", self.run_tool("look")[1])

    def test_a_request_from_before_the_set_up_begins_the_work(self):
        self.set_up()
        self.assertEqual(self.run_tool("go-on", "--who", "Sam", "--words", "register one", "--when", later(-3600))[0], 0)

    def test_a_new_set_up_lifts_no_stop(self):
        self.ready()
        self.run_tool("stop", "--who", "Kim")
        self.set_up()
        self.assertIn("Kim said stop", self.run_tool("look")[1])
        self.assertEqual(self.run_tool("go-on", "--who", "Sam", "--words", "register one", "--when", later(-60))[0], "refused")
        self.run_tool("end")  # nor do the end and a new set-up together
        self.set_up()
        self.assertIn("Kim said stop", self.run_tool("look")[1])

    def test_a_set_up_after_the_end_begins_anew(self):
        self.ready()
        self.run_tool("end")
        self.set_up()
        self.assertIn("Nobody has asked for anything yet", self.run_tool("look")[1])
        self.assertEqual(self.run_tool("go-on", "--who", "Sam", "--words", "register one", "--when", later(-60))[0], 0)

    def test_times_as_other_programs_write_them(self):
        self.set_up()
        for when in ("2026-12-25T09:00:02.123456789Z", "2026-12-25T09:00:02.5Z", "2026-12-25T09:00:02z", "2026-12-25T10:00:02.25+01:00"):
            self.assertEqual(self.run_tool("go-on", "--who", "Sam", "--words", "go", "--when", when)[0], 0, when)

    def test_times_that_say_nothing(self):
        self.set_up()
        for when in ("", "now", "2026-12-25T09:00:02", later(3600)):
            self.assertEqual(self.run_tool("go-on", "--who", "Sam", "--words", "go", "--when", when)[0], "refused", when)
        self.assertEqual(self.run_tool("look")[0], tool.STOPPED)

    def test_not_without_a_name_and_words(self):
        self.set_up()
        for who, words in ((" ", "go"), ("Sam", " ")):
            self.assertEqual(self.run_tool("go-on", "--who", who, "--words", words, "--when", later(1))[0], "refused")
        self.assertEqual(self.run_tool("look")[0], tool.STOPPED)


class ThePCAsItHasToBe(Case):
    def refused(self, word):
        for words in (["look"], ["do", "click", "5", "5"]):
            code, said = self.run_tool(*words)
            self.assertEqual(code, tool.NOT_SAFE)
            self.assertIn(word, said)
        self.assertEqual([t for t, _ in self.pc.calls if t != "ControlStatus"], [])

    def test_a_strong_tool_on_offer(self):
        self.ready()
        self.pc.tools.append("PowerShell")
        self.refused("PowerShell")

    def test_settings_that_do_not_watch_for_people(self):
        self.ready()
        for name, bad in (("policy", "relaxed"), ("idle", 10.0), ("enabled", False)):
            good = getattr(self.pc, name)
            setattr(self.pc, name, bad)
            self.refused("strict")
            setattr(self.pc, name, good)


class Looking(Case):
    def test_a_picture_for_this_user_only(self):
        self.ready()
        code, said = self.run_tool("look")
        self.assertEqual(code, 0)
        path = Path(re.fullmatch(r"picture: (.*)\n", said).group(1))
        self.assertEqual(path.read_bytes(), b"\x89PNG the screen")
        self.assertEqual(stat.S_IMODE(path.stat().st_mode), 0o600)

    def test_only_the_newest_pictures_stay(self):
        self.ready()
        with mock.patch.object(tool, "PICTURES_KEPT", 2):
            paths = [self.run_tool("look")[1].split()[1] for _ in range(4)]
        self.assertEqual(sorted(str(p) for p in (self.folder / "pictures").iterdir()), paths[2:])

    def test_a_window_behind_does_not_vouch_for_the_one_in_front(self):
        """The reader's own steps: the made-up data lies minimized, and a real record is in front."""
        self.ready()
        self.pc.seen, self.pc.behind = "Mrs Real, born 1950", "Demo Clinic - DEMO DATA"
        code, said = self.run_tool("do", "type", "50", "50", "abc")
        self.assertEqual((code, self.pc.acts()), (tool.STOPPED, []))
        self.assertEqual(self.pc.fields[(100, 100)], "")
        self.assertNotIn("Mrs Real", said)

    def test_an_expected_text_behind_does_not_count_either(self):
        self.ready("--expect", "Test Patient")
        self.pc.behind = "Test Patient"
        self.assertEqual(self.run_tool("do", "type", "50", "50", "abc")[0], tool.STOPPED)
        self.assertEqual(self.pc.fields[(100, 100)], "")

    def test_another_window_is_not_shown(self):
        self.ready()
        self.pc.front = "Inbox - Demo Clinic"  # a title that holds the agreed words only further back
        code, said = self.run_tool("look")
        self.assertEqual(code, tool.WRONG_WINDOW)
        self.assertNotIn("Inbox", said)
        self.assertFalse((self.folder / "pictures").exists())

    def test_the_pc_is_given_back(self):
        self.ready()
        self.run_tool("look")
        self.assertEqual(self.pc.state, "ready")


class Doing(Case):
    def wrong_typing(self):
        typed = self.pc.on_type
        self.pc.on_type = lambda a: typed({**a, "text": "x"})
        self.assertEqual(self.run_tool("do", "type", "50", "50", "ada")[0], tool.FAILED)
        self.pc.on_type = typed

    def test_types_and_compares(self):
        self.ready()
        code, _ = self.run_tool("do", "type", "50", "50", '1-1/4" valve & {co}', "type", "50", "100", "ada")
        self.assertEqual(code, 0)
        self.assertEqual(self.pc.fields, {(100, 100): '1-1/4" valve & {co}', (100, 200): "ada", (100, 300): ""})

    def test_a_field_that_holds_something_is_left_alone(self):
        """On the laptop 695.09 typed into a field that held it already became 695.009, and in a real program it would be somebody's record."""
        self.ready()
        for held in ("695.09", " "):
            self.pc.fields[(100, 100)] = held
            code, said = self.run_tool("do", "type", "50", "50", "695.09", "type", "50", "100", "next")
            self.assertEqual(code, tool.FAILED)
            self.assertIn("Step 1 of 2: the field is not empty, so nothing was typed there", said)
            self.assertIn("picture:", said)
            self.assertEqual((self.pc.fields[(100, 100)], self.pc.fields[(100, 200)]), (held, ""))
        self.assertNotIn("Type", [t for t, _ in self.pc.acts()])

    def test_a_field_that_took_other_letters(self):
        self.ready()
        typed = self.pc.on_type
        self.pc.on_type = lambda a: typed({**a, "text": a["text"].replace("1", "l")})
        code, said = self.run_tool("do", "type", "50", "50", "OI81957")
        self.assertEqual(code, tool.FAILED)
        self.assertIn("does not hold exactly what was typed", said)

    def test_only_our_own_wrong_typing_can_be_emptied(self):
        """The place and the text both have to be ours."""
        self.ready()
        self.pc.fields[(100, 200)] = "x"  # the same text by chance, in somebody's field
        self.assertEqual(self.run_tool("do", "empty", "50", "100")[0], tool.FAILED)
        self.wrong_typing()
        self.assertEqual(self.run_tool("do", "empty", "50", "100")[0], tool.FAILED)
        self.assertEqual(self.pc.fields[(100, 200)], "x")
        self.pc.fields[(100, 100)] = ""
        self.wrong_typing()
        self.pc.fields[(100, 100)] = "y"  # the same place, another record
        code, said = self.run_tool("do", "empty", "50", "50")
        self.assertEqual((code, self.pc.fields[(100, 100)]), (tool.FAILED, "y"))
        self.assertIn("does not hold any more what the last type left there", said)
        self.pc.fields[(100, 100)] = ""
        self.wrong_typing()
        self.assertEqual(self.run_tool("do", "empty", "50", "50")[0], 0)
        self.assertEqual(self.pc.fields[(100, 100)], "")
        self.assertEqual(self.run_tool("do", "type", "50", "50", "x")[0], 0)
        self.assertEqual(self.run_tool("do", "empty", "50", "50")[0], tool.FAILED)  # right now, so it is a record like any other
        self.assertEqual(self.pc.fields[(100, 100)], "x")

    def test_a_full_field_that_gives_nothing_away_is_left_alone(self):
        """The reader's own steps: a password box, or a program that refuses Ctrl+C. Nothing copied is no proof of empty."""
        self.ready()
        self.pc.can_copy = False
        for held in ("hunter2", " "):
            self.pc.fields[(100, 100)] = held
            code, said = self.run_tool("do", "type", "50", "50", "abc")
            self.assertEqual((code, self.pc.fields[(100, 100)]), (tool.FAILED, held))
            self.assertIn("is not empty", said)
        self.assertNotIn("Type", [t for t, _ in self.pc.acts()])

    def test_a_copy_that_comes_late(self):
        self.ready()
        self.pc.fields[(100, 100)] = "somebody's record"
        press, n = self.pc.on_shortcut, []

        def late(a):
            n.append(a["shortcut"])
            return "Pressed." if a["shortcut"] == "ctrl+c" and n.count("ctrl+c") == 1 else press(a)
        self.pc.on_shortcut = late
        self.assertEqual(self.run_tool("do", "type", "50", "50", "abc")[0], tool.FAILED)
        self.assertEqual(self.pc.fields[(100, 100)], "somebody's record")

    def test_a_field_that_cannot_be_seen_is_left_alone(self):
        self.ready()
        self.pc.can_be_seen = False
        code, said = self.run_tool("do", "type", "50", "50", "abc")
        self.assertEqual((code, self.pc.fields[(100, 100)]), (tool.FAILED, ""))
        self.assertIn("cannot be seen well enough", said)

    def test_a_field_outside_the_picture_of_the_first_screen_is_left_alone(self):
        self.ready()
        self.pc.fields[(1000, 100)], self.pc.can_copy = "hunter2", False
        code, said = self.run_tool("do", "type", "500", "50", "abc")
        self.assertEqual((code, self.pc.fields[(1000, 100)], self.pc.acts()), (tool.FAILED, "hunter2", []))
        self.assertIn("outside the first screen", said)
        self.assertIn("outside the first screen", self.run_tool("do", "type", "50", "350", "abc")[1])

    def test_a_field_that_completes_what_is_typed(self):
        self.ready()
        self.pc.completes = "sterdam"
        code, said = self.run_tool("do", "type", "50", "50", "Am")
        self.assertEqual((code, self.pc.fields[(100, 100)]), (tool.FAILED, "Amsterdam"))
        self.assertIn("holds more than what was typed", said)

    def test_a_field_that_moves_under_the_typing_is_never_emptied(self):
        """The reader's own steps: the proof of an empty field and the typing are two acts, and the typing clicks again. If somebody's field lies
        there by then, our letters stand in it. Taking the whole of it out would be worse."""
        self.ready()
        typed = self.pc.on_type

        def moved(a):
            self.pc.fields[(100, 100)] = "somebody's record"
            return typed(a)
        self.pc.on_type = moved
        code, said = self.run_tool("do", "type", "50", "50", "abc")
        self.assertEqual(code, tool.FAILED)
        self.assertIn("Only a person may empty it", said)
        self.assertEqual(self.run_tool("do", "empty", "50", "50")[0], tool.FAILED)
        self.assertEqual(self.pc.fields[(100, 100)], "somebody's recorabcd")

    def test_one_do_at_a_time(self):
        """Between the proof of an empty field and the typing nobody else may click. A stop never waits for it."""
        self.ready()
        with open(self.folder / "do.lock", "w") as f:
            fcntl.flock(f, fcntl.LOCK_EX)
            self.assertEqual(self.run_tool("stop", "--who", "Kim")[0], 0)
            self.pc.calls.clear()
            for words in (["look"], ["do", "click", "5", "5"], ["go-on", "--who", "Sam", "--words", "go on", "--when", later(2)]):  # lifted now, the do would go on
                code, said = self.run_tool(*words)
                self.assertEqual((code, self.pc.calls), (tool.NOT_SAFE, []))
                self.assertIn("Another look, do or go-on", said)
        self.assertIn("Kim said stop", self.run_tool("look")[1])

    def test_the_lock_is_held_while_the_steps_run(self):
        self.ready()

        def try_it():
            with open(self.folder / "do.lock", "w") as f:
                fcntl.flock(f, fcntl.LOCK_EX | fcntl.LOCK_NB)
        seen = []

        def happens():
            try:
                try_it()
                seen.append("free")
            except BlockingIOError:
                seen.append("held")
        self.pc.before[1] = [happens]
        self.assertEqual(self.run_tool("do", "click", "5", "5")[0], 0)
        self.assertEqual(seen, ["held"])
        try_it()  # and free afterwards

    def test_only_the_very_next_do_can_empty(self):
        """The reader's own steps: a note of a wrong typing that outlives its moment lets a later empty delete another record's field."""
        self.ready()
        for between in (["do", "type", "50", "100", "ada"], ["do", "click", "5", "5"], None):
            self.pc.fields.update({(100, 100): "", (100, 200): ""})
            self.wrong_typing()
            if between:
                self.assertEqual(self.run_tool(*between)[0], 0)
            else:
                self.go_on()
            self.assertEqual(self.run_tool("do", "empty", "50", "50")[0], tool.FAILED, between)
            self.assertEqual(self.pc.fields[(100, 100)], "x")
        self.pc.fields[(100, 100)] = ""
        self.wrong_typing()
        self.assertEqual(self.run_tool("look")[0], 0)  # a look presses nothing
        self.assertEqual(self.run_tool("do", "empty", "50", "50")[0], 0)
        self.assertEqual(self.pc.fields[(100, 100)], "")

    def test_a_step_that_was_cut_off_is_said_and_left_to_a_person(self):
        self.ready()
        c = tool.caller(str(self.folder), tool.no_call)
        typed = self.pc.on_type
        self.pc.on_type = lambda a: (typed(a), c.stop("Kim said stop."))[0]
        code, said = self.run_tool("do", "click", "5", "5", "type", "50", "50", "ada")
        self.assertEqual(code, tool.STOPPED)
        self.assertIn("1 of 2 steps were done, step 2 may be half done", said)
        self.pc.on_type = typed
        self.go_on()
        self.assertEqual(self.run_tool("do", "empty", "50", "50")[0], tool.FAILED)
        self.assertEqual(self.pc.fields[(100, 100)], "ada")

    def test_a_step_of_which_nothing_was_done_is_not_called_half(self):
        self.ready("--expect", "Test Patient")
        said = self.run_tool("do", "type", "50", "50", "ada")[1]
        self.assertIn("0 of 1 steps were done.", said)
        self.assertNotIn("half", said)

    def test_a_field_that_cannot_be_copied_is_not_called_right(self):
        self.ready()
        self.pc.can_copy = False
        code, said = self.run_tool("do", "type", "50", "50", "ada")
        self.assertEqual(code, tool.FAILED)
        self.assertIn("nobody has compared it", said)

    def test_what_is_refused_before_anything_is_done(self):
        self.ready()
        for words in ("", "jump", "click 1", "click a b", "type 1 2", "empty 1 2 type 1 2 x", "key enter", "key delete", "key ctrl+s", "key a", "key tab " * 7,
                      "key down", "key home", "key pagedown"):  # they change a drop-down, a slider, a date
            self.assertEqual(self.run_tool("do", *words.split())[0], "refused", words)
        for text in ("", "two\nlines", "a\ttab", "x" * 201):
            self.assertEqual(self.run_tool("do", "type", "1", "2", text)[0], "refused", repr(text))
        self.assertEqual(self.pc.calls, [])

    def test_keys_that_no_request_can_allow(self):
        self.set_up()
        for key in ("win+r", "Alt+Tab", "ctrl+shift+esc", "WIN", "alt + esc", "a", "", "windows+r", "command+l", "windows", "lwin", "winleft+r", "option+tab",
                    "lalt+tab", "control+escape", "sleep", "alt+f4", "alt+space", "space", "shift+a", "ctrl+v", "ctrl+a", "ctrl+w", "ctrl+alt+delete", "f13"):
            self.assertEqual(self.go_on("--key", key)[0], "refused", key)
        for key in ("Enter", "ctrl + s", "f5", "down", "tab"):
            self.assertEqual(self.go_on("--key", key)[0], 0, key)

    def test_the_text_that_has_to_stand_there(self):
        self.ready("--expect", "Test Patient", "--expect", "Tooth 14", "--key", "enter")
        self.pc.seen = "DEMO DATA, Test Patient, Tooth 14"
        self.assertEqual(self.run_tool("do", "type", "50", "50", "ada", "key", "enter")[0], 0)
        self.pc.seen = "DEMO DATA, Test Patient"
        self.assertEqual(self.run_tool("do", "click", "9", "9")[0], 0)  # a click may be what opens the record
        self.pc.calls.clear()
        code, said = self.run_tool("do", "key", "enter")
        self.assertEqual((code, self.pc.acts()), (tool.STOPPED, []))
        self.assertIn("(Tooth 14)", said)
        for words in (["type", "50", "100", "ada"], ["empty", "50", "50"]):  # their first acts, the clipboard and the click, wait for the text too
            self.go_on()
            self.pc.fields[(100, 100)] = "x"
            tool.write_json(str(self.folder), tool.WRONG_FIELD, {"at": [50, 50], "held": "x"})
            self.pc.calls.clear()
            self.assertEqual((self.run_tool("do", *words)[0], self.pc.acts()), (tool.STOPPED, []), words)
        self.pc.seen = "DEMO DATA, Test Patient, Tooth 14"
        self.assertEqual(self.run_tool("look")[0], tool.STOPPED)

    def test_a_name_in_a_list_is_not_the_name_in_the_title(self):
        self.ready("--expect-title", "Test Patient")
        self.pc.seen = "DEMO DATA, search list: Test Patient"
        self.pc.front = "Demo Clinic - Somebody Else"
        code, _ = self.run_tool("do", "type", "50", "50", "ada")
        self.assertEqual((code, self.pc.fields[(100, 100)]), (tool.STOPPED, ""))
        self.pc.front = "Demo Clinic - Test Patient"
        self.assertIn("Test Patient (in the title)", self.go_on()[1])  # after a stop it still holds
        self.assertEqual(self.run_tool("do", "type", "50", "50", "ada")[0], 0)

    def test_what_a_go_on_takes_over_from_the_task_before(self):
        """After a stop the texts still hold, because they protect. Keys are a permission: each request names its own."""
        self.ready("--expect", "Test Patient", "--key", "delete")
        self.run_tool("stop")
        said = self.go_on()[1]
        self.assertIn("Test Patient", said)
        self.assertNotIn("delete", said)
        self.assertEqual(self.run_tool("do", "key", "delete")[0], "refused")
        said = self.go_on("--key", "ctrl+s")[1]  # no stop in between: a new request
        self.assertNotIn("Test Patient", said)
        self.assertIn("ctrl+s", said)

    def test_a_go_on_that_breaks_off_leaves_no_old_keys_behind(self):
        self.ready("--expect", "Test Patient", "--key", "delete")
        self.run_tool("stop")
        with mock.patch.object(tool.os, "replace", side_effect=OSError("full")):
            self.assertEqual(self.go_on()[0], tool.NOT_SAFE)
        self.assertEqual(self.run_tool("look")[0], tool.STOPPED)
        lift = careful.Careful.go_on

        def then_the_power_goes(c, *a):
            lift(c, *a)
            raise OSError("gone")
        with mock.patch.object(careful.Careful, "go_on", then_the_power_goes):
            self.go_on()
        self.assertEqual(self.run_tool("do", "key", "delete")[0], "refused")

    def test_a_go_on_that_never_came_to_it_changes_no_task(self):
        self.ready("--expect", "Test Patient", "--key", "delete")
        before = tool.task(str(self.folder))
        for error in (careful.Busy("busy"), OSError("full")):
            with mock.patch.object(careful.Careful, "go_on", side_effect=error):
                self.assertEqual(self.go_on("--key", "enter")[0], tool.NOT_SAFE)
            self.assertEqual(tool.task(str(self.folder)), before)

    def test_a_go_on_that_is_refused_changes_no_task(self):
        self.ready("--expect", "Test Patient")
        self.run_tool("stop")
        self.run_tool("go-on", "--who", "Sam", "--words", "go", "--when", later(-60), "--expect", "Somebody else", "--key", "delete")
        self.assertEqual(tool.task(str(self.folder)), {"expect": ["Test Patient"], "title": [], "keys": []})

    def test_a_new_set_up_and_the_end_forget_the_task(self):
        for words in (None, ["end"]):
            self.ready("--expect", "Test Patient", "--key", "delete")
            self.set_up() if words is None else self.run_tool(*words)
            self.assertFalse((self.folder / tool.TASK).exists(), words)

    def test_six_steps_and_the_keys_of_the_request(self):
        self.ready("--key", "ctrl+s", "--key", "Enter", "--key", "down", "--key", "esc")
        self.assertEqual(self.run_tool("do", *"key tab key ctrl+s key enter key down key esc click 5 6".split())[0], 0)
        self.assertEqual(self.pc.acts()[-1], ("Click", {"loc": [10, 12]}))

    def test_nothing_is_pressed_in_another_window(self):
        self.ready()
        self.pc.front = "Notepad"
        code, said = self.run_tool("do", "click", "5", "5")
        self.assertEqual((code, self.pc.acts()), (tool.WRONG_WINDOW, []))
        self.assertIn("0 of 1", said)

    def test_a_window_that_comes_in_the_middle(self):
        self.ready()
        self.pc.before[1] = [lambda: setattr(self.pc, "front", "Notepad")]
        code, said = self.run_tool("do", "click", "5", "5", "click", "6", "6")
        self.assertEqual((code, len(self.pc.acts())), (tool.WRONG_WINDOW, 1))
        self.assertIn("My last step may have landed in it. 1 of 2 steps were done.", said)
        self.pc.calls.clear()
        self.assertIn("I touched nothing of it", self.run_tool("do", "click", "5", "5")[1])

    def test_a_scale_in_a_title_is_no_scale(self):
        self.ready()
        self.pc.scale, self.pc.front = None, "Demo Clinic - Coordinate Scale: 9.0"
        self.assertEqual(self.run_tool("do", "click", "5", "6")[0], 0)
        self.assertEqual(self.pc.acts(), [("Click", {"loc": [5, 6]})])

    def test_front_brings_the_agreed_window(self):
        self.ready()
        self.pc.front = "Notepad"
        self.assertEqual(self.run_tool("do", "front", "click", "5", "5")[0], 0)
        self.assertEqual(self.pc.acts()[0], ("App", {"mode": "switch", "name": "Demo Clinic"}))

    def test_without_the_mark_of_the_made_up_data_it_stops_for_good(self):
        self.ready()
        self.pc.seen = "Mrs Real"
        code, said = self.run_tool("do", "click", "5", "5")
        self.assertEqual((code, self.pc.acts()), (tool.STOPPED, []))
        self.assertNotIn("Mrs Real", said)
        self.pc.seen = "DEMO DATA"
        self.pc.calls.clear()
        self.assertEqual(self.run_tool("look")[0], tool.STOPPED)
        self.assertEqual(self.pc.calls, [])
        self.assertEqual(list(self.folder.glob("pictures/*")), [])


class Stopping(Case):
    def test_a_person_at_the_pc(self):
        self.ready()
        self.pc.before[1] = [lambda: self.pc.now("user")]
        code, _ = self.run_tool("do", "click", "5", "5", "click", "6", "6")
        self.assertEqual((code, len(self.pc.acts())), (tool.STOPPED, 1))
        self.pc.now("ready")
        self.pc.calls.clear()
        self.assertEqual(self.run_tool("do", "click", "5", "5")[0], tool.STOPPED)
        self.assertEqual(self.pc.calls, [])

    def test_a_stop_from_somewhere_else_in_the_middle(self):
        self.ready()
        c = tool.caller(str(self.folder), tool.no_call)
        self.pc.before[1] = [lambda: c.stop("Kim said stop.")]
        code, said = self.run_tool("do", "click", "5", "5", "click", "6", "6")
        self.assertEqual((code, len(self.pc.acts())), (tool.STOPPED, 1))
        self.assertIn("Kim said stop", said)

    def test_a_stop_does_not_wait_for_the_step_that_is_under_way(self):
        self.ready()
        with open(self.folder / "stopped.json.turn", "w") as f:
            fcntl.flock(f, fcntl.LOCK_EX)
            with mock.patch.object(careful, "TURN_WAIT", 0):  # whoever waits for the turn breaks off at once
                self.assertEqual(self.run_tool("stop", "--who", "Kim")[0], 0)
        self.assertIn("Kim said stop", self.run_tool("look")[1])

    def test_a_stop_holds_whatever_the_other_files_say(self):
        self.ready()
        for name in ("settings.json", tool.TASK):
            (self.folder / name).write_text("{ half")
            self.assertEqual(self.run_tool("state" if name == "settings.json" else "look")[0], tool.NOT_SAFE)
        self.assertEqual(self.run_tool("stop")[0], 0)
        self.assertIsNotNone(tool.stop_note(str(self.folder)))

    def test_an_answer_that_is_none(self):
        self.ready()
        self.pc.garbage = "{ half"
        code, said = self.run_tool("do", "click", "5", "5")
        self.assertEqual(code, tool.NOT_SAFE)
        self.assertIn("THE LINE BROKE", said)

    def test_an_answer_of_another_shape(self):
        self.ready()

        def bare(result):
            return lambda body: json.dumps({"jsonrpc": "2.0", "id": body["id"], **result})
        for odd in ("null", "[]", "7", 202, bare({}), bare({"result": None}), bare({"result": []}), bare({"result": {"tools": None}}), bare({"result": {"tools": ["x"]}}),
                    lambda body: bare({"result": {"content": [{"type": "image"}]}})(body) if body["method"] == "tools/call" else None,
                    lambda body: bare({"result": {"content": 3}})(body) if body["method"] == "tools/call" else None):
            self.pc.garbage = odd
            code, said = self.run_tool("look")
            self.assertEqual(code, tool.NOT_SAFE, odd)
            self.assertIn("THE LINE BROKE", said)

    def test_a_stop_holds_without_the_pc(self):
        self.ready()
        with mock.patch.object(road.Road, "open", side_effect=road.NoRoad("off")):
            code, said = self.run_tool("stop")
        self.assertEqual(code, 0)
        self.assertIn("could not be reached", said)
        self.assertEqual(self.run_tool("look")[0], tool.STOPPED)

    def test_a_stop_that_cannot_be_written_is_not_called_one(self):
        self.ready()
        with mock.patch.object(careful.Careful, "_write", side_effect=OSError("full")):
            code, said = self.run_tool("stop")
        self.assertEqual(code, tool.NOT_SAFE)
        self.assertIn("at the PC", said)

    def test_a_missing_mark_on_a_disk_that_takes_no_stop(self):
        self.ready()
        self.pc.seen = "Mrs Real"
        with mock.patch.object(careful.Careful, "_write", side_effect=OSError("full")):
            code, said = self.run_tool("do", "click", "5", "5")
        self.assertEqual((code, self.pc.acts()), (tool.STOPPED, []))
        self.assertIn("could not be written down", said)
        self.assertIn("at the PC", said)

    def test_the_line_breaks_in_the_middle(self):
        self.ready()
        self.pc.before[1] = [lambda: "the line breaks"]
        code, said = self.run_tool("do", "click", "5", "5")
        self.assertEqual(code, tool.NOT_SAFE)
        self.assertIn("look before anything else", said)

    def test_the_end(self):
        self.ready()
        self.run_tool("look")
        self.assertEqual(self.run_tool("end")[0], 0)
        self.assertEqual([p.name for p in self.folder.iterdir() if "road" in p.name], [])
        self.assertEqual(list((self.folder / "pictures").iterdir()), [])
        self.assertIn("THE ROAD IS GONE", (self.folder / "off-the-pc.md").read_text(encoding="utf-8"))
        self.assertEqual(self.run_tool("look")[0], tool.STOPPED)


class WhoseEyes(Case):
    def test_everything_of_the_screen_goes_through_the_eyes(self):
        """With other eyes nothing of the screen may reach the assistant: neither a title, nor a text, nor the path of a picture."""
        self.ready()
        self.pc.front = "Demo Clinic - Mrs Example"

        def scenes():
            yield ["look"]
            yield ["do", "type", "50", "50", "ada"]
            self.pc.fields[(100, 200)] = "old"
            yield ["do", "type", "50", "100", "ada"]
            self.pc.on_shortcut = lambda a: 1 / 0
            yield ["do", "key", "tab"]
            yield ["state"]
            self.pc.seen = "other"
            yield ["look"]
            yield ["state"]
            self.pc.refuses = "no such window: Demo Clinic - Mrs Example"
            yield ["state"]

        seen = []
        with mock.patch.object(eyes, "picture", seen.append), mock.patch.object(eyes, "words", seen.append):
            for words in scenes():
                _, said = self.run_tool(*words)
                for bad in ("Mrs Example", "picture", "STOPPED", "FAILED"):
                    self.assertNotIn(bad, said, words)
        self.assertEqual(len(seen), 10, seen)
        self.assertIn("Mrs Example", str(seen[-1]))


class ThePack(unittest.TestCase):
    def test_every_command_is_there_and_says_its_own_name(self):
        verbs = {"setup", "state", "look", "count", "do", "go-on", "stop", "end"}
        self.assertEqual({p.name for p in (HERE.parent / "commands").iterdir()}, verbs)
        for verb in verbs:
            folder = HERE.parent / "commands" / verb
            self.assertIn('/tool.py" %s "$@"' % verb, (folder / "run.sh").read_text())
            self.assertTrue(os.access(folder / "run.sh", os.X_OK))
            self.assertIn("Usage: gc windows-hands %s" % verb, (folder / "help.md").read_text())


if __name__ == "__main__":
    unittest.main()
