"""gc windows-hands: an assistant's hands on ONE Windows PC that nobody else uses while it works, with made-up data only.
Every look and every act goes through careful.py. Runs on macOS and Linux with Python 3.9 or newer, nothing to install."""
import argparse
import contextlib
import http.client
import ipaddress
import json
import os
import re
import sys
from datetime import datetime, timedelta, timezone

import careful
import eyes
import road
import sheet
import wire

FAILED, STOPPED, WRONG_WINDOW, NOT_SAFE = 6, 7, 8, 9
PICTURES_KEPT = 20
IDLE_SECONDS = 30.0
PORT = 8000  # where the program listens on the PC, its own default
NOT_BEGUN = "1970-01-01T00:00:00Z"  # older than any message: the request may have come before the set-up
TASK, WRONG_FIELD = "task.json", "wrong-field.json"
NOTHING_COPIED = "windows-hands: nothing was copied"
OFFICE = [ipaddress.ip_network(n) for n in ("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16")]
PLAIN = re.compile(r"[A-Za-z0-9][A-Za-z0-9._-]*")
STEPS = {"click": 2, "type": 3, "empty": 2, "key": 1, "front": 0}  # a step's name and how many words follow it
KEYS = {"tab", "shift+tab", "up", "down", "left", "right", "home", "end", "pageup", "pagedown"}  # they move and change nothing; others a person names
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
    """What the person's request brought along: texts that must stand on the screen, and keys that may be pressed beside the ones that only move."""
    return read_json(folder, TASK, {"expect": [], "keys": []})


class Eye:
    """What careful.py calls. It keeps the newest look, and lets no act through while the window in front is not an agreed one or the words
    that mark the made-up data cannot be read on the screen. careful.py looks right before every act, so the look is never an old one."""

    def __init__(self, line, windows, demo, expect=()):
        self.line, self.windows, self.demo, self.expect = line, windows, demo, expect
        self.front, self.text, self.picture, self.scale = None, "", None, 1.0

    def check(self):
        if not self.front or not self.front.name.startswith(tuple(self.windows)):
            raise WrongWindow("Another window than the agreed ones is in front. I show and touch nothing of it.")
        if self.demo not in self.text:
            raise NotSafe("The words that mark the made-up data (%s) are not on the screen." % self.demo)

    def __call__(self, tool, args):
        if tool not in ("Snapshot", "ControlStatus") and args.get("mode") != "switch":
            self.check()
        if tool in ("Type", "Shortcut") and not all(e in self.text for e in self.expect):  # a click is free: it may be what opens the record
            raise NotSafe("A text that has to stand on the screen for this task is not there (%s)." % ", ".join(e for e in self.expect if e not in self.text))
        error, text, picture = self.line.call(tool, {"use_vision": True} if tool == "Snapshot" else args)
        if tool == "Snapshot":
            self.text, self.picture = careful.plain(text), picture
            self.front = None if error else careful.front_window(self.text)
            m = re.search(r"Coordinate Scale: ([\d.]+)", text)
            self.scale = float(m.group(1)) if m else 1.0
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


def never(chord):
    """Keys that no request can allow: they leave the agreed window, or they are letters, which only "type" writes."""
    keys = set(chord.split("+"))
    return bool(len(chord) < 2 or "win" in keys or ("alt" in keys and keys & {"tab", "esc", "escape"}) or ("ctrl" in keys and keys & {"esc", "escape"}))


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
        if name == "type" and (not a[2] or re.search(r"[\x00-\x1f\x7f]", a[2])):
            raise SystemExit("REFUSED, nothing was done: a text of one line, without tabs, and not an empty one.")
        if name == "type" and len(a[2]) > LETTERS:
            raise SystemExit("REFUSED, nothing was done: %d letters at most in one text." % LETTERS)
        if name == "empty" and w:
            raise SystemExit("REFUSED, nothing was done: empty is the last step of its call. Look whether the field is empty, then type.")
        if name == "key" and (never(plain_chord(a[0])) or plain_chord(a[0]) not in KEYS | set(keys)):
            raise SystemExit("REFUSED, nothing was done: the person's request does not name the key %s (gc windows-hands go-on --help)." % a[0])
        steps.append((name, a))
    if len(steps) > STEPS_IN_ONE_GO:
        raise SystemExit("REFUSED, nothing was done: %d steps at most in one call, then a look." % STEPS_IN_ONE_GO)
    return steps


def do_step(folder, c, eye, name, a):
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
        ours = read_json(folder, WRONG_FIELD, {})
        if ours.get("at") != a[:2]:
            raise NotTyped("may only be emptied when the last type went wrong there, at the same X and Y")
        c.act("Clipboard", {"mode": "set", "text": NOTHING_COPIED})
        c.act("Click", {"loc": at})
        press("home", "shift+end")
        if copied() != ours["held"]:
            raise NotTyped("does not hold any more what the last type left there, so it was not emptied")
        press("delete")
        forget(folder, WRONG_FIELD)
        return
    c.act("Clipboard", {"mode": "set", "text": NOTHING_COPIED})
    c.act("Click", {"loc": at})
    press("home", "shift+end")
    if copied() is not None:
        raise NotTyped("is not empty, so nothing was typed there")
    c.act("Type", {"loc": at, "text": a[2]})
    press("shift+home")
    held = copied()
    if held is None:
        raise NotAsTyped("cannot be copied, so nobody has compared it")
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
    eye = Eye(line, s["windows"], s["demo"], t["expect"])
    c, done = caller(folder, eye), 0
    try:
        c.look()
        for name, a in steps:
            do_step(folder, c, eye, name, a)
            done += 1
        if steps:
            c.look()
        show(folder, eye)
        return 0
    except careful.Stopped as e:
        eyes.words("STOPPED after %d of %d steps: %s" % (done, len(steps), e))
        return STOPPED
    except careful.Failed as e:
        eyes.words("Step %d of %d FAILED, the rest was not done: %s" % (done + 1, len(steps), str(e)[:300]))
        return FAILED
    except (NotTyped, NotAsTyped) as e:
        eyes.words("Step %d of %d: the field %s. The rest was not done. Look at the picture." % (done + 1, len(steps), e))
        with contextlib.suppress(WrongWindow, NotSafe):
            show(folder, eye)
        return FAILED
    except WrongWindow as e:
        eyes.words("%s %d of %d steps were done." % (e, done, len(steps)))
        return WRONG_WINDOW
    except NotSafe as e:  # it may be the real data: only a person lifts this
        c.stop("%s I have stopped after %d of %d steps. %s" % (e, done, len(steps), careful.LOOK_AT_IT))
        eyes.words("STOPPED: %s" % stop_note(folder)[1])
        return STOPPED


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
    old = os.path.join(folder, road.KNOWN)
    if os.path.exists(old):
        before = settings(folder)
        road.Road(folder, before["host"], before["user"], before["port"]).close()
        os.remove(old)  # the print is read out again: it may be another PC
    s = {"host": a.host, "user": a.user, "port": PORT, "from_mac": a.from_mac, "windows": a.window, "demo": a.demo,
         "alone_and_made_up": {"who": a.who, "words": a.words, "at": careful.now()}}
    if not stop_note(folder):  # a stop that is there stays, with its time: a new set-up is nobody's go on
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
        said = datetime.fromisoformat(a.when.replace("Z", "+00:00"))
        if said.tzinfo is None:
            raise ValueError
    except ValueError:
        raise SystemExit("REFUSED: --when is the time of the person's message, with its zone, like 2026-12-25T09:00:02Z.")
    if not a.who.strip() or not a.words.strip():
        raise SystemExit("REFUSED: a person's name and their own words, please.")
    if said > datetime.now(timezone.utc) + timedelta(minutes=1):
        raise SystemExit("REFUSED: that message is from the future.")
    keys = [plain_chord(k) for k in a.key]
    if any(never(k) for k in keys) or any(not e.strip() for e in a.expect):
        raise SystemExit("REFUSED: --key is no letter and no key that leaves the window, and --expect is not empty.")
    connect(folder, s)
    # after a stop the texts of the task still hold, because they protect; the keys are a permission and are named anew each time
    before = task(folder)
    t = {"expect": a.expect or (before["expect"] if stop_note(folder) else []), "keys": keys}
    write_json(folder, TASK, t)  # before the stop is lifted: nothing may work with the keys of the request before
    try:
        caller(folder, no_call).go_on(a.who, a.words, said)
    except careful.TooOld as e:
        write_json(folder, TASK, before)
        raise SystemExit("REFUSED, still stopped: %s. Only a person who knows of the stop can lift it." % e)
    print("It may work, in the words of %s. Has to stand on the screen before anything is typed: %s. Keys beside the ones that only move: %s."
          % (a.who, ", ".join(t["expect"]) or "nothing named", ", ".join(t["keys"]) or "none"))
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
    caller(folder, no_call).stop("The work on this PC has ended. A new set-up begins it again.")
    s = settings(folder)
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
    q.add_argument("--demo", help="words that stand on the screen only with the made-up data")
    q.add_argument("--who", help="the person who says that nobody else uses the PC and that its data is made up")
    q.add_argument("--words", help="that person's own words")
    q.add_argument("--print", help="the line SHA256:... that the person at the PC reads out")
    v.add_parser("state", help="what is set, whether it may work, who has the PC")
    v.add_parser("look", help="one picture")
    q = v.add_parser("do", help="steps in order, then one picture")
    q.add_argument("steps", nargs=argparse.REMAINDER, help="click X Y | type X Y TEXT | empty X Y | key CHORD | front")
    q = v.add_parser("go-on", help="a person's request, or their go on after a stop")
    q.add_argument("--who", required=True)
    q.add_argument("--words", required=True, help="the person's own words, as written")
    q.add_argument("--when", required=True, help="the time of the person's message, with its zone")
    q.add_argument("--expect", action="append", default=[], help="a text that has to stand on the screen before anything is typed; again for each")
    q.add_argument("--key", action="append", default=[], help="a key the request allows, like enter or ctrl+s; again for each")
    q = v.add_parser("stop", help="stop now; anybody may")
    q.add_argument("--who", default="Somebody")
    v.add_parser("end", help="close the road for good and say what comes off the PC")
    return p


def main(words):
    a = arguments().parse_args(words)
    os.umask(0o077)  # everything written here is for this user alone
    folder = home()
    try:
        if a.verb == "look":
            return work(folder, [])
        if a.verb == "do":
            if not a.steps:
                raise SystemExit("REFUSED: no steps. gc windows-hands do --help")
            return work(folder, a.steps)
        return {"setup": set_up, "state": state, "go-on": go_on, "stop": stop, "end": end}[a.verb](folder, a)
    except (NotSafe, road.NoRoad) as e:
        print("NOTHING WAS DONE: %s" % e)
        return NOT_SAFE
    except BROKEN as e:
        eyes.words("THE LINE BROKE, look before anything else: %s" % (str(e) or type(e).__name__))
        return NOT_SAFE


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
