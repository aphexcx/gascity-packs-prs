#!/usr/bin/env python3
"""wa-token.py: a new Meta token for the Dynasty number's own gateway, and only then the end of an old one.

THE TRAP: the button "Revoke tokens" at Meta ends EVERY token of the system user "dynastywhatsapp", the one
the gateway runs on with it, and the Dynasty number falls silent for every customer. Nobody presses it. The
way is: a new token, set, tested by a message, and then ONE old token ended by this program.

  1. At Meta, make a new token for that system user: our app, "Never" as its end, and the permissions
     whatsapp_business_messaging, whatsapp_business_management and business_management.
  2. wa-token.py set --way-back NAME  asks for the new token at a hidden prompt, checks it at Meta, keeps
                                      a copy in our vault and sets it on the gateway.
  3. A person writes to the Dynasty number and gets an answer. Nothing else proves the token.
  4. wa-token.py end NAME             ends the old token for good.

THE WAY BACK, between 2 and 4: wa-token.py set --held NAME. NAME says where the old value lies:
  META_ACCESS_TOKEN...   the key file of that name in ~/.config/citadel-mayor/whatsapp
  GATEWAY_TOKEN_...      a copy that an earlier `set` put into our vault
Nobody can read a token back out of the gateway. When no such file or copy holds an old token that still
lives, there is no way back: `set` then wants --no-way-back, and says so before it asks for the new one.

THE KEYS THIS PROGRAM OPENS, all of them:
  ~/.config/citadel-mayor/cloudflare/api-token      sets META_ACCESS_TOKEN on the gateway whatsapp-gateway,
                                                    asks which version of it answers, and changes nothing else
  ~/.config/citadel-mayor/whatsapp/META_APP_SECRET  Meta wants it for the look at a token and for its end
  the old token that is named                       as above
  INFISICAL_TOKEN, from the environment             the agents' own sign-in at our vault
No key is printed, in no act and in no error, and none stands on a command line.
"""
import argparse
from contextlib import contextmanager
from datetime import datetime, timezone
import fcntl
import getpass
import hashlib
import http.client
import json
import os
from pathlib import Path
import re
import shlex
import stat
import sys
import tempfile
import time
from urllib.error import HTTPError
from urllib.parse import urlencode
from urllib.request import HTTPRedirectHandler, ProxyHandler, Request, build_opener
import warnings

GATEWAY = "whatsapp-gateway"     # the Dynasty number's, and no other
SECRET = "META_ACCESS_TOKEN"
KEYS = Path.home() / ".config/citadel-mayor"
CLOUDFLARE_KEY = KEYS / "cloudflare/api-token"
APP_SECRET = KEYS / "whatsapp/META_APP_SECRET"
FOLDER = Path.home() / ".config/wa-token"   # settings.json and state.json: no key is in either
CLOUDFLARE = "https://api.cloudflare.com/client/v4"
VAULT = "https://app.infisical.com"
META = "https://graph.facebook.com/v26.0"   # the version the gateway itself speaks
NEEDS = ("whatsapp_business_messaging", "whatsapp_business_management")
A_NEW_ONE_TOO = ("business_management",)   # it is the caller when an old one is ended
IN_A_FILE, IN_THE_VAULT = r"META_ACCESS_TOKEN(_[A-Za-z0-9_]+)?", r"GATEWAY_TOKEN_\d{8}_\d{6}"
SETTINGS = {"cloudflare_account": r"[0-9a-f]{32}", "vault_project": r"\S+", "vault_environment": r"\S+", "vault_folder": r"/\S*",
            "meta_app_id": r"\d+", "phone_number_id": r"\d+", "dynasty_number": r"\+[\d ()-]{8,24}"}
WORD = "it answered"
DEPLOY = "deploy the commit that should run, with `wrangler deploy` and not with `wrangler rollback`"
PAUSE = 5   # seconds between two looks
SETTLED = 60   # for so many seconds after a change the version before may still answer
ME = shlex.quote(os.path.abspath(sys.argv[0]))   # so that a command on the screen can be copied


class Stop(Exception):
    """The act ends here. The words are for the person at the keyboard and hold no key; `ways` are the commands that go on
    from here, each on a line of its own so that it can be copied."""

    def __init__(self, words, *ways):
        super().__init__(words)
        self.ways = ways


class NoAnswer(Stop):
    pass


class NotTheNewest(Stop):
    pass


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
    """Words of another server, fit to be shown: no key, no long run of signs that might be one."""
    text = re.sub(r"[A-Za-z0-9_+/=.-]{24,}", "(...)", scrub(str(text)))
    return "".join(c if c.isprintable() else " " for c in text)[-300:].strip().rstrip(".")


def one_key(value, what):
    value = value.strip()
    if not re.fullmatch(r"[!-~]{16,4096}", value):
        raise Stop(f"{what} is not one key")
    return hide(value)


def open_key(path):
    try:
        with os.fdopen(os.open(path, os.O_RDONLY | os.O_NOFOLLOW)) as file:
            mode = os.fstat(file.fileno()).st_mode
            value = file.read(4097)
    except (OSError, UnicodeError):
        raise Stop(f"cannot read {path}") from None
    if not stat.S_ISREG(mode) or mode & 0o077:
        raise Stop(f"{path} must be a file that only you can read (600)")
    return one_key(value, f"what {path} holds")


def typed_key():
    """The new token, at a prompt that shows nothing. Where a prompt would show it, none is asked for."""
    if not sys.stdin.isatty():
        raise Stop("the new token is typed at a hidden prompt: run this in a terminal")
    try:
        with warnings.catch_warnings():
            warnings.simplefilter("error", getpass.GetPassWarning)
            value = getpass.getpass("The new token (nothing is shown): ")
    except (getpass.GetPassWarning, EOFError, OSError, UnicodeError):
        raise Stop("no hidden prompt can be had here") from None
    return one_key(value, "what was typed")


# -- calls ----------------------------------------------------------------------------------------------


class NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, *args):
        return None   # a key goes to the address it was meant for, or nowhere


OPENER = build_opener(ProxyHandler({}), NoRedirect)


def outside(request):
    return request   # the tests put their stand-in here


def send(who, method, url, key=None, body=None):
    """One call. Gives back the status and the answer as an object (or None)."""
    data = None if body is None else json.dumps(body).encode()
    request = Request(url, data=data, method=method, headers={"User-Agent": "wa-token/1", "Accept": "application/json"})
    if data:
        request.add_header("Content-Type", "application/json")
    if key:
        request.add_unredirected_header("Authorization", "Bearer " + key)
    try:
        try:
            answer = OPENER.open(outside(request), timeout=30)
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
    return status, parsed if isinstance(parsed, dict) else None


class Cloudflare:
    """One gateway, and of it one secret."""

    # wrangler 4.154 names these two: no secret is changed while another version answers than the newest, as after a rollback.
    NOT_THE_NEWEST = (10214, 10215)

    def __init__(self, settings):
        self.root = f"{CLOUDFLARE}/accounts/{settings['cloudflare_account']}/workers/scripts/{GATEWAY}"
        self.key = open_key(CLOUDFLARE_KEY)

    def ask(self, method, path, body=None):
        status, answer = send("Cloudflare", method, self.root + path, self.key, body)
        if status == 200 and answer and answer.get("success") is True:
            return answer.get("result")
        errors = answer.get("errors") if answer else None
        first = errors[0] if isinstance(errors, list) and errors and isinstance(errors[0], dict) else {}
        raise (NotTheNewest if first.get("code") in self.NOT_THE_NEWEST else Stop)(f"Cloudflare refused {method} {path} (HTTP {status}, {foreign(first.get('code'))}) {foreign(first.get('message', ''))}".strip())

    def is_the_one(self):
        """The gateway stands in this account and has such a secret already: this program changes one, it makes none."""
        rows = self.ask("GET", "/secrets")
        if not isinstance(rows, list) or SECRET not in [row.get("name") for row in rows if isinstance(row, dict)]:
            raise Stop(f"Cloudflare shows no {SECRET} on {GATEWAY}")

    def newest(self):
        """The deployment that answers now. Each change of a secret makes a new one."""
        try:
            number = self.ask("GET", "/deployments")["deployments"][0]["id"]
        except (KeyError, IndexError, TypeError):
            number = None
        if not isinstance(number, str) or not number:
            raise Stop("Cloudflare does not say which version of the gateway answers")
        return number

    def put(self, value):
        """The value itself can never be read back; that a new version answers since then can. Gives back which one."""
        before = self.newest()
        self.ask("PUT", "/secrets", {"name": SECRET, "text": value, "type": "secret_text"})

        def changed():
            now = self.newest()
            if now == before:
                raise Stop("Cloudflare said yes, and shows no new version of the gateway")
            return now
        return until(changed)


class Vault:
    """Our own vault: one copy of each token that `set` was given."""

    def __init__(self, settings):
        token = os.environ.get("INFISICAL_TOKEN", "")
        if not re.fullmatch(r"[!-~]{20,8192}", token):
            raise Stop("no sign-in at the vault: source ~/.config/infisical-agent/token.sh first")
        self.key = hide(token)
        self.place = {"workspaceId": settings["vault_project"], "environment": settings["vault_environment"],
                      "secretPath": settings["vault_folder"]}

    def ask(self, method, name="", body=None):
        url = f"{VAULT}/api/v3/secrets/raw" + (f"/{name}" if name else "?" + urlencode(self.place))
        status, answer = send("the vault", method, url, self.key, {**self.place, **body} if body is not None else None)
        if status != 200 or answer is None:
            raise Stop(f"the vault refused {method} {name or 'the list'} (HTTP {status})")
        return answer

    def all(self):
        rows = self.ask("GET").get("secrets")
        if not isinstance(rows, list):
            raise Stop("the vault gave no list")
        return {row["secretKey"]: hide(row["secretValue"]) for row in rows if isinstance(row, dict)
                and re.fullmatch(IN_THE_VAULT, str(row.get("secretKey"))) and row.get("secretValue")}

    def keep(self, value):
        """No copy is ever written over: a token that nobody holds can only be ended by the button."""
        for name, held in self.all().items():
            if held == value:
                return name
        name = datetime.now(timezone.utc).strftime("GATEWAY_TOKEN_%Y%m%d_%H%M%S")
        try:
            self.ask("POST", name, {"secretValue": value, "type": "shared"})
            if self.all().get(name) != value:
                raise Stop("the vault said yes, and does not show the copy")
        except (Stop, KeyboardInterrupt) as broken:
            raise Stop(f"{str(broken) or 'broken off'}. The gateway has the token it had. A copy of the new token may lie in the vault as {name}") from None
        return name


class Meta:
    def __init__(self, settings):
        self.app, self.number, self.phone = settings["meta_app_id"], settings["phone_number_id"], settings["dynasty_number"]
        self.secret = open_key(APP_SECRET)

    def ask(self, path, key=None, **query):
        status, answer = send("Meta", "GET", f"{META}{path}?{urlencode(query)}", key)
        if status == 200 and answer is not None and "error" not in answer:
            return answer
        error = answer.get("error") if answer else None
        error = error if isinstance(error, dict) else {}
        raise Stop(f"Meta refused {path.split('/')[-1]} (HTTP {status}, {foreign(error.get('code'))}) {foreign(error.get('message', ''))}".strip())

    def look(self, token):
        """What Meta says of a token. It answers only for a token of our own app."""
        about = self.ask("/debug_token", input_token=token, access_token=f"{self.app}|{self.secret}").get("data")
        if not isinstance(about, dict) or not isinstance(about.get("is_valid"), bool):
            raise Stop("Meta gave no clear answer about the token")
        return about

    def fit(self, name, token, new=False):
        """The gateway can live on this token: it is good, ours, may send, and reaches the Dynasty number. A new one has no end."""
        try:
            about = self.look(token)
            if not about["is_valid"]:
                raise Stop("Meta says that this token is dead")
            if str(about.get("app_id")) != self.app:
                raise Stop("this token is not of our app")
            ends = about.get("expires_at")   # 0 is Meta's word for never
            if new and type(ends) is not int:
                raise Stop("Meta does not say that this token never ends, and the gateway renews none")
            if new and ends:
                raise Stop(f"this token ends on {a_day(ends)}, and the gateway renews none: choose Never at Meta")
            granted = about.get("scopes")
            lacks = [need for need in NEEDS + (A_NEW_ONE_TOO if new else ()) if not isinstance(granted, list) or need not in granted]
            if lacks:
                raise Stop(f"this token has no permission {' and '.join(lacks)}")
            shown = self.ask(f"/{self.number}", token, fields="display_phone_number").get("display_phone_number")
            if re.sub(r"\D", "", str(shown)) != re.sub(r"\D", "", self.phone):
                raise Stop(f"this token does not reach {self.phone}")
        except Stop as stop:
            raise type(stop)(f"{name}: {stop}") from None
        return about

    def end(self, token, caller):
        """Meta's own call for the end of ONE token, by its page on system users, "Revoke Access Token"."""
        answer = self.ask("/oauth/revoke", client_id=self.app, client_secret=self.secret, revoke_token=token, access_token=caller)
        if str(answer.get("success")).lower() != "true":
            raise Stop("Meta did not say yes")


def until(look, tries=6):
    """Another side needs a moment until all of it knows of a change."""
    for left in range(tries - 1, -1, -1):
        try:
            return look()
        except Stop:
            if not left:
                raise
            time.sleep(PAUSE)


def a_day(seconds):
    try:
        return datetime.fromtimestamp(int(seconds), timezone.utc).strftime("%Y-%m-%d")
    except (TypeError, ValueError, OverflowError, OSError):
        return "a day that Meta does not name"


def described(about):
    ends = f", ends by itself on {a_day(about['expires_at'])}" if about.get("expires_at") else ""
    return f"made on {a_day(about.get('issued_at'))} for the system user {foreign(about.get('user_id'))}{ends}"


def clock(seconds):
    """A time as this Mac shows it: a person compares it with the time beside a message on a phone."""
    return datetime.fromtimestamp(seconds).strftime("%Y-%m-%d %H:%M:%S")


# -- settings, and what the gateway has ------------------------------------------------------------------


def private_json(path):
    try:
        with os.fdopen(os.open(path, os.O_RDONLY | os.O_NOFOLLOW)) as file:
            if stat.S_IMODE(os.fstat(file.fileno()).st_mode) != 0o600:
                raise Stop(f"{path} must have the mode 600")
            found = json.load(file)
    except FileNotFoundError:
        return None
    except (OSError, ValueError):
        found = None
    if not isinstance(found, dict):
        raise Stop(f"{path} cannot be read as it should be")
    return found


def read_settings():
    settings = private_json(FOLDER / "settings.json")
    if settings is None:
        raise Stop(f"{FOLDER / 'settings.json'} is missing: wa-token.md says what goes into it")
    wrong = [name for name, form in SETTINGS.items() if not isinstance(settings.get(name), str) or not re.fullmatch(form, settings[name])]
    if wrong:
        raise Stop(f"settings.json: {', '.join(wrong)} is missing or wrong (a number too stands in quotes)")
    return settings


def summed(name, value):
    return hashlib.pbkdf2_hmac("sha256", value.encode(), name.encode(), 600_000).hex()


def read_state():
    """Which token the gateway has, by its name and its sum, and since which version of the gateway. That version is null from
    before the call until it is read back: so long it is not sure."""
    state = private_json(FOLDER / "state.json")
    if state is not None and not (isinstance(state.get("name"), str) and isinstance(state.get("sum"), str)
                                  and isinstance(state.get("version", 0), (str, type(None))) and isinstance(state.get("at"), int)):
        raise Stop("state.json is not as this program writes it")
    return state


def write_state(name, total, version):
    state = {"name": name, "sum": total, "version": version, "at": int(time.time())}
    number, new = tempfile.mkstemp(dir=FOLDER, prefix="state.")   # mkstemp makes it 600
    with os.fdopen(number, "w") as file:
        file.write(json.dumps(state) + "\n")
        file.flush()
        os.fsync(file.fileno())
    os.replace(new, FOLDER / "state.json")


@contextmanager
def alone():
    with os.fdopen(os.open(FOLDER / "lock", os.O_RDWR | os.O_CREAT | os.O_NOFOLLOW, 0o600)) as file:
        try:
            fcntl.flock(file, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            raise Stop("another wa-token is running: wait for its end") from None
        yield


def held(settings, name):
    """The value of a token that we hold, by its name. The vault is opened only for a copy that lies there."""
    if re.fullmatch(IN_A_FILE, name):
        return open_key(KEYS / "whatsapp" / name)
    if not re.fullmatch(IN_THE_VAULT, name):
        raise Stop("that is no name of a token: it begins with META_ACCESS_TOKEN (a key file) or GATEWAY_TOKEN_ (a copy in the vault)")
    value = Vault(settings).all().get(name)
    if not value:
        raise Stop(f"the vault holds no {name}")
    return value


def well(meta, name, token):
    """The token the gateway runs on, looked at once more. When it is not well, that comes before everything else."""
    ways = (f"No answer, and an old token still lives: {ME} set --held NAME",
            f"No answer, and none lives: make a new token at Meta, then {ME} set --no-way-back")
    try:
        return until(lambda: meta.fit(name, token))
    except NoAnswer as stop:
        raise Stop(f"{stop}. So it is not known here whether that token lives. Write to {meta.phone}: an answer says that it does", *ways) from None
    except Stop as stop:
        raise Stop(f"{stop}. {meta.phone} MAY BE SILENT NOW. Write to it at once", *ways) from None


# -- the two acts ------------------------------------------------------------------------------------------


def set_one(args, settings):
    cloudflare, meta = Cloudflare(settings), Meta(settings)
    cloudflare.is_the_one()
    if args.held is not None:   # the way back may be in a hurry: it asks no side that it does not need
        name, value = args.held, held(settings, args.held)
        say(f"{name}, {described(meta.fit(name, value))}, lives and reaches {meta.phone}.")
    else:
        name, value = a_new_one(args, settings, meta)
    total = summed(name, value)
    write_state(name, total, None)
    try:
        write_state(name, total, cloudflare.put(value))
    except NotTheNewest as refused:
        raise Stop(f"{refused}. That is so after a rollback: an older version of the gateway answers than the newest, and so long Cloudflare "
                   f"changes no secret. The gateway has the token of the version that answers; when that one is dead, {meta.phone} is silent now",
                   f"First {DEPLOY}",
                   f"Then: {ME} set --held {name}") from None
    except (Stop, KeyboardInterrupt) as broken:
        raise Stop(f"{str(broken) or 'broken off'}. It is not sure which token the gateway has now, and until it is, none can be ended",
                   f"Once more: {ME} set --held {name}", *([f"Back: {ME} set --held {args.way_back}"] if args.way_back else [])) from None
    say(f"SET: {GATEWAY} has {name}.")
    say(f"TEST NOW: wait one minute, then write to {meta.phone} from a phone that is connected to it, and see that an answer comes.")
    if args.way_back:
        say(f"No answer in five minutes, the way back: {ME} set --held {args.way_back}")
        say(f"An answer came, the end of the old one, for good: {ME} end {args.way_back}")
    elif args.held is not None:
        say(f"No answer in five minutes, and another token that we hold lives: {ME} set --held NAME")
        say(f"No answer, and none lives: make a new token at Meta, then {ME} set --no-way-back")
        say(f"An answer came, the end of the one that is not needed any more, for good: {ME} end NAME")
    else:
        say(f"No answer in five minutes: make another token at Meta, then {ME} set --no-way-back")


def a_new_one(args, settings, meta):
    """The new token, typed, looked at and kept. Everything that can be wrong before that is found before anybody types."""
    vault, old = Vault(settings), None
    vault.all()
    if args.no_way_back:
        say(f"THERE IS NO WAY BACK. Nobody holds the token that the gateway has now. When the new one fails, {meta.phone} is silent "
            "for every customer until another one is made at Meta. Nothing is set yet: Ctrl-C ends it here.")
    else:
        old = held(settings, args.way_back)
        say(f"The way back stands: {args.way_back}, {described(meta.fit(args.way_back, old))}, lives and reaches {meta.phone}.")
    value = typed_key()
    if value == old:
        raise Stop(f"that is {args.way_back} itself, not a new token")
    meta.fit("the new token, which is not set", value, new=True)
    name = vault.keep(value)
    say(f"The new token is good, and its copy is in the vault as {name}.")
    return name, value


def still_as_set(cloudflare, state, old):
    """The gateway runs the version that `set` made, so it has the token that `set` gave it. Else nothing is ended."""
    try:
        now = cloudflare.newest()
    except Stop as stop:
        raise Stop(f"nothing was ended. {stop}") from None
    if now != state["version"]:
        raise Stop(f"nothing was ended. The gateway got another version since {state['name']} was set. A rollback brings back the token of its time, "
                   f"so {old} may be the one it runs on", f"After a rollback, or when nobody knows: first {DEPLOY}",
                   f"Then, and after it the test message again: {ME} set --held {state['name']}")


def end_one(args, settings):
    state = read_state()
    if state is None:
        raise Stop("no token was set by this program yet, so none is ended")
    name = state["name"]
    if state["version"] is None:
        raise Stop("the last `set` was broken off, so it is not sure which token the gateway has", f"First: {ME} set --held {name}")
    cloudflare, meta = Cloudflare(settings), Meta(settings)
    live, old = held(settings, name), held(settings, args.name)
    if summed(name, live) != state["sum"]:
        raise Stop(f"{name} no longer holds the token that was set")
    if old == live:
        raise Stop(f"{args.name} is the token that the gateway runs on. It is not ended")
    still_as_set(cloudflare, state, args.name)
    try:
        runs_on, about = well(meta, name, live), meta.look(old)
    except Stop as stop:
        raise Stop(f"nothing was ended. {stop}", *stop.ways) from None
    if not about["is_valid"]:
        say(f"{args.name} is dead already, and {name} lives and reaches {meta.phone}.")
        return
    if str(about.get("app_id")) != meta.app:
        raise Stop(f"{args.name} is not of our app")
    say(f"To be ended:         {args.name}, {described(about)}")
    say(f"The gateway runs on: {name}, {described(runs_on)}, set {clock(state['at'])}")
    if about.get("user_id") != runs_on.get("user_id"):
        say("These two are of DIFFERENT system users. Is it the right one?")
    say(f"This cannot be taken back, and afterwards {args.name} is no way back any more.")
    if not sys.stdin.isatty():
        raise Stop("a person says the word for this: run it in a terminal")
    say(f"Did {meta.phone} answer a message that was written after {clock(state['at'] + SETTLED)} by this Mac's clock? Then type: {WORD}")
    try:
        if input("> ").strip().lower() != WORD:
            raise Stop("that was not the word. Nothing was ended")
    except (EOFError, UnicodeError):
        raise Stop("that was not the word. Nothing was ended") from None
    still_as_set(cloudflare, state, args.name)   # once more: the word may have taken an hour
    try:
        after_the_call(args.name, old, name, live, meta)
    except KeyboardInterrupt:
        raise Stop(f"broken off. It is not known here whether {args.name} is dead now", f"This says it: {ME} end {args.name}") from None


def after_the_call(name, old, live_name, live, meta):
    """What came of the call is read at Meta, whatever Meta said to it; and the token that must live is looked at first."""
    fault = None
    try:
        meta.end(old, live)
    except Stop as stop:
        fault = stop
    try:
        well(meta, live_name, live)
    except Stop as stop:
        raise Stop(str(stop), *stop.ways, f"Whether {name} is dead now: {ME} end {name}") from None

    def dead():
        try:
            about = meta.look(old)
        except Stop as stop:
            raise Stop(f"Meta was asked to end {name}, and {f'gave no clear yes ({fault})' if fault else 'said yes'}. Then the look at it failed: {stop}. "
                       f"It is not known here whether {name} is dead now. {live_name} lives and reaches {meta.phone}", f"This says it: {ME} end {name}") from None
        if about["is_valid"]:
            raise Stop(f"{name} still lives" + (f": {fault}" if fault else ", although Meta said yes"))
    until(dead)
    say(f"ENDED: {name} is dead, and {live_name} lives and reaches {meta.phone}. What {name} holds is of no use any more.")


# -- the words at the keyboard -----------------------------------------------------------------------------------


class Words(argparse.ArgumentParser):
    def error(self, message):   # it repeats what was typed, and that may be a token
        self.print_usage(sys.stderr)
        say(f"STOP: {foreign(message)}", sys.stderr)
        sys.exit(2)


def words():
    parser = Words(prog="wa-token.py", description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    acts = parser.add_subparsers(required=True, metavar="ACT")
    one = acts.add_parser("set", help="a new token for the gateway, or the way back to an old one")
    one.set_defaults(does=set_one)
    which = one.add_mutually_exclusive_group(required=True)
    which.add_argument("--way-back", metavar="NAME", help="ask for a new token; NAME is the old one, which is looked at first")
    which.add_argument("--no-way-back", action="store_true", help="ask for a new token although nobody holds an old one that lives")
    which.add_argument("--held", metavar="NAME", help="ask for nothing and set NAME: the way back, or a `set` that was broken off")
    one = acts.add_parser("end", help="end one old token at Meta, for good, once the new one was tested")
    one.add_argument("name", metavar="NAME")
    one.set_defaults(does=end_one)
    return parser


def main(argv=None):
    os.umask(0o077)
    args = words().parse_args(argv)
    try:
        settings = read_settings()
        with alone():
            args.does(args, settings)
        return 0
    except Stop as stop:
        say(f"STOP: {stop}.", sys.stderr)
        for way in stop.ways:
            say(f"  {way}", sys.stderr)
    except KeyboardInterrupt:
        say("STOP: broken off. The gateway and every token are as they were.", sys.stderr)
    except Exception as fault:   # its words may hold anything, so only its kind and place are shown
        place = fault.__traceback__
        while place.tb_next:
            place = place.tb_next
        say(f"STOP: a fault in this program itself ({type(fault).__name__}, line {place.tb_lineno}).", sys.stderr)
    return 1


if __name__ == "__main__":
    sys.exit(main())
