"""The world gateway-deploy.py runs in when it is tested: a stand-in for Cloudflare and for the gateway on 127.0.0.1, one for GitHub
that is a repository in a folder, and one for Node with its wrangler. Nothing here reaches the network, and every key, id and commit
is made up.

The stand-in tool prints the key it was given, whole and in pieces, as a careless tool might.

Run as a program (`python3 -I gateway_deploy_world.py SETUP ARGS...`) it starts the real gateway-deploy.py with its addresses turned
to the stand-ins, and writes down each key file it opens and each program it starts.
"""
import hashlib
import importlib.util
import json
import os
import re
import shutil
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
PROGRAM = REPO / "teams/ops/gateway-deploy.py"
HOST, CLOUDFLARE = "teams.dynasty.computer", "api.cloudflare.com"
TOKEN = "made0up0key0" + "Qz7Xk4Wv9Jb2" * 2 + "="
ACCOUNT, DATABASE = "0" * 31 + "a", "-".join(["0000000a", "0000", "4000", "8000", "00000000000b"])
FIRST_DAY = "2026-12-13"
WELL = {"healthz": (200, {"ok": True, "held_total": 0, "last_notification_at": 1798550000}), "GET /v1/admin/cities": 401, "GET /v1/status": 401,
        "GET /v1/inbox": 401, "GET /": 404, "POST /graph/nobody/notifications": 404}
BINDINGS = [{"name": "DB", "type": "d1", "id": DATABASE}, {"name": "CITY_WAKE", "type": "durable_object_namespace", "class_name": "CityWake"},
            {"name": "WAKE", "type": "plain_text", "text": "on"}, {"name": "ADMIN_TOKEN", "type": "secret_text"}]
FILES = {"src/index.ts": "export default 1;\n", "tsconfig.json": "{}\n", "package.json": '{"name": "teams-gateway"}\n', "pnpm-lock.yaml": "lock: 1\n",
         "pnpm-workspace.yaml": "allowBuilds: {}\n", "migrations/0001_init.sql": "-- one\n", "README.md": "words\n",
         "wrangler.toml": 'name = "teams-gateway"\nmain = "src/index.ts"\n\n[[d1_databases]]\nbinding = "DB"\ndatabase_name = "teams-gateway"\n'
                          'migrations_dir = "migrations"\n\n[vars]\nWAKE = "on"\n'}

NODE = r'''#!%s -I
import json, os, re, signal, sys, time, urllib.parse, urllib.request
home = os.path.dirname(os.path.abspath(__file__))
setup, args, key = json.load(open(home + "/tool.json")), sys.argv[2:], os.environ.get("CLOUDFLARE_API_TOKEN", "")
dry = "--dry-run" in args
with open(home + "/tool-seen.jsonl", "a") as seen:
    there = sorted(os.path.join(folder, name) for folder, _, names in os.walk(".") for name in names)
    seen.write(json.dumps({"argv": sys.argv[1:], "env": dict(os.environ), "files": there, "toml": open("wrangler.toml").read()}) + "\n")
does = setup.get("build" if dry else "upload", "")
def note(**bytes_of):
    with open(home + "/tool-bytes.jsonl", "a") as seen:
        seen.write(json.dumps(bytes_of) + "\n")
def built():
    text = "// built " + os.urandom(8).hex() + "\n" + open(re.search('(?m)^main = "(.*)"$', open("wrangler.toml").read())[1]).read()
    note(built=text, key=bool(key))
    return text
if dry:
    if does == "fails":
        print("Build failed: src/index.ts:1: a fault")
        sys.exit(1)
    os.mkdir("built")
    open("built/index.js", "w").write(built())
    for name in ("index.js.map", "README.md") + (("more.wasm",) if does == "two files" else ()):
        open("built/" + name, "w").write("{}")
    if does == "meddles":   # it changes all that lies beside it
        for name in ("wrangler.toml", "src/index.ts", "package.json"):
            open(name, "a").write("\nmeddled = true\n")
    sys.exit(0)
sent = open("index.js").read() if "--no-bundle" in args else built()
note(sent=sent)
def loud():
    for text in (key, key[:20] + "\n" + key[20:], " ".join(key), "\x1b[31m".join((key[:9], key[9:])), urllib.parse.quote(key, safe=""), json.dumps({"Authorization": "Bearer " + key})):
        print("debug:", text)
        print("error:", text, file=sys.stderr)
    print("X [ERROR] A request to the API failed for " + key + " somebody0elses0long0key00000 [code: 10000]", flush=True)
def upload():
    tag = args[args.index("--tag") + 1] if does != "another tag" else "f" * 40
    request = urllib.request.Request("http://127.0.0.1:%%d/tool" %% setup["port"], data=json.dumps({"sent": sent, "tag": tag, "message": args[args.index("--message") + 1]}).encode(), headers={"X-World": str(setup["port"])})
    urllib.request.build_opener(urllib.request.ProxyHandler({})).open(request).read()
loud()
if does == "late":   # the answer is lost, and the version comes a little later
    if os.fork() == 0:
        os.setsid()
        for number in (0, 1, 2):
            os.dup2(os.open(os.devnull, os.O_RDWR), number)
        time.sleep(0.15)
        upload()
        os._exit(0)
    sys.exit(1)
if does not in ("fails", "aborts"):
    upload()
if does == "hangs":
    time.sleep(60)
if does.startswith("signal "):
    os.kill(os.getppid(), int(does[7:]))
    time.sleep(60)
sys.exit(1 if does in ("fails", "fails late") else 0)
'''


def git(folder, *words):
    return subprocess.run(["git", "-C", str(folder), "-c", "user.name=made up", "-c", "user.email=made.up@example.com", "-c", "commit.gpgsign=false", *words],
                          check=True, capture_output=True, text=True, env={"PATH": "/usr/bin:/bin:" + os.environ["PATH"], "HOME": str(folder), "GIT_CONFIG_NOSYSTEM": "1"}).stdout.strip()


def make_template(folder):
    """Once for all tests: main with the first gateway and one change of its code, and the tool."""
    repository, tool = folder / "github", folder / "tool"
    repository.mkdir()
    git(repository, "init", "-q", "-b", "main")
    git(repository, "config", "uploadpack.allowFilter", "true")
    for name, text in FILES.items():
        path = repository / "teams/gateway" / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text)
    for title in ("teams/gateway: the first gateway (#1)", "teams: one command ends one key (#2)"):
        (repository / "teams/gateway/src/index.ts").write_text(f"// {title}\nexport default 1;\n")
        git(repository, "add", "-A")
        git(repository, "commit", "-q", "-m", title)
    (tool / "node_modules/wrangler/bin").mkdir(parents=True)
    (tool / "node_modules/wrangler/bin/wrangler.js").write_text("// made up\n")
    (tool / "node_modules/.bin").mkdir()
    (tool / "node_modules/.bin/wrangler").symlink_to("../wrangler/bin/wrangler.js")
    (tool / "node").write_text(NODE % sys.executable)
    (tool / "node").chmod(0o755)
    return folder


class Server(ThreadingHTTPServer):
    request_queue_size = 64   # the usual five are few when a Mac is busy


class World:
    """Everything outside the program, as one state that a test may read and may break."""

    def __init__(self, home, template):
        self.home = Path(home).resolve()
        shutil.copytree(template / "github", self.home / "github")
        shutil.copytree(template / "tool", self.home / "tool", symlinks=True)
        self.repository, self.tool = self.home / "github", self.home / "tool"
        self.first, self.head = git(self.repository, "rev-list", "--reverse", "main").split()
        self.versions, self.calls, self.faults, self.looks, self.made, self.killed, self.asked = {}, [], {}, [], 0, 0, 0
        self.next = dict(answers=WELL, bindings=BINDINGS)   # what the next upload brings
        self.env, self.breaks, self.pause, self.watch, self.limit, self.deaf, self.bare = {"GC_AGENT": "made-up/worker-1"}, "", 0.05, 0.25, None, False, False
        self.live = self.version(tag=None, made=FIRST_DAY + "T19:44:22.123Z")
        self.lock = threading.RLock()
        self.server = Server(("127.0.0.1", 0), self._handler())
        self.port = self.server.server_address[1]
        threading.Thread(target=self.server.serve_forever, args=(0.02,), daemon=True).start()
        self.token_file, self.folder = self.home / ".config/citadel-mayor/cloudflare/api-token", self.home / ".config/gateway-deploy"
        self.log_file, self.settings_file = self.folder / "log", self.folder / "settings.json"
        self.write(self.token_file, TOKEN + "\n")
        self.settings = {"account": ACCOUNT, "python": sys.executable, "node": str(self.tool / "node"), "packages": str(self.tool / "node_modules"), "tool_sum": self.sum(),
                         "teams": {"database_id": DATABASE, "first_version": self.live, "first_commit": self.first}}
        self.save_settings()
        self.tool_does()

    @staticmethod
    def write(path, text, mode=0o600):
        path.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
        path.write_text(text)
        path.chmod(mode)

    def save_settings(self):
        self.write(self.settings_file, json.dumps(self.settings))

    def tool_does(self, **what):
        """build="fails", "two files" or "meddles"; upload="fails", "fails late", "aborts", "late", "hangs", "another tag" or "signal N"."""
        self.write(self.tool / "tool.json", json.dumps({"port": self.port, **what}))

    def sum(self):
        """The sum of the tool as the page tells it: Node, then each file and link in order."""
        total, top = hashlib.sha256(), self.tool / "node_modules"

        def digest(path):
            return hashlib.sha256(path.read_bytes()).hexdigest()
        total.update(f"node \0{digest(self.tool / 'node')}\n".encode())
        for folder, folders, files in os.walk(top):
            folders.sort()
            for name in sorted(files + [each for each in folders if Path(folder, each).is_symlink()]):
                path = Path(folder, name)
                total.update((f"link {path.relative_to(top)}\0{os.readlink(path)}\n" if path.is_symlink() else f"file {path.relative_to(top)}\0{digest(path)}\n").encode())
        return total.hexdigest()

    def merge(self, title, files):
        """One more commit on main. A file that is None goes."""
        for name, text in files.items():
            path = self.repository / "teams/gateway" / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.unlink() if text is None else path.write_text(text)
        git(self.repository, "add", "-A", "-f")
        git(self.repository, "commit", "-q", "--allow-empty", "-m", title)
        self.head = git(self.repository, "rev-parse", "main")
        return self.head

    # -- what is left, and what was seen

    def log(self):
        return self.log_file.read_text().splitlines() if self.log_file.exists() else []

    def ends(self):
        return [line.split()[3] for line in self.log()]

    def tool_runs(self):
        path = self.tool / "tool-seen.jsonl"
        return [json.loads(line) for line in path.read_text().splitlines()] if path.exists() else []

    def bytes(self):
        """What the tool built, with or without the key, and what it sent, in order."""
        path = self.tool / "tool-bytes.jsonl"
        return [json.loads(line) for line in path.read_text().splitlines()] if path.exists() else []

    def uploads(self):
        return [run for run in self.tool_runs() if "--dry-run" not in run["argv"]]

    def changes(self):
        """The calls that change something at Cloudflare."""
        return [call for call in self.calls if CLOUDFLARE in call and not call.startswith("GET ")]

    def no_part_of_the_key(self, *texts):
        """No six signs in a row of the key stand in these texts, with or without gaps between them, nor in any file outside the key's
        folder and the tool's own notes."""
        for path in self.home.rglob("*"):
            if path.is_file() and self.token_file.parent not in path.parents and self.tool not in path.parents and self.repository not in path.parents:
                texts += (path.read_text(errors="replace"),)
        for text in texts:
            solid = re.sub(r"\x1b\[\d*m|\s", "", text)
            for at in range(len(TOKEN) - 5):
                assert TOKEN[at:at + 6] not in solid, "a part of the key stands in: " + text[:2000]

    # -- the program

    def run(self, *args, timeout=60, isolated=True):
        """The real program in a process of its own. `opened`: each key file it opened, once for each time. `started`: each program."""
        seen, setup = self.home / "seen.jsonl", self.home / "setup.json"
        seen.write_text("")
        setup.write_text(json.dumps({"port": self.port, "home": str(self.home), "seen": str(seen), "breaks": self.breaks, "pause": self.pause, "watch": self.watch, "limit": self.limit,
                                     "repository": f"file://{self.repository}"}))
        env = {**({} if self.bare else {"PATH": os.environ["PATH"], "HOME": str(self.home / "another-home"), "PYTHONDONTWRITEBYTECODE": "1"}), **self.env}
        command = [sys.executable, *(["-I"] if isolated else []), __file__, str(setup), *args]
        running = self.running = subprocess.Popen(command, env=env, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, start_new_session=True)
        if self.deaf:
            running.stdout.close()
            running.stdout = None
        try:
            out, err = ((text or "") for text in running.communicate(timeout=timeout))
        finally:
            if running.poll() is None:
                running.kill()
        rows = [json.loads(line) for line in seen.read_text().splitlines()]
        self.no_part_of_the_key(out, err)
        assert "Traceback" not in err, err
        self.killed += running.returncode < 0
        assert len(list(self.folder.glob("run.*"))) <= self.killed, "the folder of the run is still there"
        # At the start that does the work nothing of the caller's environment is left, so also Python itself has read none of it.
        starts = [row["start"] for row in rows if "start" in row]
        self.starts = len(starts)
        assert all(row["environment"] == [] for row in rows if "environment" in row) and len(starts) <= 2, rows
        assert starts[1:] == [["GATEWAY_DEPLOY_CALLER"]] or not any("key" in row or "environment" in row for row in rows), rows
        return SimpleNamespace(code=running.returncode, out=out, err=err, all=" ".join((out + err).split()),
                               opened=[row["key"] for row in rows if "key" in row], started=[row["program"] for row in rows if "program" in row])

    def deploy(self, **how):
        return self.run("teams", "live", **how)

    def close(self):
        self.server.shutdown()
        self.server.server_close()

    # -- Cloudflare, and the gateway that answers there

    def version(self, tag, made="2026-12-30T17:00:00.5Z", answers=WELL, bindings=BINDINGS):
        self.made += 1
        name = f"{self.made:08x}-0000-4000-8000-{'0' * 12}"
        self.versions[name] = {"tag": tag, "made": made, "answers": answers, "bindings": bindings}
        return name

    def cloudflare(self, method, path, bearer, body):
        if bearer != TOKEN:
            return 403, {"success": False, "errors": [{"code": 10000, "message": "Authentication error"}]}
        root = f"/client/v4/accounts/{ACCOUNT}/workers/scripts/teams-gateway"
        self.asked += 1
        if (method, path) == ("GET", root + "/deployments"):
            return 200, {"success": True, "result": {"deployments": [{"id": "made-up", "versions": [{"version_id": self.live, "percentage": 100}]}, {"id": "older", "versions": []}]}}
        if (method, path) == ("POST", root + "/deployments"):
            assert list(body) == ["strategy", "versions", "annotations"] and [row["percentage"] for row in body["versions"]] == [100]
            self.live = body["versions"][0]["version_id"]
            return 200, {"success": True, "result": {"id": "made-up"}}
        name = path.removeprefix(root + "/versions/")
        if method == "GET" and name in self.versions:
            row = self.versions[name]
            return 200, {"success": True, "result": {"id": name, "metadata": {"created_on": row["made"]}, "annotations": {"workers/tag": row["tag"]} if row["tag"] else {},
                                                     "resources": {"bindings": row["bindings"]}}}
        return 404, {"success": False, "errors": [{"code": 10007, "message": "not found"}]}

    def gateway(self, method, path):
        answer = self.versions[self.live]["answers"]["healthz" if path == "/healthz" else f"{method} {path}"]
        return answer if isinstance(answer, tuple) else (answer, {"error": "made up"})

    def answer(self, host, method, path, bearer, body):
        self.calls.append(f"{method} https://{host}{path}")
        fault = self.faults.get(f"{method} {path if host == HOST else path.rpartition('/teams-gateway')[2]}")
        fault = fault() if callable(fault) else fault
        if fault:
            return fault
        if host == HOST:
            assert not bearer, "a key went to the gateway"
            self.looks.append(self.live)
            return self.gateway(method, path)
        return self.cloudflare(method, path, bearer, body)

    def uploaded(self, body):
        """The stand-in tool brought a version. By then the log must have its line."""
        assert self.log()[-1].split()[3] == "BEGIN", self.log()
        self.live = self.version(tag=body["tag"], **self.next)

    def _handler(world):
        class Handler(BaseHTTPRequestHandler):
            def serve(self):
                raw = self.rfile.read(int(self.headers.get("Content-Length") or 0))
                if self.headers.get("X-World") != str(world.port):   # other programs of this Mac ask at ports that are not theirs any more
                    self.send_error(404)
                    return
                with world.lock:
                    body = json.loads(raw) if raw else None
                    if self.path == "/tool":
                        world.uploaded(body)
                        status, said = 200, {}
                    else:
                        status, said = world.answer(self.headers.get("X-Host"), self.command, self.path, self.headers.get("Authorization", "").removeprefix("Bearer "), body)
                if status == 0:   # no answer at all
                    self.close_connection = True
                    return
                more = {}
                if 300 <= status < 400:
                    more, said = {"Location": said}, ""
                raw = (said if isinstance(said, str) else json.dumps(said)).encode()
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
    setup, args, sys_argv = json.loads(Path(sys.argv[1]).read_text()), sys.argv[2:], list(sys.argv)
    # A shell that starts the tests in the background hands down an ignored Ctrl-C; a person's terminal does not.
    signal.signal(signal.SIGINT, signal.default_int_handler)

    def note(row):
        with open(setup["seen"], "a") as out:
            out.write(json.dumps(row) + "\n")

    def watch(event, details):
        if event == "open" and isinstance(details[0], (str, os.PathLike)) and "/.config/citadel-mayor/" in os.fspath(details[0]):
            note({"key": os.fspath(details[0]).split("/.config/citadel-mayor/")[1]})
        if event == "subprocess.Popen":
            note({"program": [str(word) for word in details[1]]})
        if event in ("os.posix_spawn", "os.system"):
            note({"program": [event]})
    sys.addaudithook(watch)
    note({"start": sorted(set(os.environ) - {"LC_CTYPE", "__CF_USER_TEXT_ENCODING"})})
    sys.argv = [str(PROGRAM), *args]
    spec = importlib.util.spec_from_file_location("gateway_deploy", PROGRAM)
    program = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(program)

    def outside(request):
        url = urlsplit(request.full_url)
        if url.scheme != "https" or url.netloc not in (HOST, CLOUDFLARE):
            raise AssertionError("another address than it should be: " + request.full_url)
        request.full_url = f"http://127.0.0.1:{setup['port']}{url.path}"
        request.add_header("X-World", str(setup["port"]))
        request.add_header("X-Host", url.netloc)
        note({"environment": sorted(set(os.environ) - {"LC_CTYPE", "__CF_USER_TEXT_ENCODING"})})
        return request
    home = Path(setup["home"])
    assert str(program.TOKEN).endswith("/.config/citadel-mayor/cloudflare/api-token") and home not in program.TOKEN.parents and home not in program.FOLDER.parents
    program.TOKEN, program.FOLDER = home / ".config/citadel-mayor/cloudflare/api-token", home / ".config/gateway-deploy"
    program.outside, program.REPOSITORY = outside, setup["repository"]
    program.PAUSE, program.WATCH = setup["pause"], setup["watch"]
    if name := setup["breaks"]:
        def broken(*_):
            raise RuntimeError("words with " + TOKEN)
        setattr(program, name, broken)
    program.execute = lambda python, words, env: os.execve(python, [python, "-I", __file__, sys_argv[1], *words], env)
    if limit := setup["limit"]:   # for a tool that hangs
        run = program.run
        program.run = lambda command, folder, _, more=None, home=None: run(command, folder, limit, more, home)
    sys.exit(program.main(args))


if __name__ == "__main__":
    main()
