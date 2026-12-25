"""One planted fault at a time, each in a copy: each must turn the tests red. By hand, about four minutes: python3 -B mutants.py [words of a name]"""
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

PACK = Path(__file__).resolve().parents[1]
RUN = [sys.executable, "-B", "-m", "unittest", "-f", "test_careful"]


def copy_to(folder):
    shutil.copy(PACK / "careful.py", folder)
    shutil.copytree(PACK / "tests", Path(folder, "tests"), ignore=shutil.ignore_patterns("__pycache__"))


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
 ("a silent chat undoes the stop", 'contextlib.suppress(Exception)', 'contextlib.suppress(ValueError)'),
 ("a missing folder is found out late", '        with self._turn():\n            pass  #', '        if False:\n            pass  #'),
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
 ("nobody asks before our look", '            self._nobody_at_work()\n            self._look()\n', '            self._look()\n'),
 ("nobody asks right before the act", '            self._nobody_at_work()\n            is_error', '            is_error'),
 ("nobody asks after the act", '            self._nobody_at_work(tool)\n', ''),
 ("the look comes before the giving back", '            self._nobody_at_work(tool)\n            self._look(tool)\n', '            self._look(tool)\n            self._nobody_at_work(tool)\n'),
 ("what we hold is not given back", '            self.call("ControlStatus", {"release": True})\n        return state', '            pass\n        return state'),
 ("what we hold counts as free", 'if state == "ready":\n            return\n        done', 'if state in ("ready", "ai"):\n            return\n        done'),
 ("given back, and not asked again", 'for _ in range(2):', 'for _ in range(1):'),
 ("an error counts as an answer (the fourth reader's)", 'None if is_error else re.search(r\'"state"', 're.search(r\'"state"'),
 ("no answer is a free PC (the fourth reader's)", 'else "no answer"', 'else "ready"'),
 ("a take-over that has begun is no person", 'state in ("user", "takeover_pending")', 'state == "user"'),
 ("a program that cannot work is not looked at", '            self._look(tool)  # a lock that shows is said in better words\n', ''),
 ("a program that cannot work is worked with", 'if state == "ready":\n            return\n        done', 'if state in ("ready", "unavailable"):\n            return\n        done'),
 ("a step in the wrong place is not said", 'if tool else "Nothing was pressed or typed. "\n        if state in', 'if False else "Nothing was pressed or typed. "\n        if state in'),
 ("a person at work is always waited for", 'int(self._wait_left()) // 2', 'HANDS_WAIT // 2'),
 ("a go on never ends (the fourth reader's)", 'max(0, at + HANDS_WAIT - self.clock())', 'HANDS_WAIT if at else 0'),
 ("a clock set back waits for hours", 'min(HANDS_WAIT, max(0, at + HANDS_WAIT - self.clock()))', 'max(0, at + HANDS_WAIT - self.clock())'),
 ("a time nobody can read is an error", 'contextlib.suppress(OSError, ValueError), open', 'contextlib.suppress(OSError), open'),
 ("the hands only on the disk", '        at = self.hands\n', '        at = 0\n'),
 ("the hands only in memory (the third reader's)", 'at = max(at, int(f.read()))', 'int(f.read())'),
 ("goes ahead after the wait (the third reader's)", '            state = self._who_has_it()\n        self.hands = 0', '            state = self._who_has_it() if waits else "ready"\n        self.hands = 0'),
 ("does not wait at all", 'while state != "ready" and waits:', 'while False:'),
 ("waits again after our look, by memory", '        self.hands = 0\n        with', '        with'),
 ("waits before every act", '        with contextlib.suppress(OSError):\n            os.remove(self.hands_file)\n', ''),
 ("a memory stop outlives go on (the third reader's)", 'self.stopped, self.hands = None, int(self.clock())', 'self.hands = int(self.clock())'),
 ("a refused look blames the screen (the third reader's)", '        self._stop_if_no_control(is_error, text, half)\n        seen', '        seen'),
 ("another tool's code is a stop", '", "status": \\{', '"'),
 ("go on is not written down", '                self._note(who=who, words=words)\n', ''),
 ("memory outlives a go on from elsewhere", '            self._write(line)\n        except OSError:\n', '            self._write(line)\n            self.stopped = line\n        except OSError:\n'),
 ("the form without a picture is not read", '    text = plain(text)\n', ''),
 ("the sign-in screen is said as unknown", 'if seen.kind == "blind" and "No active window found" in seen.text:', 'if False:'),
]
ONLY = sys.argv[1:]  # none = all
M = [m for m in M if not ONLY or any(o in m[0] for o in ONLY)]
left = 0
with tempfile.TemporaryDirectory() as whole:  # one copy for the whole run: a change meanwhile must not colour it
    copy_to(whole)
    PACK = Path(whole)
    src = (PACK / "careful.py").read_text(encoding="utf-8")
    if subprocess.run(RUN, cwd=PACK / "tests", capture_output=True).returncode:
        sys.exit("NOT GREEN WITHOUT A FAULT: this run would prove nothing")
    for name, a, b in M:
        if src.count(a) != 1:
            print("NOT PLANTED (%d places): %s" % (src.count(a), name))
            left += 1
            continue
        with tempfile.TemporaryDirectory() as d:
            copy_to(d)
            Path(d, "careful.py").write_text(src.replace(a, b), encoding="utf-8")
            try:
                red = subprocess.run(RUN, cwd=Path(d, "tests"), capture_output=True, timeout=60).returncode != 0
            except subprocess.TimeoutExpired:
                red = True  # it no longer ends: seen, too
        left += not red
        print("red  " if red else "GREEN, NOT CAUGHT:", name, flush=True)
print(len(M), "planted,", left, "not caught or not planted")
sys.exit(1 if left else 0)
