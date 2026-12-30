"""scripts/slack_pin_move.py: its text steps, and a whole move and way back with stand-ins for gc, Go, GitHub and the adapter.

The stand-in gc does what gc's reload does to a service: it starts the new process first and ends the old one after it.
"""
import hashlib
import importlib.util
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import time

import pytest

SCRIPT = Path(__file__).resolve().parents[1] / "slack_pin_move.py"
SPEC = importlib.util.spec_from_file_location("slack_pin_move", SCRIPT)
tool = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(tool)

OLD, NEW = "a" * 40, "b" * 40


def table(name, sha, pack="slack-full"):
    return '  [imports.%s]\n    source = "%s/tree/%s/%s"\n    version = "sha:%s"\n' % (name, tool.REPO, sha, pack, sha)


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
int main(void) {
  const char *path = getenv("GC_SERVICE_SOCKET");
  if (!path) { fprintf(stderr, "config: missing required env vars\n"); return 1; }
  struct sockaddr_un a; memset(&a, 0, sizeof a); a.sun_family = AF_UNIX; strncpy(a.sun_path, path, sizeof a.sun_path - 1);
  int s = socket(AF_UNIX, SOCK_STREAM, 0);
  if (bind(s, (struct sockaddr *)&a, sizeof a) || listen(s, 8)) return 2;
  const char *body = "ok\ncompany_barrier_ready=true\nsocket_mode=connected socket_connections=1\n"
                     "inbound_liveness=ok last_inbound=2026-01-01T00:00:00Z\n";
  for (;;) {
    char in[4096]; int c = accept(s, 0, 0);
    if (c < 0) continue;
    if (read(c, in, sizeof in) > 0) dprintf(c, "HTTP/1.1 200 OK\r\nContent-Length: %zu\r\nConnection: close\r\n\r\n%s", strlen(body), body);
    close(c);
  }
}
"""

GO = """#!/bin/bash
# go version | go version -m FILE | go build ... -o FILE .
if [ "$1" = build ]; then
  while [ "$1" != -o ]; do shift; done
  cc -w -o "$2" "%s" && printf 'vcs.revision=%%s\\nvcs.modified=false\\n' "$(git rev-parse HEAD)" > "${2%%.build.ready}.build.meta"
elif [ "$2" = -m ]; then cat "${3%%.build.ready}.build.meta"
else echo go version stand-in; fi
"""

GC = '''#!%(python)s
import hashlib, json, os, re, signal, subprocess, sys, time
ROOT = %(root)r
args = sys.argv[1:]
if args[:1] == ["--city"]:
    assert args[1] == ROOT + "/city"
    args = args[2:]
else:
    print(" ".join(args), file=open(ROOT + "/calls-without-city", "a"))
toml, lock = open(ROOT + "/city/pack.toml").read(), open(ROOT + "/city/packs.lock").read()
sha = re.search("/tree/([0-9a-f]{40})/slack-full", toml)[1]
pidfile = ROOT + "/pid"

def adapter(sha):
    return "%%s/cache/repos/%%s/slack-full/adapter" %% (ROOT, hashlib.sha256((%(clone)r + sha).encode()).hexdigest())

def start(sha):
    """as gc: the new process gets a socket of its own; it counts as up when it listens"""
    sock = "%%s/s/%%d.sock" %% (ROOT, time.time_ns() %% 10**12)
    p = subprocess.Popen(["bash", "./run.sh"], cwd=adapter(sha), env=dict(os.environ, GC_SERVICE_SOCKET=sock), start_new_session=True,
                         stdin=subprocess.DEVNULL, stdout=open(ROOT + "/service.log", "a"), stderr=subprocess.STDOUT)
    for _ in range(100):
        if p.poll() is not None:
            print("service slack: exit status %%d" %% p.returncode, file=open(ROOT + "/gc.log", "a"))
            return False
        if os.path.exists(sock):
            open(pidfile, "w").write(str(p.pid))
            return True
        time.sleep(0.05)

def stop():
    if os.path.exists(pidfile):
        try:
            os.kill(int(open(pidfile).read()), signal.SIGTERM)
        except ProcessLookupError:
            pass

what = " ".join(a for a in args if not a.startswith("--"))
if what == "version":
    print("dev")
elif what == "service list":
    print(json.dumps({"live": True, "services": [{"service_name": "slack", "state": "ready"}]}))
elif what == "service restart slack":
    stop()
    sys.exit(0 if start(sha) else 1)
elif what == "import install":
    if os.path.exists(ROOT + "/no-install"):
        sys.exit("gc import install: no network")
    open(ROOT + "/city/packs.lock", "w").write(re.sub("[0-9a-f]{40}", sha, lock))
elif what.startswith("reload"):
    old = open(pidfile).read() if os.path.exists(pidfile) else ""
    came = start(sha)  # the new one first, then the old one's end, as gc's reload does
    if old:
        try:
            os.kill(int(old), signal.SIGTERM)
        except ProcessLookupError:
            pass
    drift = "drain (template hash changed)" if os.path.exists(ROOT + "/drift") else "accept (config drift)"
    print("  session one: %%s\\nConfig reloaded: 1 agents (rev 1)\\nsoft reload: accepted config drift on 1 session(s)" %% drift,
          file=open(ROOT + "/supervisor.log", "a"))
elif what == "import check":
    print("Import state OK: 1 remote import(s) checked")
elif what == "import status":
    print("pack:slack\\t%%s/tree/%%s/slack-full\\tsha:%%s" %% (%(repo)r, sha, sha))
else:
    sys.exit("stand-in gc: " + what)
'''


@pytest.fixture
def city():
    """A city whose adapter runs from the old commit's folder, as gc left it."""
    for need in ("cc", "lsof", "git"):
        if not shutil.which(need):
            pytest.skip("needs " + need)
    root = Path(tempfile.mkdtemp(prefix="spm-", dir=os.path.realpath("/tmp")))  # short: a socket's path has about 100 letters
    for d in ("city/.gc", "cache/repos", "bin", "s", "github/slack-full/adapter"):
        (root / d).mkdir(parents=True)
    env = {k: v for k, v in os.environ.items() if not k.startswith(("GIT_", "GC_"))}
    env.update(PATH="%s:%s" % (root / "bin", env["PATH"]), COLUMNS="60", GIT_CONFIG_COUNT="1", GIT_CONFIG_VALUE_0=tool.CLONE,
               GIT_CONFIG_KEY_0="url.file://%s/github.insteadOf" % root)
    (root / "adapter.c").write_text(ADAPTER)
    for name, text in (("go", GO % (root / "adapter.c")),
                       ("pgrep", '#!/bin/bash\ncat "%s/other-gc" 2>/dev/null\n' % root),  # not the gc of this machine
                       ("gc", GC % dict(python=sys.executable, root=str(root), clone=tool.CLONE, repo=tool.REPO))):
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
    (pack / "adapter" / "run.sh").write_text('exec "$PWD/gc-slack-adapter"\n')
    (pack / "pack.toml").write_text("# one\n")
    shas = []
    for text in ("# one\n", "# two\n"):
        (pack / "pack.toml").write_text(text)
        git("add", "-A")
        git("commit", "-qm", text)
        shas.append(git("rev-parse", "HEAD"))
    city = City(root, env, *shas)
    folder = city.folder(city.old)
    subprocess.run(["git", "clone", "-q", tool.CLONE, str(folder)], check=True, env=env)
    subprocess.run(["git", "-C", str(folder), "checkout", "-q", city.old], check=True, env=env, capture_output=True)
    subprocess.run(["cc", "-w", "-o", "gc-slack-adapter", str(root / "adapter.c")], check=True, cwd=folder / "slack-full/adapter")
    (root / "city/pack.toml").write_text("[imports]\n" + table("slack", city.old))
    (root / "city/packs.lock").write_text('[packs."%s/tree/%s/slack-full"]\ncommit = "%s"\n' % (tool.REPO, city.old, city.old))
    (root / "city/city.toml").write_text("[workspace]\n")
    (root / "supervisor.log").write_text("before\n")
    city.gc("service", "restart", "slack")
    yield city
    for pid in city.adapters():
        os.kill(pid, 9)
    shutil.rmtree(root)


class City:
    def __init__(self, root, env, old, new):
        self.root, self.env, self.old, self.new = root, env, old, new

    def folder(self, sha):
        return self.root / "cache/repos" / hashlib.sha256((tool.CLONE + sha).encode()).hexdigest()

    def gc(self, *args):
        subprocess.run([str(self.root / "bin/gc"), *args], check=True, env=self.env)

    def adapters(self):
        """{pid: commit}"""
        out = subprocess.run(["ps", "-axwwo", "pid=,command="], capture_output=True, text=True).stdout.split("\n")
        ends = {str(self.folder(s) / "slack-full/adapter/gc-slack-adapter"): s for s in (self.old, self.new)}
        return {int(p): ends[c] for p, c in (l.split(None, 1) for l in out if l.strip()) if c.strip() in ends}

    def cmd(self, command):
        return [sys.executable, "-I", str(SCRIPT), "--old", self.old, "--new", self.new, "--city", str(self.root / "city"),
                "--cache", str(self.root / "cache/repos"), "--gc", str(self.root / "bin/gc"), command]

    def tool(self, command, want=0):
        p = subprocess.run(self.cmd(command), capture_output=True, text=True, env=self.env, timeout=120)
        assert p.returncode == want, p.stdout + p.stderr
        return p.stdout

    def text(self, name):
        return (self.root / name).read_text()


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
    assert not tool.is_script(city.folder(city.new) / "slack-full/adapter/gc-slack-adapter")
    assert len(list((city.root / "city").glob("*.bak-slack-pin-*"))) == 3
    assert "READ BACK IS GOOD" in city.tool("readback")
    assert "STOP" in city.tool("check", want=2)
    city.tool("move")  # a second time there is nothing left to do
    assert list(city.adapters().values()) == [city.new]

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
    (city.root / "no-install").write_text("")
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


def test_readback_names_a_session_that_was_not_accepted(city):
    city.tool("build")
    (city.root / "drift").write_text("")
    city.tool("move")
    out = city.tool("readback", want=1)
    assert "session one: drain" in out and "NOT GOOD: gc's log since the move" in out


def test_nothing_starts_beside_another_reload_of_gc(city):
    city.tool("build")
    (city.root / "other-gc").write_text("77 gc reload\n")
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
