#!/usr/bin/env python3
"""Moves one city's slack-full pin from one commit of this repository to another, and back.

  slack_pin_move.py --old SHA --new SHA --city DIR --cache DIR --gc FILE COMMAND

  check      changes nothing: the pin, the lock, the running adapter and its health, GitHub, Go
  build      clones and builds the new commit in gc's cache; nothing points at it yet
  move       moves the pin, lets gc install and reload, starts the new adapter when the old one has ended
  readback   changes nothing: files, gc's own checks, the adapter, Slack's first event, gc's log since the move
  back       the way back to the old commit, also after a move that failed or was cut off

One file, standard library only (Python 3.9 and later), macOS and Linux. It needs git, Go, ps and lsof on the machine, and
no key or right: it reads no settings file of the adapter and prints no message text. The city's gc must be running.

WHY NOT BY AN EDIT OF THE PIN. The Slack adapter runs out of the cache folder of its pin. A new pin is a new folder without
the built program: gc gives a start five seconds, and those go into a build while Slack is deaf. And gc's reload starts the new
adapter BEFORE it ends the old one. The second one ends by itself only where both want the same public port, and not before
it has dialled Slack and opened the first one's state files.
THE GATE. In the folder that is to come up, the file gc starts is a small script. While an adapter of the other folder runs
it ends with 75; else it becomes the real adapter, which lies beside it as gc-slack-adapter.build.ready (a name the pack's
.gitignore covers). `move` puts the real adapter in the script's place once it is up.

`move` and `back` may be run again: a second run goes on where the first one was cut off. Give each ten minutes.
Every refusal starts with STOP. Exit 0 = good, 1 = a check failed, 2 = STOP.
"""
import argparse
import fcntl
import hashlib
import http.client
import json
import os
import re
import shlex
import shutil
import socket
import subprocess
import sys
import tempfile
import threading
import time

REPO = "https://github.com/aphexcx/gascity-packs"
CLONE = REPO + ".git"  # gc's folder name is made from this and the commit
PACK, SERVICE, EXE = "slack-full", "slack", "gc-slack-adapter"
READY = ".build.ready"
GO_PLACES = ("/opt/homebrew/bin/go", "/usr/local/go/bin/go", "/usr/local/bin/go", "/usr/bin/go")
FLAGS = ("company_barrier_ready", "company_store_ready", "company_directory_loaded", "company_bindings_loaded",
         "company_dm_bindings_loaded")
GATE = """#!/bin/bash
# slack_pin_move.py: the adapter of this folder starts only when none of the folder below runs.
other=%s
all=$(/bin/ps -axwwo command=) && [ -n "$all" ] || { echo "slack_pin_move gate: held, ps gave nothing" >&2; exit 75; }
printf '%%s\\n' "$all" | grep -xF -- "$other" >/dev/null
case $? in
  1) ;;
  *) echo "slack_pin_move gate: held, the other adapter still runs" >&2; exit 75 ;;
esac
exec -a "$0" "$0%s" "$@"
"""


class Stop(Exception):
    pass


def say(text):
    print("%s %s" % (time.strftime("%H:%M:%SZ", time.gmtime()), text), flush=True)


def run(cmd, timeout=600, **kw):
    p = subprocess.run(cmd, capture_output=True, text=True, timeout=timeout, **kw)
    if p.returncode != 0:
        raise Stop("%s ended %d: %s" % (" ".join(cmd[:6]), p.returncode, (p.stdout + p.stderr).strip()[-600:]))
    return p.stdout.strip()


def git(folder, *args, **kw):
    return run(["git", "--no-optional-locks", "-C", folder] + list(args), **kw)


def read(path):
    with open(path, encoding="utf-8", newline="") as f:
        return f.read()


def is_script(path):
    with open(path, "rb") as f:
        return f.read(2) == b"#!"


def write_new(path, text, mode):
    """Create path with text; an existing file is an error."""
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, mode)
    with os.fdopen(fd, "w", encoding="utf-8", newline="") as f:
        f.write(text)
        f.flush()
        os.fsync(f.fileno())
    os.chmod(path, mode)


def replace(path, text, mode=None):
    tmp = "%s.slack-pin-move-%d" % (path, os.getpid())
    write_new(tmp, text, os.stat(path).st_mode & 0o777 if mode is None else mode)
    os.replace(tmp, path)


def source(sha):
    return "%s/tree/%s/%s" % (REPO, sha, PACK)


def pin_table(text, shas):
    """(start, end, sha) of the one import table of pack.toml whose source is slack-full at one of shas."""
    heads = [m.start() for m in re.finditer(r"(?m)^[ \t]*\[", text)] + [len(text)]
    found = []
    for a, b in zip(heads, heads[1:]):
        table = text[a:b]
        if re.match(r"[ \t]*\[imports\.", table):
            found += [(a, b, s) for s in shas if re.search(r'(?m)^[ \t]*source[ \t]*=[ \t]*"%s"' % re.escape(source(s)), table)]
    if len(found) != 1:
        raise Stop("pack.toml holds %d [imports...] tables of %s at %s, not one" % (
            len(found), PACK, " or ".join(s[:8] for s in shas)))
    a, b, sha = found[0]
    if text[a:b].count(sha) != 2 or not re.search(r'(?m)^[ \t]*version[ \t]*=[ \t]*"sha:%s"' % sha, text[a:b]):
        raise Stop("the %s import of pack.toml does not name %s once as source and once as version" % (PACK, sha[:8]))
    return a, b, sha


def moved(text, old, new):
    """pack.toml with this one pin at new; any other import at the same commit stays."""
    a, b, _ = pin_table(text, [old])
    return text[:a] + text[a:b].replace(old, new) + text[b:]


def lock_rows(text):
    """[(commit, the row's text)] of slack-full in packs.lock."""
    parts = re.split(r"(?m)^(?=\[)", text)
    rows = [p for p in parts if re.match(r'\[packs\."%s/tree/[^"/]+/%s"\]' % (re.escape(REPO), PACK), p)]
    return [((re.search(r'(?m)^commit = "([0-9a-f]{40})"', p) or [None, "none"])[1], p.strip()) for p in rows]


def health_faults(now, before):
    """What is worse than it should be; before is the old adapter's page at the start of the move, or None."""
    bad = []
    if now["first"] != "ok":
        bad.append("its health page does not begin with ok")
    if now["degraded"] and not (before or {}).get("degraded"):
        bad.append("it calls itself degraded: %s" % now["degraded"])
    if now["mode"] in ("connecting", "disconnected") or before and before["mode"] == "connected" != now["mode"]:
        bad.append("socket_mode is %s" % now["mode"])
    bad += ["%s is %s" % (k, now[k]) for k in FLAGS if before and before[k] == "true" != now[k]]
    return bad


class SocketHTTP(http.client.HTTPConnection):
    def __init__(self, path):
        super().__init__("localhost", timeout=10)
        self.path = path

    def connect(self):
        self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.sock.settimeout(self.timeout)
        self.sock.connect(self.path)


class PinMove:
    def __init__(self, a):
        self.a, self.old, self.new = a, a.old, a.new
        self.toml, self.lock = os.path.join(a.city, "pack.toml"), os.path.join(a.city, "packs.lock")
        self.home = os.path.join(a.city, ".gc", "slack-pin-move")
        self.quit, self.reloaded = threading.Event(), threading.Event()

    # --- where things are ------------------------------------------------------------------------------------------
    def folder(self, sha):
        return os.path.join(self.a.cache, hashlib.sha256((CLONE + sha).encode()).hexdigest())

    def binary(self, sha):
        return os.path.join(self.folder(sha), PACK, "adapter", EXE)

    def other(self, sha):
        return self.old if sha == self.new else self.new

    def gc(self, *args, **kw):
        """gc's end code and what it said. --city always: without it gc may follow the shell's own GC_CITY."""
        p = subprocess.run([self.a.gc, "--city", self.a.city] + list(args), capture_output=True, text=True, cwd=self.a.city,
                           timeout=kw.get("timeout", 900))
        return p.returncode, (p.stdout + p.stderr).strip()

    def go(self):
        found = self.a.go or shutil.which("go") or next((g for g in GO_PLACES if os.access(g, os.X_OK)), None)
        if not found:
            raise Stop("no Go found; name it with --go")
        return os.path.abspath(found)

    def adapters(self):
        """{pid: (start, folder's binary)} of every running slack-full adapter out of this cache. Without ww ps cuts a line
        at the width of the terminal, and the adapter would not be seen."""
        out, tail = {}, "/%s/adapter/%s" % (PACK, EXE)
        for line in run(["ps", "-axwwo", "pid=,lstart=,command="], env=dict(os.environ, LC_ALL="C")).split("\n"):
            m = re.match(r"\s*(\d+)\s+(\S+ +\S+ +\d+ +[\d:]+ +\d+)\s+(/.*\S)\s*$", line)
            if m and m[3].endswith(tail) and m[3].startswith(self.a.cache + "/"):
                out[int(m[1])] = (m[2], m[3])
        return out

    def of(self, sha):
        return [pid for pid, (_, cmd) in self.adapters().items() if cmd == self.binary(sha)]

    def health(self, pid):
        """The adapter's own health page, over the socket gc gave to exactly this process."""
        lsof = shutil.which("lsof") or "/usr/sbin/lsof"
        out = subprocess.run([lsof, "-a", "-U", "-p", str(pid), "-Fn"], capture_output=True, text=True, timeout=60).stdout
        paths = sorted({l[1:].split(" ")[0] for l in out.split("\n") if l.startswith("n/") and ".sock" in l})
        if not paths:
            raise Stop("process %d has no socket open yet" % pid)
        c = SocketHTTP(paths[0])
        try:
            c.request("GET", "/healthz")
            r = c.getresponse()
            body, degraded = r.read().decode("utf-8", "replace"), r.getheader("X-GC-Health", "")
            reason = r.getheader("X-GC-Health-Reason", "") or degraded
        finally:
            c.close()
        got = dict(re.findall(r"(?m)(?:^|\s)([a-z_]+)=(\S*)", body))
        page = {k: got.get(k, "none") for k in FLAGS}
        page.update(first=body.split("\n", 1)[0].strip(), degraded=reason if degraded else "",
                    mode=got.get("socket_mode", "none"), last=got.get("last_inbound", ""))
        return page

    # --- the folder ------------------------------------------------------------------------------------------------
    def gate_text(self, sha):
        return GATE % (shlex.quote(self.binary(self.other(sha))), READY)

    def gate(self, sha):
        """Put the gate into sha's folder; the real adapter stays beside it."""
        b = self.binary(sha)
        if is_script(b):
            return
        for leftover in (b + READY, b + ".build.gate"):
            if os.path.exists(leftover):
                os.unlink(leftover)
        os.link(b, b + READY)
        write_new(b + ".build.gate", self.gate_text(sha), 0o755)
        os.replace(b + ".build.gate", b)

    def ungate(self, sha):
        b = self.binary(sha)
        if is_script(b):
            if os.path.exists(b + ".build.swap"):
                os.unlink(b + ".build.swap")
            os.link(b + READY, b + ".build.swap")
            os.replace(b + ".build.swap", b)

    def checked(self, folder, sha):
        """What stands in folder, or Stop. gc refuses a folder at another commit or with an unknown file in it."""
        if not os.path.isdir(os.path.join(folder, ".git")):
            raise Stop("no checkout of %s at %s%s" % (sha[:8], folder, "; run build first" if sha == self.new else ""))
        if git(folder, "rev-parse", "HEAD") != sha:
            raise Stop("%s is not at %s" % (folder, sha[:8]))
        if git(folder, "status", "--porcelain"):
            raise Stop("%s is not clean" % folder)
        b = os.path.join(folder, PACK, "adapter", EXE)
        if not (os.path.isfile(b) and os.access(b, os.X_OK)):
            raise Stop("no built adapter at %s" % b)
        real, said = b, ""
        if is_script(b):
            if read(b) != self.gate_text(sha):
                raise Stop("the script at %s is not this tool's gate for these two commits" % b)
            real, said = b + READY, ", behind the gate"
        if sha == self.new:
            info = run([self.go(), "version", "-m", real])
            if "vcs.revision=" + sha not in info or "vcs.modified=false" not in info:
                raise Stop("the adapter at %s is not stamped as built from %s, unchanged" % (real, sha[:8]))
        return "clean checkout of %s, adapter of %d bytes%s" % (sha[:8], os.path.getsize(real), said)

    # --- check -----------------------------------------------------------------------------------------------------
    def one_healthy(self, sha):
        got = self.adapters()
        if [cmd for _, cmd in got.values()] != [self.binary(sha)]:
            raise Stop("wanted one adapter, from %s; running: %s" % (
                self.binary(sha), "; ".join("%d %s" % (p, c) for p, (_, c) in got.items()) or "none"))
        pid = list(got)[0]
        page = self.health(pid)
        bad = health_faults(page, None)
        if bad:
            raise Stop("the running adapter, process %d, is not healthy: %s" % (pid, "; ".join(bad)))
        return pid, got[pid][0], page

    def gc_is_free(self):
        p = subprocess.run(["pgrep", "-fl", r"^([^ ]*/)?gc .*(reload|import (install|add|remove|upgrade))"],
                           capture_output=True, text=True, timeout=60)
        if p.stdout.strip():
            raise Stop("another reload or import of gc runs: %s" % p.stdout.strip()[:300])

    def files_at(self):
        """(the pin's commit, the lock's commits)"""
        return pin_table(read(self.toml), [self.old, self.new])[2], [c for c, _ in lock_rows(read(self.lock))]

    def check(self):
        pin, lock = self.files_at()
        if pin != self.old or lock != [self.old]:
            raise Stop("the pin is at %s and packs.lock at %s, not both at %s" % (
                pin[:8], ", ".join(c[:8] for c in lock) or "nothing", self.old[:8]))
        text = read(self.toml)
        print("PASS the pin: pack.toml lines %s and one row of packs.lock are at %s" % (" and ".join(
            str(n) for n, (x, y) in enumerate(zip(text.split("\n"), moved(text, self.old, self.new).split("\n")), 1)
            if x != y), self.old[:8]))
        if "%s/%s" % (self.old, PACK) in read(os.path.join(self.a.city, "city.toml")):
            raise Stop("city.toml pins %s at %s too; this tool moves the pin of pack.toml alone" % (PACK, self.old[:8]))
        print("PASS the old folder: %s, %s" % (self.folder(self.old), self.checked(self.folder(self.old), self.old)))
        pid, start, page = self.one_healthy(self.old)
        print("PASS the adapter: process %d since %s, from the old folder, alone; ok, socket_mode=%s" % (pid, start, page["mode"]))
        self.gc_is_free()
        rc, said = self.gc("service", "list", "--json", timeout=120)
        row = [l for l in said.split("\n") if l.startswith("{")]
        got = json.loads(row[-1]) if rc == 0 and row else {}
        state = [s.get("state") for s in got.get("services", []) if s.get("service_name") == SERVICE]
        if not got.get("live") or state != ["ready"]:
            raise Stop("gc's running controller does not call the service %s ready: %s" % (SERVICE, state or said[-300:]))
        print("PASS gc: %s answers, version %s; service %s is ready" % (
            self.a.gc, self.gc("version", timeout=60)[1].split("\n")[0], SERVICE))
        if not os.path.isfile(self.a.log):
            raise Stop("no log of gc's supervisor at %s; name it with --log" % self.a.log)
        with tempfile.TemporaryDirectory() as tmp:  # the commit alone, without its files
            run(["git", "init", "--quiet", "--bare", tmp])
            git(tmp, "fetch", "--quiet", "--depth", "1", "--filter=blob:none", CLONE, self.new, timeout=300)
            tree = git(tmp, "rev-parse", "%s:%s" % (self.new, PACK))
        print("PASS GitHub shows %s; its %s is %s the old one's" % (
            self.new[:8], PACK, "the same as" if tree == git(self.folder(self.old), "rev-parse", "HEAD:" + PACK) else "not byte for byte"))
        print("PASS Go: %s" % run([self.go(), "version"]))
        built = os.path.isdir(self.folder(self.new))
        print("%s the new folder: %s" % ("PASS" if built else "NEXT", self.folder(self.new) + (
            ", " + self.checked(self.folder(self.new), self.new) if built else " is not there yet: run build")))
        return "CHECK IS GOOD: nothing was changed"

    # --- build -----------------------------------------------------------------------------------------------------
    def build(self):
        final = self.folder(self.new)
        if not os.path.isdir(self.folder(self.old)):
            raise Stop("gc's folder of the old commit is not at %s: another cache, or another gc" % self.folder(self.old))
        if os.path.exists(final):
            return "BUILT already: %s, %s" % (final, self.checked(final, self.new))
        for name in os.listdir(self.a.cache):
            if name.startswith(".slack-pin-move-"):
                say("left over from a build that was cut off, may be deleted: %s" % os.path.join(self.a.cache, name))
        go, tmp, t = self.go(), os.path.join(self.a.cache, ".slack-pin-move-%d" % os.getpid()), time.time()
        say("clone %s" % CLONE)
        run(["git", "clone", "--quiet", CLONE, tmp], 1800)
        git(tmp, "checkout", "--quiet", self.new)
        if subprocess.run(["git", "-C", tmp, "merge-base", "--is-ancestor", self.new, "origin/main"]).returncode != 0:
            raise Stop("%s is not on GitHub's main (left at %s)" % (self.new[:8], tmp))
        say("build, %.0f s after the start" % (time.time() - t))
        b = os.path.join(tmp, PACK, "adapter", EXE)
        env = {k: v for k, v in os.environ.items() if k != "GOFLAGS"}
        run([go, "build", "-buildvcs=true", "-o", b + READY, "."], 1800, cwd=os.path.dirname(b), env=env)
        # Its first start is slow on a Mac, and gc gives a start five seconds. Without settings it ends at once, by itself.
        p = subprocess.run([b + READY], capture_output=True, text=True, timeout=120, cwd=tmp, env={"PATH": "/usr/bin:/bin"})
        if p.returncode <= 0:
            raise Stop("the new adapter, started without settings, ended %d: %s" % (p.returncode, p.stderr.strip()[-300:]))
        write_new(b, self.gate_text(self.new), 0o755)
        said = self.checked(tmp, self.new)
        os.rename(tmp, final)
        return "BUILT in %.0f s: %s, %s; nothing points at it yet" % (time.time() - t, final, said)

    # --- move and back ---------------------------------------------------------------------------------------------
    def follow(self, to):
        """Waits for the other adapter's end, starts this one, waits until it is healthy, takes the gate out."""
        frm, begin = self.other(to), time.time()
        seen, gone, asked, last = bool(self.of(frm)), None, 0, 0.0
        while True:
            if self.quit.is_set():
                return
            f, t = self.of(frm), self.of(to)
            if f and t:
                raise Stop("TWO ADAPTERS: %s from %s beside %s from %s" % (t, to[:8], f, frm[:8]))
            if t:
                break
            if f:
                if gone:  # it was started again: the pin has not reached gc yet
                    say("the old one runs again, process %s; waiting on" % f[0])
                seen, gone, asked = True, None, 0
                if time.time() - begin > self.a.minutes * 60:
                    raise Stop("the adapter from %s still runs after %d minutes" % (frm[:8], self.a.minutes))
            elif seen or self.reloaded.is_set():
                if not gone:
                    gone = time.time()
                    say("no adapter from %s runs any more" % frm[:8])
                if time.time() - gone > 180:
                    raise Stop("no adapter from %s came up in three minutes" % to[:8])
                if asked < 6 and time.time() - last > 3:
                    asked += 1
                    rc, said = self.gc("service", "restart", SERVICE, timeout=120)
                    last = time.time()
                    say("gc service restart %s ended %d: %s" % (SERVICE, rc, said[-200:]))
            time.sleep(0.25)
        gone, before = gone or time.time(), self.record().get("health")
        say("process %d from %s is up" % (t[0], to[:8]))
        while True:
            try:
                bad = health_faults(self.health(t[0]), before)
            except (Stop, OSError, http.client.HTTPException) as e:
                bad = [str(e)]
            if not bad:
                break
            if self.of(to) != t:
                t = self.of(to) or t
            if time.time() - gone > 300:
                raise Stop("not healthy five minutes after the other one's end: %s" % "; ".join(bad))
            time.sleep(0.5)
        say("healthy, and connected as before; the gap was at most %.0f s" % (time.time() - gone))
        if len(self.adapters()) != 1:
            raise Stop("not one adapter: %s" % self.adapters())
        self.ungate(to)
        self.done = "one adapter runs, process %d, from %s" % (self.of(to)[0], to[:8])

    def record(self):
        path = os.path.join(self.home, "record.json")
        got = json.loads(read(path)) if os.path.exists(path) else {}
        return got if (got.get("old"), got.get("new")) == (self.old, self.new) else {}

    def write_pin(self, to):
        text = read(self.toml)
        new = moved(text, self.other(to), to)
        end = ".bak-slack-pin-%s" % time.strftime("%Y%m%dT%H%M%SZ", time.gmtime())
        for f in (self.toml, self.lock, os.path.join(self.a.city, "city.toml")):
            write_new(f + end, read(f), os.stat(f).st_mode & 0o777)
        if read(self.toml) != text:
            raise Stop("pack.toml changed while the backup was made: nothing moved; look first")
        replace(self.toml, new)
        for n, (x, y) in enumerate(zip(text.split("\n"), new.split("\n")), 1):
            if x != y:
                print("pack.toml:%d\n  - %s\n  + %s" % (n, x.strip(), y.strip()), flush=True)
        say("the pin is at %s; pack.toml, packs.lock and city.toml are kept as *%s" % (to[:8], end))

    def reload(self):
        """gc reload --soft, asked again while gc is busy: its own round would take the pin without the soft flag."""
        for n in range(1, 61):
            rc, said = self.gc("reload", "--soft", "--timeout", "10m")
            say("gc reload --soft, try %d, ended %d:\n%s" % (n, rc, said[-1500:]))
            if rc == 0 or "did not finish before timeout" in said:
                return
            time.sleep(3)
        raise Stop("gc took no soft reload in 60 tries")

    def shift(self, to):
        os.makedirs(self.home, exist_ok=True)
        with open(os.path.join(self.home, "lock"), "w") as guard:
            try:
                fcntl.flock(guard, fcntl.LOCK_EX | fcntl.LOCK_NB)
            except OSError:
                raise Stop("this tool already moves the pin in another process")
            return self.shift_alone(to)

    def shift_alone(self, to):
        self.gc_is_free()
        pin, lock = self.files_at()
        if to == self.new and pin == self.old:  # a first move, not the rest of one that was cut off
            if lock != [self.old]:
                raise Stop("packs.lock is at %s, not at %s" % (", ".join(c[:8] for c in lock) or "nothing", self.old[:8]))
            self.checked(self.folder(self.new), self.new)
            page = self.one_healthy(self.old)[2]
            replace_or_new(os.path.join(self.home, "record.json"), json.dumps({
                "old": self.old, "new": self.new, "health": page, "log": os.path.getsize(self.a.log)}))
        else:
            say("the pin stands at %s, packs.lock at %s, running: %s" % (pin[:8], ", ".join(c[:8] for c in lock) or "nothing", (
                "; ".join("%d from %s" % (p, c.split("/")[-4][:8]) for p, (_, c) in self.adapters().items()) or "none")))
        say(self.checked(self.folder(to), to))
        if not self.of(to):
            self.gate(to)
        self.done, trouble = None, []

        def follower():
            try:
                self.follow(to)
            except Exception as e:  # noqa: BLE001  told by the main thread
                trouble.append(e)

        thread = threading.Thread(target=follower, daemon=True)
        thread.start()
        try:
            if pin != to:
                self.write_pin(to)
            rc, said = self.gc("import", "install")
            say("gc import install ended %d: %s" % (rc, said[-600:]))
            if rc != 0:
                raise Stop("gc import install failed; gc keeps the running adapter")
            self.reload()
            self.reloaded.set()
            rc, said = self.gc("import", "check", timeout=300)
            say("gc import check ended %d: %s" % (rc, said[-600:]))
            thread.join()
        except BaseException:
            self.quit.set()
            thread.join(130)
            raise
        if trouble:
            raise trouble[0] if isinstance(trouble[0], Stop) else Stop("the follower: %r" % trouble[0])
        if rc != 0:
            raise Stop("gc import check failed")
        return "%s: %s" % ("MOVED" if to == self.new else "BACK", self.done)

    def move(self):
        try:
            return self.shift(self.new) + "; now run readback"
        except (Stop, OSError, ValueError, subprocess.SubprocessError) as e:
            raise Stop("%s\nWhen the pin has moved and Slack stays deaf, the way back is this same command with `back` in the "
                       "place of `move`." % e)

    def back(self):
        return self.shift(self.old)

    # --- readback --------------------------------------------------------------------------------------------------
    def readback(self):
        pin, rows = self.files_at()[0], lock_rows(read(self.lock))
        bad, rec = [], self.record()

        def line(ok, name, said):
            print("%s %s: %s" % ("PASS" if ok else "FAIL", name, said), flush=True)
            if not ok:
                bad.append(name)

        line(pin == self.new, "pack.toml", "the pin is at %s" % pin)
        line([c for c, _ in rows] == [self.new], "packs.lock", "\n" + "\n".join(r for _, r in rows))
        rc, said = self.gc("import", "check", timeout=300)
        line(rc == 0, "gc import check", said[-600:])
        rc, said = self.gc("import", "status", timeout=300)
        mine = [l for l in said.split("\n") if "/%s\t" % PACK in l]
        line(rc == 0 and len(mine) == 1 and self.new in mine[0], "gc import status", "\n".join(mine) or said[-300:])
        got = self.adapters()
        line([c for _, c in got.values()] == [self.binary(pin)], "one adapter, from the pin's folder", "; ".join(
            "%d since %s %s" % (p, s, c) for p, (s, c) in got.items()) or "none runs")
        for pid in list(got)[:1]:
            try:
                page = self.health(pid)
                worse = health_faults(page, rec.get("health"))
                line(not worse, "its health", "; ".join(worse) or "ok, socket_mode=%s" % page["mode"])
                print("%s Slack's first event since the adapter's start: %s" % (("PASS", page["last"]) if page["last"] else (
                    "WAIT", "none yet; write one line where the assistant reads, then run readback again")))
            except (Stop, OSError, http.client.HTTPException) as e:
                line(False, "its health", str(e))
        if rec:
            with open(self.a.log, "rb") as f:
                size = os.fstat(f.fileno()).st_size
                f.seek(rec["log"] if rec["log"] <= size else 0)
                log = f.read().decode("utf-8", "replace").split("\n")
            plan = [l.strip() for l in log if re.match(r"\s+session \S+: ", l)]
            drains = [l.strip() for l in log if "Draining session" in l]
            line(not drains and all(": accept" in l for l in plan), "gc's log since the move",
                 "%d session lines, %d of them accept; %d say Draining%s" % (
                     len(plan), sum(": accept" in l for l in plan), len(drains),
                     "".join("\n  " + l for l in drains + [l for l in plan if ": accept" not in l])))
            for l in log:
                if "Config reloaded" in l or "accepted config drift" in l:
                    print("  " + l.strip()[:200])
        else:
            line(False, "gc's log since the move", "no record of a move between these two commits")
        if bad:
            print("NOT GOOD: %s" % ", ".join(bad))
            return 1
        return "READ BACK IS GOOD"


def replace_or_new(path, text):
    (replace if os.path.exists(path) else lambda p, t: write_new(p, t, 0o600))(path, text)


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--old", required=True, help="the commit the pin stands at, 40 hex")
    ap.add_argument("--new", required=True, help="the commit it moves to, 40 hex")
    ap.add_argument("--city", required=True, help="the city's folder, with pack.toml and packs.lock")
    ap.add_argument("--cache", required=True, help="gc's pack cache, as a rule ~/.gc/cache/repos")
    ap.add_argument("--gc", required=True, help="the gc the city runs on")
    ap.add_argument("--go", help="Go; else the one on PATH")
    ap.add_argument("--log", help="the log of gc's supervisor; else supervisor.log two folders above the cache")
    ap.add_argument("--minutes", type=int, default=15, help="how long to wait for the running adapter's end")
    ap.add_argument("command", choices=["check", "build", "move", "readback", "back"])
    a = ap.parse_args(argv)
    try:
        for name in ("old", "new"):
            if not re.fullmatch(r"[0-9a-f]{40}", getattr(a, name)):
                raise Stop("--%s is not a whole commit id" % name)
        if a.old == a.new:
            raise Stop("--old and --new are the same commit")
        for name in ("city", "cache", "gc"):
            path = os.path.abspath(os.path.expanduser(getattr(a, name)))
            if not (os.path.isfile(path) and os.access(path, os.X_OK) if name == "gc" else os.path.isdir(path)):
                raise Stop("--%s: nothing usable at %s" % (name, path))
            setattr(a, name, path)
        a.log = a.log or os.path.join(os.path.dirname(os.path.dirname(a.cache)), "supervisor.log")
        out = getattr(PinMove(a), a.command)()
    except (Stop, OSError, ValueError, KeyError, subprocess.SubprocessError) as e:
        say("STOP: %s" % e)
        return 2
    if out == 1:
        return 1
    say(out)
    return 0


if __name__ == "__main__":
    sys.exit(main())
