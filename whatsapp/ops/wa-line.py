#!/usr/bin/env python3
"""wa-line: the gateway of ONE customer's own WhatsApp number, from its making to its end.

THE KEYS THIS PROGRAM OPENS, all of them:
  ~/.config/citadel-mayor/cloudflare/api-token      our sign-in at Cloudflare. It makes, rolls and removes
                                                    a gateway and its store, and ends the box's key and
                                                    codes in it (make, enroll, roll, status, remove).
  ~/.config/citadel-mayor/whatsapp/META_APP_SECRET  the secret Meta signs every notice with. It is put
                                                    into each new gateway (make).
  INFISICAL_TOKEN, from the environment             the agents' own sign-in at our vault, where each line's
                                                    admin key lies (every act).
No key is printed, in no act and in no error. None is written into the list or onto a command line.
wrangler, which deploys a gateway, gets the first one in its environment and none of the others. The box
gets its own key to its gateway through the installed box runner, which opens the host's key itself (enroll).

A line is called wa- and eight signs drawn at random. Its gateway, its store and its address carry that
name, so none of them can hold a customer's. Every act takes --dry: it says what it would do, opens no
key and calls nobody.

The app's secret is one for all lines. When it is changed, every gateway refuses every notice until it has
the new one, and no act of this program puts it there yet. When Meta itself resets it after a leak,
every customer signs up again.
"""
import argparse
from concurrent.futures import ThreadPoolExecutor
from contextlib import contextmanager, nullcontext
from datetime import datetime, timedelta, timezone
import fcntl
import http.client
import json
import os
from pathlib import Path
import re
import secrets
import shlex
import stat
import subprocess
import sys
import tarfile
import tempfile
import time
import tomllib
from urllib.error import HTTPError
from urllib.parse import quote, urlencode
from urllib.request import HTTPRedirectHandler, ProxyHandler, Request, build_opener

HOME = Path.home()
CLOUDFLARE_KEY = HOME / ".config/citadel-mayor/cloudflare/api-token"
APP_SECRET = HOME / ".config/citadel-mayor/whatsapp/META_APP_SECRET"
FOLDER = HOME / ".config/whatsapp-lines"   # lines.json and settings.json: no key is in either
CLOUDFLARE = "https://api.cloudflare.com/client/v4"
VAULT = "https://app.infisical.com"

SIGNS = "abcdefghjkmnpqrstuvwxyz23456789"   # none that is easily taken for another
NAME = r"wa-[a-hjkmnp-z2-9]{8}"
MARK_DAYS = 31      # the owner is asked about training once a month
SECRET_NAMES = ("META_APP_SECRET", "META_VERIFY_TOKEN", "ADMIN_TOKEN", "WRAP_KEY")
LEAVING = ("overrides", "subscription", "key")
CODE_SECONDS = 600  # how long an enrolment code may live once it leaves this program
# What one account holds, by Cloudflare's own pages as read on 2026-12-29.
ROOM = {"free": {"gateways": 100, "stores": 10, "timed jobs": 5}, "paid": {"gateways": 500, "stores": 1_000_000, "timed jobs": 1000}}
ADDRESSES = 100     # custom domains in one zone, on either plan
CRONS = ["2,17,32,47 * * * *"]   # a line's one timed job: the look at Meta, and once a day the cleaning
PAUSE = 5           # seconds between two looks at a gateway that is not ready yet
SETTINGS = ("cloudflare_account", "cloudflare_plan", "zone", "vault_project", "vault_environment", "vault_folder",
            "meta_app_id", "packs_repo", "pnpm", "signup_page", "box_runner", "box_preamble")
# What a gateway's wrangler.toml may hold. Anything else might be a store that two customers would share.
KNOWN = {"name", "main", "compatibility_date", "compatibility_flags", "routes", "d1_databases", "durable_objects",
         "migrations", "triggers", "observability", "vars", "workers_dev", "preview_urls"}


class Stop(Exception):
    """The act ends here. The words are for the person at the keyboard and hold no key."""


class NoAnswer(Stop):
    pass


class Joined(Stop):
    """A number has joined this line, whatever the list says of it."""


class Refused(Stop):
    def __init__(self, words, code, own=None):
        super().__init__(words)
        self.code, self.own = code, own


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


def foreign(text):
    """Words of another program or server, fit to be shown: no key, no long run of signs that might be one."""
    text = re.sub(r"[A-Za-z0-9_+/=.-]{24,}", "(...)", scrub(str(text)))
    return "".join(c if c.isprintable() else " " for c in text)[-300:].strip()


def open_key(path):
    try:
        with os.fdopen(os.open(path, os.O_RDONLY | os.O_NOFOLLOW)) as file:
            mode = os.fstat(file.fileno()).st_mode
            value = file.read(4097).strip()
    except (OSError, UnicodeError):
        raise Stop(f"cannot read {path}") from None
    if not stat.S_ISREG(mode) or mode & 0o077:
        raise Stop(f"{path} must be a file that only you can read (600)")
    if not re.fullmatch(r"[!-~]{16,4096}", value):
        raise Stop(f"{path} does not hold one key")
    return hide(value)


def vault_sign_in():
    token = os.environ.get("INFISICAL_TOKEN", "")
    if not re.fullmatch(r"[!-~]{20,8192}", token):
        raise Stop("no sign-in at the vault: source ~/.config/infisical-agent/token.sh first")
    return hide(token)


# -- calls ----------------------------------------------------------------------------------------------


class NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, *args):
        return None   # a key goes to the address it was meant for, or nowhere


OPENER = build_opener(ProxyHandler({}), NoRedirect)


def outside(request):
    return request   # the tests put their stand-in here


def send(who, method, url, key=None, body=None, timeout=30):
    """One call. Gives back the status, the answer as an object (or None) and the answer as text."""
    data = None if body is None else json.dumps(body).encode()
    request = Request(url, data=data, method=method, headers={"User-Agent": "wa-line/1", "Accept": "application/json"})
    if data:
        request.add_header("Content-Type", "application/json")
    if key:
        request.add_unredirected_header("Authorization", "Bearer " + key)
    try:
        try:
            answer = OPENER.open(outside(request), timeout=timeout)
        except HTTPError as refused:
            answer = refused
        with answer:
            status, text = answer.status, answer.read(8_000_000).decode("utf-8", "replace")
    except (OSError, http.client.HTTPException, ValueError):
        raise NoAnswer(f"{who} did not answer") from None
    try:
        parsed = json.loads(text)
    except ValueError:
        parsed = None
    return status, parsed if isinstance(parsed, dict) else None, text


class Cloudflare:
    def __init__(self, settings, key=None):
        self.root = f"{CLOUDFLARE}/accounts/{settings['cloudflare_account']}"
        self.key = key or open_key(CLOUDFLARE_KEY)
        self.found = set()   # the paths of stores and addresses that were found under a line's own name

    def ask(self, method, path, body=None):
        """Every change goes through here, and nothing but a line's own things can be changed."""
        if method != "GET" and path not in self.found and not (
                method == "POST" and path == "/d1/database" and re.fullmatch(NAME, (body or {}).get("name", ""))
                or method == "POST" and path.endswith("/query") and path.removesuffix("/query") in self.found
                or method == "PUT" and re.fullmatch(rf"/workers/scripts/{NAME}/secrets", path)
                or method == "DELETE" and re.fullmatch(rf"/workers/scripts/{NAME}\?force=true", path)):
            raise Stop("this program changes nothing at Cloudflare that is not a line's")
        status, answer, text = send("Cloudflare", method, self.root + path, self.key, body)
        if status == 200 and answer and answer.get("success") is True or status in (200, 204) and method == "DELETE" and not text:
            return answer or {}
        errors = answer.get("errors") if answer else None
        first = errors[0] if isinstance(errors, list) and errors and isinstance(errors[0], dict) else {}
        raise Refused(f"Cloudflare refused {method} {path.split('?')[0]} (HTTP {status}) {foreign(first.get('message', ''))}".strip(), status, first.get("code"))

    def own(self, path, *gone):
        """One thing asked for by its own name. None only when Cloudflare says, by its own code for such a thing, that it is
        not there: a list without it is no proof, and neither is any other 404. The addresses and the codes are those by which
        wrangler 4.154 itself asks whether a gateway and a store exist."""
        try:
            return self.ask("GET", path).get("result") or {}
        except Refused as no:
            if no.own in gone:
                return None
            raise

    def has_gateway(self, line):
        return self.own(f"/workers/services/{line}", 10007, 10090) is not None

    def store(self, line):
        """The number of the line's own store, or None."""
        found = self.own(f"/d1/database/{line}", 7404)
        if found is None:
            return None
        if found.get("name") != line or not isinstance(found.get("uuid"), str):
            raise Stop("Cloudflare gave no clear answer about the store")
        self.found.add(f"/d1/database/{found['uuid']}")
        return found["uuid"]

    def all(self, path):
        """The whole list, page after page."""
        rows, page = [], 1
        while True:
            answer = self.ask("GET", f"{path}?page={page}&per_page=100")
            some, info = answer.get("result"), answer.get("result_info") or {}
            if not isinstance(some, list) or not all(isinstance(row, dict) for row in some):
                raise Stop(f"Cloudflare gave no list for {path}")
            new = [row for row in some if row not in rows]
            rows += new
            if not new or len(rows) >= info.get("total_count", float("inf")):   # not every list names its total
                return rows
            page += 1

    def gateways(self):
        return {row.get("id") for row in self.all("/workers/scripts")}

    def stores(self):
        return self._by_name("/d1/database", "name", "uuid", NAME)

    def addresses(self, zone):
        return self._by_name("/workers/domains", "hostname", "id", rf"{NAME}\.{re.escape(zone)}")

    def _by_name(self, path, name, number, ours):
        found = {row.get(name): row.get(number) for row in self.all(path)}
        self.found |= {f"{path}/{value}" for key, value in found.items() if re.fullmatch(ours, str(key))}
        return found

    def runs(self, line):
        """What the gateway of this line is made of: its plain settings, the names of its keys, its store."""
        rows = (self.ask("GET", f"/workers/scripts/{line}/settings").get("result") or {}).get("bindings") or []
        kinds = lambda kind: {row.get("name"): row for row in rows if row.get("type") == kind}
        return ({name: row.get("text") for name, row in kinds("plain_text").items()}, set(kinds("secret_text")),
                (kinds("d1").get("DB") or {}).get("id"))

    def count(self, line, what):
        """One number out of the line's own store."""
        rows = self.ask("POST", f"/d1/database/{self.store(line)}/query", {"sql": f"SELECT {what} AS live"})
        try:
            return int(rows["result"][0]["results"][0]["live"])
        except (KeyError, IndexError, TypeError, ValueError):
            raise Stop("the store gave no clear answer") from None

    def in_store(self, line, change, left, what):
        """One change in the line's own store. It counts when nothing of what should be gone is counted any more."""
        self.ask("POST", f"/d1/database/{self.store(line)}/query", {"sql": change})
        if self.count(line, left):
            raise Stop(f"{what} does not read as ended")

    def opened_the_door(self, line):
        """Whether a box has opened this door with its key: then the key is in use, and the people and the talk hang on it."""
        return self.count(line, "(SELECT COUNT(*) FROM door WHERE city_id IS NOT NULL)") > 0

    def limit_codes(self, line, seconds):
        """No enrolment code that is not used yet lives longer than this; 0 ends it now."""
        late = f"used_at IS NULL AND expires_at > unixepoch() + {seconds}" if seconds else "used_at IS NULL AND expires_at > 0"
        self.in_store(line, f"UPDATE enroll_codes SET expires_at = {f'unixepoch() + {seconds}' if seconds else 0} WHERE {late}",
                      f"(SELECT COUNT(*) FROM enroll_codes WHERE {late})", "an enrolment code")

    def end_box_key(self, line):
        """The box's key to its gateway, and every enrolment code that could still make one."""
        self.in_store(line, "UPDATE credentials SET revoked_at = unixepoch() WHERE revoked_at IS NULL; "
                            "UPDATE enroll_codes SET expires_at = 0 WHERE used_at IS NULL",
                      "(SELECT COUNT(*) FROM credentials WHERE revoked_at IS NULL) + "
                      "(SELECT COUNT(*) FROM enroll_codes WHERE used_at IS NULL AND expires_at > 0)", "the box's key to its gateway")

    def timed_jobs(self, names):
        return sum(len((self.ask("GET", f"/workers/scripts/{quote(name, safe='')}/schedules").get("result") or {}).get("schedules") or [])
                   for name in names)


class Vault:
    """Our own vault. It holds one thing for each line: the admin key of its gateway."""

    def __init__(self, settings):
        self.key = vault_sign_in()
        self.place = {"workspaceId": settings["vault_project"], "environment": settings["vault_environment"],
                      "secretPath": settings["vault_folder"]}

    @staticmethod
    def name(line):
        return f"LINE_{line[3:].upper()}_ADMIN"

    def ask(self, method, name="", body=None):
        url = f"{VAULT}/api/v3/secrets/raw" + (f"/{name}" if name else "?" + urlencode(self.place))
        status, answer, _ = send("the vault", method, url, self.key, {**self.place, **body} if body is not None else None)
        if status != 200 or answer is None:
            raise Stop(f"the vault refused {method} {name or 'the list'} (HTTP {status})")
        return answer

    def all(self):
        rows = self.ask("GET").get("secrets")
        if not isinstance(rows, list):
            raise Stop("the vault gave no list")
        return {row.get("secretKey"): hide(row["secretValue"]) for row in rows if isinstance(row, dict) and row.get("secretValue")}

    def admin_key(self, line):
        key = self.all().get(self.name(line))
        if not key:
            raise Stop(f"the vault holds no admin key for {line}")
        return key

    def put(self, line, value):
        name = self.name(line)
        self.ask("PATCH" if name in self.all() else "POST", name, {"secretValue": value, "type": "shared"})
        if self.all().get(name) != value:
            raise Stop("the vault did not keep the admin key")

    def drop(self, line):
        if self.name(line) in self.all():
            self.ask("DELETE", self.name(line), {"type": "shared"})
            if self.name(line) in self.all():
                raise Stop("the admin key is still in the vault")


def a_code(value):
    """A short word of a gateway's own, such as signed_up; anything longer is not shown."""
    return value if isinstance(value, str) and re.fullmatch(r"[a-z_]{1,24}", value) else None


def a_commit(value):
    return value[:12] if isinstance(value, str) and re.fullmatch(r"[0-9a-f]{40}", value) else "no version"


class Gateway:
    """The admin side of one line's gateway."""

    def __init__(self, row, key):
        self.address, self.key = row["address"], key

    def ask(self, method, path, body=None, timeout=30):
        status, answer, _ = send("the gateway", method, self.address + path, self.key, body, timeout)
        if status != 200 or answer is None:
            code = a_code((answer or {}).get("error"))
            raise Refused(f"the gateway refused {path} (HTTP {status}{', ' + code if code else ''})", code)
        return answer

    def look(self):
        line = self.ask("GET", "/v1/admin/line")
        door = line.get("door")
        if not isinstance(door, dict) or door.get("state") not in ("open", "closed", "held") or line.get("key") not in ("none", "held", "wiped"):
            raise Stop("the gateway gave no clear answer about its door and its key")
        return line

    def speaks_as(self, commit):
        """The same, from the version that was just deployed: for some seconds the one before may still answer."""
        seen = self.look()
        if seen.get("commit") != commit:
            raise Stop(f"the gateway answers as {a_commit(seen.get('commit'))} and not as {commit[:12]}")
        return seen

    def box_keys(self):
        """How many keys to this gateway are out: one box has one."""
        cities = self.ask("GET", "/v1/admin/cities").get("cities")
        if not isinstance(cities, list) or not all(isinstance(city, dict) and isinstance(city.get("credentials"), int) for city in cities):
            raise Stop("the gateway does not say which box has a key")
        return [city.get("box_name") for city in cities for _ in range(city["credentials"])]

    def hold(self):
        """Our stop. It counts when it reads back, not when the gateway says yes."""
        self.ask("POST", "/v1/admin/door", {"state": "held"})
        if self.look()["door"]["state"] != "held":
            raise Stop("the gateway said yes, and its door is not held")

    def well(self):
        status, answer, _ = send("the gateway", "GET", self.address + "/healthz")
        if status != 200 or not answer or answer.get("ok") is not True:
            raise Stop(f"the gateway is not well (HTTP {status} on /healthz)")

    def meets_meta(self, word):
        """Meta's own check, as Meta makes it: the right word is echoed, a wrong one is refused."""
        for given, good in ((word, True), (word[::-1], False)):
            challenge = str(secrets.randbelow(10**9))
            status, _, text = send("the gateway", "GET", self.address + "/meta/webhook?" + urlencode(
                {"hub.mode": "subscribe", "hub.verify_token": given, "hub.challenge": challenge}))
            if (status == 200 and text == challenge) is not good:
                raise Stop(f"the gateway does not answer Meta's check as it should (HTTP {status})")


def until(look, tries):
    """A new gateway, key or address needs a moment until every one of Cloudflare's places has it."""
    for left in range(tries - 1, -1, -1):
        try:
            return look()
        except Joined:
            raise
        except Stop:
            if not left:
                raise
            time.sleep(PAUSE)


# -- the list of lines and the settings ------------------------------------------------------------------


def today():
    return datetime.now(timezone.utc).date()


def a_day(text):
    try:
        if re.fullmatch(r"\d{4}-\d\d-\d\d", text):
            return datetime.strptime(text, "%Y-%m-%d").date()
    except ValueError:
        pass
    raise Stop(f"{foreign(text)!r} is no day: write YYYY-MM-DD")


def plain(what, value):
    """Words a person typed for the list: one line, and nothing that could be a key."""
    if not value.strip() or len(value) > 120 or not value.isprintable():
        raise Stop(f"{what} must be one plain line of at most 120 signs")
    if re.search(r"[A-Za-z0-9_+/=-]{32,}", value):
        raise Stop(f"{what} looks like a key, and no key goes into the list")
    return value.strip()


def private_json(path):
    try:
        with os.fdopen(os.open(path, os.O_RDONLY | os.O_NOFOLLOW)) as file:
            if stat.S_IMODE(os.fstat(file.fileno()).st_mode) != 0o600:
                raise Stop(f"{path} must have the mode 600")
            return json.load(file)
    except FileNotFoundError:
        return None
    except (OSError, ValueError):
        raise Stop(f"{path} cannot be read as it should be. Nothing was done") from None


def read_settings():
    settings = private_json(FOLDER / "settings.json")
    if not isinstance(settings, dict):
        raise Stop(f"{FOLDER / 'settings.json'} is missing: INSTALL.md says what goes into it")
    missing = [name for name in SETTINGS if not isinstance(settings.get(name), str) or not settings[name]]
    if missing:
        raise Stop(f"settings.json lacks {', '.join(missing)}")
    if settings["cloudflare_plan"] not in ROOM or not re.fullmatch(r"[a-z0-9-]+(\.[a-z0-9-]+)+", settings["zone"]):
        raise Stop("settings.json: cloudflare_plan is free or paid, and zone is a domain's name")
    return settings


def read_list(settings):
    data = private_json(FOLDER / "lines.json")
    if data is None:
        return {"lines": {}, "left": []}
    try:
        rows = data["lines"].items()
        good = isinstance(data["left"], list) and all(
            re.fullmatch(NAME, line) and row["address"] == f"https://{line}.{settings['zone']}"
            and row["state"] in ("making", "standing", "leaving") and isinstance(row["box"], str) and isinstance(row["name"], str) for line, row in rows)
    except (KeyError, TypeError, AttributeError):
        good = False
    if not good:
        raise Stop("lines.json is not as this program writes it. Nothing was done")
    return data


@contextmanager
def lock(name, wait=True):
    FOLDER.mkdir(mode=0o700, parents=True, exist_ok=True)
    with os.fdopen(os.open(FOLDER / name, os.O_RDWR | os.O_CREAT | os.O_NOFOLLOW, 0o600)) as file:
        try:
            fcntl.flock(file, fcntl.LOCK_EX | (0 if wait else fcntl.LOCK_NB))
        except BlockingIOError:
            raise Stop("another make, enroll, roll or remove is running: wait for its end") from None
        yield


def write_down(settings, change):
    """The one road to the list: read it, change it, and put the whole new file in the place of the old."""
    with lock("lock"):
        data = read_list(settings)
        change(data)
        number, name = tempfile.mkstemp(dir=FOLDER, prefix="lines.")   # mkstemp makes it 600
        try:
            with os.fdopen(number, "w") as file:
                file.write(scrub(json.dumps(data, indent=1, sort_keys=True)) + "\n")
                file.flush()
                os.fsync(file.fileno())
            os.replace(name, FOLDER / "lines.json")
        except BaseException:
            os.unlink(name)
            raise


def the_row(data, line):
    if line not in data["lines"]:
        raise Stop(f"{line if re.fullmatch(NAME, line) else 'that'} is no line on the list")
    return data["lines"][line]


# -- the gateway's program ---------------------------------------------------------------------------------


def run(args, cwd=None, home=None, more=None, what=None, text=None):
    """Another program, with nothing of our environment but what it needs to run."""
    env = {name: os.environ[name] for name in ("PATH", "TMPDIR", "LANG") if name in os.environ}
    env.update({"HOME": str(home or HOME)}, **(more or {}))
    try:
        done = subprocess.run([str(arg) for arg in args], cwd=cwd, env=env, input=text or "",
                              capture_output=True, text=True, errors="replace", timeout=900)
    except (OSError, subprocess.SubprocessError):
        raise Stop(f"{what} did not run to its end") from None
    if done.returncode:
        raise Stop(f"{what} failed (exit {done.returncode}): {foreign(done.stderr or done.stdout)}")
    return done.stdout


@contextmanager
def the_program(settings, commit):
    """The gateway's program at one commit of main, in a folder of its own that is gone at the end."""
    if not re.fullmatch(r"[0-9a-f]{40}", commit):
        raise Stop("--commit wants a whole commit of 40 signs")
    git = ["git", "-C", settings["packs_repo"]]
    run([*git, "fetch", "--quiet", "origin", "+refs/heads/main:refs/remotes/origin/main"], what="git fetch")
    try:
        run([*git, "merge-base", "--is-ancestor", commit, "refs/remotes/origin/main"], what="git")
    except Stop:
        raise Stop(f"{commit[:12]} is not on main: only what was merged is deployed") from None
    with tempfile.TemporaryDirectory(prefix="wa-line-") as folder:
        folder = Path(folder).resolve()
        run([*git, "archive", "--format=tar", "-o", folder / "source.tar", commit, "whatsapp"], what="git archive")
        with tarfile.open(folder / "source.tar") as tar:
            tar.extractall(folder, filter="data")
        gateway, home = folder / "whatsapp/gateway", folder / "home"
        home.mkdir()
        try:
            base = tomllib.loads((gateway / "wrangler.toml").read_text())
            if "LINE_MODE" not in (gateway / "src/index.ts").read_text():
                raise Stop("the gateway of that commit knows no mode for a customer's own number")
        except (OSError, ValueError):
            raise Stop("that commit has no gateway that can be read") from None
        strange = sorted(set(base) - KNOWN)
        if strange or [store.get("binding") for store in base.get("d1_databases", [])] != ["DB"] \
                or any("script_name" in row for row in base.get("durable_objects", {}).get("bindings", [])):
            raise Stop(f"wrangler.toml holds something this program does not know ({', '.join(strange) or 'a store'}): two customers might share it")
        # The tools get a home of their own, so no login that lies in ours is opened by them.
        run([settings["pnpm"], "install", "--frozen-lockfile", "--ignore-scripts"], cwd=gateway, home=home, what="pnpm install")
        yield gateway, home, base


def deploy(settings, cloudflare, program, line, store, commit):
    """The tables first, then the program. Keys that stand in the gateway stay as they are."""
    gateway, home, base = program
    address = f"{line}.{settings['zone']}"
    config = {**base, "name": line, "workers_dev": False, "preview_urls": False, "triggers": {"crons": CRONS},
              "routes": [{"pattern": address, "custom_domain": True}],
              "d1_databases": [{**base["d1_databases"][0], "database_name": line, "database_id": store}],
              "vars": {**base.get("vars", {}), "LINE_MODE": "clients", "LINE_COMMIT": commit, "PUBLIC_URL": f"https://{address}",
                       "META_APP_ID": settings["meta_app_id"]}}
    (gateway / "wrangler.line.json").write_text(json.dumps(config))
    more = {"CLOUDFLARE_API_TOKEN": cloudflare.key, "CLOUDFLARE_ACCOUNT_ID": settings["cloudflare_account"], "CI": "1",
            "WRANGLER_SEND_METRICS": "false", "WRANGLER_LOG_PATH": str(home / "wrangler.log"), "NO_COLOR": "1"}
    for what, args in (("putting the tables in", ["d1", "migrations", "apply", line, "--remote"]), ("the deploy", ["deploy"])):
        run([gateway / "node_modules/.bin/wrangler", *args, "-c", "wrangler.line.json"], cwd=gateway, home=home, more=more, what=what)

    def as_deployed():
        plain_text, _, bound = cloudflare.runs(line)
        if (plain_text.get("LINE_MODE"), plain_text.get("LINE_COMMIT"), bound) != ("clients", commit, store):
            raise Stop("Cloudflare does not show the gateway as it was deployed")
    until(as_deployed, 4)


# -- the acts --------------------------------------------------------------------------------------------------


def room(settings, cloudflare):
    gateways, stores = cloudflare.gateways(), cloudflare.stores()
    zone = "." + settings["zone"]
    have = {"gateways": len(gateways), "stores": len(stores)}
    limits = ROOM[settings["cloudflare_plan"]]
    if settings["cloudflare_plan"] == "free":   # on the paid plan the gateways run out first
        have["timed jobs"] = cloudflare.timed_jobs(gateways)
    full = [f"{count} of {limits[what]} {what}" for what, count in have.items() if count >= limits[what]]
    addresses = sum(str(name).endswith(zone) for name in cloudflare.addresses(settings["zone"]))
    if addresses >= ADDRESSES:
        full.append(f"{addresses} of {ADDRESSES} addresses under {settings['zone']}")
    if full:
        raise Stop(f"our Cloudflare account has no room for one more line ({settings['cloudflare_plan']} plan: {', '.join(full)}). Nothing was made")


def make(args, settings, data):
    if args.again:
        row = the_row(data, args.again)
        if row["state"] != "making":
            raise Stop(f"{args.again} was made to its end: --again is for a making that stopped")
        line, box, contact, business = args.again, row["box"], row["contact"], row["name"]
    else:
        if not args.box or not args.contact or not args.name:
            raise Stop("make wants --box, --contact and --name")
        if not re.fullmatch(r"[a-z0-9]{10}", args.box):
            raise Stop("--box wants the box's id at our host, ten signs: enroll reaches no other")
        if len(args.name) > 80:
            raise Stop("--name must have at most 80 signs")
        line, box, contact = None, args.box, plain("--contact", args.contact)
        business = " ".join(plain("--name", args.name).split())
        taken = [name for name, row in data["lines"].items() if row["box"] == box]
        if taken:
            raise Stop(f"that box has a line already: {taken[0]}")
    if args.dry:
        say(f"would make {line or 'a line wa- and eight signs'} for {business}, answered by the box {box}: a gateway, a store, an address, keys of its own, a row in the list")
        return 0
    cloudflare, vault, app_secret = Cloudflare(settings), Vault(settings), open_key(APP_SECRET)
    vault.all()   # it opens for us, before anything is made
    if not line:
        room(settings, cloudflare)
    if line:
        try:
            keys_stand(settings, cloudflare, vault, line, data["lines"][line])
        except Joined:
            raise
        except Stop:
            pass   # a gateway that does not answer may be what this is for: it is asked again before a key is written
    with the_program(settings, args.commit) as program:
        if not line:
            line = "wa-" + "".join(secrets.choice(SIGNS) for _ in range(8))
            if line in data["lines"] or cloudflare.has_gateway(line) or cloudflare.store(line):
                raise Stop("the name that was drawn is taken: run it again")
            # The row comes first, so nothing can stand at Cloudflare that no list knows.
            write_down(settings, lambda data: data["lines"].update({line: {
                "name": business, "box": box, "contact": contact, "address": f"https://{line}.{settings['zone']}", "account": None, "joined": None,
                "mark": None, "state": "making", "made": str(today()), "commit": args.commit, "done": []}}))
        try:
            seen = finish(settings, cloudflare, vault, app_secret, program, line, args.commit)
        except Joined:
            raise
        except Stop as stop:
            raise Stop(f"{line}: {stop}.\nIt is on the list as not finished. Go on: make --again {line} --commit {args.commit}\n"
                       f"Or take it away: remove {line} {line}") from None
    say(f"{line} stands at https://{line}.{settings['zone']}, and no number has joined it yet. {door(line, seen)}")
    return 0


def door(line, seen):
    """The door in words, as it was read."""
    return {"closed": "The door is closed until the owner's word on the box opens it.", "open": "The door is open.",
            "held": f"The door is HELD ({a_code(seen['door'].get('why')) or 'no reason given'}): open {line} lets go of it."}[seen["door"]["state"]]


def keys_stand(settings, cloudflare, vault, line, row):
    """Whether the gateway has its keys already. The vault gets the admin key last, so without it there no ticket was ever given
    and nobody joined. With it the gateway itself must say that nobody has: the list may be an old one."""
    if not cloudflare.has_gateway(line) or Vault.name(line) not in vault.all():
        return False
    seen = Gateway(row, vault.admin_key(line)).look()
    if seen["key"] == "none":
        return True
    if seen["key"] == "held":
        write_down(settings, lambda data: the_row(data, line).update(state="standing", commit=seen.get("commit") or row["commit"]))
        joined(settings, line, row, seen)
    raise Joined(f"a number has joined {line}, so it was finished long ago: the list is older than the line. "
                 "None of its keys was changed, and the list is set right. Now: status")


def finish(settings, cloudflare, vault, app_secret, program, line, commit):
    if not cloudflare.store(line):
        cloudflare.ask("POST", "/d1/database", {"name": line})

    def store_stands():
        return cloudflare.store(line) or stop("Cloudflare does not show the store that was made")
    deploy(settings, cloudflare, program, line, until(store_stands, 4), commit)
    row = {"address": f"https://{line}.{settings['zone']}", "commit": commit, "account": None, "joined": None}
    keep = until(lambda: keys_stand(settings, cloudflare, vault, line, row), 60)
    made = {name: hide(secrets.token_urlsafe(32)) for name in (SECRET_NAMES[1:2] if keep else SECRET_NAMES[1:])}
    for name, value in {"META_APP_SECRET": app_secret, **made}.items():
        cloudflare.ask("PUT", f"/workers/scripts/{line}/secrets", {"name": name, "text": value, "type": "secret_text"})
    if not cloudflare.runs(line)[1] >= set(SECRET_NAMES):
        raise Stop("Cloudflare does not show all four keys in the gateway")
    if not keep:
        vault.put(line, made["ADMIN_TOKEN"])
    gateway = Gateway(row, made.get("ADMIN_TOKEN") or vault.admin_key(line))
    seen = until(lambda: gateway.speaks_as(commit), 60)   # a new address waits for its certificate
    until(gateway.well, 12)
    until(lambda: gateway.meets_meta(made["META_VERIFY_TOKEN"]), 12)
    if seen["door"]["state"] == "open" or seen["key"] != "none":
        raise Stop("a new gateway must have a closed door and no customer's key, and this one has not")
    write_down(settings, lambda data: data["lines"][line].update(state="standing", commit=commit))
    return seen


def stop(words):
    raise Stop(words)


# What runs on the box, as its own user in its city's folder. "sh -eu" ends it at the first act that fails.
ON_THE_BOX = """
timeout 120 gc whatsapp enroll --line clients --gateway "$2" --code "$1" --name "$3" </dev/null >/dev/null 2>&1
timeout 90 gc service restart whatsapp-clients </dev/null >/dev/null 2>&1
sleep 15
timeout 60 gc whatsapp status --line clients --json </dev/null 2>/dev/null
"""


def enroll(args, settings, data):
    row = the_row(data, args.line)
    if row["state"] != "standing":
        raise Stop(f"{args.line} is {row['state']}: no box gets a key to it")
    if args.dry:
        say(f"would give the box {row['box']} its key to {args.line} and look whether it holds it")
        return 0
    cloudflare, gateway = Cloudflare(settings), Gateway(row, Vault(settings).admin_key(args.line))
    if gateway.box_keys():
        if not args.again:
            raise Stop(f"a key to {args.line} is out already. When the box never got it, or has lost it: enroll {args.line} --again takes it back and gives a new one")
        if cloudflare.opened_the_door(args.line):
            raise Stop("the box has opened the door with the key that is out, and the people and the talk hang on it. "
                       "They have to be moved in the store first, and this program has no act for that")
        cloudflare.end_box_key(args.line)
        write_down(settings, lambda data: the_row(data, args.line).update(box_seen=None))
    code = gateway.ask("POST", "/v1/admin/enroll-codes", {"city_name": row["box"]}).get("code")
    if not isinstance(code, str) or not re.fullmatch(r"[0-9A-Z]{4}(-[0-9A-Z]{4}){3}", code):
        raise Stop("the gateway gave no enrolment code as it should be")
    hide(code)
    sent = False
    try:
        # The box runner keeps the text of each command for good, and the code stands in it.
        cloudflare.limit_codes(args.line, CODE_SECONDS)
        sent = True
        fault, works = hand_over(args, settings, row, code)
        # What counts is the gateway: a key is out only when the box itself came and fetched it.
        holds = gateway.box_keys()
    finally:
        try:
            cloudflare.limit_codes(args.line, 0)
        except Stop as stop:   # what became of the box's key is said below, whatever happens here
            say(f"The code could not be ended ({stop}). " + (
                "When it was not used it ends by itself, ten minutes after it was sent to the box." if sent else
                "It was sent to no box, and it ends by itself in three days."), sys.stderr)
    if fault or holds != [row["box"]]:
        raise Stop(f"{fault or 'the box says yes'}, and at the gateway {len(holds)} key(s) are out where one should be. "
                   "Look on the box: gc whatsapp status --line clients")
    if works:
        write_down(settings, lambda data: the_row(data, args.line).update(box_seen=str(today())))
    say(f"{args.line}: the box {row['box']} reached its gateway and holds its one key there" + ("." if works else ", not used yet."))
    say(door(args.line, gateway.look()))
    return 0


def hand_over(args, settings, row, code):
    """Have the box fetch its key with this code. Gives back what went wrong, or None, and whether the box says that the key works."""
    try:
        preamble = "".join(line for line in Path(settings["box_preamble"]).read_text().splitlines(True) if not line.startswith("#"))
    except (OSError, UnicodeError):
        return "the box preamble cannot be read", False
    # The box's own register names its city's folder. The text goes over standard input, so the code is on no command line of this Mac.
    command = ("CITY_DIR=$({\n" + preamble + "\n} >/dev/null 2>&1; printf '%s' \"$CITY_DIR\")\n"
               'test -n "$CITY_DIR" && cd "$CITY_DIR" && exec '
               + shlex.join(["runuser", "-u", "agent", "--", "env", "HOME=/home/node", "GC_HOME=/home/node/.gc",
                             "PATH=/home/node/.local/bin:/usr/local/bin:/usr/bin:/bin",
                             "sh", "-eu", "-c", ON_THE_BOX, "sh", code, row["address"], row["box"]]) + "\n")
    try:
        out = run([sys.executable, "-I", settings["box_runner"], row["box"], "/dev/stdin", "root", "--timeout", "360", "--max-bytes", "12000",
                   "--why", f"{args.line}: the box gets its key to its WhatsApp gateway",
                   *(["--owner-yes", args.owner_yes] if args.owner_yes else [])], what="the box runner", text=command)
        head, _, said = out.partition("--- stdout ---\n")
        # The runner ends with 0 when the box's own command failed, so its head is read.
        if not re.search(r"^exit_?[cC]ode = 0$", head, re.M) or "truncated = True" in head:
            return "the box did not come to the end of it", False
        says = json.loads(said.partition("--- stderr ---\n")[0])["health"]["gateway_auth"]
    except (ValueError, KeyError, TypeError):
        return "the box gave no clear answer", False
    except Stop as stop:
        return str(stop), False
    return None if says in ("ok", "not tried") else "the box says that it has no good key", says == "ok"


def mark(args, settings, data):
    row = the_row(data, args.line)
    if row["state"] != "standing":
        raise Stop(f"{args.line} is {row['state']}: a mark is for a line that stands")
    seen, by = a_day(args.day), plain("--by", args.by)
    if seen > today():
        raise Stop("the day of the mark lies in the future")
    if (today() - seen).days > MARK_DAYS:
        raise Stop(f"a mark holds {MARK_DAYS} days, and this one is older: look again")
    if args.dry:
        say(f"would write down for {args.line}: no training, seen on {seen} by {by}")
        return 0
    gateway = Gateway(row, Vault(settings).admin_key(args.line))
    write_down(settings, lambda data: the_row(data, args.line).update(mark={"day": str(seen), "by": by, "how": args.how}))
    try:   # the box learns the day from its gateway, so that it can ask the owner again in time
        if gateway.ask("POST", "/v1/admin/line", {"no_training": str(seen)}).get("no_training") != str(seen):
            raise Stop("it keeps another day")
    except Stop as stop:
        raise Stop(f"the mark stands in the list, but the gateway did not take it: {stop}. The box does not know the day yet: run it again") from None
    say(f"{args.line}: no training, seen on {seen} by {by}. It holds until {seen + timedelta(days=MARK_DAYS)}.")
    return 0


def mark_age(row):
    return (today() - a_day(row["mark"]["day"])).days if row["mark"] else None


def ticket(args, settings, data):
    row = the_row(data, args.line)
    name = row["name"]   # the line's own, from its making: a slip of the line cannot put another business's name on its link
    age = mark_age(row)
    if row["state"] != "standing":
        raise Stop(f"{args.line} is {row['state']}: no ticket")
    if age is None:
        raise Stop("no ticket: this line has no no-training mark. Look at the account the box answers with, then: mark LINE --by ... --day ... --how ...")
    if not 0 <= age <= MARK_DAYS:
        raise Stop(f"no ticket: the no-training mark is of {row['mark']['day']}, and it holds {MARK_DAYS} days. Look again, then: mark")
    if args.dry:
        say(f"would ask {args.line} for one sign-up ticket for {name} and print the owner's link")
        return 0
    answer = Gateway(row, Vault(settings).admin_key(args.line)).ask("POST", "/v1/admin/signup-tickets", {"name": name})
    paper, ends = answer.get("ticket"), answer.get("expires_at")
    if not isinstance(paper, str) or not re.fullmatch(r"[A-Za-z0-9_-]{43}", paper) or not isinstance(ends, int) or scrub(paper) != paper:
        raise Stop("the gateway gave no ticket as it should be")
    if answer.get("name") != name:
        raise Stop("no link: the gateway did not keep the name of the business, so the owner could not see a mix-up. Is its version new enough?")
    say(f"Good once, until {datetime.fromtimestamp(ends, timezone.utc):%Y-%m-%d %H:%M} UTC. For the owner alone:", sys.stderr)
    # The one thing of this kind that is printed: the owner must get it. It opens this line's sign-up and nothing else.
    print(f"For {name}, answered by the box {row['box']}:\n{settings['signup_page']}{'?lang=' + args.lang if args.lang else ''}#{args.line[3:]}.{paper}", flush=True)
    return 0


def close(args, settings, data):
    if bool(args.line) == args.all:
        raise Stop("close wants one line, or --all")
    lines = {args.line: the_row(data, args.line)} if args.line else data["lines"]
    if args.dry:
        say(f"would hold the door of: {', '.join(lines) or 'no line on the list'}" + (", and of every line that only the vault knows" if args.all else ""))
        return 0
    keys = Vault(settings).all()
    if args.all:   # the vault knows each line too, so a lost list leaves no door open
        known = ("wa-" + name[5:13].lower() for name in keys if re.fullmatch(r"LINE_[A-Z0-9]{8}_ADMIN", name))
        lines = {**{line: {"address": f"https://{line}.{settings['zone']}", "state": "ON NO LIST"} for line in known if re.fullmatch(NAME, line)}, **lines}
    if not lines:
        say("there is no line, on the list or in the vault")
        return 0

    def one(line):
        try:
            key = keys.get(Vault.name(line))
            if not key:
                raise Stop("the vault holds no admin key for it")
            Gateway(lines[line], key).hold()
            return line, None
        except Stop as stop:
            return line, str(stop)
    with ThreadPoolExecutor(max_workers=16) as pool:
        ends = list(pool.map(one, lines))
    bad = 0
    for line, fault in ends:
        # Two kinds of line can answer nobody, not yet or not any more: one that never got its admin key, so nobody could join it, and
        # one whose leaving came past its door. An unfinished line that has its key is not believed: the list may be an old one.
        row = lines[line]
        idle = "never finished, no number is on it" if row["state"] == "making" and Vault.name(line) not in keys else \
            "leaving, its door was held on the way" if any(step.startswith("meta: ") for step in row.get("done", [])) else None
        bad += bool(fault and not idle)
        say(f"{line}  " + ("held" if not fault else f"{idle} ({fault})" if idle else f"NOT CONFIRMED: {fault}")
            + (". IT IS ON NO LIST" if row["state"] == "ON NO LIST" else ""))
    return int(bad > 0)


def health(seen):
    """What the gateway's last look at Meta found; empty before it has looked."""
    found = seen.get("health")
    found = found if isinstance(found, dict) else {}
    when = found.get("checked_at")
    return {"fault": a_code(found.get("fault")), "mark": found.get("mark") if found.get("mark") in ("GREEN", "YELLOW", "RED") else None,
            "card_missing": found.get("card_missing") is True,
            "checked": f"{datetime.fromtimestamp(when, timezone.utc):%Y-%m-%d %H:%M} UTC" if isinstance(when, int) else None}


def open_(args, settings, data):
    row = the_row(data, args.line)
    if row["state"] != "standing":
        raise Stop(f"{args.line} is {row['state']}: its door stays as it is")
    if args.dry:
        say(f"would let go of the door of {args.line}")
        return 0
    gateway = Gateway(row, Vault(settings).admin_key(args.line))
    gateway.ask("POST", "/v1/admin/door", {"state": "closed"})
    seen = gateway.look()
    state = seen["door"]["state"]
    if state == "held":
        raise Stop("the gateway said yes, and its door is still held")
    say(f"{args.line}: our hold is off, and the door is {state}." + (" By the owner's word the box opens it." if state == "closed" else ""))
    if health(seen).get("fault"):
        say(f"The last check found a fault ({health(seen)['fault']}), so the next one may hold it again.")
    return 0


def roll(args, settings, data):
    if bool(args.line) == args.all:
        raise Stop("roll wants one line, or --all")
    lines = {args.line: the_row(data, args.line)} if args.line else {
        line: row for line, row in sorted(data["lines"].items()) if row["state"] == "standing"}
    if args.line and lines[args.line]["state"] == "making":
        raise Stop(f"{args.line} is not finished: make --again {args.line}")
    if args.dry:
        for line, row in lines.items():
            say(f"would roll {line} from {row['commit'][:12]} to {foreign(args.commit[:12])}")
        say(f"would roll {len(lines)} in all, one after the other")
        return 0
    order, rolled = list(lines), []
    cloudflare, keys = Cloudflare(settings), Vault(settings).all()
    with the_program(settings, args.commit) as program:
        for line in order:
            try:
                roll_one(settings, cloudflare, keys, program, line, lines[line], args)
            except Stop as stop:
                rest = order[len(rolled) + 1:]
                raise Stop(f"{line} is NOT WELL: {stop}.\nBack to what it ran: roll {line} --commit {lines[line]['commit']}\n"
                           f"Rolled: {', '.join(rolled) or 'none'}. Not touched: {', '.join(rest) or 'none'}") from None
            rolled.append(line)
            say(f"{line}  runs {args.commit[:12]} and is well")
    return 0


def roll_one(settings, cloudflare, keys, program, line, row, args):
    key, store = keys.get(Vault.name(line)), cloudflare.store(line)
    if not key or not store or not cloudflare.has_gateway(line):
        raise Stop("its gateway, its store or its admin key is not there")
    gateway = Gateway(row, key)
    try:
        before = gateway.look()
    except Stop:
        if args.all:
            raise
        before = None   # a gateway that does not answer may be what this roll is for
    deploy(settings, cloudflare, program, line, store, args.commit)
    after = until(lambda: gateway.speaks_as(args.commit), 12)
    until(gateway.well, 12)   # asked last, or the old version's good answer would stand for the new one
    door = after["door"]["state"]
    if before and (door not in (before["door"]["state"], "held") or after["key"] != before["key"]):
        raise Stop(f"its door was {before['door']['state']} and is {door}, its customer's key was {before['key']} and is {after['key']}")
    write_down(settings, lambda data: the_row(data, line).update(commit=args.commit))   # the list names what was well


def status(args, settings, data):
    lines = {args.line: the_row(data, args.line)} if args.line else data["lines"]
    if args.dry:
        say(f"would look at {', '.join(lines) or 'no line'}, at Cloudflare and in the vault, and write down a number that has joined")
        return 0
    cloudflare, keys = Cloudflare(settings), Vault(settings).all()
    gateways, stores, addresses = cloudflare.gateways(), cloudflare.stores(), cloudflare.addresses(settings["zone"])
    wrong = 0
    for line, row in sorted(lines.items()):
        faults, seen, boxes = [], None, None
        for what, there in (("gateway", line in gateways), ("store", line in stores),
                            ("address", f"{line}.{settings['zone']}" in addresses), ("admin key", Vault.name(line) in keys)):
            if not there:
                faults.append(f"it has no {what}")
        if not faults:
            try:
                runs = cloudflare.runs(line)[0].get("LINE_COMMIT")
                if runs != row["commit"]:
                    faults.append(f"it runs {a_commit(runs)}, the list says {row['commit'][:12]}")
                gateway = Gateway(row, keys[Vault.name(line)])
                gateway.well()
                seen = gateway.look()
                boxes = gateway.box_keys()
                if len(boxes) > 1:
                    faults.append(f"{len(boxes)} keys of boxes are out where one should be")
                if seen["door"]["state"] == "held" and a_code(seen["door"].get("why")) != "us":
                    faults.append(f"the gateway holds the door itself: {a_code(seen['door'].get('why'))}")
                if seen["key"] == "held":
                    joined(settings, line, row, seen)
                if boxes and not row.get("box_seen") and cloudflare.opened_the_door(line):
                    row["box_seen"] = str(today())
                    write_down(settings, lambda data: the_row(data, line).update(box_seen=row["box_seen"]))
                if row["mark"] and seen.get("no_training") != row["mark"]["day"]:
                    faults.append(f"the gateway does not know the no-training mark of {row['mark']['day']}: run mark again")
            except Stop as stop:
                faults.append(str(stop))
        if row["state"] != "standing":
            faults.append("its making is not finished: make --again " + f"{line} --commit {row['commit']}, or remove {line} {line}" if row["state"] == "making"
                          else f"its leaving is not finished: remove {line} {line}")
        age = mark_age(row)
        say(f"{line}  {row['state']}  {row['name']}, answered by the box {row['box']}  {row['address']}")
        say(f"  runs {row['commit'][:12]}, door {seen['door']['state'] if seen else 'not known'}, customer's key {seen['key'] if seen else 'not known'}")
        say("  box's key: " + ("not known" if boxes is None else f"none yet: enroll {line}" if not boxes else
                                 f"in use, seen since {row['box_seen']}" if row.get("box_seen") else "issued, not yet seen from the box"))
        if seen and health(seen)["checked"]:
            found = health(seen)
            say(f"  Meta, looked at {found['checked']}: mark {found['mark'] or 'none yet'}, fault {found['fault'] or 'none'}"
                + (", NO CARD is on file there" if found["card_missing"] else ""))
        begun = seen and seen["key"] == "held" and seen.get("joined_at") is None
        say("  number: " + ("a sign-up has begun and is not finished" if begun else
                            f"joined {row['joined']}, account {row['account']}" if row["joined"] else "none has joined"))
        say(f"  no-training mark: " + ("NONE" if age is None else f"{row['mark']['day']} by {row['mark']['by']}" + (
            "" if age <= MARK_DAYS else ", TOO OLD: the owner is asked again")))
        for fault in faults:
            say(f"  WRONG: {fault}")
        wrong += bool(faults)
    if not args.line:
        there = {name for name in {*gateways, *stores} if re.fullmatch(NAME, str(name))}
        there |= {name.split(".")[0] for name in addresses if re.fullmatch(rf"{NAME}\.{re.escape(settings['zone'])}", str(name))}
        for name in sorted(there - set(data["lines"])):
            say(f"{name}  WRONG: it stands at Cloudflare and is on no list")
            wrong += 1
        say(f"{len(lines)} on the list, {wrong} wrong")
    return int(wrong > 0)


def joined(settings, line, row, seen):
    """The two facts Meta may ask us for that only the gateway knows. A sign-up that is not finished has none."""
    account, when = seen.get("waba_id"), seen.get("joined_at")
    if when is None:
        return
    if not (isinstance(account, str) and re.fullmatch(r"\d{5,30}", account) and isinstance(when, int)):
        raise Stop(f"{line}: a number has joined, and the gateway does not say which account or when")
    new = {"account": account, "joined": f"{datetime.fromtimestamp(when, timezone.utc):%Y-%m-%d}"}
    if {name: row[name] for name in new} != new:
        write_down(settings, lambda data: the_row(data, line).update(new))
        row.update(new)


def remove(args, settings, data):
    row = the_row(data, args.line)
    say(f"{args.line}, {row['name']}, answered by the box {row['box']}. This goes, for good:")
    say(f"  the gateway {args.line} at {row['address']}, with every key in it, the customer's too")
    say("  its store: who wrote, whose chat it is, who said stop, what the box has not fetched yet")
    say(f"  the key of the box to it, and its admin key {Vault.name(args.line)} in our vault")
    say("  the row in the list, with the name and the contact")
    if args.again != args.line:
        raise Stop(f"nothing was touched. To do it, type the name twice: remove {args.line} {args.line}")
    if args.dry:
        say("would do it in this order: " + ", ".join(
            ["the door held", "the box's key", *(f"{step} at Meta" for step in LEAVING[:2]), "the customer's key", "the address", "the gateway", "the store", "our vault", "the list"]))
        return 0
    cloudflare, vault = Cloudflare(settings), Vault(settings)
    try:
        at_meta = leave(settings, cloudflare, vault, args.line, row, args.without_meta)
        take_away(settings, cloudflare, vault, args.line)
    except Stop as stop:
        raise Stop(f"{args.line}: {stop}.\nRun it again: it goes on where it stopped. A door that was held stays held") from None
    write_down(settings, lambda data: (data["lines"].pop(args.line), data["left"].append(
        {"line": args.line, "box": row["box"], "joined": row["joined"], "left": str(today()), "at_meta": at_meta})))
    say(f"{args.line} is gone: no gateway, no store, no address, no key, no row with us.")
    if at_meta != "never joined":
        say(f"At Meta: {at_meta}.")
        say("Not in our hands: the owner ends Meta's side himself in the app: Settings, Account, Business Platform, Disconnect Account.")
    say("Not touched by this: what the box itself keeps of this line.")
    return 0


def patient(call):
    """A gateway that is in the middle of a call to Meta says busy; that lasts two minutes at the most."""
    for _ in range(36):
        try:
            return call()
        except Refused as refused:
            if refused.code != "busy":
                raise
            time.sleep(PAUSE)
    return call()


# Why a step at Meta was not done, in words.
NOT_TAKEN_BACK = {"key_refused": "Meta no longer takes this customer's key; often the owner has ended it already", "refused": "Meta refused it",
                  "key_unreadable": "the gateway cannot open the customer's key, because its WRAP_KEY is another one than at the sign-up", "no_answer": "no clear answer came"}


def leave(settings, cloudflare, vault, line, row, without_meta):
    """The gateway's own part: door held, then Meta's side taken back, then the customer's key wiped."""
    done = list(row["done"])

    def note(step):
        done.append(step)
        write_down(settings, lambda data: the_row(data, line).update(state="leaving", done=done))

    def outcome():
        return next((step.removeprefix("meta: ") for step in done if step.startswith("meta: ")), None)

    if outcome():
        return outcome()   # its part is done and read back: its address may be gone by now
    if not cloudflare.has_gateway(line):
        if row["state"] == "making":
            note("meta: never joined")
            return outcome()
        if not cloudflare.store(line):
            raise Stop("Cloudflare shows neither its gateway nor its store. That is no proof that they are gone: "
                       "is cloudflare_account in settings.json the account they were made in?")
        note("meta: not taken back")
        say("NOT TAKEN BACK at Meta: the gateway was gone before it could do it, and only it had the customer's key.")
        return outcome()
    if row["state"] == "making" and Vault.name(line) not in vault.all():
        note("meta: never joined")   # it stopped before the vault had its admin key, so no ticket was ever given
        return outcome()
    try:
        gateway = Gateway(row, vault.admin_key(line))
        gateway.hold()
        seen = gateway.look()
    except Stop as stop:
        if row["state"] == "making" and without_meta:
            note("meta: not known: the gateway did not answer")
            return outcome()
        way = f"make --again {line} --commit {row['commit']}, then again. When it never answers: remove {line} {line} --without-meta" \
            if row["state"] == "making" else f"roll {line} --commit ..., then again"
        raise Stop(f"{stop}. Its door comes first, so nothing else was touched. If the gateway is broken: {way}") from None
    if seen["key"] == "held":
        joined(settings, line, row, seen)
    note("held")
    cloudflare.end_box_key(line)
    results, told = {}, {}
    for step in LEAVING:
        if step == "key" and told and seen["key"] == "held" and not without_meta:
            # Most of these can pass, and once the key is wiped nobody but the owner can take our side off his account.
            raise Stop(f"{'; '.join(told.values())}. The customer's key stays for now, so that Meta can be asked again. "
                       f"When it stays so: remove {line} {line} --without-meta")
        try:
            answer = patient(lambda: gateway.ask("POST", "/v1/admin/leave", {"step": step}, timeout=90))   # it asks Meta several times
        except Stop as stop:
            # Only Meta's silence can be passed over. The steps after it are then out of order, and with the operator's word the key goes
            # with the gateway and its store. Without that word a key that was not wiped stops it.
            silent = isinstance(stop, Refused) and stop.code in ("meta_error", "out_of_order")
            if not silent or step == "key" and not without_meta:
                way = f". When its version has no way out yet: roll {line} --commit ..., then again" \
                    if isinstance(stop, Refused) and not silent and stop.code != "busy" else ""
                raise Stop(f"{stop}{way}") from None
            answer = {"result": "no_answer"}
        result = answer.get("result")
        if result not in ("gone", "none") and (result not in NOT_TAKEN_BACK or step == "key" and result != "no_answer"):
            raise Stop(f"the gateway did not say that {step} is gone")
        seen = gateway.look()
        still = {"overrides": seen.get("overrides") != "none", "subscription": seen.get("subscribed") is not False, "key": seen["key"] == "held"}[step]
        if still and result in ("gone", "none"):
            raise Stop(f"the gateway said yes, and {step} still reads as there")
        if seen["door"]["state"] != "held":
            raise Stop("its door is no longer held")
        results[step] = result
        if result in NOT_TAKEN_BACK and step != "key":
            numbers = "/".join(str(answer.get(name)) for name in ("meta_status", "meta_code") if isinstance(answer.get(name), int))
            told[step] = f"{step}: {NOT_TAKEN_BACK[result]}" + (f" ({numbers})" if numbers else "")
        note(step)
    if told:
        say("NOT TAKEN BACK at Meta. It may stand on the customer's account until the owner ends it himself:")
        for words in told.values():
            say("  " + words)
        note("meta: not taken back: " + ", ".join(f"{step} ({results[step]})" for step in told))
    else:
        note("meta: " + ("never joined" if set(results.values()) == {"none"} and not row["joined"] else "taken back"))
    return outcome()


def take_away(settings, cloudflare, vault, line):
    """Address, gateway, store, vault: each is asked for by its name, taken away, and looked for again."""
    host = f"{line}.{settings['zone']}"
    for what, there, path in (
            ("address", lambda: cloudflare.addresses(settings["zone"]).get(host), "/workers/domains/{}"),
            ("gateway", lambda: line if cloudflare.has_gateway(line) else None, "/workers/scripts/{}?force=true"),
            ("store", lambda: cloudflare.store(line), "/d1/database/{}")):
        number = there()
        if number:
            cloudflare.ask("DELETE", path.format(number))

            def gone():
                if there():
                    raise Stop(f"Cloudflare said yes, and the {what} is still there")
            until(gone, 4)
    vault.drop(line)


# -- the words at the keyboard -----------------------------------------------------------------------------------


def words():
    parser = argparse.ArgumentParser(prog="wa-line", description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    acts = parser.add_subparsers(dest="act", required=True, metavar="ACT")

    def act(name, does, text):
        one = acts.add_parser(name, help=text, description=text)
        one.add_argument("--dry", action="store_true", help="say what it would do; open no key, call nobody")
        one.set_defaults(does=does)
        return one
    one = act("make", make, "a new line: gateway, store, address and keys of its own; its door is closed")
    one.add_argument("--box", help="the box that will answer, by its id at our host")
    one.add_argument("--contact", help="whom Meta or we can reach at the customer")
    one.add_argument("--name", metavar="BUSINESS", help="the business; its owner reads this name on the sign-up page before the button")
    one.add_argument("--commit", required=True, help="the gateway's program, a whole commit of main")
    one.add_argument("--again", metavar="LINE", help="finish a making that stopped")
    one = act("enroll", enroll, "give the line's box its key to the gateway, and look whether it holds it")
    one.add_argument("line", metavar="LINE")
    one.add_argument("--again", action="store_true", help="the box never got its key, or has lost it: take that key back first")
    one.add_argument("--owner-yes", metavar="WORDS", help="passed to the box runner, for a box whose owner is asked first")
    one = act("mark", mark, f"write down that the box's AI account does not train on what it reads; it holds {MARK_DAYS} days")
    one.add_argument("line", metavar="LINE")
    one.add_argument("--by", required=True, help="who saw it")
    one.add_argument("--day", required=True, help="YYYY-MM-DD")
    one.add_argument("--how", required=True, choices=["plan", "switch"], help="plan: business or by key; switch: the training switch was seen off")
    one = act("ticket", ticket, "the owner's sign-up link, good once; it needs a no-training mark that still holds")
    one.add_argument("line", metavar="LINE")
    one.add_argument("--lang", choices=["pt", "en"])
    one = act("status", status, "each line, what stands of it, and what stands at Cloudflare on no list")
    one.add_argument("line", metavar="LINE", nargs="?")
    one = act("close", close, "hold the door: nobody is answered, and the box cannot open it")
    one.add_argument("line", metavar="LINE", nargs="?")
    one.add_argument("--all", action="store_true", help="every line; one that fails does not stop the others")
    one = act("open", open_, "take our hold off; the owner's word on the box opens the door")
    one.add_argument("line", metavar="LINE")
    one = act("roll", roll, "a new version of the gateway's program; --all stops at the first line that is not well")
    one.add_argument("line", metavar="LINE", nargs="?")
    one.add_argument("--all", action="store_true")
    one.add_argument("--commit", required=True)
    one = act("remove", remove, "a customer leaves: everything of the line goes, for good")
    one.add_argument("line", metavar="LINE")
    one.add_argument("again", metavar="LINE", nargs="?", help="the same name once more")
    one.add_argument("--without-meta", action="store_true", help="go on although our side at Meta cannot be taken back")
    return parser


def main(argv=None):
    os.umask(0o077)
    args = words().parse_args(argv)
    try:
        settings = read_settings()
        # One of these at a time. close waits for none of them.
        alone = args.does in (make, enroll, roll, remove) and not args.dry
        with lock("act.lock", wait=False) if alone else nullcontext():
            return args.does(args, settings, read_list(settings))
    except Stop as stop:
        say(f"STOP: {stop}.", sys.stderr)
    except KeyboardInterrupt:
        say("STOP: broken off. What was done is on the list; run it again.", sys.stderr)
    except Exception as fault:   # its words may hold anything, so only its kind and place are shown
        place = fault.__traceback__
        while place.tb_next:
            place = place.tb_next
        say(f"STOP: a fault in this program itself ({type(fault).__name__}, line {place.tb_lineno}).", sys.stderr)
    return 1


if __name__ == "__main__":
    sys.exit(main())
