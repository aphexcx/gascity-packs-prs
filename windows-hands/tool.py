"""gc windows-hands: an assistant's hands on ONE Windows PC that nobody else uses while it works, with made-up data only.
Every look and every act goes through careful.py. Runs on macOS and Linux with Python 3.9 or newer, nothing to install."""
import argparse
import contextlib
import fcntl
import http.client
import io
import ipaddress
import json
import os
import re
import sys
from datetime import datetime, timedelta, timezone

import careful
import count as numbers
import eyes
import road
import sheet
import strip
import wire

FAILED, STOPPED, WRONG_WINDOW, NOT_SAFE = 6, 7, 8, 9
PICTURES_KEPT = 20
IDLE_SECONDS = 30.0
PORT = 8000  # where the program listens on the PC, its own default
NOT_BEGUN = "1970-01-01T00:00:00Z"  # older than any message: the request may have come before the set-up
TASK, WRONG_FIELD = "task.json", "wrong-field.json"
CARET = 4  # so many columns of the screen a blinking caret may change
NOTHING_COPIED = "windows-hands: nothing was copied"
OFFICE = [ipaddress.ip_network(n) for n in ("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16")]
PLAIN = re.compile(r"[A-Za-z0-9][A-Za-z0-9._-]*")
CONTROL = re.compile(r"[\x00-\x1f\x7f-\x9f\u2028\u2029]")  # line breaks of every kind, tabs and the like
ENDED = "The work on this PC has ended. A new set-up begins it again."
STEPS = {"click": 2, "type": 3, "empty": 2, "key": 1, "front": 0}  # a step's name and how many words follow it
KEYS = {"tab", "shift+tab"}  # they need no request. Arrows, home and end do: they change a drop-down, a slider or a date
NAMED = KEYS | {"enter", "esc", "delete", "backspace", "up", "down", "left", "right", "home", "end", "pageup", "pagedown", "ctrl+s", "ctrl+n", "ctrl+f", "ctrl+z",
                "ctrl+enter", "ctrl+tab", "ctrl+shift+tab"} | {"f%d" % n for n in range(1, 13)}  # what a request can name; nothing else is ever pressed
LETTERS = 200  # after 30 seconds the program lets go of the PC in the middle of a text
STEPS_IN_ONE_GO = 6  # a form can move its fields while it is filled, so the eyes look again after each small group


BROKEN = (OSError, http.client.HTTPException, ValueError, wire.Refused, careful.Busy)  # ValueError: an answer that is no JSON


class NotSafe(Exception):
    """The PC or its program is not set as it has to be."""


class WrongWindow(Exception):
    """Another window than the agreed ones is in front."""


class NotTyped(Exception):
    """Nothing was typed: the field holds something already."""


class NotAsTyped(Exception):
    """The field does not hold exactly what was typed."""


@contextlib.contextmanager
def alone(folder):
    """One look, do or go-on at a time: careful.py takes turns act by act, and between the proof of an empty field and the typing nobody else may
    click. And no go-on lifts a stop that a running do has not seen yet. A stop never waits here."""
    with open(os.path.join(folder, "do.lock"), "a") as f:
        try:
            fcntl.flock(f, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            raise NotSafe("Another look, do or go-on, or a count, is running on this PC. Wait until it has ended.")
        yield


def home():
    folder = os.environ.get("GC_PACK_STATE_DIR")
    if not folder:
        raise SystemExit("Run this through gc: gc windows-hands ...")
    os.makedirs(folder, mode=0o700, exist_ok=True)
    os.chmod(folder, 0o700)
    return folder


def read_json(folder, name, without):
    try:
        with open(os.path.join(folder, name), encoding="utf-8") as f:
            return json.load(f)
    except FileNotFoundError:
        return without
    except ValueError:
        raise NotSafe("The file %s in this pack's folder cannot be read. Somebody has to look at it." % name)


def write_json(folder, name, what):
    path = os.path.join(folder, name)
    with open(path + ".new", "w", encoding="utf-8") as f:
        json.dump(what, f, indent=1)
    os.replace(path + ".new", path)


def forget(folder, *names):
    for name in names:
        with contextlib.suppress(FileNotFoundError):
            os.remove(os.path.join(folder, name))


def settings(folder):
    s = read_json(folder, "settings.json", None)
    if not s:
        raise NotSafe("No PC has been set up here. A person begins with: gc windows-hands setup --help")
    return s


def task(folder):
    """What the person's request brought along: texts that must stand in the window in front, and keys that may be pressed beside Tab."""
    return read_json(folder, TASK, {"expect": [], "title": [], "keys": []})


class Eye:
    """What careful.py calls. It keeps the newest look, and lets no act through while the window in front is not an agreed one or the words
    that mark the made-up data cannot be read in it. careful.py looks right before every act, so the look is never an old one."""

    def __init__(self, line, windows, demo, expect=(), title=()):
        self.line, self.windows, self.demo, self.expect, self.title = line, windows, demo, expect, title
        self.front, self.text, self.picture, self.scale = None, "", None, 1.0  # text: only what belongs to the window in front
        self.screen, self.strip = (0, 0), None  # how large the first screen is; the newest picture of one line of it
        self.writes = False  # a step that types, empties or presses a key: each of its acts needs the texts of the task, its first click too
        self.acts = self.before = 0  # how often something was clicked, typed or pressed, and how often before the step that is under way

    def check(self):
        if not self.front or not self.front.name.startswith(tuple(self.windows)):
            raise WrongWindow("Another window than the agreed ones is in front, so there is no picture.")
        if self.demo not in self.text:
            raise NotSafe("The words that mark the made-up data (%s) cannot be read in the window in front." % self.demo)

    def __call__(self, tool, args):
        if tool not in ("Snapshot", "ControlStatus") and args.get("mode") != "switch":
            self.check()
            missing = [e for e in self.expect if e not in self.text] + [e for e in self.title if e not in self.front.name]
            if missing and self.writes:  # a step that only clicks is free: it may be what opens the record
                raise NotSafe("A text that has to stand in the window in front for this task is not there (%s)." % ", ".join(missing))
        self.acts += tool in ("App", "Click", "Shortcut", "Type")
        error, text, picture = self.line.call(tool, {"use_vision": True} if tool == "Snapshot" else args)
        if tool == "Snapshot":
            whole, self.picture = careful.plain(text), picture
            self.front = None if error else careful.front_window(whole)
            self.text = careful.own_words(whole, self.front) if self.front else ""
            head = whole.partition("Active Desktop:")[0]  # below it stand titles, and a title can say anything
            m = re.search(r"\(0,0,(\d+),(\d+)\) primary", head)
            self.screen = (int(m.group(1)), int(m.group(2))) if m else (0, 0)
            m = re.search(r"Coordinate Scale: ([\d.]+)", head)
            self.scale = float(m.group(1)) if m else 1.0
        if tool == "Screenshot":
            self.strip = picture
        return error, text


def connect(folder, s):
    """The line to the program on the PC, once the program is seen to be set as it has to be."""
    line = wire.Wire(road.Road(folder, s["host"], s["user"], s["port"]).open(), s["port"])
    strong = wire.STRONG & line.tools()
    if strong:
        raise NotSafe("The program on the PC offers %s. They have to be switched off there first (the sheet, part 2)." % ", ".join(sorted(strong)))
    error, text, _ = line.call("ControlStatus", {})
    try:
        now = {} if error else json.loads(text)
    except ValueError:
        now = {}
    if (now.get("enabled"), now.get("policy"), now.get("idle_timeout_seconds")) != (True, "strict", IDLE_SECONDS):
        raise NotSafe('The program on the PC does not watch for people as it has to: "strict" and 30 seconds (the sheet, part 2).')
    return line, now


def no_call(tool, args):
    raise ConnectionError("no way to the PC")


def caller(folder, call):
    return careful.Careful(call, lambda line: None, os.path.join(folder, "stopped.json"))


def stop_note(folder):
    return careful.stop_note(os.path.join(folder, "stopped.json"))


def plain_chord(chord):
    return chord.lower().replace(" ", "")


def read_steps(words, keys):
    """The words of the command line as steps. A word that does not fit is refused before anything is done."""
    steps, w = [], list(words)
    while w:
        name = w.pop(0)
        if name not in STEPS or len(w) < STEPS[name]:
            raise SystemExit("REFUSED, nothing was done: %r is no step, or something is missing behind it." % name)
        a, w = w[:STEPS[name]], w[STEPS[name]:]
        if name in ("click", "type", "empty"):
            if not (a[0].isdigit() and a[1].isdigit()):
                raise SystemExit("REFUSED, nothing was done: %s needs two numbers, X and Y of the last picture." % name)
            a[:2] = int(a[0]), int(a[1])
        if name == "type" and (not a[2] or CONTROL.search(a[2])):
            raise SystemExit("REFUSED, nothing was done: a text of one line, without tabs, and not an empty one.")
        if name == "type" and len(a[2]) > LETTERS:
            raise SystemExit("REFUSED, nothing was done: %d letters at most in one text." % LETTERS)
        if name == "empty" and w:
            raise SystemExit("REFUSED, nothing was done: empty is the last step of its call. Look whether the field is empty, then type.")
        if name == "key" and plain_chord(a[0]) not in KEYS | set(keys):
            raise SystemExit("REFUSED, nothing was done: the person's request does not name the key %s (gc windows-hands go-on --help)." % a[0])
        steps.append((name, a))
    if len(steps) > STEPS_IN_ONE_GO:
        raise SystemExit("REFUSED, nothing was done: %d steps at most in one call, then a look." % STEPS_IN_ONE_GO)
    return steps


def how_far(eye, done, steps):
    half = ", step %d may be half done" % (done + 1) if eye.acts > eye.before else ""
    return "%d of %d steps were done%s." % (done, len(steps), half) if steps else ""


def do_step(folder, c, eye, ours, name, a):
    """ours: the note of the do right before this one, when its last typing went wrong."""
    eye.writes = name in ("type", "empty", "key")

    def press(*chords):
        for chord in chords:
            c.act("Shortcut", {"shortcut": chord})

    def copied():
        press("ctrl+c")
        text = c.act("Clipboard", {"mode": "get"}).replace("\r\n", "\n")
        return None if NOTHING_COPIED in text else text[len("Clipboard content:\n"):]

    if name == "front":
        c.act("App", {"mode": "switch", "name": eye.windows[0]})
        return
    if name == "key":
        press(plain_chord(a[0]))
        return
    at = [round(a[0] * eye.scale), round(a[1] * eye.scale)]
    if name == "click":
        c.act("Click", {"loc": at})
        return
    if name == "empty":  # the program's own "clear" does nothing in a field that it cannot read, and says so only in passing
        if ours.get("at") != a[:2]:
            raise NotTyped("may only be emptied by the very next do after a type that went wrong there, at the same X and Y")
        c.act("Clipboard", {"mode": "set", "text": NOTHING_COPIED})
        c.act("Click", {"loc": at})
        press("home", "shift+end")
        if copied() != ours["held"]:
            raise NotTyped("does not hold any more what the last type left there, so it was not emptied")
        press("delete")
        return

    def line_of_the_field():
        c.act("Screenshot", {"region": [0, max(at[1] - 10, 0), eye.screen[0], min(at[1] + 10, eye.screen[1])]})
        return eye.strip

    if not (at[0] < eye.screen[0] and at[1] < eye.screen[1]):
        raise NotTyped("lies outside the first screen, where nobody can see whether it is empty, so nothing was typed there")
    # Empty has to be proved. That nothing can be copied is no proof: a password box gives nothing away either. So all of it is selected, and
    # the picture of its line must not change: what is there would show as selected.
    c.act("Clipboard", {"mode": "set", "text": NOTHING_COPIED})
    c.act("Click", {"loc": at})
    press("home")
    before = line_of_the_field()
    press("shift+end")
    try:
        changed = strip.changed_columns(before, line_of_the_field())
    except ValueError:
        raise NotTyped("cannot be seen well enough to say that it is empty, so nothing was typed there")
    if copied() is not None or changed > CARET:
        raise NotTyped("is not empty, so nothing was typed there")
    c.act("Type", {"loc": at, "text": a[2]})
    press("end", "shift+home")  # to the end first: some fields complete by themselves what is typed
    held = copied()
    if held is None:
        raise NotAsTyped("cannot be copied, so nobody has compared it")
    if len(held) > len(a[2]):  # a form can move between the proof and the typing, which clicks again: then somebody's letters stand there with ours
        raise NotAsTyped("holds more than what was typed. Only a person may empty it")
    if held != a[2]:
        write_json(folder, WRONG_FIELD, {"at": a[:2], "held": held})
        raise NotAsTyped("does not hold exactly what was typed")


def show(folder, eye):
    """Writes the picture of the last look for the eyes. Only the newest ones are kept."""
    eye.check()
    if not eye.picture:
        raise NotSafe("The look came without a picture.")
    pictures = os.path.join(folder, "pictures")
    os.makedirs(pictures, mode=0o700, exist_ok=True)
    path = os.path.join(pictures, datetime.now(timezone.utc).strftime("%Y%m%dT%H%M%S.%fZ") + ".png")
    with open(path, "xb") as f:
        f.write(eye.picture)
    for old in sorted(os.listdir(pictures))[:-PICTURES_KEPT]:
        os.remove(os.path.join(pictures, old))
    eyes.picture(path)


def work(folder, words):
    """look and do: a look first, then the steps, then a look for the eyes."""
    s, t = settings(folder), task(folder)
    steps = read_steps(words, t["keys"])
    note = stop_note(folder)
    if note:
        eyes.words("STOPPED, nothing was done: " + note[1])
        return STOPPED
    line, _ = connect(folder, s)
    eye = Eye(line, s["windows"], s["demo"], t["expect"], t["title"])
    c, done = caller(folder, eye), 0
    ours = read_json(folder, WRONG_FIELD, {}) if steps else {}
    if steps:
        forget(folder, WRONG_FIELD)  # it is good for the very next do and never again: later the same words there may be somebody's
    try:
        c.look()
        for name, a in steps:
            do_step(folder, c, eye, ours, name, a)
            done, eye.before = done + 1, eye.acts
        if steps:
            c.look()
        show(folder, eye)
        return 0
    except careful.Stopped as e:
        eyes.words("STOPPED. %s %s" % (how_far(eye, done, steps), e))
        return STOPPED
    except careful.Failed as e:
        eyes.words("Step %d of %d FAILED and may be half done, the rest was not done: %s" % (done + 1, len(steps), str(e)[:300]))
        return FAILED
    except (NotTyped, NotAsTyped) as e:
        eyes.words("Step %d of %d: the field %s. The rest was not done. Look at the picture." % (done + 1, len(steps), e))
        with contextlib.suppress(WrongWindow, NotSafe):
            show(folder, eye)
        return FAILED
    except WrongWindow as e:
        eyes.words("%s %s %s" % (e, "My last step may have landed in it." if eye.acts else "I touched nothing of it.", how_far(eye, done, steps)))
        return WRONG_WINDOW
    except NotSafe as e:  # it may be the real data: only a person lifts this
        line = "%s I have stopped. %s %s" % (e, how_far(eye, done, steps), careful.LOOK_AT_IT)
        c.stop(line)
        if not stop_note(folder):
            line += " THIS STOP could not be written down here, so the next call knows nothing of it: switch the program off at the PC."
        eyes.words("STOPPED: " + line)
        return STOPPED


STOPPED_BEFORE = "STOPPED, nothing was counted. gc windows-hands state says why."


class Unseen:
    """What careful.py calls for a count: a look without a picture. Its text is kept here for the numbers and goes nowhere else."""

    def __init__(self, line):
        self.line, self.text = line, ""

    def __call__(self, tool, args):
        error, text, _ = self.line.call(tool, {"use_vision": False} if tool == "Snapshot" else args)
        if tool == "Snapshot":
            self.text = careful.plain(text)
        return error, text


def count(folder, a):
    """One look, and one line of numbers. Nothing of the screen may stand in what this says or writes down, so it passes on no words but fixed ones:
    not those of a stop from before, nor those in which the program refuses. That is why its line does not leave through eyes.py."""
    words = [w if isinstance(w, str) else "" for w in a.field]  # Python 3.9 makes an empty list of the word --
    if any(not w or w != w.strip() or CONTROL.search(w) for w in words) or len(set(words)) < len(words):
        raise SystemExit("REFUSED, nothing was done: one line of text behind each --field, not an empty one, none twice, and no blank at its ends.")
    s = settings(folder)
    with alone(folder):
        if stop_note(folder):
            print(STOPPED_BEFORE)
            return STOPPED
        try:
            line, _ = connect(folder, s)
            eye = Unseen(line)
            c = caller(folder, eye)
            c.numbers_only = True
            c.look()
            if not careful.front_window(eye.text).name.startswith(tuple(s["windows"])):
                print("Another window than the agreed ones is in front, so nothing was counted.")
                return WRONG_WINDOW
            print(numbers.line(eye.text, words, a.form_empty))
            return 0
        except careful.StoppedBefore:
            print(STOPPED_BEFORE)
            return STOPPED
        except careful.Stopped as e:
            print("STOPPED, nothing was counted. %s" % e)
            return STOPPED
        except numbers.NotCounted as e:
            print("NOT COUNTED: %s" % e)
            return FAILED
        except BROKEN:
            print("THE LINE BROKE, nothing was counted. Somebody has to look at the PC and its program.")
            return NOT_SAFE


def set_up(folder, a):
    if a.print:
        s = settings(folder)
        road.Road(folder, s["host"], s["user"], s["port"]).pin(a.print)
        connect(folder, s)
        print("The road is open, the PC is the right one, and its program is set as it has to be.")
        print("Nothing works there yet: it begins with a person's request (gc windows-hands go-on --help).")
        return 0
    missing = [n for n in ("host", "user", "from_mac", "window", "demo", "who", "words") if not getattr(a, n)]
    if missing:
        raise SystemExit("REFUSED, nothing was written: missing " + ", ".join("--" + n.replace("_", "-") for n in missing))
    for name in ("host", "from_mac"):
        try:
            address = ipaddress.ip_address(getattr(a, name))
        except ValueError:
            raise SystemExit("REFUSED: --%s has to be an address in numbers, like 192.168.1.40." % name.replace("_", "-"))
        if not any(address in net for net in OFFICE):
            raise SystemExit("REFUSED: %s is no address of an office's own network. This pack goes over no other road." % address)
    if not PLAIN.fullmatch(a.user):
        raise SystemExit("REFUSED: --user has to be the plain name of a Windows user on that PC.")
    if min(len(w.strip()) for w in a.window + [a.demo, a.who, a.words]) < 2:
        raise SystemExit("REFUSED: a window's title, --demo, --who and --words cannot be empty.")
    if any(CONTROL.search(w) for w in a.window + [a.demo, a.who, a.words]):
        raise SystemExit("REFUSED: a window's title, --demo, --who and --words are one line each, without tabs. They go into the sheet.")
    old = os.path.join(folder, road.KNOWN)
    if os.path.exists(old):
        before = settings(folder)
        road.Road(folder, before["host"], before["user"], before["port"]).close()
        os.remove(old)  # the print is read out again: it may be another PC
    s = {"host": a.host, "user": a.user, "port": PORT, "from_mac": a.from_mac, "windows": a.window, "demo": a.demo,
         "alone_and_made_up": {"who": a.who, "words": a.words, "at": careful.now()}}
    note = stop_note(folder)
    if not note or note[1] == ENDED:  # any other stop that is there stays, with its time: a new set-up is nobody's go on
        write_json(folder, "stopped.json", {"at": NOT_BEGUN, "line": "Nobody has asked for anything yet. A person's request begins the work."})
    write_json(folder, "settings.json", s)
    forget(folder, TASK, WRONG_FIELD)
    path = os.path.join(folder, "for-the-pc.md")
    with open(path, "w", encoding="utf-8") as f:
        f.write(sheet.for_the_pc(s, road.public_key(folder)))
    print("The sheet for the person at the PC: " + path)
    print("It holds no secret. When it is done, that person reads out one line that begins with SHA256: Then: gc windows-hands setup --print LINE")
    return 0


def state(folder, a):
    s = settings(folder)
    print("PC %s, windows that may be in front: %s, made-up data marked by: %s" % (s["host"], " / ".join(s["windows"]), s["demo"]))
    said = s["alone_and_made_up"]
    print('alone and made up: "%s" (%s, %s)' % (said["words"], said["who"], said["at"]))
    note = stop_note(folder)
    since = "" if not note or note[0].year == 1970 else " since " + note[0].strftime("%Y-%m-%d %H:%M UTC")
    eyes.words("stopped%s: %s" % (since, note[1]) if note else "may work: a person said go on")
    _, now = connect(folder, s)
    print("the road is open, the program is set as it has to be; who has the PC: " + str(now.get("state")))
    return 0


def go_on(folder, a):
    s = settings(folder)
    try:
        said = datetime.fromisoformat(re.sub(r"[zZ]$", "+00:00", re.sub(r"[.,]\d+", "", a.when)))  # Python 3.9 takes few forms of a second's parts
        if said.tzinfo is None:
            raise ValueError
    except ValueError:
        raise SystemExit("REFUSED: --when is the time of the person's message, with its zone, like 2026-12-25T09:00:02Z.")
    if not a.who.strip() or not a.words.strip():
        raise SystemExit("REFUSED: a person's name and their own words, please.")
    if said > datetime.now(timezone.utc) + timedelta(minutes=1):
        raise SystemExit("REFUSED: that message is from the future.")
    keys = [plain_chord(k) for k in a.key]
    if any(not e.strip() for e in a.expect + a.expect_title):
        raise SystemExit("REFUSED: --expect and --expect-title are not empty.")
    if not set(keys) <= NAMED:
        raise SystemExit("REFUSED: a request can name these keys and no others: " + ", ".join(sorted(NAMED - KEYS)))
    connect(folder, s)
    # after a stop the texts of the task still hold, because they protect; the keys are a permission and are named anew each time
    before, note = task(folder), stop_note(folder)
    kept = before if note and not a.expect and not a.expect_title else {"expect": a.expect, "title": a.expect_title}
    t = {"expect": kept["expect"], "title": kept["title"], "keys": keys}
    write_json(folder, TASK, t)  # before the stop is lifted: nothing may work with the keys of the request before
    forget(folder, WRONG_FIELD)  # whatever stands there now, a person has seen it
    try:
        caller(folder, no_call).go_on(a.who, a.words, said)
    except (careful.TooOld, careful.Busy, OSError) as e:
        if bool(stop_note(folder)) == bool(note):  # it changed nothing, so the task before stands
            write_json(folder, TASK, before)
        if isinstance(e, careful.TooOld):
            raise SystemExit("REFUSED, still stopped: %s. Only a person who knows of the stop can lift it." % e)
        raise
    print("It may work, in the words of %s. Has to stand in the window before anything is typed: %s. Keys beside tab and shift+tab: %s."
          % (a.who, ", ".join(t["expect"] + ["%s (in the title)" % e for e in t["title"]]) or "nothing named", ", ".join(t["keys"]) or "none"))
    return 0


def stop(folder, a):
    line = None
    c = caller(folder, lambda tool, args: line.call(tool, args)[:2])
    c.stop("%s said stop. %s" % (a.who, careful.OFF))  # the note first: it holds whatever happens to the line
    if not stop_note(folder):
        raise NotSafe("The stop could not be written down here. Switch the program off at the PC.")
    try:
        line, _ = connect(folder, settings(folder))
        line.call("ControlStatus", {"release": True})
        print("Stopped.")
    except (NotSafe, road.NoRoad, *BROKEN):
        print("Stopped here: nothing more goes to the PC. It could not be reached to give it back.")
    return 0


def end(folder, a):
    s = settings(folder)
    if not stop_note(folder):  # a person's stop stays as it is, also over the end and a new set-up
        caller(folder, no_call).stop(ENDED)
    road.Road(folder, s["host"], s["user"], s["port"]).close()
    pictures = os.path.join(folder, "pictures")
    for name in os.listdir(pictures) if os.path.isdir(pictures) else []:
        os.remove(os.path.join(pictures, name))
    forget(folder, road.KEY, road.KEY + ".pub", road.KNOWN, TASK, WRONG_FIELD)
    path = os.path.join(folder, "off-the-pc.md")
    with open(path, "w", encoding="utf-8") as f:
        f.write(sheet.off_the_pc())
    print("The road is closed, its key and all pictures are gone from this machine.")
    print("The last part is for the person at the PC: " + path)
    return 0


def arguments():
    p = argparse.ArgumentParser(prog="gc windows-hands")
    v = p.add_subparsers(dest="verb", required=True)
    q = v.add_parser("setup", help="a person sets up the one PC")
    q.add_argument("--host", help="the PC's address in the office's network")
    q.add_argument("--user", help="the Windows user the program runs as")
    q.add_argument("--from-mac", help="this machine's address in the office's network")
    q.add_argument("--window", action="append", help="how the title of a window begins that may be in front; again for each")
    q.add_argument("--demo", help="words that stand in that window only with the made-up data")
    q.add_argument("--who", help="the person who says that nobody else uses the PC and that its data is made up")
    q.add_argument("--words", help="that person's own words")
    q.add_argument("--print", help="the line SHA256:... that the person at the PC reads out")
    v.add_parser("state", help="what is set, whether it may work, who has the PC")
    v.add_parser("look", help="one picture")
    q = v.add_parser("count", help="numbers of what Windows gives as text of the window in front, no picture and no word of it")
    q.add_argument("--field", action="append", default=[], metavar="WORD",
                   help="what a person typed into a field of a made-up record: where it stands, without saying it; again for each")
    q.add_argument("--form-empty", action="store_true", help="a person says that the form in front is empty: how many edit fields show a value all the same")
    q = v.add_parser("do", help="steps in order, then one picture")
    q.add_argument("steps", nargs=argparse.REMAINDER, help="click X Y | type X Y TEXT | empty X Y | key CHORD | front")
    q = v.add_parser("go-on", help="a person's request, or their go on after a stop")
    q.add_argument("--who", required=True)
    q.add_argument("--words", required=True, help="the person's own words, as written")
    q.add_argument("--when", required=True, help="the time of the person's message, with its zone")
    q.add_argument("--expect", action="append", default=[], help="a text that has to stand in the window in front before anything is typed; again for each")
    q.add_argument("--expect-title", action="append", default=[], help="the same, in the title of that window")
    q.add_argument("--key", action="append", default=[], help="a key the request allows, one of a short list (gc windows-hands go-on --help); again for each")
    q = v.add_parser("stop", help="stop now; anybody may")
    q.add_argument("--who", default="Somebody")
    v.add_parser("end", help="close the road for good and say what comes off the PC")
    return p


def understood(words):
    """argparse repeats a word that it does not understand. For a count that can be the word of a field, so there it is not said."""
    hush = contextlib.redirect_stderr(io.StringIO()) if words[:1] == ["count"] else contextlib.nullcontext()
    try:
        with hush:
            return arguments().parse_args(words)
    except SystemExit as e:
        if e.code and words[:1] == ["count"]:
            print("REFUSED, nothing was done: count takes --field WORD, again for each, and --form-empty.", file=sys.stderr)
        raise


def main(words):
    a = understood(words)
    os.umask(0o077)  # everything written here is for this user alone
    folder = home()
    try:
        if a.verb == "do" and not a.steps:
            raise SystemExit("REFUSED: no steps. gc windows-hands do --help")
        if a.verb in ("look", "do", "go-on"):
            with alone(folder):
                return go_on(folder, a) if a.verb == "go-on" else work(folder, a.steps if a.verb == "do" else [])
        return {"setup": set_up, "state": state, "stop": stop, "end": end, "count": count}[a.verb](folder, a)
    except (NotSafe, road.NoRoad) as e:
        print("NOTHING WAS DONE: %s" % e)
        return NOT_SAFE
    except BROKEN as e:
        eyes.words("THE LINE BROKE, look before anything else: %s" % (str(e) or type(e).__name__))
        return NOT_SAFE


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
