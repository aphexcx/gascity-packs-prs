"""The world wa-line.py runs in when it is tested: a stand-in for Cloudflare, for our vault, for the
gateways and for pnpm and wrangler, all on 127.0.0.1. Nothing here reaches the network, and every key
is made up.

Run as a program (`python3 wa_line_world.py PORT PROGRAM OPENED ARGS...`) it starts the real wa-line.py
with each outside address turned to the stand-in, and writes down every file it opens under a key folder.
"""
import importlib.util
import json
import os
import re
import sqlite3
import subprocess
import sys
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.parse import parse_qs, urlsplit

REPO = Path(__file__).resolve().parents[2]
PROGRAM = REPO / "whatsapp" / "ops" / "wa-line.py"
ACCOUNT = "0" * 31 + "a"
KEYS = {
    "cloudflare": "cf-made-up-key-0123456789abcdefghijkl",
    "app": "app-made-up-secret-0123456789abc",
    "vault": "vault.made-up.sign-in-0123456789abcdefghijklmnop",
}
CREDENTIAL = "wgc_made-up-lasting-key-of-the-box-0123456789"

# The stand-ins for other programs. They are written once and linked into each world, because macOS looks
# at every new program before its first run. Beside the link lies where.json: the world's log and port.
TOOLS = {
    "pnpm": r'''#!%(python)s
import json, os, pathlib, sys
here = pathlib.Path(sys.argv[0]).parent
with open(json.loads((here / "where.json").read_text())["log"], "a") as f:
    f.write(json.dumps({"tool": "pnpm", "argv": sys.argv[1:], "env": dict(os.environ), "cwd": os.getcwd()}) + "\n")
there = pathlib.Path("node_modules/.bin")
there.mkdir(parents=True)
(there / "wrangler").symlink_to(here / "wrangler")
(there / "where.json").symlink_to(here / "where.json")
''',
    "wrangler": r'''#!%(python)s
import json, os, pathlib, sys, urllib.request
argv, where = sys.argv[1:], json.loads((pathlib.Path(sys.argv[0]).parent / "where.json").read_text())
with open(where["log"], "a") as f:
    f.write(json.dumps({"tool": "wrangler", "argv": argv, "env": dict(os.environ), "cwd": os.getcwd()}) + "\n")
config = json.loads(pathlib.Path(argv[argv.index("-c") + 1]).read_text())
body = {"act": "deploy" if argv[0] == "deploy" else "tables", "argv": argv, "config": config,
        "tables": sorted(p.name for p in pathlib.Path(config["d1_databases"][0]["migrations_dir"]).glob("*.sql"))}
request = urllib.request.Request(f"http://127.0.0.1:{where['port']}/wrangler", data=json.dumps(body).encode(),
    headers={"Authorization": "Bearer " + os.environ["CLOUDFLARE_API_TOKEN"]})
try:
    print(urllib.request.urlopen(request).read().decode())
except urllib.error.HTTPError as refused:
    print(refused.read().decode(), file=sys.stderr)
    sys.exit(1)
''',
    # The box runner as it answers on a good day. It runs the text it is given, with the box's tools made up.
    "runner.py": r'''
import json, os, pathlib, subprocess, sys
text, here = open(sys.argv[2]).read(), pathlib.Path(sys.argv[0]).parent
with open(json.loads((here / "where.json").read_text())["log"], "a") as f:
    f.write(json.dumps({"tool": "runner", "argv": sys.argv[1:], "text": text, "env": dict(os.environ)}) + "\n")
done = subprocess.run(["sh", "-c", text], capture_output=True, text=True, env={"PATH": f"{here}/box:" + os.environ["PATH"]})
with open(json.loads((here / "where.json").read_text())["log"], "a") as f:
    f.write(json.dumps({"tool": "came back", "text": done.stdout + done.stderr}) + "\n")
print(f"POST /instances/{sys.argv[1]}/exec -> 200 in 1.0s (made up)")
print("exit_code =", done.returncode)
print("--- stdout ---")
print(done.stdout)
if done.stderr:
    print("--- stderr ---")
    print(done.stderr)
''',
    "box/timeout": '#!/bin/sh\nshift; exec "$@"\n',
    "box/sleep": "#!/bin/sh\nexit 0\n",
    # runuser and env give the command the box's own PATH; here it keeps the made-up one.
    "box/runuser": '#!/bin/sh\nwhile [ "$1" != sh ]; do shift; done; exec "$@"\n',
    "box/gc": """#!/bin/sh
here=$(dirname "$0")
case "$1 $2" in
  "whatsapp enroll") exec %(python)s "$here/enroll.py" "$@" ;;
  "service restart") printf '%%s\\n' "$*" >> "$here/said" ;;
  "whatsapp status") [ "$*" = "whatsapp status --line clients --json" ] && cat "$here/status" ;;
  *) exit 9 ;;
esac
""",
    # The box's `gc whatsapp enroll`, as far as the gateway sees it. It is worse than the real one: it says the
    # credential aloud, twice.
    "box/enroll.py": r'''
import json, pathlib, sys, urllib.request
words, where = sys.argv[1:], json.loads((pathlib.Path(sys.argv[0]).parent / "where.json").read_text())
assert words[:4] == ["whatsapp", "enroll", "--line", "clients"] and words[4::2] == ["--gateway", "--code", "--name"], words
request = urllib.request.Request(f"http://127.0.0.1:{where['port']}/v1/enroll", data=json.dumps({"code": words[7], "name": words[9]}).encode(),
    headers={"X-Stand-In-For": words[5].removeprefix("https://")})
answer = urllib.request.urlopen(request).read().decode()
print(answer)
print(answer, file=sys.stderr)
''',
}


def make_repo(home, toml=""):
    """A repository with a remote of its own; its main holds the gateway's real wrangler.toml. One git call writes
    all of it, because each one costs a second on a busy machine. The commits: two of main that know a customer's
    line, one that was never merged, and one of main from before there was such a line."""
    home = Path(home)
    origin, clone, marks = home / "origin.git", home / "packs", home / "marks"

    def git(*args, stream=None):
        subprocess.run(["git", *map(str, args)], cwd=home, check=True, capture_output=True, input=stream, env={
            "PATH": os.environ["PATH"], "HOME": str(home), "GIT_CONFIG_NOSYSTEM": "1"})

    def commit(mark, branch, start, files):
        head = f"commit refs/heads/{branch}\nmark :{mark}\ncommitter T <t@example.com> {mark} +0000\ndata 1\nx\n"
        return head + (f"from :{start}\n" if start else "") + "".join(
            f"M 100644 inline whatsapp/gateway/{name}\ndata {len(text.encode())}\n{text}\n" for name, text in files.items())
    toml += (REPO / "whatsapp/gateway/wrangler.toml").read_text()
    git("init", "-q", "--bare", "-b", "main", origin)
    git("--git-dir", origin, "fast-import", "--quiet", f"--export-marks={marks}", stream="".join([
        commit(1, "main", 0, {"wrangler.toml": toml, "src/index.ts": "// no mode for a customer's own number yet\n"}),
        commit(2, "main", 1, {"src/index.ts": "// version 1, LINE_MODE\n", "migrations/0001_x.sql": "-- made up\n"}),
        commit(3, "main", 2, {"src/index.ts": "// version 2, LINE_MODE\n", "migrations/0002_x.sql": "-- made up\n"}),
        commit(4, "aside", 3, {"src/index.ts": "// not merged, LINE_MODE\n"})]).encode())
    git("clone", "-q", origin, clone)
    at = dict(row.split() for row in marks.read_text().splitlines())
    for name, text in TOOLS.items():
        tool = Path(home) / "tools" / name
        tool.parent.mkdir(parents=True, exist_ok=True)
        tool.write_text(text % {"python": sys.executable} if "%(python)s" in text else text)
        tool.chmod(0o755)
    return clone, [at[f":{mark}"] for mark in (2, 3, 4, 1)]


class World:
    """Everything outside the program, as one state that a test may read and may break."""

    def __init__(self, home, repo):
        self.home = Path(home)
        self.repo, self.commits = repo
        self.gateways = {}   # name -> {config, secrets, door, key, ...}
        self.stores = {}     # name -> uuid
        self.tables = {}     # uuid -> a real SQLite store with the gateway's own tables
        self.addresses = {}  # host -> id
        self.vault = {}      # name -> value
        self.calls = []      # (method, host, path)
        self.faults = {}     # "METHOD path-regexp" -> (status, body) or a function
        self.last_page = 100
        self.old_answers = 0   # how often a gateway still answers as its old version after a deploy
        self.sick = None       # a commit whose program is not well
        self.lock = threading.RLock()
        self.log = self.home / "tools.jsonl"
        self.server = ThreadingHTTPServer(("127.0.0.1", 0), self._handler())
        self.port = self.server.server_address[1]
        threading.Thread(target=self.server.serve_forever, args=(0.02,), daemon=True).start()
        self._files()

    # -- the Mac's side ---------------------------------------------------------------------------

    def _files(self):
        keys = self.home / ".config/citadel-mayor"
        for path, value in (("cloudflare/api-token", KEYS["cloudflare"]), ("whatsapp/META_APP_SECRET", KEYS["app"])):
            self._private(keys / path, value + "\n")
        # Two keys that are none of this program's: it must never open them.
        self._private(keys / "whatsapp/ADMIN_TOKEN", "the-dynasty-numbers-own-admin-key-0123\n")
        self._private(keys / "whatsapp/META_ACCESS_TOKEN", "the-dynasty-numbers-own-meta-key-0123\n")
        tools = self.home / "tools"
        self.box = tools / "box"
        (self.box / "city").mkdir(parents=True)
        for name in TOOLS:
            (tools / name).symlink_to(self.repo.parent / "tools" / name)
        for place in (tools, self.box):
            (place / "where.json").write_text(json.dumps({"log": str(self.log), "port": self.port}))
        self.box_says("not tried")
        (tools / "preamble.sh").write_text(f"# a note that is not sent\necho preamble\nCITY_DIR={self.box}/city\n")
        self.folder = self.home / ".config/whatsapp-lines"
        self.settings = {
            "cloudflare_account": ACCOUNT, "cloudflare_plan": "paid", "zone": "lines.example", "vault_project": "11111111-2222-3333-4444-555555555555",
            "vault_environment": "agents", "vault_folder": "/whatsapp-lines", "meta_app_id": "100000000000001",
            "packs_repo": str(self.repo), "pnpm": str(tools / "pnpm"), "signup_page": "https://example.com/whatsapp/connect",
            "box_runner": str(tools / "runner.py"), "box_preamble": str(tools / "preamble.sh"),
        }
        self.write_settings()

    def write_settings(self, **changes):
        self.settings.update(changes)
        self._private(self.folder / "settings.json", json.dumps(self.settings))

    def box_says(self, gateway_auth):
        health = {"ok": True, "line": "clients", "city": "x", "gateway_auth": gateway_auth}
        (self.box / "status").write_text(json.dumps({"line": "clients", "health": health, "taking": False}, indent=2) + "\n")

    def replace(self, name, text):
        """Put another text in the place of one stand-in, in this world alone."""
        tool = self.home / "tools" / name
        tool.unlink()
        tool.write_text(text)

    @staticmethod
    def _private(path, text):
        path.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
        path.write_text(text)
        path.chmod(0o600)

    def lines(self):
        return json.loads((self.folder / "lines.json").read_text())

    def edit(self, change):
        data = self.lines()
        change(data)
        self._private(self.folder / "lines.json", json.dumps(data))

    def tools(self, tool=None):
        rows = [json.loads(row) for row in self.log.read_text().splitlines()] if self.log.exists() else []
        return [row for row in rows if tool in (None, row["tool"])]

    def run(self, *args, vault=KEYS["vault"], timeout=60):
        """The real program in a process of its own, with an environment that holds nothing of ours."""
        opened = self.home / "opened.txt"
        opened.write_text("")
        env = {"PATH": os.environ["PATH"], "HOME": str(self.home), "TMPDIR": str(self.home), "PYTHONDONTWRITEBYTECODE": "1"}
        if vault:
            env["INFISICAL_TOKEN"] = vault
        done = subprocess.run([sys.executable, "-I", __file__, str(self.port), str(PROGRAM), str(opened), *args],
                              env=env, capture_output=True, text=True, timeout=timeout, stdin=subprocess.DEVNULL)
        done.opened = set(opened.read_text().split())
        done.all = done.stdout + done.stderr
        return done

    def secrets(self):
        """Every key there is in this world, made by the program or not."""
        made = [value for gateway in self.gateways.values() for value in gateway["secrets"].values()]
        return set(KEYS.values()) | set(made) | set(self.vault.values())

    def close(self):
        self.server.shutdown()
        self.server.server_close()

    # -- the outside ------------------------------------------------------------------------------

    def answer(self, method, host, path, query, headers, body):
        bearer = headers.get("Authorization", "").removeprefix("Bearer ")
        self.challenge = query.get("hub.challenge", [""])[0]
        for pattern, fault in list(self.faults.items()):
            if re.fullmatch(pattern, f"{method} {path}"):
                fault = fault(method, path, body) if callable(fault) else fault
                if fault:
                    return fault
        if path == "/wrangler":
            return self.wrangler(bearer, body)
        if host == "api.cloudflare.com":
            return self.cloudflare(method, path, query, bearer, body)
        if host == "app.infisical.com":
            return self.infisical(method, path, query, bearer, body)
        name = host.partition(".")[0]
        if host in self.addresses and name in self.gateways:
            return self.gateway(self.gateways[name], method, path, query, bearer, body)
        return 404, "error code: 1042"

    def wrangler(self, bearer, body):
        config = body["config"]
        name, store = config["name"], config["d1_databases"][0]
        if bearer != KEYS["cloudflare"] or self.stores.get(store["database_name"]) != store["database_id"]:
            return 403, "no such store"
        old = self.gateways.get(name)
        if body["act"] == "tables":
            self.migrations = body["tables"]
            return 200, "applied"
        gateway = old or {"secrets": {}, "door": {"state": "closed", "why": "never_opened", "changed_at": 1}, "key": "none",
                          "waba_id": None, "joined_at": None, "overrides": "none", "subscribed": False, "tickets": 0}
        self.gateways[name] = {**gateway, "config": config}
        if old:
            self.gateways[name].update(before=old["config"]["vars"]["LINE_COMMIT"], lag=self.old_answers)
        for route in config["routes"]:
            if route["custom_domain"]:
                self.addresses.setdefault(route["pattern"], f"{len(self.calls):032x}")
        return 200, "deployed"

    def cloudflare(self, method, path, query, bearer, body):
        ok = lambda result, **more: (200, {"success": True, "errors": [], "result": result, **more})
        if bearer != KEYS["cloudflare"]:
            return 403, {"success": False, "errors": [{"code": 10000, "message": "Authentication error"}], "result": None}
        path = path.removeprefix(f"/client/v4/accounts/{ACCOUNT}")
        page = int(query.get("page", ["1"])[0])
        if path == "/workers/domains" and method == "GET":
            rows = [{"id": "d" * 32, "hostname": "whatsapp.lines.example", "service": "whatsapp-gateway"},
                    *({"id": number, "hostname": host, "service": host.partition(".")[0]} for host, number in self.addresses.items())]
            return ok(rows[(page - 1) * self.last_page:page * self.last_page] if self.last_page < 100 else rows)
        if path.startswith("/workers/domains/") and method == "DELETE":
            for host in [h for h, number in self.addresses.items() if number == path.rsplit("/", 1)[1]]:
                del self.addresses[host]
            return 204, ""
        if re.fullmatch(r"/workers/scripts/[^/]+/schedules", path) and method == "GET":
            return ok({"schedules": [{"cron": "17 4 * * *"}]})
        if path == "/workers/scripts" and method == "GET":
            rows = [{"id": name} for name in ["whatsapp-gateway", *self.gateways]]
            return ok(rows[(page - 1) * self.last_page:page * self.last_page] if self.last_page < 100 else rows)   # no total is given
        if path == "/d1/database" and method == "GET":
            rows = [{"name": "whatsapp-gateway", "uuid": "99999999-0000-0000-0000-000000000000"},
                    *({"name": name, "uuid": uuid} for name, uuid in self.stores.items())]
            size = min(int(query.get("per_page", ["100"])[0]), self.last_page)
            return ok(rows[(page - 1) * size:page * size], result_info={"page": page, "per_page": size, "total_count": len(rows)})
        if path == "/d1/database" and method == "POST":
            uuid = f"{len(self.calls):08x}-0000-4000-8000-000000000000"
            self.stores[body["name"]] = uuid
            self.tables[uuid] = sqlite3.connect(":memory:", check_same_thread=False, isolation_level=None)
            self.tables[uuid].executescript((REPO / "whatsapp/gateway/migrations/0001_init.sql").read_text())
            # The one column of the door that is read in the store: the box that opened it first.
            self.tables[uuid].executescript("CREATE TABLE door (one INTEGER, city_id TEXT); INSERT INTO door VALUES (1, NULL)")
            return ok({"uuid": uuid, "name": body["name"]})
        if path.endswith("/query") and method == "POST":
            store = self.tables[path.split("/")[3]]
            if ";" in body["sql"]:
                store.executescript(body["sql"])
                return ok([{"results": [], "success": True}])
            asked = store.execute(body["sql"])
            if not asked.description:
                return ok([{"results": [], "success": True}])
            return ok([{"results": [dict(zip([c[0] for c in asked.description], row)) for row in asked], "success": True}])
        if path.startswith("/d1/database/") and method == "GET":   # by its name, as wrangler asks
            name = path.rsplit("/", 1)[1]
            if name not in self.stores:
                return 404, {"success": False, "errors": [{"code": 7404, "message": "The database could not be found"}], "result": None}
            return ok({"uuid": self.stores[name], "name": name})
        if path.startswith("/d1/database/") and method == "DELETE":
            for name in [n for n, uuid in self.stores.items() if uuid == path.rsplit("/", 1)[1]]:
                del self.stores[name]
            return ok(None)
        if path.startswith("/workers/services/") and method == "GET":   # as wrangler asks whether a gateway exists
            name = path.rsplit("/", 1)[1]
            if name not in self.gateways:
                return 404, {"success": False, "errors": [{"code": 10007, "message": "This Worker does not exist"}], "result": None}
            return ok({"id": name, "default_environment": {"environment": "production"}})
        found = re.fullmatch(r"/workers/scripts/([^/]+)(/secrets|/settings)?", path)
        gateway = self.gateways.get(found[1]) if found else None
        if gateway is None:
            return 404, {"success": False, "errors": [{"code": 10405, "message": "no settings"}], "result": None}
        if method == "DELETE" and not found[2]:
            del self.gateways[found[1]]
            return 200, ""
        if method == "PUT" and found[2] == "/secrets":
            gateway["secrets"][body["name"]] = body["text"]
            return ok({"name": body["name"], "type": "secret_text"})
        if method == "GET" and found[2] == "/settings":
            config = gateway["config"]
            return ok({"bindings": [
                *({"type": "plain_text", "name": k, "text": v} for k, v in config["vars"].items()),
                *({"type": "secret_text", "name": k} for k in gateway["secrets"]),
                {"type": "d1", "name": "DB", "id": config["d1_databases"][0]["database_id"]}]})
        return 405, {"success": False, "errors": [{"code": 10405, "message": "Method not allowed"}], "result": None}

    def infisical(self, method, path, query, bearer, body):
        if bearer != KEYS["vault"]:
            return 401, {"message": "Token missing or wrong"}
        where = body if body else {k: v[0] for k, v in query.items()}
        if (where.get("workspaceId"), where.get("environment"), where.get("secretPath")) != (
                self.settings["vault_project"], "agents", "/whatsapp-lines"):
            return 404, {"message": "Folder not found"}
        name = path.removeprefix("/api/v3/secrets/raw").strip("/")
        if method == "GET" and not name:
            return 200, {"secrets": [{"secretKey": k, "secretValue": v} for k, v in self.vault.items()], "imports": []}
        if method == "POST" and name not in self.vault or method == "PATCH" and name in self.vault:
            self.vault[name] = body["secretValue"]
            return 200, {"secret": {"secretKey": name}}
        if method == "DELETE" and name in self.vault:
            del self.vault[name]
            return 200, {"secret": {"secretKey": name}}
        return 400, {"message": "no"}

    def gateway(self, gateway, method, path, query, bearer, body):
        secrets, door = gateway["secrets"], gateway["door"]
        speaks = gateway["config"]["vars"]["LINE_COMMIT"]
        if gateway.get("lag", 0) > 0:
            gateway["lag"] -= 1
            speaks = gateway["before"]
        if path == "/healthz" and speaks == self.sick:
            return 500, {"error": "internal"}
        if path == "/healthz":
            return 200, {"ok": True, "pending_total": 0, "last_webhook_at": None}
        if path == "/meta/webhook" and method == "GET":
            right = secrets.get("META_VERIFY_TOKEN") == query.get("hub.verify_token", [""])[0]
            return (200, query["hub.challenge"][0]) if right else (403, {"error": "forbidden"})
        store = self.tables[gateway["config"]["d1_databases"][0]["database_id"]]
        if path == "/v1/enroll":
            if not store.execute("UPDATE enroll_codes SET used_at = 1 WHERE code = ? AND used_at IS NULL AND expires_at > unixepoch()", (body["code"],)).rowcount:
                return 403, {"error": "bad_code"}
            store.execute("INSERT INTO cities VALUES ('c' || hex(randomblob(4)), ?, ?, 1)", (body["name"], body["name"]))
            store.execute("INSERT INTO credentials SELECT hex(randomblob(32)), id, 1, NULL FROM cities ORDER BY rowid DESC LIMIT 1")
            return 200, {"city_id": "c", "credential": CREDENTIAL}
        if not secrets.get("ADMIN_TOKEN") or bearer != secrets["ADMIN_TOKEN"]:
            return 401, {"error": "unauthorized"}
        view = lambda: (200, {"commit": speaks, "door": dict(door), "health": gateway.get("health"), "no_training": gateway.get("no_training"), **{k: gateway[k] for k in ("key", "waba_id", "joined_at", "overrides", "subscribed")}})
        if path == "/v1/admin/enroll-codes":
            code = f"MADE-UPCD-{len(self.calls):04d}-0001"
            store.execute("INSERT INTO enroll_codes (code, city_name, created_at, expires_at) VALUES (?, ?, 1, 9e9)", (code, body["city_name"]))
            return 200, {"code": code, "expires_at": 9_000_000_000}
        if path == "/v1/admin/cities":
            return 200, {"cities": [{"box_name": name, "credentials": count} for name, count in store.execute(
                "SELECT box_name, (SELECT COUNT(*) FROM credentials k WHERE k.city_id = c.id AND k.revoked_at IS NULL) FROM cities c")], "counters": {}}
        if path == "/v1/admin/line" and method == "POST":
            if not re.fullmatch(r"\d{4}-\d\d-\d\d", body["no_training"]):
                return 400, {"error": "bad_request"}
            gateway["no_training"] = body["no_training"]
        if path == "/v1/admin/line":
            return view()
        if path == "/v1/admin/door":
            if body["state"] == "held":
                door.update(state="held", why="us")
            elif body["state"] == "closed" and door["state"] == "held":
                door.update(state="closed", why="owner")
            return view()
        if path == "/v1/admin/signup-tickets":
            if gateway["key"] == "held":
                return 409, {"error": "signed_up"}
            if not re.fullmatch(r"\S(.{0,78}\S)?", body.get("name", "")):
                return 400, {"error": "bad_request"}
            gateway["tickets"] += 1
            return 200, {"ticket": f"{gateway['tickets']:043d}", "expires_at": int(time.time()) + 3600, "name": body["name"]}
        if path == "/v1/admin/leave":
            step = body["step"]
            if door["state"] != "held":
                return 409, {"error": "not_held"}
            if step == "subscription" and gateway["overrides"] == "set" or step == "key" and gateway["subscribed"]:
                return 409, {"error": "out_of_order"}
            result = "none" if gateway["key"] == "none" else "gone"
            if step == "overrides":
                gateway["overrides"] = "none"
            elif step == "subscription":
                gateway["subscribed"] = False
            elif gateway["key"] == "held":
                gateway.update(key="wiped", waba_id=None, joined_at=None)
            return 200, {"step": step, "result": result}
        return 404, {"error": "not_found"}

    def join(self, line):
        """An owner's sign-up, as the gateway's own part will do it."""
        self.gateways[line].update(key="held", waba_id="200000000000002", joined_at=1798500000, overrides="set", subscribed=True)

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

    def watch(event, details):
        if event == "open" and isinstance(details[0], (str, os.PathLike)) and "/.config/citadel-mayor/" in os.fspath(details[0]):
            with os.fdopen(os.open(opened, os.O_WRONLY | os.O_APPEND), "w") as out:
                out.write(os.fspath(details[0]).split("/.config/citadel-mayor/")[1] + "\n")
    sys.addaudithook(watch)
    spec = importlib.util.spec_from_file_location("wa_line", program)
    wa_line = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(wa_line)

    def outside(request):
        url = urlsplit(request.full_url)
        if url.scheme != "https":
            raise AssertionError("an address without https: " + request.full_url)
        request.add_header("X-Stand-In-For", url.netloc)
        request.full_url = f"http://127.0.0.1:{port}{url.path}" + (f"?{url.query}" if url.query else "")
        return request
    wa_line.outside = outside
    wa_line.PAUSE = 0.01
    sys.exit(wa_line.main(args))


if __name__ == "__main__":
    main()
