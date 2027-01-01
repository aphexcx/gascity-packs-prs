#!/usr/bin/python3 -I
"""gateway-deploy.py: deploy one of our gateways at Cloudflare from the head of main, look at it, and go back when the look is bad.

  gateway-deploy.py teams          the plan: what is live, what main has, and what stands in the way. It changes nothing
  gateway-deploy.py teams live     does it, once
  gateway-deploy.py teams back     goes back to the version that was live before the last deploy of this program

It takes the gateway's name and one of these words, and nothing else: no path, no commit, no address and no key. Of the
environment it reads who calls, for its log. Then it starts itself anew, with the Python that its settings name and an empty
environment.

THE KEY THIS PROGRAM OPENS, the only one: ~/.config/citadel-mayor/cloudflare/api-token, once in a run. It goes to
https://api.cloudflare.com, and in its environment to the one child that uploads. No part of it is ever printed.
"""
import argparse
from collections import namedtuple
from contextlib import contextmanager
from datetime import datetime, timezone
import fcntl
import hashlib
import http.client
import io
import json
import os
from pathlib import Path
import pwd
import re
import shlex
import shutil
import signal
import stat
import subprocess
import sys
import tarfile
import tempfile
import time
from urllib.error import HTTPError
from urllib.request import HTTPRedirectHandler, ProxyHandler, Request, build_opener

Gateway = namedtuple("Gateway", "name worker folder host database asks")
GATEWAYS = {"teams": Gateway(
    "teams", "teams-gateway", "teams/gateway", "teams.dynasty.computer", "DB",
    # What it says to a caller without a key. The answers must be the same after a deploy.
    (("GET", "/v1/admin/cities"), ("GET", "/v1/status"), ("GET", "/v1/inbox"), ("GET", "/"), ("POST", "/graph/nobody/notifications")))}
REPOSITORY = "https://github.com/aphexcx/gascity-packs-prs.git"
CLOUDFLARE = "https://api.cloudflare.com/client/v4"
ACCOUNT = pwd.getpwuid(os.getuid())   # not HOME: a caller could set that
TOKEN = Path(ACCOUNT.pw_dir, ".config/citadel-mayor/cloudflare/api-token")
FOLDER = Path(ACCOUNT.pw_dir, ".config/gateway-deploy")   # settings.json, log and the folder of a run: no key is in any of them
GIT = "/usr/bin/git"
COMMIT, VERSION = r"[0-9a-f]{40}", r"[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}"
SETTINGS = {"account": r"[0-9a-f]{32}", "python": r"/\S.*", "node": r"/\S.*", "packages": r"/\S.*", "tool_sum": r"[0-9a-f]{64}|"}
OF_A_GATEWAY = {"database_id": VERSION, "first_version": VERSION + "|", "first_commit": COMMIT}
# A change of one of these is more than new code. A person looks first: the words say at what.
GUARDED = {"wrangler.toml": "the settings of the Worker: what is bound, scheduled or routed, and whether Cloudflare has it already",
           "tsconfig.json": "how the code is built",
           "package.json": "the packages: they have to be installed anew, and the settings of this program with them",
           "pnpm-lock.yaml": "the packages: they have to be installed anew, and the settings of this program with them",
           "pnpm-workspace.yaml": "the packages: they have to be installed anew, and the settings of this program with them",
           "migrations": "the database's form: a migration has to be applied before the code that needs it"}
NOTHING, MAYBE = "Nothing was changed", "The act had begun, and it is not known here how far it came"
PAUSE = 5     # seconds between two looks
WATCH = 60    # for so long the gateway is looked at after a change: the version before may still answer in between
BAD = 3       # so many bad looks in a row are a bad look
BAD_ENDS = ("BAD_LOOK", "NOT_BACK")   # of a run whose version may still be live
ME = shlex.quote(os.path.abspath(sys.argv[0]))   # so that a command on the screen can be copied

Live = namedtuple("Live", "version made commit bindings ours")   # what Cloudflare says answers now. ours: it carries this program's tag
# One run as the log has it. `end` is "" when it was cut off; `look` is how the gateway answered before it, and `words` what its last line says.
Run = namedtuple("Run", "at act commit before after end by look words")


class Stop(Exception):
    """The run ends here. `stands` is what is so now, `then` the one next command. No part of the key is in any of them."""

    def __init__(self, words, stands="", then=""):
        super().__init__(words)
        self.stands, self.then = stands, then


class Same(Stop):
    """What is live is what main has."""


# -- the key, and what is said ------------------------------------------------------------------------

_parts = set()   # each six signs in a row of the key


def hide(value):
    _parts.update(value[at:at + 6] for at in range(len(value) - 5))
    return value


def scrub(text):
    """Without any part of the key: of six signs or more, also when there are gaps or line ends between them."""
    solid = [at for at, sign in enumerate(text) if sign.isprintable() and not sign.isspace()] if _parts else []
    signs, marked = "".join(text[at] for at in solid), bytearray(len(text))
    for at in range(len(signs) - 5):
        if signs[at:at + 6] in _parts:
            first, last = solid[at], solid[at + 5]
            marked[first:last + 1] = b"\1" * (last + 1 - first)
    return re.sub("\0+", "(a key)", "".join("\0" if mark else sign for sign, mark in zip(text.replace("\0", " "), marked)))


def say(text="", out=None):
    try:
        print(scrub(text), file=out or sys.stdout, flush=True)
    except OSError:   # nobody reads any more. The run still goes to its end
        pass


def on_one_line(text):
    return " ".join("".join(c if c.isprintable() else " " for c in scrub(str(text))).split())


def foreign(text):
    """Words of another program or server, fit to be shown: no part of the key, no long run of signs that might be another one."""
    text = re.sub(r"\x1b\[[0-9;?]*[A-Za-z]", "", str(text))
    return re.sub(r"[A-Za-z0-9_+/=.-]{24,}", "(...)", on_one_line(text))[-400:].strip().rstrip(".")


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


# -- calls ----------------------------------------------------------------------------------------------


class NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, *args):
        return None   # the key goes to the address it was meant for, or nowhere


OPENER = build_opener(ProxyHandler({}), NoRedirect)


def outside(request):
    return request   # the tests put their stand-ins here


def send(who, method, url, key=None, body=None, limit=30):
    """One call. Gives back the status and the answer as an object (or None)."""
    request = Request(url, data=None if body is None else json.dumps(body).encode(), method=method,
                      headers={"User-Agent": "gateway-deploy/1", "Accept": "application/json", "Content-Type": "application/json"})
    if key:
        request.add_unredirected_header("Authorization", "Bearer " + key)
    try:
        try:
            answer = OPENER.open(outside(request), timeout=limit)
        except HTTPError as refused:
            answer = refused
        with answer:
            status, text = answer.status, answer.read(8_000_000).decode("utf-8", "replace")
    except (OSError, http.client.HTTPException, ValueError):
        raise Stop(f"{who} did not answer") from None
    try:
        parsed = json.loads(text)
    except ValueError:
        parsed = None
    return status, parsed if isinstance(parsed, dict) else None


class Cloudflare:
    """One Worker of our account: which version answers, and the way back to an earlier one."""

    def __init__(self, settings, gateway):
        self.own = settings[gateway.name]
        self.root = f"{CLOUDFLARE}/accounts/{settings['account']}/workers/scripts/{gateway.worker}"
        self.key = open_token()

    def ask(self, method, path, body=None):
        status, answer = send("Cloudflare", method, self.root + path, self.key, body)
        if status == 200 and answer and answer.get("success") is True and isinstance(answer.get("result"), dict):
            return answer["result"]
        errors = answer.get("errors") if answer else None
        first = errors[0] if isinstance(errors, list) and errors and isinstance(errors[0], dict) else {}
        raise Stop(f"Cloudflare refused {method} {path} (HTTP {status}, {foreign(first.get('code'))}) {foreign(first.get('message', ''))}".strip())

    def live(self):
        try:
            (one,) = self.ask("GET", "/deployments")["deployments"][0]["versions"]
            version = one["version_id"]
            if one["percentage"] != 100 or not re.fullmatch(VERSION, version):
                raise ValueError
        except (KeyError, IndexError, TypeError, ValueError):
            raise Stop("Cloudflare does not say clearly which one version of the gateway answers") from None
        return self.about(version)

    def about(self, version):
        try:
            about = self.ask("GET", f"/versions/{version}")
            made, tag = about["metadata"]["created_on"], (about.get("annotations") or {}).get("workers/tag") or ""
            bindings = {(row["name"], row["type"], json.dumps(row, sort_keys=True)) for row in about["resources"]["bindings"]}
            if not re.match(r"\d{4}-\d\d-\d\dT\d\d:\d\d", made):
                raise ValueError
        except (KeyError, IndexError, TypeError, ValueError):
            raise Stop(f"Cloudflare does not say clearly what the version {version} is") from None
        # The version from before this program has no tag: the settings name its id and the commit it was built from.
        ours = bool(re.fullmatch(COMMIT, tag))
        commit = tag if ours else self.own["first_commit"] if version == self.own["first_version"] else None
        return Live(version, made[:16].replace("T", " ") + "Z", commit, bindings, ours)

    def go_to(self, version):
        """Without the word "force": when a secret was changed since that version, Cloudflare refuses, for the old value would come back with it."""
        self.ask("POST", "/deployments", {"strategy": "percentage", "versions": [{"version_id": version, "percentage": 100}],
                                          "annotations": {"workers/message": "gateway-deploy: back"}})


# -- the gateway itself, asked without a key ---------------------------------------------------------------


def ask_the_gateway(gateway):
    """What it says now: the time of its last notification, and its answers to a caller without a key."""
    status, health = send("the gateway", "GET", f"https://{gateway.host}/healthz", limit=10)
    if status != 200 or not health or health.get("ok") is not True or "last_notification_at" not in health:
        raise Stop(f"the gateway does not say that it is well (HTTP {status})")
    last = health["last_notification_at"]
    if last is not None and type(last) is not int:
        raise Stop("the gateway does not say when its last notification came")
    said = {f"{method} {path}": send("the gateway", method, f"https://{gateway.host}{path}", limit=10)[0] for method, path in gateway.asks}
    if open_ones := [ask for ask, status in said.items() if status not in (401, 404)]:
        raise Stop(f"the gateway does not refuse a caller without a key as it should: {open_ones[0]} got HTTP {said[open_ones[0]]}")
    return last, said


def packed(look):
    """A look in one word, for the log."""
    last, said = look
    return f"{'-' if last is None else last}:{','.join(map(str, said.values()))}"


def unpacked(gateway, word):
    found = re.fullmatch(r"(-|\d+):(\d{3}(?:,\d{3})*)", word)
    codes = found[2].split(",") if found else []
    if len(codes) != len(gateway.asks):
        return None, None   # no look, or one of another form of this program: then the gateway must be well, and nothing more is known
    return None if found[1] == "-" else int(found[1]), {f"{method} {path}": int(code) for (method, path), code in zip(gateway.asks, codes)}


def compared(gateway, before, now):
    """Asked again after a change, and held against how it answered before it. The last notification never goes back: another database would show it.
    Gives back what it says now."""
    last, said = ask_the_gateway(gateway)
    if before[0] is not None and (last is None or last < before[0]):
        raise Stop("the gateway shows an older last notification than before: it does not read the same database")
    if before[1] is not None and said != before[1]:
        raise Stop(f"the gateway answers otherwise than before: {next(ask for ask in said if said[ask] != before[1][ask])}")
    now()
    return last, said


def watch(gateway, before, now):
    """Looks for WATCH seconds. Gives back what the bad look saw, "" when it is well, and words about bad looks in between. BAD of them in a
    row are a bad look, and so are more bad ones than good ones. `now` asks Cloudflare."""
    looks, all_bad, bad, why, end = 0, 0, 0, "", time.monotonic() + WATCH
    while True:
        looks += 1
        try:
            compared(gateway, before, now)
            bad = 0
        except Stop as seen:
            bad, all_bad, why = bad + 1, all_bad + 1, str(seen)
        if bad >= BAD:
            return why, ""
        if not bad and time.monotonic() >= end:
            some = f"{all_bad} of {looks} looks were bad, the last one: {why}" if all_bad else ""
            return (some, "") if all_bad * 2 > looks else ("", some)
        time.sleep(PAUSE)


def watch_the_way_back(gateway, before, now):
    """The look after a way back, "" when it is well. Cloudflare takes its time to bring the earlier version everywhere, and until then the ill one
    may answer. So the first good look is waited for, as long as a watch takes. When nobody knows how the gateway answered before, that look is
    what the later ones are held against."""
    end = time.monotonic() + WATCH
    while True:
        try:
            good = compared(gateway, before, now)
            return watch(gateway, before if before[1] is not None else good, now)[0]
        except Stop as ill:
            if time.monotonic() >= end:
                return str(ill)
        time.sleep(PAUSE)


# -- settings, and the tool ------------------------------------------------------------------------------------


def read_settings(gateway):
    path = FOLDER / "settings.json"
    try:
        with os.fdopen(os.open(path, os.O_RDONLY | os.O_NOFOLLOW)) as file:
            private = stat.S_IMODE(os.fstat(file.fileno()).st_mode) == 0o600
            settings = json.load(file)
    except (OSError, ValueError):
        raise Stop(f"{path} cannot be read: gateway-deploy.md says what goes into it") from None

    def fits(values, forms):
        return isinstance(values, dict) and all(isinstance(values.get(name), str) and re.fullmatch(form, values[name]) for name, form in forms.items())
    if not private or not fits(settings, SETTINGS) or not fits(settings.get(gateway.name), OF_A_GATEWAY) or not fits({"looked_at": "", **settings[gateway.name]}, {"looked_at": COMMIT + "|"}):
        raise Stop(f"{path} must have the mode 600 and hold what gateway-deploy.md says")
    return settings


def sum_of(settings):
    """One sum of the whole tool that gets the key: Node, and each file and link of the packages."""
    total, top = hashlib.sha256(), Path(settings["packages"])

    def add(kind, name, value):
        total.update(f"{kind} {name}\0{value}\n".encode())
    try:
        with open(settings["node"], "rb") as file:
            add("node", "", hashlib.file_digest(file, "sha256").hexdigest())
        root = top.resolve(strict=True)
        for folder, folders, files in os.walk(root):
            folders.sort()
            for name in sorted(files + [each for each in folders if os.path.islink(os.path.join(folder, each))]):
                path = Path(folder, name)
                if path.is_symlink():
                    if not path.resolve(strict=True).is_relative_to(root):
                        raise Stop(f"a link in {top} leads out of it")
                    add("link", path.relative_to(root), os.readlink(path))
                elif stat.S_ISREG(path.lstat().st_mode):
                    with open(path, "rb") as file:
                        add("file", path.relative_to(root), hashlib.file_digest(file, "sha256").hexdigest())
                else:
                    raise Stop(f"{top} holds something that is no file")
    except OSError:
        raise Stop("the tool that deploys cannot be read: the settings name Node and its packages") from None
    return total.hexdigest()


def run(command, folder, limit, more=None, home=None):
    """One child, quiet and bounded. Nothing of our own environment goes to it, and it ends with all that it started."""
    env = {"PATH": f"{os.path.dirname(command[0])}:/usr/bin:/bin", "HOME": str(home or folder), "TMPDIR": str(home or folder), "LANG": "C.UTF-8", **(more or {})}
    try:
        child = subprocess.Popen(command, cwd=folder, env=env, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.PIPE, start_new_session=True)
    except OSError:
        raise Stop(f"{os.path.basename(command[0])} cannot be started") from None
    try:
        out, err = child.communicate(timeout=limit)
    except subprocess.TimeoutExpired:
        raise Stop(f"{os.path.basename(command[0])} did not come to its end in {limit} seconds") from None
    finally:
        try:
            os.killpg(child.pid, signal.SIGKILL)
        except (ProcessLookupError, PermissionError):
            pass
        child.wait()
    return child.returncode, out, err


class Tool:
    """The pinned wrangler, for two acts: it builds without the key, and it brings with the key what was built."""

    QUIET = {"CI": "1", "NO_COLOR": "1", "WRANGLER_SEND_METRICS": "false", "WRANGLER_WRITE_LOGS": "false", "WRANGLER_HIDE_BANNER": "true"}

    def __init__(self, settings, source):
        self.command = [settings["node"], os.path.join(settings["packages"], "wrangler/bin/wrangler.js"), "deploy", "--config", "wrangler.toml"]
        self.account, self.source = settings["account"], source

    def build(self):
        """The one file that Cloudflare is to run, as bytes."""
        code, out, err = run([*self.command, "--dry-run", "--outdir", "built"], self.source.place, 180, self.QUIET)
        built = self.source.place / "built"
        names = {path.name for path in built.glob("*")}
        if code != 0 or "index.js" not in names:
            raise Stop(f"main's gateway does not build: {foreign((out + err).decode('utf-8', 'replace'))}")
        if more := names - {"index.js", "index.js.map", "README.md"}:
            raise Stop(f"main's gateway builds into more than the one file that this program brings: {on_one_line(', '.join(sorted(more)))[:200]}")
        return (built / "index.js").read_bytes()

    def upload(self, key, bundle, top):
        """These bytes go up as they are: with --no-bundle the gateway is not built again where the key is, wrangler only looks what form the file
        has. Its source map stays behind. The folder for it is made after the build has ended, under a name that nobody knew, and nobody writes to
        it. --strict: when somebody changed the Worker by hand at Cloudflare, it stops and writes nothing over it."""
        folder, home = (Path(tempfile.mkdtemp(prefix=name, dir=top)) for name in ("up.", "home."))
        try:
            (folder / "index.js").write_bytes(bundle)
            (folder / "wrangler.toml").write_text(self.source.for_the_upload)
            for path in (folder / "index.js", folder / "wrangler.toml"):
                path.chmod(0o400)
            folder.chmod(0o500)
            code, out, err = run([*self.command, "--no-bundle", "--outdir", str(home / "out"), "--strict", "--tag", self.source.head, "--message", f"gateway-deploy {self.source.head[:12]}"],
                                 folder, 300, {**self.QUIET, "CLOUDFLARE_API_TOKEN": key, "CLOUDFLARE_ACCOUNT_ID": self.account}, home)
        finally:
            folder.chmod(0o700)   # so that it can go with the folder of the run
        said = foreign((out + err).decode("utf-8", "replace"))
        if code != 0:
            raise Stop(f"the upload ended with a fault: {said}")
        return said


# -- main, as GitHub has it --------------------------------------------------------------------------------------


class Source:
    """The head of main, fetched anew for each run into a folder that goes with it. Nothing that lies on this Mac is deployed."""

    def __init__(self, gateway, top):
        self.gateway, self.clone, self.place = gateway, top / "main.git", top / "place"
        self.place.mkdir()
        self.git("clone", "--quiet", "--bare", "--single-branch", "--branch", "main", "--filter=blob:none", REPOSITORY, str(self.clone), place=top)
        self.head = self.git("rev-parse", "refs/heads/main").strip()
        if not re.fullmatch(COMMIT, self.head):
            raise Stop("GitHub does not say what the head of main is")

    def git(self, *words, place=None, raw=False):
        code, out, err = run([GIT, *words], place or self.clone, 180, {"GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": "/dev/null", "GIT_TERMINAL_PROMPT": "0"})
        if code != 0:
            raise Stop(f"main could not be read from GitHub: git {words[0]}: {foreign(err.decode('utf-8', 'replace'))}")
        return out if raw else out.decode("utf-8", "replace")

    def title(self, commit):
        return on_one_line(self.git("log", "-1", "--format=%s", commit))[:160]

    def on_main(self, commit):
        return commit in self.git("rev-list", "refs/heads/main").split()

    def later(self, one, other):
        """The later one of two commits of main."""
        rows = self.git("rev-list", "refs/heads/main").split()
        return one if one in rows and rows.index(one) < rows.index(other) else other

    def titles(self, since):
        """Each change of the gateway's code between two commits, the newest first."""
        rows = self.git("log", "--no-merges", "--format=%h %s", f"{since}..{self.head}", "--", f"{self.gateway.folder}/src").splitlines()
        return [on_one_line(row)[:160] for row in rows]

    def changed(self, since, path):
        return [on_one_line(name) for name in self.git("diff", "--no-renames", "--name-only", since, self.head, "--", f"{self.gateway.folder}/{path}").splitlines()]

    def lay_out(self, own):
        """What is built, and nothing beside it: the code, how it is built, and the settings with the two lines that main does not name."""
        import tomllib   # here, for the Python that a caller has may be older than the one that does the work
        folder = self.gateway.folder
        packed = self.git("archive", "--format=tar", f"{self.head}:{folder}", "src", "tsconfig.json", "wrangler.toml", "package.json", raw=True)
        with tarfile.open(fileobj=io.BytesIO(packed)) as tar:
            tar.extractall(self.place, filter="data")
        path = self.place / "wrangler.toml"
        text = path.read_text()
        route = f'routes = [{{ pattern = "{self.gateway.host}", custom_domain = true }}]\n'
        wanted = re.sub(r"(?m)^\[", lambda first: route + "\n" + first[0], text, count=1)
        wanted = re.sub(rf'(?m)^(database_name = "{self.gateway.worker}")$', rf'\1\ndatabase_id = "{own["database_id"]}"', wanted)
        for_the_upload = re.sub(r"(?m)^main = .*$", 'main = "index.js"', wanted, count=1)
        try:
            before, after, brings = tomllib.loads(text), tomllib.loads(wanted), tomllib.loads(for_the_upload)
            as_built = brings == {**after, "main": "index.js"} and "build" not in brings   # a [build] would run where the key is
            route, number = after.pop("routes"), after["d1_databases"][0].pop("database_id")
        except (tomllib.TOMLDecodeError, KeyError, IndexError, TypeError):
            raise Stop("main's wrangler.toml has not the form that this program knows") from None
        if before != after or not as_built or before.get("name") != self.gateway.worker or number != own["database_id"] or route != [{"pattern": self.gateway.host, "custom_domain": True}]:
            raise Stop("main's wrangler.toml has not the form that this program knows")
        path.write_text(wanted)
        self.for_the_upload = for_the_upload


# -- the log --------------------------------------------------------------------------------------------------------------

LINE = re.compile(rf"(\S+) (\w+) (live|back) (BEGIN|\w+) commit=({COMMIT}|-) before=({VERSION}|-) after=({VERSION}|-) by=(\S+)(?: look=(\S+))?(?: (.*))?")


CALLER = "GATEWAY_DEPLOY_CALLER"
OF_THE_SYSTEM = {"LC_CTYPE", "__CF_USER_TEXT_ENCODING"}   # Python and macOS set these two themselves


def execute(python, words, env):
    os.execve(python, [python, "-I", os.path.abspath(__file__), *words], env)   # the tests start their own world here


def who_calls(settings, words):
    """Who calls, for the log: the session of the city that runs this, or the account at the keyboard. Nothing else of the caller's environment
    has a say. By now Python has read some of it, which certificates to trust for one, so the program starts itself anew without it, in the
    Python of its settings. It keeps its process number through that, and by the number it knows its own note from one that a caller typed."""
    env, python = os.environ, settings["python"]
    try:
        with open(python, "rb") as file:
            script = file.read(2) == b"#!"
    except OSError:
        raise Stop("the Python that the settings name cannot be read") from None
    if script:
        raise Stop("the Python that the settings name is a script. It must be the program itself")
    number, _, who = env.get(CALLER, "").partition(" ")
    if number == str(os.getpid()) and who:
        if not sys.flags.isolated or set(env) - OF_THE_SYSTEM != {CALLER} or not os.path.samefile(sys.executable, python):
            raise Stop("the program did not start anew as it should: the Python is another one than the settings name, or its environment is not empty")
        env.clear()
        return re.sub(r"[^A-Za-z0-9_@./-]+", "-", who)[:120]   # only what the caller says, and one word, so that it cannot break a line of the log
    who = env.get("GC_AGENT") or env.get("GC_SESSION_NAME") or f"{ACCOUNT.pw_name}@terminal"
    try:
        execute(python, words, {CALLER: f"{os.getpid()} {who}"})
    except OSError:
        raise Stop("the Python that the settings name cannot be started") from None


class Log:
    """Each run writes a line before its act and one at its end, and one between them when a look was bad. The file holds a second run off."""

    def __init__(self, gateway, who):
        self.gateway, self.who, self.path, self.file, self.begun = gateway, who, FOLDER / "log", None, False

    @contextmanager
    def alone(self):
        try:
            self.file = os.open(self.path, os.O_RDWR | os.O_APPEND | os.O_CREAT | os.O_NOFOLLOW, 0o600)
        except OSError:
            raise Stop(f"the log {self.path} cannot be written") from None
        try:
            fcntl.flock(self.file, fcntl.LOCK_EX | fcntl.LOCK_NB)
            yield
        except BlockingIOError:
            raise Stop("another gateway-deploy is running: wait for its end") from None
        finally:
            os.close(self.file)

    def busy(self):
        """Is a run at it now? The plan asks, and waits for nobody."""
        try:
            with open(self.path) as file:
                fcntl.flock(file, fcntl.LOCK_SH | fcntl.LOCK_NB)
        except FileNotFoundError:
            pass
        except BlockingIOError:
            return True
        except OSError:
            raise Stop(f"the log {self.path} cannot be read") from None
        return False

    def write(self, act, end, commit, before, after="-", words="", look=""):
        line = f"{datetime.now(timezone.utc):%Y-%m-%dT%H:%M:%SZ} {self.gateway.name} {act} {end} commit={commit or '-'} before={before} after={after} by={self.who}{f' look={look}' if look else ''}"
        line = scrub(f"{line} {on_one_line(words)}".rstrip())
        try:
            os.write(self.file, f"{line}\n".encode())
        except OSError:
            if end == "BEGIN":
                raise Stop(f"the log {self.path} cannot be written") from None
            say(f"This line is not in the log, which cannot be written: {line}", sys.stderr)
        self.begun = True

    WORDS = {"BEGIN", "DONE", "BAD_LOOK", "WENT_BACK", "NOT_BACK", "NOT_KNOWN", "STOPPED"}

    def runs(self):
        """Each run that began, the oldest first. A later line of a run says how far it came. A line with a word that this program does not write
        stops it: nobody can say what came of that run, and to guess could mean to go back to the wrong version."""
        try:
            lines = self.path.read_text(errors="replace").splitlines()
        except FileNotFoundError:
            return []
        except OSError:
            raise Stop(f"the log {self.path} cannot be read") from None
        runs = []
        for line in lines:
            row = LINE.fullmatch(line)
            if row and row[2] == self.gateway.name and row[4] not in self.WORDS:
                raise Stop(f"the log {self.path} has a line of {row[1]} with the word {row[4]}, which this program does not write",
                           f"{NOTHING}. A person looks at Cloudflare which version should be live, and then puts this log aside")
            if not row or row[2] != self.gateway.name or row[4] == "STOPPED":
                continue
            begins = row[4] == "BEGIN"
            one = Run(row[1], row[3], row[5], row[6], row[7], "" if begins else row[4], row[8], row[9] or "", row[10] or "")
            if begins or not runs or runs[-1].act != one.act:
                runs.append(one)
            else:
                runs[-1] = one._replace(at=runs[-1].at, look=runs[-1].look, after=runs[-1].after if one.after == "-" else one.after)
        return runs


# -- the acts ---------------------------------------------------------------------------------------------------------------


def in_words(source, live):
    if live.commit is None:
        return f"version {live.version}, made {live.made}. Neither its tag nor the settings say which commit it is"
    title = source.title(live.commit) if source.on_main(live.commit) else "not a commit of main"
    return f"version {live.version}, made {live.made}, commit {live.commit[:12]}: {title}"


def brought_by(run, live):
    """Is what is live the version that this run brought? Only our own tag proves it: the same commit can be deployed by hand as well."""
    return live.ours and live.commit == run.commit and live.version != run.before and run.after in ("-", live.version)


def open_end(log, live):
    """Words about the last run when it had no clear end, for the next one."""
    last = (log.runs() or [None])[-1]
    how = last and {"": "was cut off in the middle", "BAD_LOOK": "was cut off in the middle, on its way back after a bad look", "NOT_KNOWN": "had no clear end"}.get(last.end)
    if not how:
        return ""
    there = brought_by(last, live) if last.act == "live" else live.version == last.after
    now = "the version from before it is live" if live.version == last.before else "what it was bringing is live" if there else "neither what it was bringing nor the version from before is live"
    return f"The run of {last.at} (`{last.act}`, commit {last.commit[:12]}, by {last.by}) {how}. Now {now}."


def that_counts(log, live):
    """The last deploy of this program whose version came. Its line in the log names the version that it brought. Without one, two things prove
    that it came: that version is live, or a later `back` went from its commit to the version before it. Else it is passed over."""
    gone_back = set()
    for run in reversed(log.runs()):
        if run.act == "back":
            gone_back.add((run.commit, run.after))
        elif run.after != "-" or brought_by(run, live) or (run.commit, run.before) in gone_back:
            return run
    return None


def unfinished(log, live):
    """The last deploy of this program, when its version is live and the look after it never came to a good end."""
    last = that_counts(log, live)
    return last if last and last.end in ("", "NOT_KNOWN", *BAD_ENDS) and brought_by(last, live) else None


def ready(settings, gateway, source, live):
    """Everything that must be so before a deploy. Gives back what will change, by title, what the gateway says now, and what was built."""
    own = settings[gateway.name]
    if live.commit is None:
        raise Stop(f"it is not known which commit is live, so nobody can say what a deploy would change. Version {live.version}, made {live.made}, has no tag of this program, "
                   "and it is not the first_version of the settings. Before the first run a person looks whether it is the one that was there, and writes its id there. "
                   "Later it means that somebody deployed or changed the Worker by another way")
    if not source.on_main(live.commit):
        raise Stop(f"the commit that is live, {live.commit[:12]}, is not in main's history")
    if not any(name == gateway.database and kind == "d1" and own["database_id"] in json.loads(row).values() for name, kind, row in live.bindings):
        raise Stop("the settings name another database than the one that the live gateway uses")
    if (tool := sum_of(settings)) != settings["tool_sum"]:
        raise Stop(f"the tool that deploys is not the one that the settings name: Node or a file of its packages is another. Its sum is {tool}")
    since = source.later(own.get("looked_at", ""), live.commit)   # up to there a person has looked, and done what was to be done
    moved = [f"{name}: {why}" for path, why in GUARDED.items() for name in source.changed(since, path)]
    if moved:
        raise Stop("more than the code has changed since the live version, so this program does not deploy it. A person looks first at\n  " + "\n  ".join(moved))
    if not source.changed(live.commit, "src"):
        raise Same("there is nothing to deploy: the code that is live is main's")
    source.lay_out(own)
    bundle = Tool(settings, source).build()
    return source.titles(live.commit), ask_the_gateway(gateway), bundle


def plan(settings, gateway, top, log):
    source, live = Source(gateway, top), Cloudflare(settings, gateway).live()
    say(f"""THE PLAN for the gateway {gateway.name}, https://{gateway.host}. Nothing is done yet.
LIVE: {in_words(source, live)}.
MAIN: commit {source.head[:12]}: {source.title(source.head)}.""")
    if log.busy():
        say("A deploy is running at this moment: this plan may be old when it ends.")
    else:
        if words := open_end(log, live):
            say(words)
        if last := unfinished(log, live):
            if last.end in BAD_ENDS:
                raise Stop(f"the look after the deploy of {last.at} was bad, and its version is still live. The log says: {last.words}",
                           "The gateway needs the way back. When that is refused again, a person goes back at Cloudflare, on the page Deployments", f"{ME} {gateway.name} back")
            try:
                compared(gateway, unpacked(gateway, last.look), lambda: None)
            except Stop as ill:
                raise Stop(f"the deploy of {last.at} has no good end, its version is live, and at this one look the gateway is not well: {ill}",
                           f"Nobody has looked at it for long enough. The next command does, and goes back by itself when it is ill. `{gateway.name} back` goes back at once",
                           f"{ME} {gateway.name} live") from None
            say(f"THE LOOK AFTER THE DEPLOY OF {last.at} DID NOT COME TO A GOOD END, and its version is live. At this one look the gateway is well.\nMake the whole look up first, nothing new is uploaded: {ME} {gateway.name} live")
            return
    clear = [run for run in log.runs() if run.act == "live" and run.end not in ("", "NOT_KNOWN")]
    last = clear[-1] if clear and clear[-1].end in ("WENT_BACK", *BAD_ENDS) else None
    # Main moves many times a day, and mostly elsewhere: what counts is whether that which makes the gateway is still the same.
    bad = last and source.on_main(last.commit) and not any(source.changed(last.commit, path) for path in ("src", *GUARDED))
    if bad:
        say(f"This very code was deployed before, as commit {last.commit[:12]}, and the look after it was bad at {last.at}. The log says why.")
    try:
        titles, _, _ = ready(settings, gateway, source, live)
    except Same as same:
        if bad:
            raise Stop("the code that is live is main's, and the last look after this very code was bad",
                       *(("There is nothing to deploy. When the way back is refused, a person goes back at Cloudflare, on the page Deployments", f"{ME} {gateway.name} back")
                         if brought_by(last, live) else ("There is nothing to deploy. Another hand made this version live: a person looks whether it is well",))) from None
        say(f"NOTHING TO DO: {same}.")
        return
    say("WHAT CHANGES, by title:\n  " + "\n  ".join(titles or ["(no title: the code goes back to an earlier form)"]))
    say(f"""The settings, the packages and the database's form are as they are live. Main's gateway builds, and the live one answers as it should.
1. Main's commit is uploaded and takes over at once. The boxes' open connections break and come back by themselves.
2. For {WATCH} seconds the gateway is looked at: Cloudflare names the new version with the same bindings, and the gateway answers as before.
3. A bad look: it goes back to the version that is live now, looks again and says so.
Do it: {ME} {gateway.name} live
Back afterwards: {ME} {gateway.name} back""")


def same_as(cloudflare, version, bindings):
    """A look at Cloudflare's own word: this version answers, and it is bound to the same things as the one before."""
    def look():
        now = cloudflare.live()
        if now.version != version:
            raise Stop("Cloudflare names another version than the one that should answer")
        if now.bindings != bindings:
            raise Stop("the version that answers is not bound to the same things as the one before: " + ", ".join(sorted({row[0] for row in now.bindings ^ bindings})))
    return look


def switched(cloudflare, version):
    """Goes to an earlier version. "" when Cloudflare names it afterwards, also when the answer to the call itself was lost."""
    try:
        cloudflare.go_to(version)
        return ""
    except Stop as refused:
        try:
            return "" if cloudflare.live().version == version else str(refused)
        except Stop as silent:
            return f"{refused}. Then {silent}"


def live(settings, gateway, top, log):
    cloudflare = Cloudflare(settings, gateway)
    was = cloudflare.live()
    if words := open_end(log, was):
        say(words)
    if last := unfinished(log, was):
        say(f"The look after the deploy of {last.at} did not come to a good end. It is made up now, and nothing new is uploaded.")
        earlier = cloudflare.about(last.before)
        log.write("live", "BEGIN", last.commit, last.before, look=last.look)
        look_after(gateway, cloudflare, log, was, earlier, unpacked(gateway, last.look), "")
        say(f"This run made the look up and uploaded nothing. What main has by now, the plan says: {ME} {gateway.name}")
        return
    source = Source(gateway, top)
    titles, before, bundle = ready(settings, gateway, source, was)
    if cloudflare.live() != was:
        raise Stop("somebody else deployed or changed the Worker while this run got ready. Run the plan again", then=f"{ME} {gateway.name}")
    log.write("live", "BEGIN", source.head, was.version, look=packed(before))
    say(f"Uploading commit {source.head[:12]}: {'; '.join(titles)}")
    fault = said = ""
    try:
        said = Tool(settings, source).upload(cloudflare.key, bundle, top)
    except (Stop, KeyboardInterrupt) as broken:
        fault = str(broken) or "broken off"
    # What counts is what Cloudflare names, whatever the tool said. An upload that was cut off may still arrive a little later.
    now, silent = None, ""
    for turn in range(3):
        time.sleep(PAUSE if turn else 0)
        try:
            now, silent = cloudflare.live(), ""
        except Stop as nobody:
            now, silent = None, str(nobody)
        if now and now.version != was.version:
            break
    if now is None or now.version == was.version:   # it may have come, or still come: the next run holds this line against what is live then
        fault = fault or f"the tool named no fault. Its last words: {said}"
        seen = silent or f"Cloudflare names the version from before, {was.version}"
        log.write("live", "NOT_KNOWN", source.head, was.version, words=f"{fault}. Then: {seen}")
        raise Stop(f"{fault}. Then: {seen}", "It is not known whether the new version came, or still comes. The plan holds it against what is live", f"{ME} {gateway.name}")
    if now.commit != source.head:   # what this run brought is not known by its id, and may still come
        log.write("live", "NOT_KNOWN", source.head, was.version, words=f"{OTHERS}. Version {now.version} is live")
        raise Stop(OTHERS, f"Version {now.version} is live, and it is not from this run", f"{ME} {gateway.name}")
    look_after(gateway, cloudflare, log, now, was, before, fault)


OTHERS = "somebody else deployed or changed the Worker at the same time, so this run leaves it alone"


def look_after(gateway, cloudflare, log, now, was, before, fault):
    """The look after a deploy, and the way back when it is bad. `now` is the version that came, `was` the one from before it."""
    try:
        why, some = watch(gateway, before, same_as(cloudflare, now.version, was.bindings))
        if why and cloudflare.live().version != now.version:
            log.write("live", "NOT_KNOWN", now.commit, was.version, now.version, OTHERS)
            raise Stop(OTHERS, "Another version than this run's is live", f"{ME} {gateway.name}")
    except KeyboardInterrupt:   # no line for its end: the next run makes the look up
        raise Stop("broken off while the gateway was looked at", f"Commit {now.commit[:12]} is live as version {now.version}, and the look after it did not come to its end", f"{ME} {gateway.name} live") from None
    except Stop as silent:
        if silent.stands:
            raise
        why = f"{why}. {silent}"   # Cloudflare does not answer: the way back is tried all the same
    if not why:
        log.write("live", "DONE", now.commit, was.version, now.version, " ".join(filter(None, (fault, some))))
        say(f"DONE: commit {now.commit[:12]} is live as version {now.version}. For {WATCH} seconds the gateway was looked at, and it is well."
            + (f"\nNot all the time: {some}." if some else "") + (f"\nThe tool did not say so: {fault}." if fault else "") + f"\nBack, if it is ever needed: {ME} {gateway.name} back")
        return
    log.write("live", "BAD_LOOK", now.commit, was.version, now.version, why)   # each line names the version that came, wherever the gateway goes
    say(f"A BAD LOOK: {why}. Going back to version {was.version}.")
    refused = switched(cloudflare, was.version)
    wrong = refused or watch_the_way_back(gateway, before, same_as(cloudflare, was.version, was.bindings))
    if wrong:
        log.write("live", "NOT_BACK", now.commit, was.version, now.version, f"{why}. Then: {wrong}")
        raise Stop(f"the look after the deploy was bad: {why}. The way back did not end well either: {wrong}", "The gateway needs a person now", f"{ME} {gateway.name}")
    log.write("live", "WENT_BACK", now.commit, was.version, now.version, why)
    raise Stop(f"the look after the deploy was bad: {why}", f"It went back: version {was.version} is live again, and the gateway answers as it should")


def back(settings, gateway, top, log):   # it needs no look at GitHub, which may be away
    cloudflare = Cloudflare(settings, gateway)
    now = cloudflare.live()
    last = that_counts(log, now)
    if words := open_end(log, now):
        say(words)
    if not last and not any(run.act == "live" and run.before != now.version for run in log.runs()):
        raise Stop("the log has no deploy of this program to go back from")
    if last and now.version == last.before:
        raise Stop(f"the version from before the last deploy is live already, {now.version}")
    if not last or not brought_by(last, now):
        raise Stop("something else is live than the last deploy of this program: a person looks at it at Cloudflare first")
    earlier = cloudflare.about(last.before)
    log.write("back", "BEGIN", now.commit, now.version, last.before)
    # Held against how it was before that deploy, and never against the version that is left now: that one may be ill.
    wrong = switched(cloudflare, last.before) or watch_the_way_back(gateway, unpacked(gateway, last.look), same_as(cloudflare, last.before, earlier.bindings))
    if wrong:
        log.write("back", "NOT_KNOWN", now.commit, now.version, words=wrong)
        raise Stop(f"the way back did not end well: {wrong}", "It is not known here whether the gateway is well", f"{ME} {gateway.name}")
    log.write("back", "DONE", now.commit, now.version, last.before)
    say(f"DONE: version {last.before} is live again, the one from before the deploy of {last.at}. The gateway answers as it did before that.")


# -- the words at the keyboard -----------------------------------------------------------------------------------------


def words():
    parser = argparse.ArgumentParser(prog="gateway-deploy.py", description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter, allow_abbrev=False)
    parser.add_argument("gateway", choices=sorted(GATEWAYS), help="which gateway")
    parser.add_argument("act", nargs="?", choices=["plan", "live", "back"], default="plan", help="without a word it is the plan")
    return parser


def clear_away():
    """The folders of runs that were killed: main's code and nothing else. Only `live` does it, and only while it holds the log."""
    for left in FOLDER.glob("run.*"):
        try:
            if time.time() - left.lstat().st_mtime > 86400:
                for folder in left.glob("up.*") if not left.is_symlink() else ():
                    if not folder.is_symlink():
                        folder.chmod(0o700)   # it was made so that nobody writes to it
                shutil.rmtree(left, ignore_errors=True)
        except OSError:
            pass


def main(argv=None):
    os.umask(0o077)
    args, log = words().parse_args(argv), None
    gateway = GATEWAYS[args.gateway]
    for ends in (signal.SIGTERM, signal.SIGHUP):   # a time limit or a closed window: it still says and logs what stands
        if signal.getsignal(ends) == signal.SIG_DFL:
            signal.signal(ends, signal.default_int_handler)
    try:
        settings = read_settings(gateway)
        log = Log(gateway, who_calls(settings, [args.gateway, args.act]))
        log.runs()   # a log that cannot be read as it should stops it here, before the key is opened
        with tempfile.TemporaryDirectory(prefix="run.", dir=FOLDER, ignore_cleanup_errors=True) as top:
            if args.act == "plan":
                plan(settings, gateway, Path(top), log)
                return 0
            with log.alone():
                if args.act == "live":
                    clear_away()
                try:
                    {"live": live, "back": back}[args.act](settings, gateway, Path(top), log)
                except Stop as stop:
                    if not log.begun:
                        log.write(args.act, "STOPPED", None, "-", words=str(stop))
                    raise
        return 0
    except Stop as stop:
        say(f"STOP: {stop}.\nNOW: {stop.stands or NOTHING}.", sys.stderr)
        if stop.then:
            say(f"NEXT: {stop.then}", sys.stderr)
    except KeyboardInterrupt:
        say(f"STOP: broken off.\nNOW: {MAYBE if log and log.begun else NOTHING}.\nNEXT: {ME} {gateway.name}", sys.stderr)
    except Exception as fault:   # its words may hold anything, so only its kind and place are shown
        place = fault.__traceback__
        while place.tb_next:
            place = place.tb_next
        say(f"STOP: a fault in this program itself ({type(fault).__name__}, line {place.tb_lineno}).\nNOW: {MAYBE if log and log.begun else NOTHING}.\nNEXT: {ME} {gateway.name}", sys.stderr)
    return 1


if __name__ == "__main__":
    sys.exit(main())
