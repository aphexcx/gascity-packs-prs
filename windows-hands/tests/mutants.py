"""One planted fault at a time, each in a copy: each must turn the tests red. By hand, a few minutes: python3 -B mutants.py [words of a name]"""
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

PACK = Path(__file__).resolve().parents[1]
TESTS = {"careful.py": "test_careful", "tool.py": "test_tool", "sheet.py": "test_road", "road.py": "test_road"}


def copy_to(folder):
    shutil.copytree(PACK, folder, ignore=shutil.ignore_patterns("__pycache__"), dirs_exist_ok=True)


def run(file, folder):
    return subprocess.run([sys.executable, "-B", "-m", "unittest", "-f", TESTS[file]], cwd=Path(folder, "tests"), capture_output=True, timeout=120).returncode


M = [
 ("an unknown answer is taken for open", '    if front is None:\n        return Look("blind", text)', '    if front is None:\n        return Look("open", text)'),
 ("an error is not looked at (the reader's)", 'front = None if is_error else front_window(text)', 'front = front_window(text)'),
 ("a nameless window is open", 'Look("open" if front.name else "blind", text)', 'Look("open", text)'),
 ("no look before the act", '            self._look()\n            self._nobody_at_work()\n', '            self._nobody_at_work()\n'),
 ("no look after the act", '            self._look(tool)\n', ''),
 ("a no is said as a take-over", 'if code == "CONTROL_DENIED":', 'if False:'),
 ("a held key is no person", '"PHYSICAL_INPUT_HELD", ', ''),
 ("the stop in memory is not read", '        line = self.stopped\n', '        line = None\n'),
 ("the desktop is not given back", 'lambda: self.call("ControlStatus", {"release": True}), ', ''),
 ("a silent chat undoes the stop", 'contextlib.suppress(Exception):\n                step()', 'contextlib.suppress(ValueError):\n                step()'),
 ("a missing folder is found out late", '        for name in (".turn", ".note"):', '        for name in ():'),
 ("go on without words", 'or not words.strip()', ''),
 ("go on without a name", 'not who.strip() or ', ''),
 ("a failed act looks like a good one", '                raise Failed(text)', '                return text'),
 ("blames Windows for any blindness", 'and "screen grab failed" not in text', 'and False'),
 ("no lock by its name", 'if front.name == LOCK_WINDOW:', 'if False:'),
 ("nothing covers all", 'if covers_all(front, text):', 'if False:'),
 ("covers all: depth does not matter", 'front.depth == 0 and ', ''),
 ("a covered screen is worked on", 'if seen.kind == "covered":', 'if False:'),
 ("digits shift the row", '\\n([^\\n]*) (\\d+) +[A-Za-z]+ +', '\\n([^\\n]*?) (\\d+) +[^\\n]*? +'),
 ("a code nobody knows is no stop", '        self._stop("The program on the PC does not let me work', '        return\n        self._stop("The program on the PC does not let me work'),
 ("no codes at all", '        if not m:\n            return', '        return'),
 ("words only as codes (the reader's)", 'code = m.group(1) or m.group(2)', 'code = m.group(1)\n        if not code:\n            return'),
 ("a quoted word is a stop (the fourth reader's)", '(?:ready|ai|user|takeover_pending|unavailable|disabled)\\s*$', ''),
 ("a word in the middle of a sentence is a stop", '(?:^|: )(%s)', '(%s)'),
 ("a word that is the whole answer is no stop (the fifth reader's)", '(?:^|: )(%s)', '(?:: )(%s)'),
 ("a word with more behind it is a stop", 'disabled)\\s*$', 'disabled)'),
 ("the stop on the disk is not read", 'json.load(f)["line"] or self._unreadable()', '(json.load(f), None)[1]'),
 ("an empty note is no stop (the reader's)", ' or self._unreadable()\n        except', '\n        except'),
 ("an unreadable stop is no stop", 'line = line or self._unreadable()', 'line = line or None'),
 ("a full disk loses the stop (the reader's)", '            self.stopped = line\n', ''),
 ("a full disk is not said", '            line += " I could not', '            _ = " I could not'),
 ("no turns", 'fcntl.flock(f, fcntl.LOCK_EX | fcntl.LOCK_NB)', 'pass'),
 ("waits for ever", 'range(TURN_WAIT)', 'range(10 * TURN_WAIT)'),
 ("covers all: size does not matter", ' and front.size[0] >= int(m.group(1)) and front.size[1] >= int(m.group(2))', ''),
 ("covers all: exactly one screen", 'front.size[0] >= int(m.group(1))', 'front.size[0] == int(m.group(1))'),
 ("the disk after the PC", '        try:\n            self._write(line)', '        self.call("ControlStatus", {"release": True})\n        try:\n            self._write(line)'),
 ("nobody asks before our look", '            self._nobody_at_work(ours=0)\n            self._look()\n', '            self._look()\n'),
 ("nobody asks right before the act", '            self._nobody_at_work()\n            is_error', '            is_error'),
 ("nobody asks after the act", '            self._nobody_at_work(tool)\n            self._look(tool)\n', '            self._look(tool)\n'),
 ("nobody asks after the last look (the fifth reader's)", '            self._nobody_at_work(tool)\n            if is_error', '            if is_error'),
 ("nobody asks after a failed act (the fifth reader's)", 'may be half done, " % tool)\n            self._nobody_at_work(tool)\n', 'may be half done, " % tool)\n            if is_error:\n                raise Failed(text)\n            self._nobody_at_work(tool)\n'),
 ("the look comes before the giving back", '            self._nobody_at_work(tool)\n            self._look(tool)\n', '            self._look(tool)\n            self._nobody_at_work(tool)\n'),
 ("what we hold is not given back", '            self.call("ControlStatus", {"release": True})\n            state, count', '            state, count'),
 ("what we hold counts as free", 'if state == "ready":\n            return\n        done', 'if state in ("ready", "ai"):\n            return\n        done'),
 ("given back, and not asked again", '            state, count, why = self._ask()\n        else', '            state = "ready"\n        else'),
 ("an error counts as an answer (the fourth reader's)", 'd = {} if is_error else json.loads(text)', 'd = json.loads(text)'),
 ("no answer is a free PC (the fourth reader's)", 'return "no answer", None, None', 'return "ready", None, None'),
 ("a take-over that has begun is no person", 'state in ("user", "takeover_pending")', 'state == "user"'),
 ("a program that cannot work is not looked at", '            self._look(tool)  # a lock that shows is said in better words\n', ''),
 ("a program that cannot work is worked with", 'if state == "ready":\n            return\n        done', 'if state in ("ready", "unavailable"):\n            return\n        done'),
 ("a step in the wrong place is not said", 'if tool else "Nothing was pressed or typed. "\n        if state in', 'if False else "Nothing was pressed or typed. "\n        if state in'),
 ("a person at work is always waited for", 'min(HANDS_WAIT, max(0, last["go_on"] + HANDS_WAIT - self.clock())) if last["left"] is None else 0', 'HANDS_WAIT'),
 ("waits for a person who came after our look (the fifth reader's)", ' if last["left"] is None else 0', ''),
 ("a go on never ends (the fourth reader's)", 'max(0, last["go_on"] + HANDS_WAIT - self.clock())', '(HANDS_WAIT if last["go_on"] else 0)'),
 ("a clock set back waits for hours", 'min(HANDS_WAIT, max(0, last["go_on"] + HANDS_WAIT - self.clock()))', 'max(0, last["go_on"] + HANDS_WAIT - self.clock())'),
 ("a record nobody can read is an error", '(OSError, ValueError, KeyError, TypeError, OverflowError)', '(OSError, ValueError)'),
 ("a record nobody can read fits any PC", '"left": -9}', '"left": None}'),
 ("the record only on the disk", '            self.last = new\n', '            pass\n'),
 ("the record in memory outlives the disk's (the fifth reader's)", '            self.last = None\n        except OSError', '            self.last = new\n        except OSError'),
 ("goes ahead after the wait (the third reader's)", 'if state == "ready":\n            return\n        done', 'if state == "ready" or seconds:\n            return\n        done'),
 ("does not wait at all", 'range(int(seconds) // 2)', 'range(0)'),
 ("asks thirty times in one second (the fifth reader's)", 'self.sleep(2)', 'self.sleep(0)'),
 ("waits again after our look (the fifth reader's)", ' if last["left"] is None else 0', ''),
 ("a person who came and went is not noticed (the fifth reader's)", 'count != left + ours', 'False'),
 ("our own act counts as somebody", '    def _nobody_at_work(self, tool=None, ours=2):', '    def _nobody_at_work(self, tool=None, ours=0):'),
 ("our own look in strict counts as somebody", '    def _who_has_it(self, ours=2):', '    def _who_has_it(self, ours=0):'),
 ("a hold of a broken act passes for ours (the fifth reader's)", 'self._nobody_at_work(ours=0)', 'self._nobody_at_work()'),
 ("a look covers up a broken act", '            self._who_has_it(ours=0)\n', ''),
 ("a look covers up a broken act, asked but forgiven", 'self._who_has_it(ours=0)', 'self._who_has_it()'),
 ("only a higher count is somebody (the fifth reader's)", 'count != left + ours', 'count > left + ours'),
 ("a disk that works again is not believed (the fifth reader's)", '            self.last = None\n        except OSError', '            pass\n        except OSError'),
 ("only a lower count is somebody", 'count != left + ours', 'count < left + ours'),
 ("the count is not kept", '            self._remember(left=count)\n', '            pass\n'),
 ("a go on does not forgive what the person did", 'go_on=int(self.clock()), left=None)', 'go_on=int(self.clock()))'),
 ("a look keeps the PC (the fifth reader's)", '            seen = self._look()\n            self._who_has_it()\n', '            seen = self._look()\n'),
 ("a call that breaks off keeps the PC (the fifth reader's)", '                with contextlib.suppress(Exception):\n                    self.call("ControlStatus", {"release": True})\n                raise', '                raise'),
 ("the giving back hides the first error", '                with contextlib.suppress(Exception):\n                    self.call("ControlStatus", {"release": True})\n                raise', '                self.call("ControlStatus", {"release": True})\n                raise'),
 ("the program's own reason is not said (the fifth reader's)", 'if why else "The PC', 'if False else "The PC'),
 ("a program set not to watch is not named", 'if state == "disabled":', 'if False:'),
 ("a memory stop outlives go on (the third reader's)", '            self.stopped = None\n            self._remember', '            self._remember'),
 ("a refused look blames the screen (the third reader's)", '        self._stop_if_no_control(is_error, text, half)\n        seen', '        seen'),
 ("another tool's code is a stop", '", "status": \\{', '"'),
 ("go on is not written down", '                self._note(who=who, words=words)\n', ''),
 ("memory outlives a go on from elsewhere", '            self._write(line)\n        except OSError:\n', '            self._write(line)\n            self.stopped = line\n        except OSError:\n'),
 ("the form without a picture is not read", '    text = plain(text)\n', ''),
 ("the sign-in screen is said as unknown", 'if seen.kind == "blind" and "No active window found" in seen.text:', 'if False:'),
]
M = [("careful.py", *m) for m in M] + [("tool.py", *m) for m in [
 ("any window may be in front", 'if not self.front or not self.front.name.startswith(tuple(self.windows)):', 'if False:'),
 ("the title may hold the words anywhere", 'self.front.name.startswith(tuple(self.windows))', 'any(w in self.front.name for w in self.windows)'),
 ("the mark of the made-up data is not looked for", 'if self.demo not in self.text:', 'if False:'),
 ("a missing mark is no lasting stop", '        c.stop("%s I have stopped', '        ("%s I have stopped'),
 ("the expected text is not looked for", 'if tool in ("Type", "Shortcut") and not all(', 'if False and not all('),
 ("one expected text is enough", 'not all(e in self.text for e in self.expect)', 'self.expect and not any(e in self.text for e in self.expect)'),
 ("strong tools are fine", '    if strong:', '    if False:'),
 ("the program's settings do not matter", '!= (True, "strict", IDLE_SECONDS):', '== ():'),
 ("a stop is not read before the PC is called", '    if note:\n        eyes.words("STOPPED, nothing', '    if False:\n        eyes.words("STOPPED, nothing'),
 ("a full field is typed into", '    if copied() is not None:', '    if copied() is ():'),
 ("nobody compares", '    if held != a[2]:', '    if False:'),
 ("not copied counts as right", '    if held is None:\n        raise', '    if held is None:\n        return\n        raise'),
 ("any field can be emptied", '        if ours.get("at") != a[:2]:', '        if not ours:'),
 ("a right field can be emptied later", '        press("delete")\n        forget(folder, WRONG_FIELD)', '        press("delete")'),
 ("empty may be followed by more", '        if name == "empty" and w:', '        if False:'),
 ("any length", 'len(a[2]) > LETTERS', 'False'),
 ("any number of steps", '    if len(steps) > STEPS_IN_ONE_GO:', '    if False:'),
 ("any key", 'or plain_chord(a[0]) not in KEYS | set(keys)', ''),
 ("a request can allow the keys that leave the window", '    if any(never(k) for k in keys) or', '    if'),
 ("two lines in one text", 'or re.search(r"[\\x00-\\x1f\\x7f]", a[2])', ''),
 ("the scale is forgotten", 'at = [round(a[0] * eye.scale), round(a[1] * eye.scale)]', 'at = a[:2]'),
 ("an old message lifts a stop", 'go_on(a.who, a.words, said)', 'go_on(a.who, a.words)'),
 ("keys are taken over", '"keys": keys}\n    write_json', '"keys": keys or before["keys"]}\n    write_json'),
 ("a refused go on changes the task", '        write_json(folder, TASK, before)\n', ''),
 ("the texts are lost at a stop", '(before["expect"] if stop_note(folder) else [])', '[]'),
 ("a new request takes the old texts over", 'if stop_note(folder) else []', ''),
 ("a set-up keeps the task", '    write_json(folder, "settings.json", s)\n    forget(folder, TASK, WRONG_FIELD)', '    write_json(folder, "settings.json", s)'),
 ("whatever stands there is emptied", '        if copied() != ours["held"]:', '        if False:'),
 ("a stop reads the settings first", 'def stop(folder, a):\n', 'def stop(folder, a):\n    settings(folder)\n'),
 ("an answer that is no JSON is a crash", 'http.client.HTTPException, ValueError,', 'http.client.HTTPException,'),
 ("a broken line's words go round the eyes", '        eyes.words("THE LINE BROKE', '        print("THE LINE BROKE'),
 ("a message from the future", '    if said > datetime.now(timezone.utc) + timedelta(minutes=1):', '    if False:'),
 ("a time without a zone", '        if said.tzinfo is None:', '        if False:'),
 ("a new set-up washes a stop away", '    if not stop_note(folder):  # a stop', '    if True:  # a stop'),
 ("a new set-up trusts the PC before", '        os.remove(old)  # the print', '        pass  # the print'),
 ("any network", 'if not any(address in net for net in OFFICE):', 'if False:'),
 ("any user's name", '    if not PLAIN.fullmatch(a.user):', '    if False:'),
 ("an empty mark", '    if min(len(w.strip())', '    if False and min(len(w.strip())'),
 ("pictures for everybody", '    os.umask(0o077)', '    os.umask(0o022)'),
 ("all pictures stay", '[:-PICTURES_KEPT]', '[:0]'),
 ("a stop that was not written is called one", '    if not stop_note(folder):\n        raise NotSafe("The stop could', '    if False:\n        raise NotSafe("The stop could'),
 ("the end keeps the key", 'forget(folder, road.KEY, road.KEY + ".pub", road.KNOWN, TASK, WRONG_FIELD)', 'forget(folder, TASK)'),
 ("the end keeps the pictures", '        os.remove(os.path.join(pictures, name))', '        pass'),
 ("the program's words go round the eyes", '        eyes.words("Step %d of %d FAILED', '        print("Step %d of %d FAILED'),
 ("the stop's words go round the eyes", '    eyes.words("stopped%s: %s"', '    print("stopped%s: %s"'),
]] + [("road.py", *m) for m in [
 ("another machine's print is taken", 'if code or m.group(0) not in seen.split():', 'if False:'),
 ("a PC whose key changed is taken", '"StrictHostKeyChecking": "yes"', '"StrictHostKeyChecking": "no"'),
 ("a dead tunnel's socket stays", '                os.remove(old)\n        settings', '                pass\n        settings'),
 ("anybody's folder in /tmp", ' or stat.S_IMODE(s.st_mode) != 0o700', ''),
 ("the socket is open to all", '"StreamLocalBindMask": "0177"', '"StreamLocalBindMask": "0000"'),
 ("close closes nothing", '            run(self._ssh("-O", "exit"))', '            pass'),
]] + [("sheet.py", *m) for m in [
 ("every port", "'PermitOpen 127.0.0.1:%(port)d', ", ""),
 ("any key", "'AuthorizedKeysFile __PROGRAMDATA__/ssh/windows_hands_key'", "'AuthorizedKeysFile none'"),
]]
ONLY = sys.argv[1:]  # none = all; a file's name = all of that file
M = [m for m in M if not ONLY or m[0] in ONLY or any(o in m[1] for o in ONLY)]
left = 0
with tempfile.TemporaryDirectory() as whole:  # one copy for the whole run: a change meanwhile must not colour it
    copy_to(whole)
    PACK = Path(whole)
    if any(run(file, whole) for file in sorted({m[0] for m in M})):
        sys.exit("NOT GREEN WITHOUT A FAULT: this run would prove nothing")
    for file, name, a, b in M:
        src = (PACK / file).read_text(encoding="utf-8")
        if src.count(a) != 1:
            print("NOT PLANTED (%d places): %s: %s" % (src.count(a), file, name), flush=True)
            left += 1
            continue
        with tempfile.TemporaryDirectory() as d:
            copy_to(d)
            Path(d, file).write_text(src.replace(a, b), encoding="utf-8")
            try:
                red = run(file, d) != 0
            except subprocess.TimeoutExpired:
                red = True  # it no longer ends: seen, too
        left += not red
        print("red  " if red else "GREEN, NOT CAUGHT:", "%s: %s" % (file, name), flush=True)
print(len(M), "planted,", left, "not caught or not planted")
sys.exit(1 if left else 0)
