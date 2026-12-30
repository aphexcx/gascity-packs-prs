"""scripts/slack_pin_move.py: its text steps, and a whole move and way back with stand-ins for gc, Go, GitHub and the adapter.

The stand-in gc does what gc's reload does to a service: it starts the new process first and ends the old one after it.
"""
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import time
from types import SimpleNamespace

import pytest

SCRIPT = Path(__file__).resolve().parents[1] / "slack_pin_move.py"
SPEC = importlib.util.spec_from_file_location("slack_pin_move", SCRIPT)
tool = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(tool)

OLD, NEW = "a" * 40, "b" * 40


def table(name, sha, pack="slack-full"):
    return '  [imports.%s]\n    source = "%s/tree/%s/%s"\n    version = "sha:%s"\n' % (name, tool.REPO, sha, pack, sha)


def row(sha, **changes):
    """slack-full's row of packs.lock, as gc writes it; a change to None leaves the line out"""
    lines = dict(dict(version="sha:" + sha, commit=sha, fetched="2026-01-01T00:00:00Z"), **changes)
    return '[packs."%s/tree/%s/slack-full"]\n' % (tool.REPO, sha) + "".join('%s = "%s"\n' % kv for kv in lines.items() if kv[1])


def test_only_the_slack_pin_moves_when_another_pack_stands_at_the_same_commit():
    text = "[pack]\nname = \"city\"\n\n[imports]\n" + table("gascity", OLD, "gascity") + table("slack", OLD) + table("gchat", OLD, "gchat")
    assert tool.moved(text, OLD, NEW) == text.replace(table("slack", OLD), table("slack", NEW))
    assert tool.moved(tool.moved(text, OLD, NEW), NEW, OLD) == text


@pytest.mark.parametrize("text", [
    table("gchat", OLD, "gchat"),  # no slack-full
    table("slack", NEW),  # at another commit
    table("slack", OLD) + table("slack2", OLD),  # twice
    table("slack", OLD).replace('version = "sha:' + OLD, 'version = "sha:' + NEW),  # source and version differ
])
def test_a_pin_that_is_not_as_expected_is_refused(text):
    with pytest.raises(tool.Stop):
        tool.moved(text, OLD, NEW)


def test_a_move_and_a_way_back_in_the_same_second_keep_their_own_copies(tmp_path, monkeypatch):
    for name in ("pack.toml", "packs.lock", "city.toml"):
        (tmp_path / name).write_text(table("slack", OLD))
    monkeypatch.setattr(tool.time, "strftime", lambda *_: "20260101T000000Z")
    move = tool.PinMove(SimpleNamespace(old=OLD, new=NEW, city=str(tmp_path)))
    for to in (NEW, OLD):
        move.write_pin(to, move.copies_end())
    assert (tmp_path / "pack.toml.bak-slack-pin-20260101T000000Z").read_text() == table("slack", OLD)
    assert (tmp_path / "pack.toml.bak-slack-pin-20260101T000000Z-2").read_text() == table("slack", NEW)
    assert (tmp_path / "pack.toml").read_text() == table("slack", OLD)


def page(**changes):
    return dict({k: "true" for k in tool.FLAGS}, first="ok", degraded="", mode="connected", last="", **changes)


def test_health_is_held_against_the_old_adapters_page():
    before = page()
    assert tool.health_faults(page(), before) == []
    assert tool.health_faults(dict(page(), mode="connecting"), before)
    assert tool.health_faults(dict(page(), mode="disabled"), before)  # it was connected before
    assert tool.health_faults(dict(page(), company_store_ready="false"), before)
    assert tool.health_faults(dict(page(), degraded="inbound stalled"), before)
    webhook = dict(page(), mode="disabled", company_store_ready="false")  # a city without Socket Mode and company rooms
    assert tool.health_faults(webhook, webhook) == []


# --- the whole move ---------------------------------------------------------------------------------------------------

ADAPTER = r"""
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/socket.h>
#include <sys/un.h>
#include <unistd.h>
__attribute__((used)) static const char stamp[] = STAMP;
int main(void) {
  const char *path = getenv("GC_SERVICE_SOCKET");
  if (!path) { fprintf(stderr, "config: missing required env vars\n"); return 1; }
  struct sockaddr_un a; memset(&a, 0, sizeof a); a.sun_family = AF_UNIX; strncpy(a.sun_path, path, sizeof a.sun_path - 1);
  int s = socket(AF_UNIX, SOCK_STREAM, 0);
  if (bind(s, (struct sockaddr *)&a, sizeof a) || listen(s, 8)) return 2;
  for (;;) {
    char in[4096], last[64] = "", body[512]; int c = accept(s, 0, 0);
    if (c < 0) continue;
    FILE *f = fopen(LAST, "r");  /* the time of the last event: the real adapter too keeps it on the disk over a restart */
    if (f) { if (!fgets(last, sizeof last, f)) last[0] = 0; fclose(f); }
    snprintf(body, sizeof body, "ok\ncompany_barrier_ready=true\nsocket_mode=connected socket_connections=1\n"
             "inbound_liveness=ok%s%s\n", last[0] ? " last_inbound=" : "", last);
    if (read(c, in, sizeof in) > 0) dprintf(c, "HTTP/1.1 200 OK\r\nContent-Length: %zu\r\nConnection: close\r\n\r\n%s", strlen(body), body);
    close(c);
  }
}
"""

GO = r"""#!/bin/bash
# go version | go version -m FILE | go build ... -o FILE .
env | cut -d= -f1 >> "@ROOT@/names"
if [ "$1" = build ]; then
  while [ "$1" != -o ]; do shift; done
  stamp="vcs.revision=$(git rev-parse HEAD) vcs.modified=false"
  cc -w -DLAST='"@ROOT@/last"' -DSTAMP="\"$stamp\"" -o "$2" "@ROOT@/adapter.c"
elif [ "$2" = -m ]; then grep -aoE 'vcs[.][a-z]+=[a-z0-9]+' "$3" || true
else echo go version stand-in; fi
"""

GC = r'''#!@PYTHON@
"""gc's answers and log lines, as gc 0a7679499 writes them. A file in ROOT that is named below makes it do otherwise."""
import datetime, hashlib, json, os, re, signal, subprocess, sys, time
ROOT = "@ROOT@"
CITY = ROOT + "/city"

def told(name):
    """what the file says, or None"""
    path = ROOT + "/" + name
    return open(path).read() if os.path.exists(path) else None

def note(name, *lines):
    with open(ROOT + "/" + name, "a") as f:
        f.write("".join(l + "\n" for l in lines))

note("names", *os.environ)
args = sys.argv[1:]
if args[:1] == ["--city"]:
    assert args[1] == CITY
    args = args[2:]
else:
    note("calls-without-city", " ".join(args))
toml, lock = told("city/pack.toml"), told("city/packs.lock")
sha = re.search("/tree/([0-9a-f]{40})/slack-full", toml)[1]
source = "@REPO@/tree/%s/slack-full" % sha

def up():
    try:
        os.kill(int(told("pid")), 0)
        return True
    except (OSError, TypeError):
        return False

def start(sha):
    """as gc: the new process gets a socket of its own; it counts as up when it listens"""
    door = "%s/t/gcsvc-%d/%s" % (ROOT, os.getuid(), hashlib.sha256(CITY.encode()).hexdigest()[:8])
    os.makedirs(door, exist_ok=True)
    sock = "%s/slack-%d.sock" % (door, time.time_ns() % 10**12)
    pack = "%s/cache/repos/%s/slack-full" % (ROOT, hashlib.sha256(("@CLONE@" + sha).encode()).hexdigest())
    p = subprocess.Popen(["bash", "./adapter/run.sh"], cwd=pack, start_new_session=True, stdin=subprocess.DEVNULL,
                         env=dict(os.environ, GC_SERVICE_SOCKET=sock, **json.loads(told("service-env") or "{}")),
                         stdout=open(ROOT + "/service.log", "a"), stderr=subprocess.STDOUT)
    for _ in range(100):
        if p.poll() is not None:
            note("gc.log", "service slack: exit status %d" % p.returncode)
            return False
        if os.path.exists(sock):
            open(ROOT + "/pid", "w").write(str(p.pid))
            return True
        time.sleep(0.05)

def stop(pid):
    if pid:
        try:
            os.kill(int(pid), signal.SIGTERM)
        except ProcessLookupError:
            pass

def reload():
    kept = told("keeps-the-process") is not None  # the same pin again: gc has nothing to start
    if not kept:
        old = told("pid")
        start(sha)  # the new one first, then the old one's end, as gc's reload does
        stop(old)
    if told("event-meanwhile") is not None:
        time.sleep(1.1)
        open(ROOT + "/last", "w").write(datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"))
    slow =int(told("reload-times-out") or 0)
    if slow:
        open(ROOT + "/reload-times-out", "w").write(str(slow - 1))
        said = "Reload did not finish before timeout; it may still complete later."
        print(json.dumps({"schema_version": "1", "ok": False, "error": {"message": said}, "outcome": "timeout"})
              if "--json" in args else said)
        sys.exit(1)
    rev = hashlib.sha256((toml + lock).encode()).hexdigest()
    action = "drain" if told("drift") is not None else "accept"
    changes = [{"kind": "session", "name": "one", "action": action, "reasons": ["template hash changed"]}]
    if told("no-sessions") is not None:
        changes = []
    message = "Config reloaded: 1 agents, 0 rigs (rev %s)" % rev[:12]
    soft = "soft reload: accepted config drift on %d session(s)" % len(changes)
    plan = ["reload plan: %d service(s), %d session(s)" % (not kept, len(changes))]
    plan += [] if kept else ["  service slack: restart (pack source changed)"]
    plan += ["  session %s: %s (%s)" % (c["name"], c["action"], c["reasons"][0]) for c in changes]
    note("supervisor.log", *plan, message, "gc supervisor: " + soft)
    if "--json" in args:
        print(json.dumps({"schema_version": "1", "ok": True, "command": "reload", "action": "reload", "message": message, "soft": True,
                          "outcome": "applied", "revision": rev, "changes": changes, "accepted_drift_count": len(changes)}))
    else:
        print("\n".join([message] + plan + [soft]))

what = " ".join(a for a in args if not a.startswith("--"))
note("calls", what)
if what == "version":
    print("dev")
elif what == "service list":
    print(json.dumps({"live": True, "services": [{"service_name": "slack", "state": "ready" if up() else "degraded"}]}))
elif what == "service restart slack":
    stop(told("pid"))
    sys.exit(0 if start(sha) else 1)
elif what == "import install":
    if told("no-install") is not None:
        sys.exit("gc import install: no network")
    now = datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    lock = re.sub('fetched = ".*"', 'fetched = "%s"' % now, re.sub("[0-9a-f]{40}", sha, lock))
    open(CITY + "/packs.lock", "w").write(lock)
elif what.startswith("reload"):
    reload()
elif what == "import check":
    print("Import state OK: 1 remote import(s) checked")
elif what == "import status":
    row = dict(re.findall('(?m)^([a-z]+) = "(.*)"', lock))
    pin = {"version": row["version"], "commit": told("status-commit") or row["commit"], "fetched": row.get("fetched", "")}
    entry = {"name": "pack:slack", "source": source, "constraint": "sha:" + sha, "kind": "remote", "pin": pin}
    if "--json" in args:
        print(json.dumps({"schema_version": "1", "ok": True, "root": CITY, "imports": [entry]}, indent=2))
    else:
        print("packs.lock sha256: 0")
        print("\t".join([entry["name"], source, entry["constraint"], "remote", pin["version"], pin["commit"]]))
else:
    sys.exit("stand-in gc: " + what)
'''

# the two ways the pack has started its adapter: out of its own folder alone, and an installed one first
LOCAL = r'''#!/usr/bin/env bash
bin_dir="$(cd "$(dirname "$0")" && pwd)"
adapter_bin="$bin_dir/gc-slack-adapter"
exec "$adapter_bin" "$@"
'''
INSTALLED_FIRST = r'''#!/usr/bin/env bash
bin_dir="$(cd "$(dirname "$0")" && pwd)"
adapter_bin="${GC_SLACK_ADAPTER_BIN:-}"
if [[ -z "$adapter_bin" ]]; then
  adapter_bin="$(type -P gc-slack-adapter 2>/dev/null || true)"
fi
if [[ -n "$adapter_bin" ]]; then
  exec "$adapter_bin" "$@"
fi
adapter_bin="$bin_dir/gc-slack-adapter"
exec "$adapter_bin" "$@"
'''
SERVICE = '[[service]]\nname = "slack"\nkind = "proxy_process"\n\n[service.process]\ncommand = ["./adapter/run.sh"]\n'


@pytest.fixture
def city(request):
    """A city whose adapter runs from the old commit's folder, as gc left it. The fixture's param: both commits' launchers."""
    for need in ("cc", "lsof", "git"):
        if not shutil.which(need):
            pytest.skip("needs " + need)
    root = Path(tempfile.mkdtemp(prefix="spm-", dir=os.path.realpath("/tmp")))  # short: a socket's path has about 100 letters
    for d in ("city/.gc", "cache/repos", "bin", "home", "github/slack-full/adapter"):
        (root / d).mkdir(parents=True)
    env = {k: v for k, v in os.environ.items() if not k.startswith(("GIT_", "GC_"))}
    env.update(PATH="%s:%s" % (root / "bin", env["PATH"]), COLUMNS="60", HOME=str(root / "home"), GIT_CONFIG_NOSYSTEM="1")
    (root / "home/.gitconfig").write_text('[url "file://%s/github"]\n\tinsteadOf = %s\n' % (root, tool.CLONE))
    (root / "adapter.c").write_text(ADAPTER)
    for name, text in (("go", GO), ("gc", GC), ("pgrep", '#!/bin/bash\ncat "@ROOT@/other-gc" 2>/dev/null\n')):  # not this machine's gc
        for mark, value in (("@ROOT@", str(root)), ("@PYTHON@", sys.executable), ("@CLONE@", tool.CLONE), ("@REPO@", tool.REPO)):
            text = text.replace(mark, value)
        (root / "bin" / name).write_text(text)
        (root / "bin" / name).chmod(0o755)

    def git(*args):
        return subprocess.run(["git", "-C", str(root / "github"), "-c", "user.name=t", "-c", "user.email=t@example.invalid", *args],
                              check=True, capture_output=True, text=True, env=env).stdout.strip()

    git("init", "-q", "-b", "main")
    git("config", "uploadpack.allowAnySHA1InWant", "true")
    git("config", "uploadpack.allowFilter", "true")
    pack = root / "github" / "slack-full"
    (pack / ".gitignore").write_text("adapter/gc-slack-adapter\nadapter/gc-slack-adapter.build.*\n")
    shas = []
    for text, launcher in zip(("# one\n", "# two\n"), getattr(request, "param", (LOCAL, LOCAL))):
        (pack / "pack.toml").write_text(text + SERVICE)
        (pack / "adapter" / "run.sh").write_text(launcher)
        git("add", "-A")
        git("commit", "-qm", text)
        shas.append(git("rev-parse", "HEAD"))
    city = City(root, env, git, *shas)
    city.checkout(city.old)
    city.go_build(city.old)
    (root / "city/pack.toml").write_text("[imports]\n" + table("slack", city.old))
    (root / "city/packs.lock").write_text(row(city.old))
    (root / "city/city.toml").write_text("[workspace]\n")
    (root / "supervisor.log").write_text("before\n")
    city.gc("service", "restart", "slack")
    yield city
    for pid, cmd in city.processes():
        if cmd.startswith(str(root)):
            os.kill(pid, 9)
    shutil.rmtree(root)


class City:
    def __init__(self, root, env, git, old, new):
        self.root, self.env, self.git, self.old, self.new = root, env, git, old, new

    def folder(self, sha):
        return self.root / "cache/repos" / hashlib.sha256((tool.CLONE + sha).encode()).hexdigest()

    def binary(self, sha):
        return self.folder(sha) / "slack-full/adapter/gc-slack-adapter"

    def checkout(self, sha):
        """What gc's import install puts into the cache: the files of the commit, no program."""
        for args in (["clone", "-q", tool.CLONE, str(self.folder(sha))], ["-C", str(self.folder(sha)), "checkout", "-q", sha]):
            subprocess.run(["git", *args], check=True, env=self.env, capture_output=True)

    def go_build(self, sha, into=None):
        """What the pack's own launcher does when the program is missing. into: the program lands in that commit's folder."""
        subprocess.run([str(self.root / "bin/go"), "build", "-o", str(self.binary(into or sha)), "."], check=True, env=self.env,
                       cwd=self.binary(sha).parent)

    def stamp(self, sha):
        """The commit that the program in sha's folder was built from."""
        said = subprocess.run([str(self.root / "bin/go"), "version", "-m", str(self.binary(sha))], check=True, capture_output=True,
                              text=True, env=self.env).stdout
        return dict(l.split("=") for l in said.split()).get("vcs.revision")

    def gc(self, *args):
        subprocess.run([str(self.root / "bin/gc"), *args], check=True, env=self.env)

    def processes(self):
        out = subprocess.run(["ps", "-axwwo", "pid=,command="], capture_output=True, text=True).stdout.split("\n")
        return [(int(p), c.strip()) for p, c in (l.split(None, 1) for l in out if l.strip())]

    def adapters(self):
        """{pid: commit}"""
        ends = {str(self.binary(s)): s for s in (self.old, self.new)}
        return {p: ends[c] for p, c in self.processes() if c in ends}

    def cmd(self, command, *more):
        return [sys.executable, "-I", str(SCRIPT), "--old", self.old, "--new", self.new, "--city", str(self.root / "city"),
                "--cache", str(self.root / "cache/repos"), "--gc", str(self.root / "bin/gc"), *more, command]

    def tool(self, command, *more, want=0):
        p = subprocess.run(self.cmd(command, *more), capture_output=True, text=True, env=self.env, timeout=120)
        assert p.returncode == want, p.stdout + p.stderr
        return p.stdout

    def text(self, name):
        return (self.root / name).read_text()

    def tell(self, name, text=""):
        """Writes a file that the stand-ins look at."""
        (self.root / name).write_text(text)

    def event(self, age=0):
        """Slack's last event came in age seconds ago. An adapter shows whole seconds, so this waits for the next one.
        The answer is the link that Slack's "Copy link" gives for a line written in that second."""
        time.sleep(1.1)
        at = int(time.time()) - age
        self.tell("last", time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(at)))
        return link(at)


def link(at):
    return "https://made-up.slack.com/archives/C0MADEUP/p%d000100" % at


def test_check_build_move_readback_and_back(city):
    before = city.text("city/pack.toml")
    assert "CHECK IS GOOD" in city.tool("check")
    assert "run build first" in city.tool("move", want=2)
    assert city.text("city/pack.toml") == before and list(city.adapters().values()) == [city.old]
    assert "BUILT in" in city.tool("build")
    assert list(city.adapters().values()) == [city.old]

    out = city.tool("move")
    assert "MOVED: one adapter runs" in out
    assert "exit status 75" in city.text("gc.log")  # gc started the new one beside the old one, and the gate held it
    assert list(city.adapters().values()) == [city.new]
    assert city.text("city/pack.toml") == before.replace(city.old, city.new)
    assert not tool.is_script(city.binary(city.new))
    assert len(list((city.root / "city").glob("*.bak-slack-pin-*"))) == 3
    assert "READ BACK IS GOOD" in city.tool("readback", "--answered", city.event())
    assert "STOP" in city.tool("check", want=2)

    assert "BACK: one adapter runs" in city.tool("back")
    assert list(city.adapters().values()) == [city.old]
    assert city.text("city/pack.toml") == before
    assert "CHECK IS GOOD" in city.tool("check")


def test_an_adapter_outside_the_old_folder_stops_the_check_and_the_move(city):
    city.tool("build")
    for pid in city.adapters():
        os.kill(pid, 15)
    time.sleep(0.3)
    assert "running: none" in city.tool("check", want=2)
    before = city.text("city/pack.toml")
    assert "running: none" in city.tool("move", want=2)
    assert city.text("city/pack.toml") == before


def test_a_failed_install_leaves_the_old_adapter_and_the_same_command_finishes_later(city):
    city.tool("build")
    city.tell("no-install")
    assert "gc import install failed" in city.tool("move", want=2)
    assert list(city.adapters().values()) == [city.old]
    (city.root / "no-install").unlink()
    assert "MOVED" in city.tool("move")
    assert list(city.adapters().values()) == [city.new]


def test_the_way_back_brings_the_old_adapter_up_when_none_runs(city):
    city.tool("build")
    city.tool("move")
    for pid in city.adapters():
        os.kill(pid, 15)
    (city.root / "pid").unlink()
    assert "BACK" in city.tool("back")
    assert list(city.adapters().values()) == [city.old]


def test_nothing_starts_beside_another_reload_of_gc(city):
    city.tool("build")
    city.tell("other-gc", "77 gc reload\n")
    before = city.text("city/pack.toml")
    assert "another reload or import of gc runs: 77 gc reload" in city.tool("move", want=2)
    assert city.text("city/pack.toml") == before


def test_a_pin_in_city_toml_too_is_refused(city):
    (city.root / "city/city.toml").write_text('source = "%s"\n' % tool.source(city.old))
    assert "city.toml pins" in city.tool("check", want=2)


def test_every_call_of_gc_names_the_city(city):
    """Without --city gc may follow the shell's own GC_CITY to another city."""
    city.env["GC_CITY"] = "/another/city"
    city.tool("build")
    city.tool("move")
    assert city.text("calls-without-city").split() == ["service", "restart", "slack"]  # the fixture's own first start


# --- the read back ----------------------------------------------------------------------------------------------------

def test_readback_is_good_only_with_an_event_that_came_in_after_the_adapters_start(city):
    city.event(age=3600)  # the old adapter had one an hour ago, and the new one shows the same time from the disk
    city.tool("build")
    city.tool("move")
    assert "WAIT Slack reaches the adapter" in city.tool("readback", want=3)
    for nothing in ("", "soon"):
        city.tell("last", nothing)
        out = city.tool("readback", "--answered", link(time.time() + 1), want=3)
        assert "WAIT Slack reaches the adapter" in out and "GOOD" not in out
    line = city.event()
    out = city.tool("readback", "--answered", line)
    assert "PASS Slack reaches the adapter" in out and "READ BACK IS GOOD" in out
    time.sleep(1.1)
    city.gc("service", "restart", "slack")  # another start: the time on the disk is again no sign for this process
    assert "WAIT Slack reaches the adapter" in city.tool("readback", "--answered", line, want=3)


def test_a_reaction_alone_does_not_finish_the_line_check(city):
    """A reaction on an older message is an event too, and the adapter's page shows no more than when the last event came in."""
    city.tool("build")
    city.tool("move")
    city.event()
    out = city.tool("readback", want=3)
    assert "GOOD" not in out
    assert "PASS Slack reaches the adapter" in out and "WAIT your test line" in out
    assert "NOT FINISHED. Shown: Slack reaches the adapter. Not shown: that the assistant answered a line of yours" in out
    assert "came in since" in city.tool("readback", "--answered", link(time.time() + 60), want=3)  # a line, and nothing after it
    out = city.tool("readback", "--answered", city.event())
    assert "PASS your test line" in out and "by your word" in out and "READ BACK IS GOOD" in out


def test_a_line_from_before_the_move_that_slack_sends_again_does_not_finish_the_line_check(city):
    before = city.event()
    city.tool("build")
    city.tool("move")
    city.event()  # Slack's retry of that line, after the new adapter's start
    out = city.tool("readback", want=3)
    assert "PASS Slack reaches the adapter" in out and "WAIT your test line" in out
    out = city.tool("readback", "--answered", before, want=3)
    assert "WAIT your test line: the one you name was written at" in out and "GOOD" not in out
    assert "READ BACK IS GOOD" in city.tool("readback", "--answered", city.event())


def test_a_repeated_move_that_keeps_the_process_takes_no_event_from_before_it(city):
    city.tool("build")
    city.tool("move")
    pids = list(city.adapters())
    before = city.event()
    city.tell("keeps-the-process")
    city.tool("move")
    assert list(city.adapters()) == pids
    out = city.tool("readback", want=3)
    assert "WAIT Slack reaches the adapter" in out and "Not shown: that Slack reaches the adapter" in out
    assert "GOOD" not in city.tool("readback", "--answered", before, want=3)
    city.tell("event-meanwhile")  # one that comes in while the move still runs
    city.tool("move")
    assert "WAIT Slack reaches the adapter" in city.tool("readback", want=3)
    since = city.event()
    assert "READ BACK IS GOOD" in city.tool("readback", "--answered", since)
    city.tell("no-install")  # and a repeated move that fails half way is a move too
    city.tool("move", want=2)
    assert list(city.adapters()) == pids
    assert "WAIT Slack reaches the adapter" in city.tool("readback", "--answered", since, want=3)


def test_the_answered_line_is_named_by_its_link_or_its_ts():
    whole = link(1767225600)
    for named in (whole, whole + "?thread_ts=1767220000.000200&cid=C0MADEUP", "1767225600.000100"):
        assert tool.line_time(named) == 1767225600, named
    for other in ("", "yes", "2026-01-01T00:00:00Z", "1767225600", "https://made-up.slack.com/archives/C0MADEUP", whole + " and more"):
        with pytest.raises(tool.Stop):
            tool.line_time(other)


def test_readback_names_a_session_that_was_not_accepted(city):
    city.tool("build")
    city.tell("drift")
    city.tool("move")
    city.event()
    out = city.tool("readback", want=1)
    assert "session one: drain" in out and "NOT GOOD: gc's log since the move" in out


def test_a_reload_that_planned_no_session_is_told_apart_from_one_the_log_does_not_show(city):
    city.tool("build")
    city.tell("no-sessions")
    city.tool("move")
    assert "0 session lines" in city.tool("readback", "--answered", city.event())
    log = city.text("supervisor.log")
    shown = [l for l in log.split("\n") if "Config reloaded" not in l]
    for other in ("before\nanother line\n",  # nothing of the reload
                  "\n".join(shown),  # its plan without the line that says it was applied
                  log.replace("before", "a new log") + "more lines\n" * 100):  # archived and begun again, longer than it was
        city.tell("supervisor.log", other)
        assert "NOT GOOD: gc's log since the move" in city.tool("readback", want=1), other[:80]


def test_readback_wants_the_whole_lock_row_and_the_commit_gc_resolved(city):
    city.tool("build")
    city.tool("move")
    line = city.event()
    city.tell("status-commit", OLD)
    assert "NOT GOOD: gc import status" in city.tool("readback", "--answered", line, want=1)
    (city.root / "status-commit").unlink()
    city.tool("readback", "--answered", line)
    for change in (dict(fetched=None), dict(fetched="yesterday"), dict(fetched="0001-01-01T00:00:00Z"), dict(version="sha:" + OLD),
                   dict(commit=OLD)):
        city.tell("city/packs.lock", row(city.new, **change))
        assert re.search(r"NOT GOOD: .*packs\.lock", city.tool("readback", want=1)), change


# --- the build --------------------------------------------------------------------------------------------------------

def test_a_clean_checkout_without_its_program_is_built_in_place(city):
    city.checkout(city.new)  # another import at the same commit brought it
    assert "run build" in city.tool("check")
    assert "BUILT in" in city.tool("build")
    assert tool.is_script(city.binary(city.new)) and city.binary(city.new).with_name("gc-slack-adapter.build.ready").is_file()
    assert "BUILT already" in city.tool("build")
    assert "MOVED" in city.tool("move")
    assert city.stamp(city.new) == city.new


def test_a_commit_that_is_not_on_githubs_main_is_not_built(city):
    city.git("branch", "side")
    city.git("reset", "-q", "--hard", city.old)
    for bring in (None, city.checkout, city.go_build):  # no folder, no program in it, all there
        if bring:
            bring(city.new)
        assert "is not on GitHub's main" in city.tool("build", want=2), bring


def test_nothing_is_built_where_something_points_already(city):
    for name in ("pack.toml", "packs.lock", "city.toml"):
        path = city.root / "city" / name
        was = path.read_text()
        path.write_text(table("slack", city.new) if name == "city.toml" else was.replace(city.old, city.new))
        assert "%s points at" % name in city.tool("build", want=2)
        path.write_text(was)
    assert not city.folder(city.new).exists()


# --- the way back's program -------------------------------------------------------------------------------------------

def test_the_way_back_brings_the_old_program_back_first(city):
    city.tool("build")
    for fault in ("missing", "of another commit", "missing, and the kept copy is damaged"):
        city.tool("move")
        city.binary(city.old).unlink()
        if fault == "of another commit":
            city.go_build(city.new, into=city.old)
        if "damaged" in fault:
            kept, = (city.root / "city/.gc/slack-pin-move").glob("gc-slack-adapter.*")
            kept.write_bytes(kept.read_bytes()[:-1] + b"?")
        assert "BACK" in city.tool("back"), fault
        assert list(city.adapters().values()) == [city.old] and city.stamp(city.old) == city.old, fault


def test_a_program_of_another_commit_in_the_old_folder_stops_the_check_and_the_move(city):
    city.tool("build")
    city.go_build(city.new, into=city.old)
    before = city.text("city/pack.toml")
    for command in ("check", "move"):
        assert "was built from %s" % city.new[:8] in city.tool(command, want=2)
    assert city.text("city/pack.toml") == before


def test_an_old_program_without_a_stamp_gets_a_stamped_one_for_the_way_back(city):
    subprocess.run(["cc", "-w", "-DSTAMP=\"\"", '-DLAST="%s/last"' % city.root, "-o", str(city.binary(city.old)),
                    str(city.root / "adapter.c")], check=True)
    assert "no stamp of its commit" in city.tool("check")
    city.tool("build")
    assert city.stamp(city.old) is None  # what runs is not touched
    city.tool("move")
    city.tool("back")
    assert city.stamp(city.old) == city.old


# --- the end of a move ------------------------------------------------------------------------------------------------

def test_a_second_move_tells_of_the_adapter_that_runs_after_gcs_last_reload(city):
    city.tool("build")
    city.tool("move")
    first, = city.adapters()
    out = city.tool("move")
    last, = city.adapters()
    assert first != last and "MOVED: one adapter runs, process %d," % last in out


def test_a_reload_that_timed_out_is_asked_for_again(city):
    city.tool("build")
    city.tell("reload-times-out", "1")
    assert "MOVED" in city.tool("move")
    assert city.text("calls").count("reload") == 2
    city.tool("readback", "--answered", city.event())
    city.tell("reload-times-out", "99")
    assert "no finished soft reload" in city.tool("move", "--minutes", "0", want=2)


# --- the launcher -----------------------------------------------------------------------------------------------------

def test_the_launchers_the_tool_knows():
    files = {"pack.toml": SERVICE, "adapter/run.sh": LOCAL}
    assert tool.may_start_an_installed_one(files.get) is False
    assert tool.may_start_an_installed_one(dict(files, **{"adapter/run.sh": INSTALLED_FIRST}).get) is True
    pack = SCRIPT.parents[1] / "slack-full"  # as this commit has it
    assert tool.may_start_an_installed_one(lambda name: (pack / name).read_text()) is True
    for name, text in (("pack.toml", SERVICE.replace("run.sh", "gc-slack-adapter")), ("adapter/run.sh", "exec ./another\n")):
        with pytest.raises(tool.Stop):
            tool.may_start_an_installed_one(dict(files, **{name: text}).get)


@pytest.mark.parametrize("city", [(INSTALLED_FIRST, INSTALLED_FIRST), (INSTALLED_FIRST, LOCAL)], indirect=True)
def test_a_move_from_a_launcher_that_took_the_folders_own_program(city):
    city.tool("check")
    city.tool("build")
    city.tool("move")
    assert list(city.adapters().values()) == [city.new]
    city.tool("back")
    assert list(city.adapters().values()) == [city.old]


@pytest.mark.parametrize("city", [(LOCAL, INSTALLED_FIRST)], indirect=True)
def test_a_launcher_that_may_start_an_installed_adapter_is_refused_before_the_pin_moves(city):
    before = city.text("city/pack.toml")
    assert "installed gc-slack-adapter" in city.tool("check", want=2)
    city.tool("build")
    assert "installed gc-slack-adapter" in city.tool("move", want=2)
    assert city.text("city/pack.toml") == before


@pytest.mark.parametrize("city", [(INSTALLED_FIRST, INSTALLED_FIRST)], indirect=True)
def test_an_installed_adapter_on_the_machine_is_refused_before_the_pin_moves(city):
    city.tool("build")
    shutil.copy(city.binary(city.old), city.root / "bin/gc-slack-adapter")
    before = city.text("city/pack.toml")
    for command in ("check", "move"):
        assert "installed gc-slack-adapter" in city.tool(command, want=2)
    assert city.text("city/pack.toml") == before


@pytest.mark.parametrize("name", ["gc-slack-adapter", "another-name"])
@pytest.mark.parametrize("city", [(INSTALLED_FIRST, INSTALLED_FIRST)], indirect=True)
def test_an_installed_adapter_that_gc_starts_all_the_same_ends_the_move_after_one_start_at_most(city, name):
    """The settings changed after the old adapter's start; the tool cannot read them."""
    city.tool("build")
    (city.root / "installed").mkdir()
    shutil.copy(city.binary(city.old), city.root / "installed" / name)
    city.tell("service-env", json.dumps({"GC_SLACK_ADAPTER_BIN": str(city.root / "installed" / name)}))
    (city.root / "calls").unlink()
    assert "another program" in city.tool("move", want=2)
    calls = [c for c in city.text("calls").split("\n") if c.startswith("service")]
    if name == "gc-slack-adapter":  # ps shows it
        assert "service restart slack" not in calls
    else:  # gc says it, and is asked only after one start: Slack is deaf until then
        assert calls[0] == "service restart slack" and calls.count("service restart slack") == 1
    city.tell("service-env", "{}")
    assert "BACK" in city.tool("back")
    assert list(city.adapters().values()) == [city.old]


# --- what the children get, and the copies ----------------------------------------------------------------------------

def test_no_child_gets_a_variable_that_is_not_on_the_list(city):
    city.env.update(MADE_UP_TOKEN="x", GC_CITY="/another/city")
    (city.root / "names").unlink()
    city.tool("check")
    city.tool("build")
    city.tool("move")
    names = set(city.text("names").split())
    assert {"PATH", "HOME"} <= names and not {"MADE_UP_TOKEN", "GC_CITY"} & names


def test_the_three_files_lie_beside_themselves_with_their_modes_and_the_way_back_names_them(city):
    files = {city.root / "city" / name: mode for name, mode in (("pack.toml", 0o644), ("packs.lock", 0o600), ("city.toml", 0o640))}
    for path, mode in files.items():
        path.chmod(mode)
    were = {path: path.read_bytes() for path in files}
    city.tool("build")
    city.tell("reload-times-out", "99")
    failed = city.tool("move", "--minutes", "0", want=2)
    for path, mode in files.items():
        kept, = path.parent.glob(path.name + ".bak-slack-pin-*")
        assert kept.read_bytes() == were[path] and kept.stat().st_mode & 0o777 == mode
        assert str(kept) in failed
    city.tell("reload-times-out", "0")
    assert str(kept) in city.tool("back")
