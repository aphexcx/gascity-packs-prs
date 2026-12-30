"""The world wa-token.py runs in when it is tested: a stand-in for Meta, for Cloudflare and for our vault,
all on 127.0.0.1, and a terminal of its own to type at. Nothing here reaches the network, and every key,
id and number is made up.

Run as a program (`python3 wa_token_world.py PORT PROGRAM OPENED ARGS...`) it starts the real wa-token.py
with each outside address turned to the stand-in, and writes down every file it opens under a key folder
and every other program it starts. It asks its questions in a way that loses no Ctrl-C, and goes only when its last
words have been read.
"""
import getpass
import importlib.util
import json
import os
import pty
import re
import select
import signal
import subprocess
import sys
import termios
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from types import SimpleNamespace
from urllib.parse import parse_qs, urlsplit

REPO = Path(__file__).resolve().parents[2]
PROGRAM = REPO / "whatsapp" / "ops" / "wa-token.py"
ACCOUNT, APP, NUMBER, PHONE = "0" * 31 + "a", "100000000000001", "100000000000002", "+1 555-010-0199"
KEYS = {
    "cloudflare": "cf-made-up-key-0123456789abcdefghijkl",
    "app": "app0made0up0secret00123456789abc",
    "vault": "vault.made-up.sign-in-0123456789abcdefghijklmnop",
}
# Tokens as Meta knows them. OLD is what the gateway has at the start; ELSE is another one of the same system user.
OLD, NEW, ELSE = "made0up0old0" + "o1d" * 40, "made0up0new0" + "n3w" * 40, "made0up0else" + "e1s" * 40
OLD_NAME, ELSE_NAME = "META_ACCESS_TOKEN_first", "META_ACCESS_TOKEN"
HIDDEN, WORD = ("nothing is shown): ", None), ("> ", "it answered\n")


def token(**more):
    return {"app": APP, "valid": True, "issued": 1794268800, "expires": 0, "user": "61550000000001", "reaches": {NUMBER: PHONE},
            "scopes": ["business_management", "whatsapp_business_management", "whatsapp_business_messaging"], **more}


class World:
    """Everything outside the program, as one state that a test may read and may break."""

    def __init__(self, home):
        self.home = Path(home)
        self.tokens = {OLD: token(), NEW: token(issued=1798560000), ELSE: token(issued=1793750400)}
        self.secrets = {"META_ACCESS_TOKEN": OLD, "META_APP_SECRET": KEYS["app"], "ADMIN_TOKEN": "the-gateways-own-admin-key-0123"}
        self.deployments = ["first"]
        self.rolled_back = False   # an older version answers than the newest
        self.vault = {"LINE_X_ADMIN": "a-key-that-is-none-of-this-programs"}
        self.calls = []      # (method, host, path)
        self.faults = {}     # "METHOD path-regexp" -> (status, body), or a function that gives such a pair or None
        self.lock = threading.RLock()
        self.server = ThreadingHTTPServer(("127.0.0.1", 0), self._handler())
        self.port = self.server.server_address[1]
        threading.Thread(target=self.server.serve_forever, args=(0.02,), daemon=True).start()
        self.keys = self.home / ".config/citadel-mayor"
        self.folder = self.home / ".config/wa-token"
        for path, value in (("cloudflare/api-token", KEYS["cloudflare"]), ("whatsapp/META_APP_SECRET", KEYS["app"]),
                            (f"whatsapp/{OLD_NAME}", OLD), (f"whatsapp/{ELSE_NAME}", ELSE),
                            ("whatsapp/ADMIN_TOKEN", "never-opened-by-this-program-0123")):
            self.write(self.keys / path, value + "\n")
        self.settings = {"cloudflare_account": ACCOUNT, "vault_project": "11111111-2222-3333-4444-555555555555", "vault_environment": "agents",
                         "vault_folder": "/whatsapp-token", "meta_app_id": APP, "phone_number_id": NUMBER, "dynasty_number": PHONE}
        self.write(self.folder / "settings.json", json.dumps(self.settings))

    @staticmethod
    def write(path, text, mode=0o600):
        path.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
        path.write_text(text)
        path.chmod(mode)

    def state(self):
        path = self.folder / "state.json"
        return json.loads(path.read_text()) if path.exists() else None

    def copies(self):
        """The copies of tokens in the vault: name -> value."""
        return {name: value for name, value in self.vault.items() if name.startswith("GATEWAY_TOKEN_")}

    def alive(self):
        return {name for name, value in (("old", OLD), ("new", NEW), ("else", ELSE)) if self.tokens[value]["valid"]}

    def left_behind(self):
        """All that lies in this home outside the key folder, as one text."""
        return "\n".join(path.read_text(errors="replace") for path in self.home.rglob("*") if path.is_file() and self.keys not in path.parents)

    def deploy(self, token):
        """Another version of the gateway, the newest from now on; `token` is what it has."""
        self.secrets["META_ACCESS_TOKEN"], self.rolled_back = token, False
        self.deployments.insert(0, f"deployed-{len(self.deployments)}")

    def rollback(self):
        """`wrangler rollback` to the version from before the first act: its token comes back, and it is not the newest."""
        self.deploy(OLD)
        self.rolled_back = True

    def ctrl_c(self):
        """Ctrl-C while the program waits for an answer, which it then never gets."""
        os.kill(self.running.pid, signal.SIGINT)
        time.sleep(0.2)
        return 0, ""

    def called(self, pattern):
        return [call for call in self.calls if re.search(pattern, " ".join(call))]

    def run(self, *args, typed=(), vault=KEYS["vault"], terminal=True, timeout=60):
        """The real program in a process of its own, at a terminal of its own. `typed` is what a person types, each after the
        words it waits for; a function is called at that moment and gives the words. `screen` is all that this terminal has shown, an echo of what was typed included."""
        opened = self.home / "opened.txt"
        opened.write_text("")
        env = {"PATH": os.environ["PATH"], "HOME": str(self.home), "TMPDIR": str(self.home), "PYTHONDONTWRITEBYTECODE": "1", "TERM": "dumb"}
        if vault:
            env["INFISICAL_TOKEN"] = vault
        command = [sys.executable, "-I", __file__, str(self.port), str(PROGRAM), str(opened), *args]
        result = lambda code, screen: SimpleNamespace(code=code, screen=screen, opened=set(opened.read_text().split()), argv=command)
        if not terminal:
            done = subprocess.run(command, env=env, stdin=subprocess.DEVNULL, capture_output=True, text=True, timeout=timeout, start_new_session=True)
            return result(done.returncode, done.stdout + done.stderr)
        ours, theirs = pty.openpty()
        running = self.running = subprocess.Popen(command, env=env, stdin=theirs, stdout=theirs, stderr=theirs, start_new_session=True)
        os.close(theirs)
        shown, waits, seen, end = b"", list(typed), 0, time.monotonic() + timeout
        try:
            while time.monotonic() < end:
                gone = running.poll() is not None   # asked before the look: what it said last is read before the end counts
                if select.select([ours], [], [], 0.05)[0]:
                    try:
                        some = os.read(ours, 65536)
                    except OSError:   # the program is gone, and its terminal with it
                        some = b""
                    if not some:
                        break
                    shown += some
                elif gone:
                    break
                if waits and waits[0][0].encode() in shown[seen:]:
                    seen = len(shown)
                    words = waits.pop(0)[1]
                    os.write(ours, (words() if callable(words) else words).encode())
                elif not waits and shown[seen:].endswith((HIDDEN[0].encode(), WORD[0].encode())):
                    raise AssertionError(f"it asks for something that nobody types here: {shown.decode()}")
            code = running.wait(max(0.1, end - time.monotonic()))
        finally:
            if running.poll() is None:
                running.kill()
                running.wait()
            os.close(ours)
        assert not waits, f"the program never asked for {waits[0][0]!r}: {shown.decode()}"
        return result(code, shown.decode().replace("\r\n", "\n"))

    def set_new(self, value=NEW, *how, **more):
        return self.run("set", *(how or ("--way-back", OLD_NAME)), typed=[(HIDDEN[0], value + "\n")], **more)

    def close(self):
        self.server.shutdown()
        self.server.server_close()

    # -- the outside ------------------------------------------------------------------------------

    def answer(self, method, host, path, query, headers, body):
        bearer = headers.get("Authorization", "").removeprefix("Bearer ")
        for pattern, fault in list(self.faults.items()):
            if re.fullmatch(pattern, f"{method} {path}"):
                fault = fault(query, body) if callable(fault) else fault
                if fault:
                    return fault
        side = {"api.cloudflare.com": self.cloudflare, "app.infisical.com": self.infisical, "graph.facebook.com": self.meta}[host]
        return side(method, path, {name: values[0] for name, values in query.items()}, bearer, body)

    def cloudflare(self, method, path, query, bearer, body):
        ok = lambda result: (200, {"success": True, "errors": [], "messages": [], "result": result})
        no = lambda status, code, message: (status, {"success": False, "errors": [{"code": code, "message": message}], "result": None})
        if bearer != KEYS["cloudflare"]:
            return no(403, 10000, "Authentication error")
        path = path.removeprefix(f"/client/v4/accounts/{ACCOUNT}/workers/scripts/whatsapp-gateway")
        if (method, path) == ("GET", "/secrets"):
            return ok([{"name": name, "type": "secret_text"} for name in self.secrets])
        if (method, path) == ("GET", "/deployments"):
            return ok({"deployments": [{"id": number, "source": "api", "versions": []} for number in self.deployments]})
        if (method, path) == ("PUT", "/secrets") and self.rolled_back:
            return no(400, 10215, "Secret edit failed. The latest version of your Worker isn't currently deployed.")
        if (method, path) == ("PUT", "/secrets") and body["type"] == "secret_text":
            self.secrets[body["name"]] = body["text"]
            self.deployments.insert(0, f"deployment-{len(self.calls)}")
            return ok({"name": body["name"], "type": "secret_text"})
        return no(404, 10007, "This Worker does not exist on your account.")

    def infisical(self, method, path, query, bearer, body):
        if bearer != KEYS["vault"]:
            return 401, {"message": "Token missing or wrong"}
        where = body or query
        if (where.get("workspaceId"), where.get("environment"), where.get("secretPath")) != (
                self.settings["vault_project"], self.settings["vault_environment"], self.settings["vault_folder"]):
            return 404, {"message": "Folder not found"}
        name = path.removeprefix("/api/v3/secrets/raw").strip("/")
        if method == "GET" and not name:
            return 200, {"secrets": [{"secretKey": k, "secretValue": v} for k, v in self.vault.items()], "imports": []}
        if method == "POST" and name and name not in self.vault:
            self.vault[name] = body["secretValue"]
            return 200, {"secret": {"secretKey": name}}
        return 400, {"message": "no"}

    def meta(self, method, path, query, bearer, body):
        no = lambda status, code, message: (status, {"error": {"message": message, "type": "OAuthException", "code": code, "fbtrace_id": "A"}})
        path = path.removeprefix("/v26.0")
        assert method == "GET", method
        if path == "/debug_token":
            if query["access_token"] != f"{APP}|{KEYS['app']}":
                return no(400, 190, "Invalid OAuth access token signature.")
            known = self.tokens.get(query["input_token"])
            if known is None:
                return 200, {"data": {"error": {"code": 190, "message": f"Malformed access token {query['input_token']}"}, "is_valid": False, "scopes": []}}
            if known["app"] != APP:
                return no(400, 100, "(#100) The App_id in the input_token did not match the Viewing App")
            return 200, {"data": {"app_id": known["app"], "type": "SYSTEM_USER", "application": "made up", "expires_at": known["expires"], "is_valid": known["valid"],
                                  "issued_at": known["issued"], "scopes": known["scopes"], "user_id": known["user"]}}
        if path == "/oauth/revoke":
            gone, caller = self.tokens.get(query["revoke_token"]), self.tokens.get(query["access_token"])
            if (query["client_id"], query["client_secret"]) != (APP, KEYS["app"]) or not caller or not caller["valid"] or caller["app"] != APP or not gone or gone["app"] != APP:
                return no(400, 100, "Invalid parameter")
            gone["valid"] = False
            return 200, {"success": "true"}
        known = self.tokens.get(bearer)
        if not known or not known["valid"]:
            return no(401, 190, "Error validating access token: The session has been invalidated")
        number = path.strip("/")
        if number not in known["reaches"]:
            return no(400, 100, f"Unsupported get request. Object with ID '{number}' does not exist, cannot be loaded due to missing permissions")
        return 200, {"id": number, "display_phone_number": known["reaches"][number]}

    def _handler(world):
        class Handler(BaseHTTPRequestHandler):
            def serve(self):
                url = urlsplit(self.path)
                host = self.headers.get("X-Stand-In-For", "")
                raw = self.rfile.read(int(self.headers.get("Content-Length") or 0))
                with world.lock:
                    world.calls.append((self.command, host, url.path))
                    status, body = world.answer(self.command, host, url.path, parse_qs(url.query), self.headers, json.loads(raw) if raw else None)
                if status == 0:   # no answer at all
                    self.close_connection = True
                    return
                more = {}
                if status in (301, 302, 307):
                    more, body = {"Location": body}, ""
                raw = (body if isinstance(body, str) else json.dumps(body)).encode()
                self.send_response(status)
                for key, value in {"Content-Length": str(len(raw)), **more}.items():
                    self.send_header(key, value)
                self.end_headers()
                self.wfile.write(raw)

            do_GET = do_POST = do_PUT = do_PATCH = do_DELETE = serve

            def log_message(self, *args):
                pass
        return Handler


def main():
    port, program, opened, args = sys.argv[1], sys.argv[2], sys.argv[3], sys.argv[4:]
    # A shell that starts the tests in the background hands down an ignored Ctrl-C; a person's terminal does not.
    signal.signal(signal.SIGINT, signal.default_int_handler)
    if os.isatty(0):   # make the test's terminal this process's own, so that a hidden prompt and Ctrl-C work as they do for a person
        import fcntl
        fcntl.ioctl(0, termios.TIOCSCTTY, 0)

    def watch(event, details):
        if event == "open" and isinstance(details[0], (str, os.PathLike)) and "/.config/citadel-mayor/" in os.fspath(details[0]):
            with os.fdopen(os.open(opened, os.O_WRONLY | os.O_APPEND), "w") as out:
                out.write(os.fspath(details[0]).split("/.config/citadel-mayor/")[1] + "\n")
        if event in ("subprocess.Popen", "os.exec", "os.posix_spawn", "os.system", "os.fork"):
            with os.fdopen(os.open(opened, os.O_WRONLY | os.O_APPEND), "w") as out:
                out.write(f"another-program:{event}\n")
    sys.addaudithook(watch)
    sys.argv = [program, *args]
    spec = importlib.util.spec_from_file_location("wa_token", program)
    wa_token = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(wa_token)

    def outside(request):
        url = urlsplit(request.full_url)
        if url.scheme != "https":
            raise AssertionError("an address without https: " + request.full_url)
        request.add_header("X-Stand-In-For", url.netloc)
        request.full_url = f"http://127.0.0.1:{port}{url.path}" + (f"?{url.query}" if url.query else "")
        return request

    woken, wake = os.pipe()   # every signal writes into it, as long as this process lives
    os.set_blocking(wake, False)
    signal.set_wakeup_fd(wake)

    def awaited(source):
        """Waits until a line can be read from `source`, or until a signal has come. Python shows a prompt and then reads, and a Ctrl-C between
        the two is only noted: the read goes on until Enter, Ctrl-D or a second Ctrl-C. A person types again. A test that types at the
        sight of the prompt waited for ever, now and then. Here the signal itself ends the wait."""
        select.select([source, woken], [], [])
        return source

    def asked(prompt):
        print(prompt, end="", flush=True)
        awaited(sys.stdin)
        return input()

    def asked_hidden(prompt="", stream=None, input=None, **more):
        return hidden(prompt, stream, SimpleNamespace(readline=lambda: awaited(input or sys.stdin).readline()), **more)
    hidden, getpass._raw_input = getpass._raw_input, asked_hidden   # it shows the prompt of getpass and reads the answer
    wa_token.input = asked
    wa_token.outside = outside
    wa_token.PAUSE = 0.01
    try:
        sys.exit(wa_token.main(args))
    finally:
        if os.isatty(1):   # its last words are read before it goes: macOS throws away what a closed terminal still holds
            sys.stdout.flush()
            termios.tcdrain(1)


if __name__ == "__main__":
    main()
