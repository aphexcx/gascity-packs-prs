"""dy-wpweva, step 1: the caller sees a locked or blind screen, says so and stops; and a person's stop lasts until a person says "go on".
The answers in recorded/ came from Windows-MCP 0.9.1 on a test laptop; the README says what was taken out of them."""
import fcntl
import json
import os
import sys
import tempfile
import threading
import unittest
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent))

import careful  # noqa: E402


def recorded(name):
    r = json.loads((HERE / "recorded" / (name + ".json")).read_text(encoding="utf-8"))
    return r["isError"], r["text"]


class WhatALookShows(unittest.TestCase):
    def test_an_ordinary_desktop_is_open(self):
        self.assertEqual(careful.read_look(*recorded("look_desktop")).kind, "open")

    def test_the_lock_picture_is_locked(self):
        self.assertEqual(careful.read_look(*recorded("look_locked")).kind, "locked")

    def test_a_look_after_the_lock_is_blind(self):
        self.assertEqual(careful.read_look(*recorded("look_blind_after_lock")).kind, "blind")

    def test_a_look_at_the_question_for_rights_is_blind(self):
        self.assertEqual(careful.read_look(*recorded("look_blind_at_rights_question")).kind, "blind")

    def test_an_answer_nobody_knows_is_blind(self):
        for text in ("", "[]", "something new in the next version"):
            self.assertEqual(careful.read_look(False, text).kind, "blind", text)

    def test_a_page_that_only_speaks_of_the_lock_screen_is_open(self):
        _, text = recorded("look_desktop")
        text += '\n├── window "Windows Default Lock Screen, a manual - Notepad"\n'
        self.assertEqual(careful.read_look(False, text).kind, "open")

    def test_no_window_in_front_is_not_taken_for_open(self):
        _, text = recorded("look_desktop")
        head, _, rest = text.partition("Focused Window:")
        self.assertEqual(careful.read_look(False, head + "Focused Window:\n    No active window found\n\n    Opened Windows:\n").kind, "blind")


STATUS_AI = (False, '{"state":"ai","generation":9,"wait_seconds":0.0}')
FREE, USER = recorded("status_free"), recorded("status_person_has_it")
STATUS_GONE = (False, '{"state":"unavailable","generation":9,"wait_seconds":0.0}')  # from the program's source, never recorded


class FakePC:
    """Answers from a list, in order, and writes down what was asked. It stands for the laptop; the answers are the laptop's own.
    As the program does, it holds the desktop from an act until it is given back, and meanwhile says nothing of a person."""

    def __init__(self, *answers):
        self.answers, self.asked, self.given_back, self.who_has_it, self.holds, self.all = list(answers), [], 0, [FREE], False, []

    def __call__(self, tool, args):
        self.all.append("give back" if args.get("release") else tool)
        if (tool, args) == ("ControlStatus", {}):
            if self.holds:
                return STATUS_AI
            return self.who_has_it.pop(0) if len(self.who_has_it) > 1 else self.who_has_it[0]
        if (tool, args) == ("ControlStatus", {"release": True}):
            self.given_back, self.holds = self.given_back + 1, False
            return False, '{"state":"ready"}'
        self.asked.append(tool)
        self.holds = self.holds or tool != "Snapshot"
        return self.answers.pop(0)


OPEN, LOCKED, BLIND = recorded("look_desktop"), recorded("look_locked"), recorded("look_blind_at_rights_question")
TYPED = (False, "Typed line 001 of test. at (1150,841).")


class WithAStopFile(unittest.TestCase):
    def setUp(self):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        self.file = os.path.join(folder.name, "stopped.json")
        self.said = []

    def caller(self, *answers):
        self.pc = FakePC(*answers)
        return careful.Careful(self.pc, self.said.append, self.file)


class ALockedOrBlindScreen(WithAStopFile):
    def test_nothing_is_pressed_on_a_locked_screen(self):
        c = self.caller(LOCKED)
        with self.assertRaises(careful.Stopped):
            c.act("Click", {"loc": [1800, 900]})
        self.assertEqual(self.pc.asked, ["Snapshot"])

    def test_the_lock_is_said_in_plain_words(self):
        c = self.caller(LOCKED)
        with self.assertRaises(careful.Stopped):
            c.act("Click", {"loc": [1800, 900]})
        self.assertEqual(self.said, ["The PC is locked. Nothing was pressed or typed. Somebody has to unlock it and say \"go on\"."])

    def test_nothing_is_pressed_while_windows_asks_something(self):
        c = self.caller(BLIND)
        with self.assertRaises(careful.Stopped):
            c.act("Type", {"loc": [1, 1], "text": "x"})
        self.assertEqual(self.pc.asked, ["Snapshot"])
        self.assertEqual(self.said, ["I cannot see the screen: Windows is asking something, or the PC is locked. Nothing was pressed or typed. Somebody has to look at the PC and say \"go on\"."])

    def test_on_an_open_screen_the_act_goes_through(self):
        c = self.caller(OPEN, TYPED, OPEN)
        self.assertEqual(c.act("Type", {"loc": [1, 1], "text": "x"}), TYPED[1])
        self.assertEqual(self.said, [])

    def test_a_lock_that_comes_during_the_act_is_noticed_right_after_it(self):
        c = self.caller(OPEN, recorded("click_on_lock_said_ok"), BLIND)
        with self.assertRaises(careful.Stopped):
            c.act("Click", {"loc": [1800, 900]})
        self.assertEqual(self.said, ["I cannot see the screen any more: Windows is asking something, or the PC is locked. My last step (Click) may not have arrived. Somebody has to look at the PC and say \"go on\"."])

    def test_a_lock_picture_right_after_the_act_is_said_as_a_lock(self):
        c = self.caller(OPEN, recorded("click_on_lock_said_ok"), LOCKED)
        with self.assertRaises(careful.Stopped):
            c.act("Click", {"loc": [1800, 900]})
        self.assertEqual(self.said, ["The PC was locked while I worked. My last step (Click) may not have arrived. Somebody has to unlock it and say \"go on\"."])


class APersonWantsThePC(WithAStopFile):
    def stopped_by_a_person(self):
        c = self.caller(OPEN, recorded("type_cut_off_by_person"))
        with self.assertRaises(careful.Stopped):
            c.act("Type", {"loc": [1, 1], "text": "x"})
        return c

    def test_each_of_the_three_real_answers_is_a_stop(self):
        for name in ("type_refused_key_held", "type_refused_person_has_it", "type_cut_off_by_person"):
            with self.subTest(name):
                self.said.clear()
                if os.path.exists(self.file):
                    os.remove(self.file)
                c = self.caller(OPEN, recorded(name))
                with self.assertRaises(careful.Stopped):
                    c.act("Type", {"loc": [1, 1], "text": "x"})
                self.assertEqual(self.said, ["Somebody has taken the PC. I have stopped, my last step (Type) may be half done, and I stay off until somebody says \"go on\"."])

    def test_after_a_stop_the_pc_is_not_called_at_all(self):
        c = self.stopped_by_a_person()
        for n in range(40):
            with self.assertRaises(careful.Stopped):
                c.act("Type", {"loc": [1, 1], "text": "x"})
            with self.assertRaises(careful.Stopped):
                c.look()
        self.assertEqual(self.pc.asked, ["Snapshot", "Type"])

    def test_it_is_said_once_not_each_time(self):
        c = self.stopped_by_a_person()
        for n in range(5):
            with self.assertRaises(careful.Stopped):
                c.act("Type", {"loc": [1, 1], "text": "x"})
        self.assertEqual(len(self.said), 1)

    def test_a_new_start_of_the_caller_stays_stopped(self):
        self.stopped_by_a_person()
        c = self.caller(OPEN, TYPED, OPEN)
        with self.assertRaises(careful.Stopped):
            c.act("Type", {"loc": [1, 1], "text": "x"})
        self.assertEqual(self.pc.asked, [])

    def test_go_on_from_a_person_lets_it_work_again(self):
        self.stopped_by_a_person()
        c = self.caller(OPEN, TYPED, OPEN)
        c.go_on("Sam", "go on")
        self.assertEqual(c.act("Type", {"loc": [1, 1], "text": "x"}), TYPED[1])

    def test_who_said_go_on_is_written_down_beside_the_stop(self):
        c = self.stopped_by_a_person()
        c.go_on("Sam", "ok, go on")
        with open(self.file + ".history", encoding="utf-8") as f:
            stop, go = [json.loads(line) for line in f]
        self.assertIn("Somebody has taken the PC", stop["line"])
        self.assertEqual((go["who"], go["words"]), ("Sam", "ok, go on"))

    def test_go_on_without_a_persons_name_or_words_is_refused(self):
        c = self.stopped_by_a_person()
        for who, words in (("", "go on"), ("Sam", ""), ("  ", "go on"), ("Sam", "  ")):
            with self.assertRaises(ValueError):
                c.go_on(who, words)
        with self.assertRaises(careful.Stopped):
            c.look()

    def test_a_stop_file_nobody_can_read_is_a_stop(self):
        with open(self.file, "w") as f:
            f.write("{half")
        c = self.caller(OPEN)
        with self.assertRaises(careful.Stopped):
            c.look()
        self.assertEqual(self.pc.asked, [])


class WhatAStopLeavesBehind(WithAStopFile):
    def test_each_stop_gives_the_desktop_back_once(self):
        for answers in ((LOCKED,), (BLIND,), (OPEN, recorded("type_cut_off_by_person"))):
            with self.subTest(answers[-1][1][:40]):
                if os.path.exists(self.file):
                    os.remove(self.file)
                c = self.caller(*answers)
                for n in range(3):
                    with self.assertRaises(careful.Stopped):
                        c.act("Type", {"loc": [1, 1], "text": "x"})
                self.assertEqual(self.pc.given_back, 1)

    def test_the_stop_holds_when_the_pc_does_not_answer_the_giving_back(self):
        def pc(tool, args):
            if tool == "ControlStatus":
                raise OSError("gone")
            return LOCKED
        c = careful.Careful(pc, self.said.append, self.file)
        with self.assertRaises(careful.Stopped):
            c.look()
        self.assertTrue(os.path.exists(self.file))
        self.assertEqual(len(self.said), 1)

    def test_the_stop_holds_when_nobody_can_be_told(self):
        def say(line):
            raise OSError("no chat")
        c = careful.Careful(FakePC(LOCKED), say, self.file)
        with self.assertRaises(careful.Stopped):
            c.look()
        with self.assertRaises(careful.Stopped):
            careful.Careful(FakePC(OPEN), self.said.append, self.file).look()

    def test_an_act_that_failed_for_another_reason_is_an_error_and_no_stop(self):
        c = self.caller(OPEN, (True, "Error calling tool 'Type': the field reads back without the text"), OPEN, OPEN, TYPED, OPEN)
        with self.assertRaises(careful.Failed):
            c.act("Type", {"loc": [1, 1], "text": "x"})
        self.assertEqual(c.act("Type", {"loc": [1, 1], "text": "x"}), TYPED[1])
        self.assertEqual(self.said, [])


class WhatTheFreshReaderFound(WithAStopFile):
    """12/25, the read of the first version: each of these typed on, lost the stop or blamed the wrong one."""

    ACT = ("Type", {"loc": [1, 1], "text": "x"})

    def test_every_word_of_the_program_for_no_control_is_a_stop(self):
        for code in ("CONTROL_DENIED", "TAKEOVER_PENDING", "CONTROL_UNAVAILABLE", "A_CODE_OF_THE_NEXT_VERSION"):
            with self.subTest(code):
                if os.path.exists(self.file):
                    os.remove(self.file)
                c = self.caller(OPEN, (True, '{"code": "%s", "status": {"state": "ai"}}' % code), OPEN, OPEN, TYPED, OPEN)
                for n in range(2):
                    with self.assertRaises(careful.Stopped):
                        c.act(*self.ACT)
                self.assertEqual(self.pc.asked, ["Snapshot", "Type"])

    def test_a_no_of_the_person_is_said_as_a_no(self):
        c = self.caller(OPEN, (True, '{"code": "CONTROL_DENIED", "status": {"state": "user"}}'))
        with self.assertRaises(careful.Stopped):
            c.act(*self.ACT)
        self.assertEqual(self.said, ["Somebody at the PC said no. I have stopped and stay off until somebody says \"go on\"."])

    def test_a_folder_that_is_not_there_is_refused_before_the_first_act(self):
        with self.assertRaises(OSError):
            careful.Careful(FakePC(OPEN), self.said.append, os.path.join(self.file, "no", "stopped.json"))

    def test_a_stop_that_cannot_be_written_still_holds_and_is_told(self):
        c = self.caller(LOCKED, OPEN, TYPED, OPEN)
        folder = os.path.dirname(self.file)
        os.chmod(folder, 0o500)  # nothing new can be written there, as on a full disk
        self.addCleanup(os.chmod, folder, 0o700)
        for n in range(2):
            with self.assertRaises(careful.Stopped):
                c.act(*self.ACT)
        self.assertEqual((self.pc.asked, self.pc.given_back, len(self.said)), (["Snapshot"], 1, 1))

    def test_a_history_that_cannot_be_written_does_not_silence_the_stop(self):
        c = self.caller(LOCKED)
        os.mkdir(self.file + ".history")
        with self.assertRaises(careful.Stopped):
            c.look()
        self.assertEqual((self.pc.given_back, len(self.said)), (1, 1))

    def test_the_stop_is_on_the_disk_before_the_pc_or_the_chat_is_called(self):
        there = []

        def pc(tool, args):
            if tool == "ControlStatus":
                there.append(os.path.exists(self.file))
            return LOCKED
        c = careful.Careful(pc, lambda line: there.append(os.path.exists(self.file)), self.file)
        with self.assertRaises(careful.Stopped):
            c.look()
        self.assertEqual(there, [True, True])

    def test_a_lock_screen_in_another_language_is_not_open(self):
        text = LOCKED[1].replace("Windows Default Lock Screen", "Windows-Standardsperrbildschirm")
        self.assertNotEqual(text, LOCKED[1])
        self.assertEqual(careful.read_look(False, text).kind, "covered")

    def test_the_lock_is_known_by_its_name_when_it_does_not_fill_the_first_screen(self):
        text = LOCKED[1].replace("Windows Default Lock Screen        0  Normal       2256      1504", "Windows Default Lock Screen        1  Normal       1920      1080")
        self.assertNotEqual(text, LOCKED[1])
        self.assertEqual(careful.read_look(False, text).kind, "locked")

    def test_an_ordinary_program_in_full_screen_is_open(self):
        text = LOCKED[1].replace("Windows Default Lock Screen        0  Normal       2256      1504", "Order entry                        2  Maximized    2256      1504")
        self.assertNotEqual(text, LOCKED[1])
        self.assertEqual(careful.read_look(False, text).kind, "open")

    def test_the_search_of_the_start_menu_is_open_though_it_lies_on_top_too(self):
        text = LOCKED[1].replace("Windows Default Lock Screen        0  Normal       2256      1504", "Search                             0  Normal       1176       960")
        self.assertNotEqual(text, LOCKED[1])
        self.assertEqual(careful.read_look(False, text).kind, "open")

    def test_a_window_without_a_name_in_front_is_blind(self):
        text = LOCKED[1].replace("Windows Default Lock Screen        0  Normal       2256      1504", "                                   0  Normal       1176       960", 1)
        self.assertNotEqual(text, LOCKED[1])
        self.assertEqual(careful.read_look(False, text).kind, "blind")

    def test_a_blind_look_of_another_kind_does_not_blame_windows(self):
        c = self.caller((True, "Error calling tool 'Snapshot': something new"))
        with self.assertRaises(careful.Stopped):
            c.look()
        self.assertEqual(self.said, ["I cannot see the screen, and I do not know why. Nothing was pressed or typed. Somebody has to look at the PC and say \"go on\"."])

    def test_an_error_with_a_desktop_in_it_is_not_open(self):
        self.assertEqual(careful.read_look(True, OPEN[1]).kind, "blind")

    def test_two_callers_on_one_pc_take_turns_and_both_see_a_stop(self):
        first = self.caller(OPEN)
        second = careful.Careful(FakePC(OPEN, TYPED, OPEN), self.said.append, self.file)
        inside = []

        def pc(tool, args):
            if tool == "Type":
                t = threading.Thread(target=lambda: inside.append(self.tries(second)))
                t.start()
                t.join(0.3)
                inside.append("the first is still at it")
                self.waiting = t
                return recorded("type_cut_off_by_person")
            return OPEN if tool == "Snapshot" else FREE
        first.call = pc
        with self.assertRaises(careful.Stopped):
            first.act(*self.ACT)
        self.waiting.join(5)
        self.assertEqual(inside, ["the first is still at it", "stopped"])

    def tries(self, c):
        try:
            c.act(*self.ACT)
            return "typed"
        except careful.Stopped:
            return "stopped"

    def test_go_on_said_to_another_process_reaches_this_one_too(self):
        c = self.caller(LOCKED, OPEN, TYPED, OPEN)
        with self.assertRaises(careful.Stopped):
            c.look()
        careful.Careful(FakePC(), self.said.append, self.file).go_on("Sam", "go on")
        self.assertEqual(c.act(*self.ACT), TYPED[1])
        self.assertEqual(self.pc.asked, ["Snapshot", "Snapshot", "Type", "Snapshot"])

    def test_after_go_on_it_waits_until_the_person_has_let_go(self):
        c = self.caller(LOCKED, OPEN, TYPED, OPEN)
        with self.assertRaises(careful.Stopped):
            c.look()
        c.go_on("Sam", "go on")
        waited = []
        c.sleep = waited.append
        self.pc.who_has_it = [recorded("status_person_has_it"), recorded("status_person_has_it"), recorded("status_free")]
        self.assertEqual(c.act(*self.ACT), TYPED[1])
        self.assertEqual(len(waited), 2)


class WhatTheSecondReadFound(WithAStopFile):
    ACT = WhatTheFreshReaderFound.ACT

    def test_the_programs_words_stop_in_plain_text_too(self):
        for word in ("USER_CONTROL", "CONTROL_DENIED", "TAKEOVER_PENDING", "CONTROL_UNAVAILABLE", "PHYSICAL_INPUT_HELD"):
            with self.subTest(word):
                if os.path.exists(self.file):
                    os.remove(self.file)
                c = self.caller(OPEN, (True, "Error calling tool 'Type': %s: user" % word), OPEN)
                with self.assertRaises(careful.Stopped):
                    c.act(*self.ACT)

    def test_a_stop_file_without_a_reason_is_a_stop(self):
        for text in ('{"line": ""}', '{"line": null}', "{}", "[]", ""):
            with self.subTest(text):
                with open(self.file, "w") as f:
                    f.write(text)
                with self.assertRaises(careful.Stopped) as e:
                    self.caller(OPEN).look()
                self.assertIn("cannot be read", str(e.exception))

    def test_a_stop_that_cannot_be_written_says_so(self):
        c = self.caller(LOCKED)
        folder = os.path.dirname(self.file)
        os.chmod(folder, 0o500)
        self.addCleanup(os.chmod, folder, 0o700)
        with self.assertRaises(careful.Stopped):
            c.look()
        self.assertTrue(self.said[0].endswith("I could not write this stop down: do not start me again before that."), self.said)

    def test_a_turn_that_another_one_never_ends_is_an_error_not_a_wait_for_ever(self):
        c = self.caller(OPEN)
        waited = []
        c.sleep = waited.append
        with open(self.file + ".turn", "w") as f:
            fcntl.flock(f, fcntl.LOCK_EX)
            for step in (c.look, lambda: c.act(*self.ACT), lambda: c.go_on("Sam", "go on")):
                with self.assertRaises(careful.Busy):
                    step()
        self.assertEqual(self.pc.asked, [])
        self.assertAlmostEqual(sum(waited) / 3, careful.TURN_WAIT, delta=1)

    def test_a_program_on_top_of_everything_is_not_called_a_lock_for_sure(self):
        text = LOCKED[1].replace("Windows Default Lock Screen        0  Normal", "Order entry                        0  Maximized")
        self.assertNotEqual(text, LOCKED[1])
        c = self.caller((False, text))
        with self.assertRaises(careful.Stopped):
            c.look()
        self.assertEqual(self.said, ["One window lies over the whole screen (Order entry): the PC is probably locked. Nothing was pressed or typed. Somebody has to look at the PC and say \"go on\"."])

    def test_digits_in_a_title_do_not_shift_the_row(self):
        for title in ("Report 0  final", "Order 4711  2  copies", "0  0  0"):
            with self.subTest(title):
                text = LOCKED[1].replace("Windows Default Lock Screen        0  Normal       2256      1504", "%-27s        2  Normal       1692      1046" % title)
                self.assertEqual(careful.front_window(text), (title, 2, (1692, 1046)))
                self.assertEqual(careful.read_look(False, text).kind, "open")


class WhatTheThirdReadFound(WithAStopFile):
    ACT = WhatTheFreshReaderFound.ACT

    def test_a_new_start_after_go_on_waits_for_the_hands_too(self):
        with self.assertRaises(careful.Stopped):
            self.caller(LOCKED).look()
        self.caller().go_on("Sam", "go on")
        c = self.caller(OPEN, TYPED, OPEN)
        self.pc.who_has_it = [USER, USER, FREE]
        waited = []
        c.sleep = waited.append
        self.assertEqual(c.act(*self.ACT), TYPED[1])
        self.assertEqual(len(waited), 2)

    def test_the_waiting_is_done_once_not_before_every_act(self):
        c = self.caller(OPEN, TYPED, OPEN, OPEN, TYPED, OPEN)
        c.go_on("Sam", "go on")
        waited = []
        c.sleep = waited.append
        self.pc.who_has_it = [USER, FREE, FREE, FREE, USER]  # the act asks three times: before our look, after it, and after the act
        c.act(*self.ACT)
        with self.assertRaises(careful.Stopped):
            c.act(*self.ACT)
        self.assertEqual(len(waited), 1, "the second person was sat out instead of being a stop")

    def test_a_person_at_work_is_a_stop_before_any_tool_also_one_the_program_does_not_guard(self):
        for tool in ("App", "Clipboard", "Type"):
            with self.subTest(tool):
                if os.path.exists(self.file):
                    os.remove(self.file)
                self.said.clear()
                c = self.caller(OPEN, TYPED, OPEN)
                self.pc.who_has_it = [USER]
                waited = []
                c.sleep = waited.append
                with self.assertRaises(careful.Stopped):
                    c.act(tool, {})
                self.assertEqual(waited, [], "a person in the middle of a job is a stop at once, not something to sit out")
                self.assertEqual(self.pc.asked, [])
                self.assertEqual(self.said, ["Somebody is working at the PC. Nothing was pressed or typed. I have stopped and stay off until somebody says \"go on\"."])

    def test_a_person_who_never_lets_go_is_a_stop(self):
        c = self.caller(OPEN, TYPED, OPEN)
        c.go_on("Sam", "go on")
        c.sleep = lambda s: None
        self.pc.who_has_it = [USER]
        with self.assertRaises(careful.Stopped):
            c.act(*self.ACT)
        self.assertEqual(self.pc.asked, [])

    def test_an_error_with_a_code_of_something_else_is_no_stop(self):
        c = self.caller(OPEN, (True, 'Error calling tool: {"code": "ERROR_FILE_NOT_FOUND"}'), OPEN)
        with self.assertRaises(careful.Failed):
            c.act(*self.ACT)

    def test_a_person_can_lift_a_stop_that_the_disk_refused(self):
        c = self.caller(LOCKED, OPEN, TYPED, OPEN)
        folder = os.path.dirname(self.file)
        os.chmod(folder, 0o500)
        self.addCleanup(os.chmod, folder, 0o700)
        with self.assertRaises(careful.Stopped):
            c.look()
        c.go_on("Sam", "go on")
        self.assertEqual(c.act(*self.ACT), TYPED[1])

    def test_a_lock_over_two_screens_is_not_open(self):
        text = LOCKED[1].replace("Windows Default Lock Screen        0  Normal       2256", "Sperrbildschirm                    0  Normal       4512")
        self.assertNotEqual(text, LOCKED[1])
        self.assertEqual(careful.read_look(False, text).kind, "covered")

    def test_a_refused_look_says_who_has_the_pc(self):
        c = self.caller(recorded("type_refused_person_has_it"))
        with self.assertRaises(careful.Stopped):
            c.look()
        self.assertEqual(self.said, ["Somebody has taken the PC. I have stopped, and I stay off until somebody says \"go on\"."])


class WhatTheLaptopShowed(WithAStopFile):
    """The first contact after the reads: another form of the answer, and a third face of a locked PC."""

    def test_a_look_without_a_picture_comes_as_a_list_and_is_read_too(self):
        _, text = recorded("look_desktop_no_picture")
        self.assertTrue(text.startswith("["))
        look = careful.read_look(False, text)
        self.assertEqual((look.kind, careful.front_window(look.text).name), ("open", "field - Notepad"))

    def test_the_sign_in_screen_is_not_open_in_either_form(self):
        for name in ("look_signin", "look_signin_no_picture"):
            self.assertEqual(careful.read_look(*recorded(name)).kind, "blind", name)

    def test_the_sign_in_screen_is_said_as_what_it_probably_is(self):
        c = self.caller(recorded("look_signin_no_picture"))
        with self.assertRaises(careful.Stopped):
            c.look()
        self.assertEqual(self.said, ["No window is in front: the PC is probably locked, waits for a sign-in, or somebody has clicked on the empty desktop. Nothing was pressed or typed. Somebody has to look at the PC and say \"go on\"."])


class APersonTheProgramOnlySeesOnceItLetsGo(WithAStopFile):
    """While the program holds the desktop it sees a touchpad and ordinary keys and says nothing. Once it is given back, they count as a person."""
    ACT = WhatTheFreshReaderFound.ACT

    def test_the_pc_is_given_back_right_after_every_act_before_we_look(self):
        c = self.caller(OPEN, TYPED, OPEN)
        c.act(*self.ACT)
        after = self.pc.all[self.pc.all.index("Type") + 1:]
        self.assertLess(after.index("give back"), after.index("Snapshot"))
        self.assertFalse(self.pc.holds)

    def test_a_person_at_work_during_the_act_is_a_stop_right_after_it(self):
        c = self.caller(OPEN, TYPED, OPEN)
        self.pc.who_has_it = [FREE, FREE, USER]
        with self.assertRaises(careful.Stopped):
            c.act(*self.ACT)
        self.assertEqual(self.said, ["Somebody is working at the PC. My last step (Type) may have landed in the wrong place. I have stopped and stay off until somebody says \"go on\"."])

    def test_a_person_who_comes_during_our_look_is_a_stop_before_the_act(self):
        c = self.caller(OPEN, TYPED, OPEN)
        self.pc.who_has_it = [FREE, USER]
        with self.assertRaises(careful.Stopped):
            c.act(*self.ACT)
        self.assertEqual(self.pc.asked, ["Snapshot"])
        self.assertIn("Nothing was pressed or typed.", self.said[0])

    def test_after_go_on_a_person_who_comes_back_during_our_look_is_not_waited_for(self):
        c = self.caller(OPEN, TYPED, OPEN)
        c.go_on("Sam", "go on")
        waited = []
        c.sleep = waited.append
        self.pc.who_has_it = [FREE, USER]
        with self.assertRaises(careful.Stopped):
            c.act(*self.ACT)
        self.assertEqual((waited, self.pc.asked), ([], ["Snapshot"]))

    def test_a_desktop_that_a_broken_run_still_holds_is_given_back_before_we_ask(self):
        c = self.caller(OPEN, TYPED, OPEN)
        self.pc.holds, self.pc.who_has_it = True, [USER]
        with self.assertRaises(careful.Stopped):
            c.act(*self.ACT)
        self.assertEqual(self.pc.asked, [])

    def test_a_pc_that_does_not_let_itself_be_given_back_is_a_stop(self):
        c = self.caller(OPEN, TYPED, OPEN)
        self.pc.who_has_it = [STATUS_AI]
        with self.assertRaises(careful.Stopped):
            c.act(*self.ACT)
        self.assertEqual((self.pc.asked, self.said), ([], ["The program on the PC does not tell me whether somebody is at work (ai). Nothing was pressed or typed. I have stopped and stay off until somebody says \"go on\"."]))


class WhatTheFourthReadFound(WithAStopFile):
    ACT = WhatTheFreshReaderFound.ACT

    def test_every_answer_but_a_free_pc_is_a_stop_before_any_tool(self):
        for name, answer in (("no answer", (True, "Error calling tool 'ControlStatus': something new")), ("no answer", (False, "")), ("no answer", (False, "[]")),
                             ("no answer", (False, '{"generation":9}')), ("no answer", (True, FREE[1])), ("disabled", (False, '{"state":"disabled","enabled":false}'))):
            with self.subTest(answer):
                if os.path.exists(self.file):
                    os.remove(self.file)
                self.said.clear()
                c = self.caller(OPEN, TYPED, OPEN)
                self.pc.who_has_it = [answer]
                with self.assertRaises(careful.Stopped):
                    c.act("App", {})
                self.assertEqual(self.pc.asked, [])
                self.assertIn("(%s)" % name, self.said[0])

    def test_a_take_over_that_has_just_begun_is_a_person(self):
        c = self.caller(OPEN, TYPED, OPEN)
        self.pc.who_has_it = [(False, '{"state":"takeover_pending"}')]
        with self.assertRaises(careful.Stopped):
            c.act("App", {})
        self.assertIn("Somebody is working at the PC.", self.said[0])

    def test_a_program_that_cannot_work_is_looked_at_and_the_lock_is_named(self):
        c = self.caller(LOCKED)
        self.pc.who_has_it = [STATUS_GONE]
        with self.assertRaises(careful.Stopped):
            c.act(*self.ACT)
        self.assertEqual(self.said, ["The PC is locked. Nothing was pressed or typed. Somebody has to unlock it and say \"go on\"."])

    def test_a_program_that_cannot_work_is_a_stop_though_the_screen_looks_open(self):
        c = self.caller(OPEN, TYPED, OPEN)
        self.pc.who_has_it = [STATUS_GONE]
        with self.assertRaises(careful.Stopped):
            c.act(*self.ACT)
        self.assertEqual(self.pc.asked, ["Snapshot"])
        self.assertEqual(self.said, ["The program on the PC cannot work now: the PC is probably locked, or Windows is asking something. Nothing was pressed or typed. Somebody has to look at the PC and say \"go on\"."])

    def test_a_pc_locked_during_the_act_is_named_as_locked(self):
        c = self.caller(OPEN, TYPED, LOCKED)
        self.pc.who_has_it = [FREE, FREE, STATUS_GONE]
        with self.assertRaises(careful.Stopped):
            c.act(*self.ACT)
        self.assertEqual(self.said, ["The PC was locked while I worked. My last step (Type) may not have arrived. Somebody has to unlock it and say \"go on\"."])

    def test_after_go_on_a_pc_that_has_just_been_unlocked_is_waited_for(self):
        c = self.caller(OPEN, TYPED, OPEN)
        c.go_on("Sam", "go on")
        c.sleep = lambda s: None
        self.pc.who_has_it = [STATUS_GONE, USER, FREE]
        self.assertEqual(c.act(*self.ACT), TYPED[1])

    def test_a_go_on_does_not_wait_for_a_person_who_comes_later(self):
        for later, waits in ((0, 30), (40, 10), (61, 0), (-1000, 30)):  # -1000: the clock was set back
            with self.subTest(later):
                if os.path.exists(self.file):
                    os.remove(self.file)
                c = self.caller(OPEN, OPEN, TYPED, OPEN)
                c.clock = lambda: 5000.0
                c.go_on("Sam", "look")
                c.look()
                c = self.caller(OPEN, TYPED, OPEN)  # a new start reads the time from the disk
                c.clock = lambda: 5000.0 + later
                waited = []
                c.sleep = waited.append
                self.pc.who_has_it = [USER]
                with self.assertRaises(careful.Stopped):
                    c.act(*self.ACT)
                self.assertEqual(len(waited), waits)

    def test_a_go_on_whose_time_cannot_be_read_is_no_wait(self):
        for text in ("", "soon", "nan", "inf"):
            with self.subTest(text):
                if os.path.exists(self.file):
                    os.remove(self.file)
                with open(self.file + ".hands", "w") as f:
                    f.write(text)
                c = self.caller(OPEN, TYPED, OPEN)
                waited = []
                c.sleep = waited.append
                self.pc.who_has_it = [USER]
                with self.assertRaises(careful.Stopped):
                    c.act(*self.ACT)
                self.assertEqual(waited, [])

    def test_a_person_is_waited_for_after_go_on_also_when_the_disk_refuses_the_time(self):
        c = self.caller(OPEN, TYPED, OPEN)
        os.mkdir(self.file + ".hands")
        c.go_on("Sam", "go on")
        c.sleep = lambda s: None
        self.pc.who_has_it = [USER, FREE]
        self.assertEqual(c.act(*self.ACT), TYPED[1])

    def test_an_error_that_quotes_the_programs_words_is_no_stop(self):
        for text in ("Error calling tool 'Type': the field holds 'USER_CONTROL' and not the text", "Error calling tool 'App': CONTROL_DENIED: no program of this name",
                     "Error calling tool 'App': no window is called CONTROL_DENIED: user", "Error calling tool 'Type': the field says: USER_CONTROL: user name"):
            with self.subTest(text):
                c = self.caller(OPEN, (True, text), OPEN)
                with self.assertRaises(careful.Failed):
                    c.act(*self.ACT)
        self.assertEqual(self.said, [])


if __name__ == "__main__":
    unittest.main()
