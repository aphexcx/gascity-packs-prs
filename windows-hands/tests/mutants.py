"""One planted fault at a time, each in a copy: each must turn the tests red. By hand, about four minutes: python3 -B mutants.py [words of a name]"""
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

PACK = Path(__file__).resolve().parents[1]
RUN = [sys.executable, "-B", "-m", "unittest", "test_careful"]


def copy_to(folder):
    shutil.copy(PACK / "careful.py", folder)
    shutil.copytree(PACK / "tests", Path(folder, "tests"), ignore=shutil.ignore_patterns("__pycache__"))


M = [
 ("an unknown answer is taken for open", '    if front is None:\n        return Look("blind", text)', '    if front is None:\n        return Look("open", text)'),
 ("an error is not looked at (the reader's)", 'front = None if is_error else front_window(text)', 'front = front_window(text)'),
 ("a nameless window is open", 'Look("open" if front.name else "blind", text)', 'Look("open", text)'),
 ("no look before the act", '            self._look()\n            is_error', '            is_error'),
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
 ("no codes at all", '        if not code:\n            return', '        return'),
 ("words only as codes (the reader's)", 'next((w for w in WORDS if w in text), None)', 'None'),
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
 ("nobody asks who is at work", '            self._nobody_at_work()\n', ''),
 ("a person at work is always waited for", ' if self.hands or os.path.exists(self.hands_file) else 0', ''),
 ("the hands only in memory (the third reader's)", 'if self.hands or os.path.exists(self.hands_file) else 0', 'if self.hands else 0'),
 ("goes ahead after the wait (the third reader's)", '            if not waits:\n                self._stop("Somebody is working', '            if not waits and not self.hands:\n                self._stop("Somebody is working'),
 ("waits before every act", '        with contextlib.suppress(OSError):\n            os.remove(self.hands_file)\n', ''),
 ("a memory stop outlives go on (the third reader's)", 'self.stopped, self.hands = None, True', 'self.hands = True'),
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
