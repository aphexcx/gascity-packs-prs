"""The world teams-code.py runs in when it is tested: a stand-in for our Teams gateway on 127.0.0.1, one for the box
runner, and a box made of a folder and a few small programs. Nothing here reaches the network, and every key, code,
name and id is made up.

The stand-in runner keeps the text of every command for good, as the real one does, and runs that text in a real shell.

Run as a program (`python3 teams_code_world.py PORT PROGRAM SEEN ARGS...`) it starts the real teams-code.py with the
gateway's address turned to the stand-in, and writes down each key file it opens and each program it starts.
"""
import importlib.util
import json
import os
import re
import secrets
import shlex
import signal
import subprocess
import sys
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from types import SimpleNamespace
from urllib.parse import urlsplit

REPO = Path(__file__).resolve().parents[2]
PROGRAM = REPO / "teams" / "ops" / "teams-code.py"
HOST = "teams.dynasty.computer"
GATEWAY = "https://" + HOST
TOKEN = "made0up0admin0token0" + "Zq7" * 8 + "="
BOX, BOX_ID, OURS, OURS_ID = "corner-bakery", "made0up001", "our-try-1", "made0up002"
LETTERS = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

PREAMBLE = """# made up: what finds the city's folder on a box, and the folder of its gc
echo "preamble: words that nobody wants in the answer"
CITY_DIR=$BOX/the-city
GC_HOME_BOX=$BOX/.gc
[ -d "$CITY_DIR" ] || exit 3
"""

RUNNER = r'''
import json, os, signal, subprocess, sys, time
home = os.path.dirname(os.path.abspath(__file__))
box, stubs = home + "/box", os.environ["STUBS"]
text = open(sys.argv[2]).read()
with open(home + "/kept-texts.jsonl", "a") as kept:
    kept.write(json.dumps({"argv": sys.argv[1:], "text": text}) + "\n")
step = len(open(home + "/kept-texts.jsonl").readlines())
does = json.load(open(home + "/runner.json")).get(str(step), "")
if does.startswith("refuse"):
    print("REFUSED, exit 2, no request sent: " + does[7:], file=sys.stderr)
    sys.exit(2)
lost = "TIMEOUT: no answer from the plane in 300 s"
if does == "never":
    print(lost)
    sys.exit(1)
if does == "late":   # the answer is lost, and the box comes to it a little later
    if os.fork():
        print(lost)
        sys.stdout.flush()
        os._exit(1)
    os.setsid()
    for number in (0, 1, 2):
        os.dup2(os.open(os.devnull, os.O_RDWR), number)
    time.sleep(0.6)
there = text.replace("/tmp/teams-code.", '"$BOX"/tmp/teams-code.')
done = subprocess.run(["sh", "-c", ":" if does.startswith("only ") else there], capture_output=True, text=True, stdin=subprocess.DEVNULL,
                      env={"PATH": stubs + ":/usr/bin:/bin", "BOX": box, "PORT": os.environ["PORT"]})
with open(box + "/answers.txt", "a") as answers:
    answers.write(done.stdout + done.stderr)
if does.startswith("signal "):
    os.kill(os.getppid(), int(does[7:]))
    time.sleep(5)
if does == "lost":
    print(lost)
    sys.exit(1)
out = does.partition(" ")[2] if does.startswith(("say ", "only ")) else done.stdout.replace(box + "/tmp/", "/tmp/")
print("POST /instances/%s/exec -> 200 in 0.1s (command file %s)" % (sys.argv[1], sys.argv[2]))
print("exit_code =", done.returncode)
if does == "cut":
    print("truncated = True (the middle cut)")
print("--- stdout ---")
if does.startswith("warns"):   # no word on standard output, and a warning on the other; the real runner puts an empty line between them
    print("--- stderr ---\na warning" if does == "warns at once" else "\n--- stderr ---\na warning")
    sys.exit(0)
print(out)
if done.stderr:
    print("--- stderr ---")
    print(done.stderr)
'''

STUBS = {
    "runuser": '#!/bin/sh\n[ "$1 $2 $3" = "-u agent --" ] || exit 9\nshift 3\nAS=agent exec "$@"\n',
    "timeout": '#!/bin/sh\nshift\nexec "$@"\n',
    "gc": r'''#!/bin/sh
[ "$AS" = agent ] && [ "$PWD" = "$BOX/the-city" ] && [ "$GC_HOME" = "$BOX/.gc" ] && [ "$HOME" = "$BOX" ] || exit 9
printf '%s\n' "$*" >> "$BOX/gc.argv"
case "$1 $2 $3" in
  "teams status --json")
    says() { echo '{"schema_version":"1","ok":false,"error":{"code":"'"$1"'","message":"made up","exit_code":1}}'; exit 1; }
    # what gc itself says of a command that no imported pack has, and, when it is strict, of one that declares no JSON
    [ ! -e "$BOX/no-pack" ] || says json_command_not_found
    [ "${GC_JSON_CONTRACT_STRICT:-1}" = 0 ] || says json_unsupported
    cat "$BOX/status.json" 2>/dev/null || exit 1 ;;
  "teams enroll --code")
    [ ! -e "$BOX/refuses" ] || { echo "a fault that repeats the code $4" >&2; exit 1; }
    curl -sf -m 10 -o "$BOX/key" -H "X-World: $PORT" -d "{\"code\": \"$4\", \"name\": \"$6\"}" "http://127.0.0.1:$PORT/v1/enroll" || exit 1
    [ ! -e "$BOX/cannot-save" ] || { rm "$BOX/key"; exit 1; }
    echo "Teams ingress enrolled" ;;
  *) exit 9 ;;
esac
''',
}


def make_stubs(folder):
    """Once for all tests: macOS looks at each newly written program when it first runs, and that takes its time."""
    for name, text in STUBS.items():
        (folder / name).write_text(text)
        (folder / name).chmod(0o755)
    return folder


def city(name, **more):
    return {"id": "city_" + secrets.token_hex(12), "name": name, "box_name": name, "created_at": 1798000000, "last_received_at": None, "dropped": 0,
            "last_dropped_at": None, "held": 0, "held_bytes": 0, "credentials": 1, "client_states": 0, "tokenless": 0, "last_tokenless_at": None, **more}


class World:
    """Everything outside the program, as one state that a test may read and may break."""

    def __init__(self, home, stubs):
        self.home, self.stubs = Path(home).resolve(), stubs
        self.cities, self.codes, self.calls, self.faults = [], {}, [], {}
        self.env = {}
        self.pause = 0.1   # between two looks at the gateway's list
        self.sockets_close = True   # the gateway can close a box's open connections
        self.breaks = ""   # a function of the program that fails, with words that nobody may see
        self.lock = threading.RLock()
        self.server = ThreadingHTTPServer(("127.0.0.1", 0), self._handler())
        self.port = self.server.server_address[1]
        threading.Thread(target=self.server.serve_forever, args=(0.02,), daemon=True).start()
        self.token_file = self.home / ".config/citadel-mayor/teams/ADMIN_TOKEN"
        self.folder = self.home / ".config/teams-code"
        self.log_file = self.folder / "log"
        self.box = self.home / "box"
        for folder in ("the-city", "tmp", ".gc"):
            (self.box / folder).mkdir(parents=True)
        (self.box / ".local").mkdir()
        (self.box / ".local/bin").symlink_to(stubs)
        self.write(self.token_file, TOKEN + "\n")
        self.write(self.home / "runner.py", RUNNER)
        self.write(self.home / "preamble.sh", PREAMBLE)
        self.write(self.home / "runner.json", "{}")
        self.settings = {"box_runner": str(self.home / "runner.py"), "box_preamble": str(self.home / "preamble.sh"),
                         "boxes": str(self.home / "boxes.json"), "our_boxes": str(self.home / "ours.json")}
        self.write(self.folder / "settings.json", json.dumps(self.settings))
        self.boxes = [{"name": BOX, "instance": BOX_ID, "customer": True}, {"name": OURS, "instance": OURS_ID, "customer": False},
                      {"name": BOX + "-2", "instance": "made0up003", "customer": True}]
        self.ours = [{"name": OURS, "id": OURS_ID, "ours_by": "made up"}]
        self.lists()
        self.box_says(enabled=True, enrolled=False, gateway=GATEWAY)

    @staticmethod
    def write(path, text, mode=0o600):
        path.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
        path.write_text(text)
        path.chmod(mode)

    def lists(self):
        self.write(self.home / "boxes.json", json.dumps({"schema": 1, "boxes": self.boxes}))
        self.write(self.home / "ours.json", json.dumps({"what": "made up", "boxes": self.ours}))

    def box_says(self, **inbound):
        self.write(self.box / "status.json", json.dumps({"state": "ready", "subject": "someone@example.com", "inbound": inbound or None}))

    def runner_does(self, **steps):
        """What the runner does at its first, second and third call: look=, mask=, spend=. "say X" runs the text and answers X, "only X" does not run it."""
        numbers = {"look": 1, "mask": 2, "spend": 3}
        (self.home / "kept-texts.jsonl").unlink(missing_ok=True)
        self.write(self.home / "runner.json", json.dumps({numbers[name]: what for name, what in steps.items()}))

    # -- what is left, and what was seen

    def kept(self):
        path = self.home / "kept-texts.jsonl"
        return [json.loads(line) for line in path.read_text().splitlines()] if path.exists() else []

    def gc_calls(self):
        path = self.box / "gc.argv"
        return path.read_text().splitlines() if path.exists() else []

    def answers(self):
        """All that came back from the box, through the host of the boxes and the runner."""
        return (self.box / "answers.txt").read_text()

    def log(self):
        return self.log_file.read_text().splitlines() if self.log_file.exists() else []

    def live(self):
        return [row["name"] for row in self.cities if row["credentials"]]

    def masks(self):
        return list((self.box / "tmp").iterdir())

    def no_secret(self, *texts):
        """Neither the token nor any code stands in these texts, nor in any file on this Mac outside the key folder."""
        for path in self.home.rglob("*"):
            if path.is_file() and self.token_file.parent not in path.parents and self.box not in path.parents:
                texts += (path.read_text(errors="replace"),)
        for text in texts:
            bare = re.sub(r"[\s-]", "", text).upper()
            assert TOKEN not in text and TOKEN.upper() not in bare, "the token stands in: " + text
            for code in self.codes:
                assert code not in bare, "the code stands in: " + text

    # -- the program

    def run(self, *args, timeout=60):
        """The real program in a process of its own. `opened`: each key file it opened, once for each time. `started`: the command line of each program."""
        seen = self.home / "seen.jsonl"
        seen.write_text("")
        env = {"PATH": os.environ["PATH"], "HOME": str(self.home), "TMPDIR": str(self.home), "PYTHONDONTWRITEBYTECODE": "1",
               "STUBS": str(self.stubs), "PORT": str(self.port), "BREAKS": self.breaks, "PAUSE": str(self.pause), **self.env}
        command = [sys.executable, "-I", __file__, str(self.port), str(PROGRAM), str(seen), *args]
        running = self.running = subprocess.Popen(command, env=env, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                                                  text=True, start_new_session=True)
        try:
            out, err = running.communicate(timeout=timeout)
        finally:
            if running.poll() is None:
                running.kill()
        rows = [json.loads(line) for line in seen.read_text().splitlines()]
        self.no_secret(out, err, json.dumps(rows))
        assert "Traceback" not in err, err
        return SimpleNamespace(code=running.returncode, out=out, err=err, all=" ".join((out + err).split()),
                               opened=[row["key"] for row in rows if "key" in row], started=[row["program"] for row in rows if "program" in row])

    def enrol(self, *more, name=BOX, whose="--customer", **how):
        return self.run("enrol", name, *([whose] if whose else []), "--live", *more, **how)

    def end_key(self, *more, name=BOX, whose="--customer", yes="she said yes on the phone", number=True, **how):
        """A live end. `number`: the id to give, True for the one that a plan would print, None for none."""
        if number is True:
            its = sorted((row for row in self.cities if row["name"].strip().lower() == name), key=lambda row: not row["credentials"])
            number = its[0]["id"] if its else "city_" + "0" * 24
        return self.run("end", name, *([whose] if whose else []), "--live", *([] if number is None else ["--id", number]),
                        *(["--owner-yes", yes] if yes is not None else []), *more, **how)

    def close(self):
        self.server.shutdown()
        self.server.server_close()

    # -- the gateway: what teams/gateway/src/gateway.ts does

    def ctrl_c(self, *_):
        """Ctrl-C while the program waits for an answer, which it then never gets."""
        os.kill(self.running.pid, signal.SIGINT)
        time.sleep(0.2)
        return 0, ""

    def answer(self, method, path, bearer, body):
        fault = self.faults.get(f"{method} {path}")
        fault = fault(body) if callable(fault) else fault
        if fault:
            return fault
        now = int(time.time())
        if (method, path) == ("POST", "/v1/enroll"):
            code = self.codes.get(body["code"].upper().replace("-", ""))
            if not code or code["used"] or code["ends"] <= now:
                return 403, {"error": "forbidden"}
            code["used"] = True
            self.cities.append(city(code["city"], box_name=body["name"], created_at=now))
            return 200, {"city_id": self.cities[-1]["id"], "credential": "tgc_" + secrets.token_urlsafe(32)}
        if bearer != TOKEN:
            return 401, {"error": "unauthorized"}
        if (method, path) == ("GET", "/v1/admin/cities"):
            return 200, {"cities": self.cities, "stats": {}}
        if (method, path) == ("POST", "/v1/admin/enroll-codes"):
            return self.mint(body)
        if (method, path) == ("POST", "/v1/admin/end-credentials"):
            return self.end(body)
        return 404, {"error": "not_found"}

    def mint(self, body):
        code = "".join(secrets.choice(LETTERS) for _ in range(16))
        self.codes[code] = {"city": body["city_name"], "ends": int(time.time()) + 259200, "used": False}
        return 200, {"code": "-".join(re.findall("....", code)), "expires_at": self.codes[code]["ends"]}

    def mint_and_lose_the_answer(self, body):
        self.mint(body)
        return 0, ""

    def end(self, body):
        assert list(body) == ["city_id"]
        row = next((row for row in self.cities if row["id"] == body["city_id"]), None)
        if not row:
            return 404, {"error": "unknown_city"}
        ended, row["credentials"] = row["credentials"], 0
        return 200, {"ended": ended, "sockets_closed": self.sockets_close}

    def end_and_lose_the_answer(self, body):
        self.end(body)
        return 0, ""

    def _handler(world):
        class Handler(BaseHTTPRequestHandler):
            def serve(self):
                raw = self.rfile.read(int(self.headers.get("Content-Length") or 0))
                bearer = self.headers.get("Authorization", "").removeprefix("Bearer ")
                if self.headers.get("X-World") != str(world.port):   # other programs of this Mac ask at ports that are not theirs any more
                    self.send_error(404)
                    return
                with world.lock:
                    world.calls.append(f"{self.command} {self.path}")
                    status, body = world.answer(self.command, self.path, bearer, json.loads(raw) if raw else None)
                if status == 0:   # no answer at all
                    self.close_connection = True
                    return
                more = {}
                if 300 <= status < 400:
                    more, body = {"Location": body}, ""
                raw = (body if isinstance(body, str) else json.dumps(body)).encode()
                self.send_response(status)
                for key, value in {"Content-Length": str(len(raw)), **more}.items():
                    self.send_header(key, value)
                self.end_headers()
                self.wfile.write(raw)

            do_GET = do_POST = serve

            def log_message(self, *args):
                pass
        return Handler


def main():
    port, program, seen, args = sys.argv[1], sys.argv[2], sys.argv[3], sys.argv[4:]
    # A shell that starts the tests in the background hands down an ignored Ctrl-C; a person's terminal does not.
    signal.signal(signal.SIGINT, signal.default_int_handler)

    def note(row):
        with open(seen, "a") as out:
            out.write(json.dumps(row) + "\n")

    def watch(event, details):
        if event == "open" and isinstance(details[0], (str, os.PathLike)) and "/.config/citadel-mayor/" in os.fspath(details[0]):
            note({"key": os.fspath(details[0]).split("/.config/citadel-mayor/")[1]})
        if event == "subprocess.Popen":
            note({"program": [str(word) for word in details[1]]})
        if event in ("os.exec", "os.posix_spawn", "os.system"):
            note({"program": [event]})
    sys.addaudithook(watch)
    sys.argv = [program, *args]
    spec = importlib.util.spec_from_file_location("teams_code", program)
    teams_code = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(teams_code)

    def outside(request):
        url = urlsplit(request.full_url)
        if (url.scheme, url.netloc) != ("https", HOST):
            raise AssertionError("another address than the gateway's: " + request.full_url)
        request.full_url = f"http://127.0.0.1:{port}{url.path}"
        request.add_header("X-World", port)
        return request
    teams_code.outside = outside
    teams_code.PAUSE = float(os.environ["PAUSE"])
    if name := os.environ["BREAKS"]:
        def broken(*_):
            raise (OSError if name == "add_line" else RuntimeError)("words with " + TOKEN)
        setattr(teams_code, name, broken)
    sys.exit(teams_code.main(args))


if __name__ == "__main__":
    main()
