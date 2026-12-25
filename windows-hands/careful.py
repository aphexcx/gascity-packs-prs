"""dy-wpweva: the careful caller between the assistant and Windows-MCP.
Before and after every act it looks. A locked or blind screen, a person at the PC, or a person's no is a stop: said once in plain words, the
desktop given back, and nothing more called until a person says "go on". The stop lies in a file, so a new start does not lift it, and callers
on the same file take turns. It runs on our side (Linux or macOS), never on the PC itself. NOT ITS JOB: to know whether "go on" really came from a person. Whoever wires it must never give go_on to the assistant.
AT THE START OF A JOB the wiring passes the person's request through go_on too: a person whose hands are still on the PC is waited for only
in the minute after a go_on; at any other moment a person at work is a stop.
WHY IT GIVES THE PC BACK AFTER EVERY ACT: while the program holds the PC it sees a touchpad and ordinary keys and says nothing of them. Once it
has let go, what it saw in the last ten seconds counts as a person. Its leave to work stays, so its notice does not come again."""
import contextlib
import fcntl
import json
import os
import re
import time
from collections import namedtuple
from datetime import datetime, timezone

LOCK_WINDOW = "Windows Default Lock Screen"  # its name on an English Windows 10, seen 12/25
PERSON = ("USER_CONTROL", "PHYSICAL_INPUT_HELD", "CONTROL_PREEMPTED", "TAKEOVER_PENDING")  # the program's words for somebody at the PC
WORDS = PERSON + ("CONTROL_DENIED", "CONTROL_UNAVAILABLE")  # all its words for "not now"
NO_CONTROL = re.compile(r'"code": "([A-Z_]+)", "status": \{'  # its own form; another tool's code is no word about control
                        r"|(?:^|: )(%s): (?:ready|ai|user|takeover_pending|unavailable|disabled)\s*$" % "|".join(WORDS))  # and in plain text, at the end
HANDS_WAIT = 60   # seconds a person may take to let go of the PC after a "go on"
TURN_WAIT = 180   # seconds for another caller to end its turn: the wait above, its questions and one act with its looks
UNLOCK = "Somebody has to unlock it and say \"go on\"."
LOOK_AT_IT = "Somebody has to look at the PC and say \"go on\"."
OFF = "I have stopped and stay off until somebody says \"go on\"."

Look = namedtuple("Look", "kind text")
Front = namedtuple("Front", "name depth size")


class Stopped(Exception):
    """The caller has stopped. The words are for the assistant and the person it works for."""


class Busy(Exception):
    """Another caller has not ended its turn. Nothing was called."""


class Failed(Exception):
    """One act did not work, for a reason that is no stop."""


def now():
    return datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def plain(text):
    """A look without a picture comes as a list of texts in quotes; a look with one comes as the text itself."""
    try:
        parts = json.loads(text) if text.startswith("[") else [text]
        return "\n".join(parts)
    except (ValueError, TypeError):
        return text


def front_window(text):
    """The window in front, from a Snapshot's own table; None when there is no such row."""
    m = re.search(r"Focused Window:\n[^\n]*\n[- ]+\n([^\n]*) (\d+) +[A-Za-z]+ +(\d+) +(\d+) +\d+ *\n", text)  # from the right: a title may hold digits
    return m and Front(m.group(1).strip(), int(m.group(2)), (int(m.group(3)), int(m.group(4))))


def covers_all(front, text):
    """On top of everything and as large as the first screen: how a lock screen lies there in any language."""
    m = re.search(r"\(0,0,(\d+),(\d+)\) primary", text)
    return front.depth == 0 and m is not None and front.size[0] >= int(m.group(1)) and front.size[1] >= int(m.group(2))


def read_look(is_error, text):
    """open, locked, covered or blind. Whatever is not understood is blind: never taken for an open screen."""
    text = plain(text)
    front = None if is_error else front_window(text)
    if front is None:
        return Look("blind", text)
    if front.name == LOCK_WINDOW:
        return Look("locked", text)
    if covers_all(front, text):
        return Look("covered", text)
    return Look("open" if front.name else "blind", text)


class Careful:
    """call(tool, args) -> (is_error, text) reaches the PC; say(line) tells the assistant; stop_file keeps a stop, in a folder that is there."""

    def __init__(self, call, say, stop_file):
        self.call, self.say, self.stop_file, self.sleep, self.clock = call, say, stop_file, time.sleep, time.time
        self.stopped = None  # the same stop in memory, for a disk that does not take it
        self.hands_file = stop_file + ".hands"  # the time of a "go on", until the person's hands are off the PC, for whichever caller acts next
        self.hands = 0  # the same in memory, for a disk that does not take it
        with self._turn():
            pass  # a folder that is not there is refused here, not at the first stop

    @contextlib.contextmanager
    def _turn(self):
        """One caller at a time, also from another process: nobody types between another one's stop and its note of it. Never a wait for ever."""
        with open(self.stop_file + ".turn", "w") as f:
            for _ in range(TURN_WAIT):
                try:
                    fcntl.flock(f, fcntl.LOCK_EX | fcntl.LOCK_NB)
                    break
                except BlockingIOError:
                    self.sleep(1)
            else:
                raise Busy("Another caller has been at this PC for more than %d seconds and has not ended its turn. Nothing was called." % TURN_WAIT)
            yield

    def _check(self):
        line = self.stopped
        try:
            with open(self.stop_file, encoding="utf-8") as f:
                line = json.load(f)["line"] or self._unreadable()
        except FileNotFoundError:
            pass
        except (OSError, ValueError, KeyError, TypeError):
            line = line or self._unreadable()
        if line:
            raise Stopped(line)

    @staticmethod
    def _unreadable():
        return "I have stopped, and my note of the reason cannot be read. " + LOOK_AT_IT

    def _write(self, line):
        with open(self.stop_file, "w", encoding="utf-8") as f:
            json.dump({"at": now(), "line": line}, f)
            f.flush()
            os.fsync(f.fileno())

    def _note(self, **what):
        with open(self.stop_file + ".history", "a", encoding="utf-8") as f:
            f.write(json.dumps({"at": now(), **what}) + "\n")

    def _stop(self, line):
        """The disk first, then the PC and the chat: whichever of them fails, the stop holds and the others still hear of it.
        Memory only for a disk that does not take it: a stop on the disk can be lifted by a "go on" that another process got."""
        try:
            self._write(line)
        except OSError:
            line += " I could not write this stop down: do not start me again before that."
            self.stopped = line
        for step in (lambda: self._note(line=line), lambda: self.call("ControlStatus", {"release": True}), lambda: self.say(line)):
            with contextlib.suppress(Exception):
                step()
        raise Stopped(line)

    def _stop_if_no_control(self, is_error, text, half=""):
        m = is_error and NO_CONTROL.search(text)
        if not m:
            return
        code = m.group(1) or m.group(2)
        if code == "CONTROL_DENIED":
            self._stop("Somebody at the PC said no. " + OFF)
        if code in PERSON:
            self._stop("Somebody has taken the PC. I have stopped, %sand I stay off until somebody says \"go on\"." % half)
        self._stop("The program on the PC does not let me work (%s). %s" % (code, OFF))

    def _look(self, tool=None):
        """tool: the act that was just done; None before an act."""
        is_error, text = self.call("Snapshot", {})
        half = "my last step (%s) may be half done, " % tool if tool else ""
        self._stop_if_no_control(is_error, text, half)
        seen = read_look(is_error, text)
        done = "My last step (%s) may not have arrived. " % tool if tool else "Nothing was pressed or typed. "
        if seen.kind == "locked":
            self._stop(("The PC was locked while I worked. " if tool else "The PC is locked. ") + done + UNLOCK)
        if seen.kind == "covered":
            self._stop("One window lies over the whole screen (%s): the PC is probably locked. %s%s" % (front_window(seen.text).name or "it has no name", done, LOOK_AT_IT))
        if seen.kind == "blind" and "No active window found" in seen.text:
            self._stop("No window is in front: the PC is probably locked, waits for a sign-in, or somebody has clicked on the empty desktop. " + done + LOOK_AT_IT)
        if seen.kind == "blind" and "screen grab failed" not in text:
            self._stop("I cannot see the screen, and I do not know why. " + done + LOOK_AT_IT)
        if seen.kind == "blind":
            self._stop("I cannot see the screen%s: Windows is asking something, or the PC is locked. %s%s" % (" any more" if tool else "", done, LOOK_AT_IT))
        return seen

    def _who_has_it(self):
        """The program's word for who has the PC, "ready" for nobody. What we or a broken run still hold is given back first."""
        for _ in range(2):
            is_error, text = self.call("ControlStatus", {})
            m = None if is_error else re.search(r'"state": ?"([a-z_]+)"', text)
            state = m.group(1) if m else "no answer"
            if state != "ai":
                break
            self.call("ControlStatus", {"release": True})
        return state

    def _wait_left(self):
        """Seconds a person still has to let go after a "go on"; 0 without one, or when its time cannot be read."""
        at = self.hands
        with contextlib.suppress(OSError, ValueError), open(self.hands_file, encoding="utf-8") as f:
            at = max(at, int(f.read()))
        return min(HANDS_WAIT, max(0, at + HANDS_WAIT - self.clock()))

    def _nobody_at_work(self, tool=None):
        """Asked before our look, after it, and after the act (tool), because the program guards only some of its tools. After a "go on", which may
        have been typed on this very PC, it waits for the ten quiet seconds the program needs; at any other moment a person at work is a stop."""
        waits, state = int(self._wait_left()) // 2, self._who_has_it()
        while state != "ready" and waits:
            waits -= 1
            self.sleep(2)
            state = self._who_has_it()
        self.hands = 0
        with contextlib.suppress(OSError):
            os.remove(self.hands_file)
        if state == "ready":
            return
        done = "My last step (%s) may have landed in the wrong place. " % tool if tool else "Nothing was pressed or typed. "
        if state in ("user", "takeover_pending"):
            self._stop("Somebody is working at the PC. " + done + OFF)
        if state == "unavailable":
            self._look(tool)  # a lock that shows is said in better words
            self._stop("The program on the PC cannot work now: the PC is probably locked, or Windows is asking something. " + done + LOOK_AT_IT)
        self._stop("The program on the PC does not tell me whether somebody is at work (%s). %s%s" % (state, done, OFF))

    def look(self):
        with self._turn():
            self._check()
            return self._look()

    def act(self, tool, args):
        with self._turn():
            self._check()
            self._nobody_at_work()
            self._look()
            self._nobody_at_work()
            is_error, text = self.call(tool, args)
            self._stop_if_no_control(is_error, text, "my last step (%s) may be half done, " % tool)
            self._nobody_at_work(tool)
            self._look(tool)
            if is_error:
                raise Failed(text)
            return text

    def go_on(self, who, words):
        """Lifts a stop, only with a person's name and their own words."""
        if not who.strip() or not words.strip():
            raise ValueError("a stop is lifted only by a person: their name and their words")
        with self._turn():
            with contextlib.suppress(FileNotFoundError):
                os.remove(self.stop_file)  # if this fails the stop holds, and the person hears of it
            self.stopped, self.hands = None, int(self.clock())
            with contextlib.suppress(OSError):
                self._note(who=who, words=words)
                with open(self.hands_file, "w", encoding="utf-8") as f:
                    f.write(str(self.hands))
