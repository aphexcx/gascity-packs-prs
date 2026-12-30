#!/usr/bin/env -S python3 -I
"""teams-code.py: connect one named box to our Teams gateway. It gets the one-use code from the gateway and hands it to
that box in the same run.

  teams-code.py enrol BOX                     the plan; it opens no key, calls nobody and changes nothing
  teams-code.py enrol BOX --customer --live   does it once, for a customer's box (for one of our own: --ours)
  teams-code.py list                          the gateway's boxes: name, enrolled or not, when the last notification came

THE KEY THIS PROGRAM OPENS, the only one: ~/.config/citadel-mayor/teams/ADMIN_TOKEN, once in a run. It goes to
https://teams.dynasty.computer and nowhere else. It never goes to a box.

THE CODE is shown to nobody and stands in no file of this Mac. The box runner keeps the text of every command for good,
so the box makes a random mask first, and the text that is kept holds the code under that mask alone.
"""
import argparse
from collections import namedtuple
from contextlib import contextmanager
from datetime import datetime, timezone
import fcntl
import http.client
import json
import os
from pathlib import Path
import re
import shlex
import signal
import stat
import subprocess
import sys
import time
from urllib.error import HTTPError
from urllib.request import HTTPRedirectHandler, ProxyHandler, Request, build_opener

GATEWAY = "https://teams.dynasty.computer"
TOKEN = Path.home() / ".config/citadel-mayor/teams/ADMIN_TOKEN"
FOLDER = Path.home() / ".config/teams-code"   # settings.json and log: no key is in either
SETTINGS = ("box_runner", "box_preamble", "boxes", "our_boxes")
WHOSE = {"customer": "a customer's box", "ours": "one of our own boxes"}
LETTERS = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"   # those of a code
NO_CODE = "No code was made, and the box got no key"
PAUSE = 5   # seconds between two looks at the gateway's list
ME = shlex.quote(os.path.abspath(sys.argv[0]))   # so that a command on the screen can be copied

Box = namedtuple("Box", "name number whose again owner_yes")


class Stop(Exception):
    """The act ends here. `stands` is what is so now, `then` the one next command. No key and no code is in any of them."""

    def __init__(self, words, stands=NO_CODE, then=""):
        super().__init__(words)
        self.stands, self.then = stands, then


class Refused(Stop):
    """The gateway said no, so it did nothing."""


# -- keys, and what is said ---------------------------------------------------------------------------

_keys = set()


def hide(value):
    _keys.add(value)
    return value


def scrub(text):
    for key in _keys:
        text = text.replace(key, "(a key)")
    return text


def say(text="", out=None):
    print(scrub(text), file=out or sys.stdout, flush=True)


def on_one_line(text):
    return " ".join("".join(c if c.isprintable() else " " for c in scrub(str(text))).split())


def foreign(text):
    """Words of another program or server, fit to be shown: no key, no long run of signs that might be one."""
    return re.sub(r"[A-Za-z0-9_+/=.-]{24,}", "(...)", on_one_line(text))[:600].rstrip(".")


def open_token():
    """The file is looked at once it is open, so that what was looked at is what is read."""
    try:
        with os.fdopen(os.open(TOKEN, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)) as file:
            about = os.fstat(file.fileno())
            if not stat.S_ISREG(about.st_mode) or about.st_mode & 0o077 or about.st_uid != os.getuid():
                raise Stop(f"{TOKEN} must be a file that only you can read (600)")
            value = file.read(4097).strip()
    except (OSError, UnicodeError):
        raise Stop(f"cannot read {TOKEN}") from None
    if not re.fullmatch(r"[!-~]{16,4096}", value):
        raise Stop(f"what {TOKEN} holds is not one key")
    return hide(value)


# -- the gateway ----------------------------------------------------------------------------------------


class NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, *args):
        return None   # the key goes to the address it was meant for, or nowhere


OPENER = build_opener(ProxyHandler({}), NoRedirect)


def outside(request):
    return request   # the tests put their stand-in here


class Gateway:
    def __init__(self):
        self.key = open_token()

    def ask(self, method, path, body=None):
        request = Request(GATEWAY + path, data=None if body is None else json.dumps(body).encode(), method=method,
                          headers={"User-Agent": "teams-code/1", "Accept": "application/json", "Content-Type": "application/json"})
        request.add_unredirected_header("Authorization", "Bearer " + self.key)
        try:
            try:
                answer = OPENER.open(outside(request), timeout=30)
            except HTTPError as refused:
                answer = refused
            with answer:
                status, text = answer.status, answer.read(8_000_000).decode("utf-8", "replace")
        except (OSError, http.client.HTTPException):
            raise Stop("the gateway did not answer") from None
        try:
            parsed = json.loads(text)
        except ValueError:
            parsed = None
        parsed = parsed if isinstance(parsed, dict) else {}
        if status == 200:
            return parsed
        why = f"the gateway refused {method} {path} (HTTP {status}{', ' + foreign(parsed['error']) if parsed.get('error') else ''})"
        if status == 401:
            why += f": what {TOKEN} holds is not its key"
        raise (Refused if 300 <= status < 500 else Stop)(why)

    def rows(self):
        rows = self.ask("GET", "/v1/admin/cities").get("cities")
        if not isinstance(rows, list) or not all(isinstance(row, dict) and type(row.get("credentials")) is int and isinstance(row.get("name"), str)
                                                 and isinstance(row.get("box_name"), str) for row in rows):
            raise Stop("the gateway gave no list as it should be")
        return rows

    def live(self, name):
        """The enrolments of this name that hold a key. One that was ended stays on the list for good, with no key."""
        return [row for row in self.rows() if row["credentials"] > 0 and name in (row["name"].strip().lower(), row["box_name"].strip().lower())]

    def code(self, name):
        answer = self.ask("POST", "/v1/admin/enroll-codes", {"city_name": name})
        code = answer.get("code")
        if not isinstance(code, str) or not re.fullmatch(rf"[{LETTERS}]{{4}}(-[{LETTERS}]{{4}}){{3}}", code):
            raise Stop("the gateway gave no code as it should be")
        hide(code)
        return hide(code.replace("-", ""))


# -- settings, and whose box it is ---------------------------------------------------------------------------


def read_settings():
    path = FOLDER / "settings.json"
    try:
        with os.fdopen(os.open(path, os.O_RDONLY | os.O_NOFOLLOW)) as file:
            private = stat.S_IMODE(os.fstat(file.fileno()).st_mode) == 0o600
            settings = json.load(file)
    except (OSError, ValueError):
        raise Stop(f"{path} cannot be read: teams-code.md says what goes into it") from None
    if not private or not isinstance(settings, dict) or not all(isinstance(settings.get(name), str) and settings[name].startswith("/") for name in SETTINGS):
        raise Stop(f"{path} must have the mode 600 and name a full path for each of {', '.join(SETTINGS)}")
    return settings


def rows_of(path):
    try:
        with open(path, encoding="utf-8") as file:
            rows = json.load(file)["boxes"]
        if isinstance(rows, list) and all(isinstance(row, dict) for row in rows):
            return rows
    except (OSError, ValueError, KeyError, TypeError):
        pass
    raise Stop(f"the list of boxes {path} cannot be read")


def the_box(settings, args):
    """The one box of exactly this name, and whose it is by both lists: the word on the command line must say the same."""
    name = args.box
    boxes, ours = rows_of(settings["boxes"]), rows_of(settings["our_boxes"])
    found = [row for row in boxes if row.get("name") == name]
    if not found or not re.fullmatch(r"[a-z0-9][a-z0-9-]{0,60}", name):
        raise Stop(f"no box has exactly this name: {on_one_line(name)[:100] or '(none)'}")
    number, customer = found[0].get("instance"), found[0].get("customer")
    if not isinstance(number, str) or not re.fullmatch(r"[a-z0-9]{6,20}", number):
        raise Stop(f"{name} has no id in the list of boxes")
    if len([row for row in boxes if row.get("name") == name or row.get("instance") == number]) > 1:
        raise Stop(f"the list has more than one box with the name {name} or its id")
    own = [(row.get("name"), row.get("id")) for row in ours if row.get("name") == name or row.get("id") == number]
    if own == [(name, number)] and customer is False:
        whose = "ours"
    elif not own and customer is True:
        whose = "customer"
    else:
        raise Stop(f"the list of boxes and the list of our own do not agree whose box {name} is")
    if args.whose and args.whose != whose:
        raise Stop(f"{name} is {WHOSE[whose]}, and the call says --{args.whose}")
    if args.live and not args.whose:
        raise Stop(f"the call does not say whose box it is, --customer or --ours. The plan says it: {ME} enrol {name}")
    yes = ["--owner-yes", args.owner_yes] if args.owner_yes else []
    return Box(name, number, whose, shlex.join(["enrol", name, f"--{whose}", "--live", *yes]), yes)


# -- the box ------------------------------------------------------------------------------------------------------

# Each runs on the box as its own user, in its city's folder. "sh -eu" ends it at the first act that fails.
# gc has a say in --json: it answers itself when no pack has the command, and could refuse one that declares no JSON.
LOOK = """
GC_JSON_CONTRACT_STRICT=0 timeout 60 gc teams status --json </dev/null 2>/dev/null | jq -c '
  if (.state // "") != "" then (.inbound | if . then [.enabled, .enrolled, .gateway] else [] end)
  elif (.error.code? // "") == "json_command_not_found" then "no pack" else "unclear" end'
"""
MASK = """
umask 077
for old in /tmp/teams-code.??????????; do   # what a run that was broken off left here, and nothing else
  case ${old#/tmp/teams-code.} in *[!A-Za-z0-9]*) continue ;; esac
  [ -d "$old" ] && [ ! -L "$old" ] && [ -O "$old" ] && [ -f "$old/mask" ] || continue
  rm -f "$old/mask"
  rmdir "$old" 2>/dev/null || :
done
d=$(mktemp -d /tmp/teams-code.XXXXXXXXXX)
od -An -v -N16 -tu1 /dev/urandom > "$d/mask"
read -r mask < "$d/mask"
printf '%s\\n%s\\n' "$d" "$mask"
"""
SPEND = """
read -r mask < "$1/mask"
rm -f "$1/mask"
rmdir "$1" || :
code=$(printf '%s %s\\n' "$2" "$mask" | awk '{
  letters = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
  for (i = 1; i <= 16; i++) printf "%s", substr(letters, (index(letters, substr($1, i, 1)) + 255 - $(i + 1)) % 32 + 1, 1)
}')
timeout 120 gc teams enroll --code "$code" --name "$3" </dev/null >/dev/null 2>&1
echo spent
"""


def on_the_box(settings, box, script, *words):
    """What a script says on the box. The text goes to the runner over standard input. Of the box's words only its gateway's origin is ever shown."""
    try:
        preamble = "".join(line for line in Path(settings["box_preamble"]).read_text().splitlines(True) if not line.startswith("#"))
    except (OSError, UnicodeError):
        raise Stop("the box preamble cannot be read") from None
    text = ("{\n" + preamble + "\n} >/dev/null 2>&1\n"   # it reads the city's folder and gc's own from the box's register, or ends the command
            'home=${GC_HOME_BOX%/.gc}\n'
            'test -n "$CITY_DIR" && test -n "$home" && cd "$CITY_DIR" && exec runuser -u agent -- env HOME="$home" GC_HOME="$GC_HOME_BOX" '
            'PATH="$home/.local/bin:/usr/local/bin:/usr/bin:/bin" ' + shlex.join(["sh", "-eu", "-c", script, "sh", *words]) + "\n")
    try:
        done = subprocess.run([sys.executable, "-I", settings["box_runner"], box.number, "/dev/stdin", "root", "--timeout", "300", "--max-bytes", "12000",
                               "--why", f"teams-code: {box.name} gets its key to our Teams gateway", *box.owner_yes],
                              input=text, capture_output=True, text=True, errors="replace", timeout=330)
    except (OSError, subprocess.TimeoutExpired):
        raise Stop("the box runner did not come to its end") from None
    if "no request sent" in done.stderr:
        raise Stop(f"nothing was sent to the box: {foreign(done.stderr.partition('no request sent')[2].lstrip(': '))}")
    head, _, said = done.stdout.partition("--- stdout ---\n")
    # The runner ends with 0 when the box's own command failed, so its head is read.
    ended = re.search(r"^exit_?[cC]ode = (\d+)$", head, re.M)
    if not ended or "truncated = True" in head:
        raise Stop("no clear answer came from the box")
    if ended[1] != "0":
        raise Stop("the command on the box ended with a fault")
    return ("\n" + said).partition("\n--- stderr ---\n")[0].strip()


def ready(settings, box):
    """One look at the box, before any key is opened: a code that it cannot spend is not made."""
    not_yet = f"{box.name} is not ready for a code: "
    said = on_the_box(settings, box, LOOK)
    if not said:
        raise Stop(not_yet + "`gc teams status` gives no answer there. Its city has not imported the teams pack, or the pack's service does not run")
    if said == '"no pack"':
        raise Stop(not_yet + "its city has not imported the teams pack")
    if said == "[]":
        raise Stop(not_yet + "its teams pack is older than this command and takes in no messages")
    try:
        enabled, enrolled, gateway = json.loads(said)
    except (ValueError, TypeError):
        raise Stop("no clear answer came from the box") from None
    if gateway is None:
        raise Stop(not_yet + "its teams pack is older than this command and does not say which gateway it speaks to")
    if enabled is False:
        raise Stop(not_yet + "TEAMS_GATEWAY_URL and TEAMS_GATEWAY_CREDENTIAL do not both stand in its teams pack's env. A box's own start writes them once its image has Teams, and this command never does")
    if gateway == "":
        raise Stop(not_yet + "TEAMS_GATEWAY_URL in its teams pack's env is no web address")
    origin = gateway.lower().rstrip("/") if isinstance(gateway, str) else ""
    if enabled is not True or not isinstance(enrolled, bool) or not re.fullmatch(r"https?://[a-z0-9.:\[\]-]{1,253}", origin):
        raise Stop("no clear answer came from the box")
    if origin != GATEWAY:   # the box would send our code there
        raise Stop(f"{box.name} speaks to another gateway: {origin}, not to {GATEWAY}")
    if enrolled:
        raise Stop(f"{box.name} holds a key to a Teams gateway already", then=f"{ME} list")


def a_mask(settings, box):
    """16 random numbers that the box keeps in a folder of its own until it takes the code. Alone they are worth nothing."""
    folder, _, numbers = on_the_box(settings, box, MASK).partition("\n")
    mask = [int(word) if re.fullmatch(r"\d{1,3}", word, re.A) else 256 for word in numbers.split()]
    if not re.fullmatch(r"/tmp/teams-code\.[A-Za-z0-9]{10}", folder) or len(mask) != 16 or max(mask) > 255:
        raise Stop("no clear answer came from the box")
    return folder, mask


# -- the acts ---------------------------------------------------------------------------------------------------------


def clock(seconds):
    try:
        return datetime.fromtimestamp(seconds).astimezone().strftime("%Y-%m-%d %H:%M %Z")
    except (TypeError, ValueError, OverflowError, OSError):
        return "at a time that the gateway does not name"


def plan(box):
    say(f"""THE PLAN for {box.name}. Nothing is done yet.
{box.name} is {WHOSE[box.whose]}, by the city's lists.
1. One look on the box, `gc teams status`. When it is not ready for a code, speaks to another gateway or holds a key already, that is the end, and no key of ours was opened.
2. The gateway's key is opened and goes to {GATEWAY} alone. When the gateway shows a live key for this name, that is the end.
3. The gateway makes a code for one use. The box gets it at once and spends it with its own `gc teams enroll`.
4. The gateway's list says whether the box is enrolled. That is not yet that messages arrive: the box also needs a route for Teams (teams-code.md).
When the run breaks off between the code and the box: nobody has that code, and it dies by itself after 72 hours. Nothing has to wait for that: the gateway
makes a code each time it is asked, so a second run gets a new one at once.
Do it: {ME} {box.again}""")


def live(settings, box):
    ready(settings, box)
    gateway = Gateway()
    if there := gateway.live(box.name):
        rows = " and ".join(f"{on_one_line(row.get('id'))}, named {on_one_line(row['name'])}, since {clock(row.get('created_at'))}" for row in there)
        raise Stop(f"{box.name} is enrolled already: on the gateway's list {rows}. The box says that it holds no key. It may still be at an enrolment: wait two minutes "
                   "and run this again. The same words again: that enrolment has to be ended first, by its id (teams/gateway/README.md, \"Revoke a city's credential\")")
    folder, mask = a_mask(settings, box)
    code = fault = None
    try:
        code = gateway.code(box.name)
        masked = "".join(LETTERS[(LETTERS.index(letter) + number) % 32] for letter, number in zip(code, mask))
        if on_the_box(settings, box, SPEND, folder, masked, box.name) != "spent":
            raise Stop("no clear answer came from the box")
    except (Stop, KeyboardInterrupt) as broken:
        if code is None and isinstance(broken, Refused):
            raise
        fault = str(broken) or "broken off"
        if code is None:
            raise Stop(fault, "It is not known whether the gateway made a code. If it did, nobody has it, and it dies by itself after 72 hours. The box got none") from None
    # What counts is the gateway: it shows a key only when the box itself came with the code and fetched it.
    try:
        there = gateway.live(box.name)
        for _ in range(3 if fault else 0):   # the box may still be at it
            if not there:
                time.sleep(PAUSE)
                there = gateway.live(box.name)
    except (Stop, KeyboardInterrupt) as broken:
        raise Stop(f"{fault or 'the box says that it spent the code'}. Then the look at the gateway's list failed: {str(broken) or 'broken off'}",
                   f"It is not known here whether {box.name} is enrolled", f"{ME} list") from None
    if not there:
        raise Stop(fault or "the box says that it spent the code, and the gateway does not show it",
                   f"{box.name} is NOT enrolled up to now. Its code is shown nowhere, and it dies by itself after 72 hours")
    if fault:
        raise Stop(fault, f"The gateway shows {box.name} as enrolled, but the box did not say that it keeps its key. The next run looks at the box and says it, and makes no second enrolment")


def add_line(file, line):
    os.write(file, line.encode())


@contextmanager
def logged(name):
    """One line for each live run: time, box, outcome. The file is there before anything begins, and holds a second run off."""
    path = FOLDER / "log"
    try:
        file = os.open(path, os.O_WRONLY | os.O_APPEND | os.O_CREAT | os.O_NOFOLLOW, 0o600)   # the end of the program closes it
    except OSError:
        raise Stop(f"the log {path} cannot be written") from None
    try:
        fcntl.flock(file, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except BlockingIOError:
        raise Stop("another teams-code is running: wait for its end") from None
    outcome = "STOP: a fault in the program"
    try:
        yield
        outcome = "done"
    except Stop as stop:
        outcome = f"STOP: {stop}. {stop.stands}."
        raise
    except KeyboardInterrupt:
        outcome = f"STOP: broken off. {NO_CODE}."
        raise
    finally:
        line = scrub(f"{datetime.now(timezone.utc):%Y-%m-%dT%H:%M:%SZ} {on_one_line(name)[:100] or '(none)'} {outcome}\n")
        try:
            add_line(file, line)
        except OSError:
            say(f"This run is not in the log, which cannot be written: {line.strip()}", sys.stderr)


def enrol(args, settings):
    if not args.live:
        plan(the_box(settings, args))
        return
    with logged(args.box):
        box = the_box(settings, args)
        try:
            live(settings, box)
        except Stop as stop:
            stop.then = stop.then or f"{ME} {box.again}"
            raise
    say(f"DONE: {box.name} is enrolled. It spent its code and keeps its key, and the gateway shows it.\n"
        "NEXT: write one line to the assistant in Teams. Its answer says that messages arrive.")


def show(args, settings):
    rows = [(row["name"] if row["name"] == row["box_name"] else f"{row['name']} (the box says: {row['box_name']})",
             "enrolled" if row["credentials"] > 0 else "not enrolled (its key was ended)",
             f"last notification {clock(row['last_received_at'])}" if row.get("last_received_at") else "no notification yet") for row in Gateway().rows()]
    if not rows:
        say("No box is enrolled.")
    rows = [[on_one_line(word) for word in row] for row in rows]
    wide = [max(map(len, column)) for column in zip(*rows)]
    for name, enrolled, last in rows:
        say(f"{name:{wide[0]}}  {enrolled:{wide[1]}}  {last}")


# -- the words at the keyboard -----------------------------------------------------------------------------------------


def words():
    parser = argparse.ArgumentParser(prog="teams-code.py", description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    acts = parser.add_subparsers(required=True, metavar="ACT")
    one = acts.add_parser("enrol", help="connect one box; without --live it prints the plan")
    one.add_argument("box", metavar="BOX", help="the box's exact name in the city's list of boxes")
    one.add_argument("--live", action="store_true", help="do it, once")
    whose = one.add_mutually_exclusive_group()
    whose.add_argument("--customer", dest="whose", action="store_const", const="customer", help="you say that it is a customer's box")
    whose.add_argument("--ours", dest="whose", action="store_const", const="ours", help="you say that it is one of our own boxes")
    one.add_argument("--owner-yes", metavar="WORDS", help="passed to the box runner, for a box whose owner is asked first")
    one.set_defaults(does=enrol)
    acts.add_parser("list", help="the gateway's boxes").set_defaults(does=show)
    return parser


def main(argv=None):
    os.umask(0o077)
    args = words().parse_args(argv)
    for ends in (signal.SIGTERM, signal.SIGHUP):   # a time limit or a closed window: it still says and logs what stands
        if signal.getsignal(ends) == signal.SIG_DFL:
            signal.signal(ends, signal.default_int_handler)
    try:
        args.does(args, read_settings())
        return 0
    except Stop as stop:
        say(f"STOP: {stop}.", sys.stderr)
        if args.does is enrol:
            say(f"NOW: {stop.stands}.", sys.stderr)
        if stop.then:
            say(f"NEXT: {stop.then}", sys.stderr)
    except KeyboardInterrupt:
        say("STOP: broken off." + (f"\nNOW: {NO_CODE}." if args.does is enrol else ""), sys.stderr)
    except Exception as fault:   # its words may hold anything, so only its kind and place are shown
        place = fault.__traceback__
        while place.tb_next:
            place = place.tb_next
        say(f"STOP: a fault in this program itself ({type(fault).__name__}, line {place.tb_lineno}).\nNEXT: {ME} list", sys.stderr)
    return 1


if __name__ == "__main__":
    sys.exit(main())
