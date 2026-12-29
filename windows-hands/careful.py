"""dy-wpweva: the careful caller between the assistant and Windows-MCP.
Before and after every act it looks. A locked or blind screen, a person at the PC, or a person's no is a stop: said once in plain words, the
desktop given back, and nothing more called until a person says "go on". The stop lies in a file, so a new start does not lift it, and callers
on the same file take turns. It runs on our side (Linux or macOS), never on the PC itself. NOT ITS JOB: to know whether "go on" really came from a person. Whoever wires it must never give go_on to the assistant.
AT THE START OF A JOB the wiring passes the person's request through go_on too: a person whose hands are still on the PC is waited for only
in the minute after a go_on; at any other moment a person at work is a stop, and so is a person who was there since our last step.
WHY IT GIVES THE PC BACK AFTER EVERY ACT: while the program holds the PC it sees a touchpad and ordinary keys and says nothing of them. Once it
has let go, by its code what it saw in the last idle_timeout_seconds counts as a person. ON A REAL LAPTOP THAT DID NOT HOLD FOR A FINGER: ten taps
on the touch screen while it held the PC left no trace (2026-12-25). A touch between two acts is noticed; for a touchpad inside an act it is not
known yet. Its leave to work stays until a person comes.
HOW IT KNOWS OF A PERSON WHO HAS GONE AGAIN: the program counts every change of who has the PC ("generation"). Holding it and giving it back are
two; any other count since we left was not us."""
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


class StoppedBefore(Stopped):
    """The stop was there already, or came from elsewhere: its words are not of this caller."""


class Busy(Exception):
    """Another caller has not ended its turn. Nothing was called."""


class Failed(Exception):
    """One act did not work, for a reason that is no stop."""


class TooOld(Exception):
    """The person's words were written before the stop: they cannot be meant to lift it."""


def now():
    return datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def stop_note(path):
    """(since when, the line) of the stop, or None. A note that nobody can read is a stop of just now."""
    try:
        with open(path, encoding="utf-8") as f:
            d = json.load(f)
        return datetime.fromisoformat(d["at"].replace("Z", "+00:00")), str(d["line"])
    except FileNotFoundError:
        return None
    except (OSError, ValueError, KeyError, TypeError, AttributeError):
        return datetime.now(timezone.utc), "I have stopped, and my note of the reason cannot be read."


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


def own_words(text, front):
    """What belongs to the window in front: its title and its own branch of the tree. A look also names every window behind it, and leaves out one
    that does not answer. So when the title is there twice, nobody can say whose branch it is, and the title alone counts."""
    head, _, tree = text.partition("\nUI Tree:\ndesktop\n")
    behind = re.findall(r"^(.*?) +\d+ +[A-Za-z]+ +\d+ +\d+ +\d+ *$", head.partition("Opened Windows:")[2], re.M)
    branches, own = [], []
    for line in tree.splitlines():
        if line[:1] in ("├", "└"):  # a window of its own
            m = re.match(r'[├└]── [^"]*"(.*)"', line)
            branches.append(m.group(1).strip() if m else None)
        elif branches and branches[-1] == front.name:
            own.append(line)
    return "\n".join([front.name] + (own if (branches + behind).count(front.name) == 1 else []))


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
        self.last_file = stop_file + ".last"  # what the next caller has to know of the last one, see _last
        self.last = None  # the same in memory, only while the disk does not take it
        self.numbers_only = False  # True: a look is all there is, without a picture; and a stop's words hold no window's title and nothing of the program's own
        for name in (".turn", ".note"):
            with open(self.stop_file + name, "a"):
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
            raise StoppedBefore(line)

    @staticmethod
    def _unreadable():
        return "I have stopped, and my note of the reason cannot be read. " + LOOK_AT_IT

    @contextlib.contextmanager
    def _at_the_note(self):
        """Held for a moment only, to write the stop or to lift it: no stop is lost because it comes while another one is lifted."""
        with open(self.stop_file + ".note", "w") as f:
            fcntl.flock(f, fcntl.LOCK_EX)
            yield

    def _write(self, line):
        with self._at_the_note(), open(self.stop_file, "w", encoding="utf-8") as f:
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

    def stop(self, line):
        """A person's stop, from any process and at any moment. It waits for no turn: an act that is under way ends, and the next one finds the note."""
        with contextlib.suppress(Stopped):
            self._stop(line)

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
            title = front_window(seen.text).name or "it has no name"
            self._stop("One window lies over the whole screen%s: the PC is probably locked. %s%s" % ("" if self.numbers_only else " (%s)" % title, done, LOOK_AT_IT))
        if seen.kind == "blind" and "No active window found" in seen.text:
            self._stop("No window is in front: the PC is probably locked, waits for a sign-in, or somebody has clicked on the empty desktop. " + done + LOOK_AT_IT)
        if seen.kind == "blind" and "screen grab failed" not in text:
            self._stop("I cannot see the screen, and I do not know why. " + done + LOOK_AT_IT)
        if seen.kind == "blind":
            self._stop("I cannot see the screen%s: Windows is asking something, or the PC is locked. %s%s" % (" any more" if tool else "", done, LOOK_AT_IT))
        return seen

    def _last(self):
        """go_on: the time of the last "go on"; it counts only while left is None. left: the program's count when we left the PC; None = not yet."""
        if self.last is not None:
            return self.last
        try:
            with open(self.last_file, encoding="utf-8") as f:
                d = json.load(f)
            return {"go_on": int(d["go_on"]), "left": None if d["left"] is None else int(d["left"])}
        except FileNotFoundError:
            return {"go_on": 0, "left": None}
        except (OSError, ValueError, KeyError, TypeError, OverflowError):
            return {"go_on": 0, "left": -9}  # nobody can read it: no wait for a person, and no count that fits

    def _remember(self, **what):
        new = {**self._last(), **what}
        try:
            with open(self.last_file, "w", encoding="utf-8") as f:
                json.dump(new, f)
            self.last = None
        except OSError:
            self.last = new

    def _ask(self):
        is_error, text = self.call("ControlStatus", {})
        try:
            d = {} if is_error else json.loads(text)
            return d["state"], int(d["generation"]), d.get("reason")
        except (ValueError, KeyError, TypeError):
            return "no answer", None, None

    def _who_has_it(self, ours=2):
        """The program's word for who has the PC, and its reason. "ready" is nobody now and nobody since we left; "changed" is nobody now, but
        somebody since. A hold is given back first. ours: the changes it stands for, 2 (taken and given back) for one of this turn. A turn
        never ends with a hold, so one that is there at its beginning (0) was left by an act that broke off, or is somebody else's."""
        left = self._last()["left"]
        state, count, why = self._ask()
        if state == "ai":
            self.call("ControlStatus", {"release": True})
            state, count, why = self._ask()
        else:
            ours = 0
        if state == "ready" and left is not None and count != left + ours:
            return "changed", why
        if state == "ready" and count != left:
            self._remember(left=count)
        return state, why

    def _nobody_at_work(self, tool=None, ours=2):
        """Asked before our look, after it, after the act (tool) and after the look behind it. After a "go on", which may have been typed on this
        very PC, it waits for the quiet seconds the program needs; once we have found the PC free, a person at work is a stop."""
        last = self._last()
        seconds = min(HANDS_WAIT, max(0, last["go_on"] + HANDS_WAIT - self.clock())) if last["left"] is None else 0
        state, why = self._who_has_it(ours)
        for _ in range(int(seconds) // 2):
            if state == "ready":
                break
            self.sleep(2)
            self._check()  # a stop that came meanwhile
            state, why = self._who_has_it()
        if state == "ready":
            return
        if self.numbers_only:
            self._check()  # a stop that came meanwhile gave the PC back, and it keeps its own words
        done = "My last step (%s) may have landed in the wrong place. " % tool if tool else "Nothing was pressed or typed. "
        if state in ("user", "takeover_pending"):
            self._stop("Somebody is working at the PC. " + done + OFF)
        if state == "changed":
            self._stop(("Somebody seems to have been at the PC while I worked; or it was locked for a moment, or the program there let go of it by itself. " if tool else
                        "Somebody seems to have been at the PC since my last step; or it was locked, a step of mine broke off, or the program there had a fault. ") + done + OFF)
        if state == "unavailable":
            self._look(tool)  # a lock that shows is said in better words
            because = "It says: %s. " % why if why and not self.numbers_only else "The PC is probably locked, or Windows is asking something. "
            self._stop("The program on the PC cannot work now. " + because + done + LOOK_AT_IT)
        if state == "disabled":
            self._stop("The program on the PC is set not to watch for people, so I cannot work beside one. %sSomebody has to change that setting ([control] enabled) and say \"go on\"." % done)
        self._stop("The program on the PC does not tell me whether somebody is at work (%s). %s%s" % (state, done, OFF))

    @contextlib.contextmanager
    def _at_the_pc(self):
        """One turn. A call that breaks off leaves the PC to the person at once; the error goes on to whoever called us."""
        with self._turn():
            self._check()
            try:
                yield
            except (Stopped, Failed):
                raise
            except Exception:
                with contextlib.suppress(Exception):
                    self.call("ControlStatus", {"release": True})
                raise

    def look(self):
        """After a "go on" it waits for the person's hands, as act does. Else it asks before and behind the look only to keep the count: in the
        program's setting "strict" a look takes the PC too. A person who was there is said before the next act. For numbers only there is no next
        act, and without a picture a look can succeed at a locked screen: there both answers are a stop."""
        with self._at_the_pc():
            if self.numbers_only or self._last()["left"] is None:
                self._nobody_at_work(ours=0)
            else:
                self._who_has_it(ours=0)
            seen = self._look()
            (self._nobody_at_work if self.numbers_only else self._who_has_it)()
            return seen

    def act(self, tool, args):
        with self._at_the_pc():
            self._nobody_at_work(ours=0)
            self._look()
            self._nobody_at_work()
            self._check()  # the look took a second or two, and a stop does not wait for our turn
            is_error, text = self.call(tool, args)
            self._stop_if_no_control(is_error, text, "my last step (%s) may be half done, " % tool)
            self._nobody_at_work(tool)
            self._look(tool)
            self._nobody_at_work(tool)
            if is_error:
                raise Failed(text)
            return text

    def go_on(self, who, words, said=None):
        """Lifts a stop, only with a person's name and their own words. said: when the person wrote them; a stop of that second or later stays."""
        if not who.strip() or not words.strip():
            raise ValueError("a stop is lifted only by a person: their name and their words")
        with self._turn():
            with self._at_the_note(), contextlib.suppress(FileNotFoundError):
                note = stop_note(self.stop_file)
                if said and note and said.replace(microsecond=0) <= note[0]:
                    raise TooOld("the message is not newer than the stop (%s)" % note[0].strftime("%Y-%m-%dT%H:%M:%SZ"))
                os.remove(self.stop_file)  # if this fails the stop holds, and the person hears of it
            self.stopped = None
            self._remember(go_on=int(self.clock()), left=None)  # whatever the person did there until now is no surprise
            with contextlib.suppress(OSError):
                self._note(who=who, words=words)
