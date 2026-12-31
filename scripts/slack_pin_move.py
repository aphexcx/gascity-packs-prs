#!/usr/bin/env python3
"""Moves one city's slack-full pin from one commit of this repository to another, and back.

  slack_pin_move.py --old SHA --new SHA --city DIR --cache DIR --gc FILE COMMAND

  check      changes nothing in the city: the pin, the lock, the running adapter and its health, GitHub, Go
  build      builds the new commit in gc's cache, where the pin does not point yet; keeps a copy of the old program
  move       moves the pin, lets gc install and reload, starts the new adapter when the old one has ended
  readback   changes nothing in the city: files, gc's own checks, the adapter, your test line in Slack, gc's log since the move.
             It ends good only with --answered: write a line after the move, see the assistant's answer, name that line
  back       the way back to the old commit, also after a move that failed or was cut off. pack.toml, packs.lock and
             city.toml as they were lie beside themselves as *.bak-slack-pin-TIME; `move` and `back` name them

One file, standard library only (Python 3.9 and later), macOS and Linux. It needs git, Go, ps, pgrep, lsof and Bash on the
machine, and no key or right: it reads no settings file of the adapter and no message, and hands the programs it starts only
the variables named in PASSED. What git, Go and gc say is printed as they say it. The city's gc must be running.

WHY NOT BY AN EDIT OF THE PIN. The Slack adapter runs out of the cache folder of its pin. A new pin is a new folder without
the built program: gc gives a start five seconds, and those go into a build while Slack is deaf. And gc's reload starts the new
adapter BEFORE it ends the old one. The second one ends by itself only where both want the same public port, and by then it
may have dialled Slack and opened the first one's state files.
THE GATE. In the folder that is to come up, the file gc starts is a small script. While an adapter of the other folder runs
it ends with 75; else it becomes the real adapter, which lies beside it as gc-slack-adapter.build.ready (a name the pack's
.gitignore covers). `move` puts the real adapter in the script's place once it is up.
WHERE IT DOES NOT GO. Later commits of the pack start an installed gc-slack-adapter first, if the service's settings or its PATH
name one, and the gate does not stand before that one. The tool reads no settings. So between two such commits `move` and `back`
let gc restart the service once BEFORE they touch the pin (Slack is deaf for about a second more), and stop there when another
program than that of its own folder came up. When none came up, `back` goes on: it does not need the adapter it leaves. `move`
then has gc start the old one once more and stops, and says whether that one runs. Between such a commit and an earlier one the
tool does not move: nothing would show it there.

`move` and `back` may be run again: a second run goes on from what the files and the running adapter show. They end by
themselves, as a rule within a minute; --minutes bounds each of the two long waits, for the old adapter's end and for gc's reload.
Every refusal starts with STOP. Exit 0 = good, 1 = a check failed, 2 = STOP, 3 = the test line is not shown yet, not finished.
"""
import argparse
import calendar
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
READY, CHOSEN = ".build.ready", ".build.chosen"
GO_PLACES = ("/opt/homebrew/bin/go", "/usr/local/go/bin/go", "/usr/local/bin/go", "/usr/bin/go")
# all that a program started from here gets of this shell's variables (a proxy's address: no way to GitHub without it)
PASSED = ("PATH", "HOME", "USER", "LOGNAME", "SHELL", "TMPDIR", "LANG", "GC_HOME", "XDG_RUNTIME_DIR", "XDG_CONFIG_HOME",
          "XDG_CACHE_HOME", "GOPATH", "GOMODCACHE", "GOCACHE", "GOPROXY", "GOSUMDB", "GOTOOLCHAIN",
          "http_proxy", "https_proxy", "no_proxy", "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY")
FLAGS = ("company_barrier_ready", "company_store_ready", "company_directory_loaded", "company_bindings_loaded",
         "company_dm_bindings_loaded")
OURS = "#!/bin/bash\n# slack_pin_move.py: "
GATE = OURS + """the adapter of this folder starts only when none of the folder below runs.
: > "$0%s"  # the launcher came to this folder's own program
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


def child(cmd, timeout=600, env=None, **kw):
    env = dict({k: os.environ[k] for k in PASSED if k in os.environ}, **(env or {}))
    return subprocess.run(cmd, capture_output=True, text=True, timeout=timeout, env=env, **kw)


def run(cmd, timeout=600, **kw):
    p = child(cmd, timeout, **kw)
    if p.returncode != 0:
        raise Stop("%s ended %d: %s" % (" ".join(cmd[:6]), p.returncode, (p.stdout + p.stderr).strip()[-600:]))
    return p.stdout.strip()


def git(folder, *args, **kw):
    return run(["git", "--no-optional-locks", "-C", folder] + list(args), **kw)


def read(path):
    with open(path, encoding="utf-8", newline="") as f:
        return f.read()


def digest(path):
    with open(path, "rb") as f:
        return hashlib.sha256(f.read()).hexdigest()


def is_script(path):
    with open(path, "rb") as f:
        return f.read(2) == b"#!"


def without(path):
    """path, with no file there"""
    if os.path.lexists(path):
        os.unlink(path)
    return path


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


def named(text):
    """[(source, the entry's text)] of every entry of a TOML file that names a slack-full, each inline table by itself."""
    out = []
    for table in re.split(r"(?m)^(?=[ \t]*\[)", re.sub(r"(?m)^[ \t]*#.*", "", text)):
        inline = [l for l in table.split("\n") if re.search(r"=[ \t]*\{", l)]
        for entry in inline + ["\n".join(l for l in table.split("\n") if l not in inline)]:
            out += [(src, entry) for src in re.findall(r"""["']([^"'\s]*/%s/?(?:#[^"'\s]*)?)["']""" % PACK, entry)]
    return out


def points(path, sha):
    """Does an entry of this file point slack-full at sha, by its source, its version or its commit? gc goes by the last two
    first. Stop when an entry names this repository's pack without a commit in its source: what it points at would not be seen."""
    entries = named(read(path))
    if any(sha in entry for _, entry in entries):
        return True
    for src, _ in entries:
        if REPO.split("github.com/")[1] in src.lower() and not re.fullmatch(
                "%s/tree/[0-9a-f]{40}/%s" % (re.escape(REPO), PACK), src):
            raise Stop("%s names %s in a form this tool does not know: %s" % (path, PACK, src))
    return False


def when(text):
    """The seconds of a time as gc and the adapter write it (UTC, whole seconds); 0 for anything else, and for gc's empty time."""
    try:
        return max(0, calendar.timegm(time.strptime(text or "", "%Y-%m-%dT%H:%M:%SZ")))
    except ValueError:
        return 0


def utc(seconds):
    return time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(seconds))


def line_time(link):
    """The second in which a Slack line was written, from its link (Slack: Copy link) or its ts."""
    m = re.fullmatch(r"(?:https://[^/\s]+/archives/[^/\s]+/p)?(\d{10})\.?\d{6}(?:\?\S*)?", link)
    if not m:
        raise Stop("--answered: this is not the link of one line in Slack (Copy link)")
    return int(m[1])


def lock_faults(row, sha):
    """What a row of packs.lock lacks of a whole entry at sha."""
    got = dict(re.findall(r'(?m)^([a-z]+) = "([^"]*)"$', row))
    bad = [] if row.startswith('[packs."%s"]' % source(sha)) else ["its source is not at %s" % sha[:8]]
    bad += ["%s is %s" % (k, got.get(k, "missing")) for k, want in (("version", "sha:" + sha), ("commit", sha)) if got.get(k) != want]
    return bad + ([] if when(got.get("fetched")) else ["fetched is %s" % got.get("fetched", "missing")])


def may_start_an_installed_one(text_of):
    """Does this commit's launcher look for an installed adapter before its folder's own? text_of(name) gives a file of the pack."""
    launcher = text_of("adapter/run.sh")
    lines = [l.strip() for l in launcher.split("\n")]
    if 'command = ["./adapter/run.sh"]' not in text_of("pack.toml").split("\n") or not {
            'adapter_bin="$bin_dir/%s"' % EXE, 'exec "$adapter_bin" "$@"'} <= set(lines):
        raise Stop("the pack starts its adapter in a way this tool does not know (pack.toml, adapter/run.sh)")
    return "GC_SLACK_ADAPTER_BIN" in launcher or bool(re.search(r"(type -P|command -v|which) +%s\b" % EXE, launcher))


def shows_reload(lines, done):
    """Do the lines of gc's log hold the reload that `move` saw end, whole and in one piece? gc writes its plan, the sessions of
    the plan, the line with the new revision, then how many sessions the soft reload accepted. When gc's own watcher had taken
    the files before (gc's answer: no_change), the line with the revision stands before the plan, and none stands after it."""
    rev, last, plan = done["revision"][:12], None, None
    for l in lines:
        begins = re.match(r"reload plan: \d+ service\(s\), (\d+) session\(s\)$", l)
        applied = re.search(r"\b(?:Config|Orders) reloaded: .*\((?:config )?rev ([0-9a-f]+)\)$", l)
        accepted = re.search(r"soft reload: accepted config drift on (\d+) session\(s\)", l)
        if begins:
            plan, before, revs, shown = int(begins[1]), last, [], []
        elif applied:
            last = applied[1]
            if plan is not None:
                revs.append(last)
        elif plan is not None and re.match(r"  session \S+: ", l):  # two spaces: gc writes "session lifecycle: ..." too
            shown.append(l.strip())
        elif plan is not None and accepted:
            how = "applied" if rev in revs else "no_change" if before == rev and not revs else None
            if how and done.get("outcome") in (None, how) and done.get("accepted") in (None, int(accepted[1])) and (
                    len(shown) == plan and all(any(l.startswith(s) for l in shown) for s in done["sessions"])):
                return True
            plan = None
    return False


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
        self.files = (self.toml, self.lock, os.path.join(a.city, "city.toml"))
        self.home = os.path.join(a.city, ".gc", "slack-pin-move")
        self.quit, self.reloaded = threading.Event(), threading.Event()
        self.edit = None  # the end of the names of the copies that this run made
        self.door = None  # the folder in which gc makes the sockets of this city's services, once an adapter has shown it

    # --- where things are ------------------------------------------------------------------------------------------
    def folder(self, sha):
        return os.path.join(self.a.cache, hashlib.sha256((CLONE + sha).encode()).hexdigest())

    def binary(self, sha):
        return os.path.join(self.folder(sha), PACK, "adapter", EXE)

    def other(self, sha):
        return self.old if sha == self.new else self.new

    def gc_json(self, *args, **kw):
        """gc's end code, its JSON answer ({} when it gave none) and all it said. --city always: without it gc may follow a
        setting of the shell to another city."""
        p = child([self.a.gc, "--city", self.a.city] + list(args), cwd=self.a.city, timeout=kw.get("timeout", 900))
        for text in (p.stdout, p.stdout.strip().split("\n")[-1]):
            try:
                got = json.loads(text)
            except ValueError:
                continue
            if isinstance(got, dict):
                return p.returncode, got, (p.stdout + p.stderr).strip()
        return p.returncode, {}, (p.stdout + p.stderr).strip()

    def gc(self, *args, **kw):
        rc, _, said = self.gc_json(*args, **kw)
        return rc, said

    def service_states(self, timeout=120):
        """What gc's running controller calls the service, and what it calls the process behind it: that one is "ready" as long as it
        answers gc, also when it calls itself degraded, as the pack's adapter does until gc has taken its registration."""
        rc, got, said = self.gc_json("service", "list", "--json", timeout=timeout)
        states = [(s.get("state"), s.get("local_state")) for s in got.get("services", []) if s.get("service_name") == SERVICE]
        return states[0] if rc == 0 and got.get("live") and len(states) == 1 else (said[-300:] or "nothing",) * 2

    def service_state(self, timeout=120):
        """What gc's running controller calls the service; "ready" when the adapter it started answers."""
        return self.service_states(timeout)[0]

    def go(self):
        found = self.a.go or shutil.which("go") or next((g for g in GO_PLACES if os.access(g, os.X_OK)), None)
        if not found:
            raise Stop("no Go found; name it with --go")
        return os.path.abspath(found)

    def adapters(self):
        """{pid: (start in UTC, program)} of every running Slack adapter out of this cache, and of one from elsewhere that gc
        gave a socket of this city. Without ww ps cuts a line at the width of the terminal, and the adapter would not be seen.
        A gate is none: it may become one, with its socket, between the two looks here, and would count as one from elsewhere."""
        out, gates = {}, ["/bin/bash " + self.binary(sha) for sha in (self.old, self.new)]
        for line in run(["ps", "-axwwo", "pid=,lstart=,command="], env={"LC_ALL": "C", "TZ": "UTC"}).split("\n"):
            m = re.match(r"\s*(\d+)\s+(\S+ +\S+ +\d+ +[\d:]+ +\d+)\s+(/.*\S)\s*$", line)
            if m and m[3].endswith("/" + EXE) and m[3] not in gates and (
                    m[3].startswith(self.a.cache + "/") or self.door and self.door in map(os.path.dirname, self.sockets(m[1]))):
                out[int(m[1])] = (m[2], m[3])
        return out

    def of(self, sha):
        return [pid for pid, (_, cmd) in self.adapters().items() if cmd == self.binary(sha)]

    def sockets(self, pid):
        lsof = shutil.which("lsof") or "/usr/sbin/lsof"
        out = child([lsof, "-a", "-U", "-p", str(pid), "-Fn"], timeout=60).stdout
        return sorted({l[1:].split(" ")[0] for l in out.split("\n") if l.startswith("n/") and ".sock" in l})

    def health(self, pid):
        """The adapter's own health page, over the socket gc gave to exactly this process."""
        paths = self.sockets(pid)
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
                    mode=got.get("socket_mode", "none"), last=got.get("last_inbound", ""), door=os.path.dirname(paths[0]))
        return page

    # --- the folder ------------------------------------------------------------------------------------------------
    def gate_text(self, sha):
        return GATE % (CHOSEN, shlex.quote(self.binary(self.other(sha))), READY)

    def gated(self, sha):
        return os.path.isfile(self.binary(sha)) and is_script(self.binary(sha))

    def gate(self, sha):
        """Put the gate into sha's folder; the real adapter, when there is one, stays beside it."""
        b = self.binary(sha)
        if self.gated(sha):
            if not read(b).startswith(OURS):
                raise Stop("the script at %s is not this tool's gate" % b)
        elif os.path.isfile(b):
            os.link(b, without(b + READY))
        write_new(without(b + ".build.gate"), self.gate_text(sha), 0o755)
        os.replace(b + ".build.gate", b)

    def ungate(self, sha):
        b = self.binary(sha)
        without(b + CHOSEN)
        if self.gated(sha) and os.path.exists(b + READY):
            os.link(b + READY, without(b + ".build.swap"))
            os.replace(b + ".build.swap", b)
        elif self.gated(sha) and read(b).startswith(OURS):  # there was no program behind it
            os.unlink(b)

    def checkout(self, folder, sha):
        """Is folder a clean checkout of sha? gc refuses one at another commit or with an unknown file in it."""
        if not os.path.isdir(os.path.join(folder, ".git")):
            raise Stop("no checkout of %s at %s%s" % (sha[:8], folder, "; run build first" if sha == self.new else ""))
        if git(folder, "rev-parse", "HEAD") != sha:
            raise Stop("%s is not at %s" % (folder, sha[:8]))
        if git(folder, "status", "--porcelain"):
            raise Stop("%s is not clean" % folder)

    def program(self, folder, sha):
        """The real adapter in folder, beside the gate or in its own place."""
        b = os.path.join(folder, PACK, "adapter", EXE)
        real = b
        if os.path.isfile(b) and is_script(b):
            if read(b) != self.gate_text(sha):
                raise Stop("the script at %s is not this tool's gate for these two commits" % b)
            if not os.access(b, os.X_OK):  # the launcher would build another program, and that one waits for nobody
                raise Stop("the gate at %s lost its mode%s" % (b, ", and build gives it back" if sha == self.new else ""))
            real = b + READY
        if not (os.path.isfile(real) and os.access(real, os.X_OK)):
            raise Stop("no built adapter at %s" % real)
        return real

    def stamped(self, path, sha):
        """Did Go build this program from sha, unchanged? False when it carries no stamp; Stop when it carries another."""
        info = run([self.go(), "version", "-m", path])
        rev = re.search(r"vcs\.revision=([0-9a-f]+)", info)
        if rev and (rev[1] != sha or "vcs.modified=false" not in info):
            raise Stop("the adapter at %s was built from %s%s, not from %s as it is on GitHub" % (
                path, rev[1][:8], "" if "vcs.modified=false" in info else " with changes", sha[:8]))
        return bool(rev)

    def checked(self, folder, sha):
        """What stands in folder, or Stop."""
        self.checkout(folder, sha)
        real = self.program(folder, sha)
        stamp = self.stamped(real, sha)
        if not stamp and sha == self.new:
            raise Stop("the adapter at %s carries no stamp of its commit" % real)
        return "clean checkout of %s, adapter of %d bytes%s%s" % (
            sha[:8], os.path.getsize(real), ", behind the gate" if real.endswith(READY) else "",
            "" if stamp else ", with no stamp of its commit: build keeps a stamped one for the way back")

    def looks_first(self, sha):
        """Does the launcher in sha's folder look for an installed adapter before its folder's own?"""
        return may_start_an_installed_one(lambda name: read(os.path.join(self.folder(sha), PACK, name)))

    def one_sided(self, first, not_first):
        return Stop("the launcher of %s starts an installed %s first, where the adapter's settings or the service's PATH name one, "
                    "and the launcher of %s does not. Before the pin moves nothing shows which one gc would start at %s, so this "
                    "tool does not move between the two" % (first[:8], EXE, not_first[:8], first[:8]))

    def launchers(self, new):
        """Stop when this tool does not move between the two launchers. new: does the new one look for an installed one first?"""
        if self.looks_first(self.old) != new:  # also when only the old one does: the way back must be as sure as the move
            raise self.one_sided(*((self.new, self.old) if new else (self.old, self.new)))
        found = new and shutil.which(EXE)
        if found:
            raise Stop("the launcher of %s starts an installed %s first, and %s is one; this tool gates only the folder's own and "
                       "does not move there" % (self.new[:8], EXE, found))

    def start_anew(self, frm, why):
        """gc ends what runs and starts the service where the pin stands, at frm. What is there then: the process of frm's adapter
        or None, whether another program serves, and what gc calls the service."""
        try:
            rc, said = self.gc("service", "restart", SERVICE, timeout=120)
        except subprocess.TimeoutExpired:
            rc, said = 1, "no answer in two minutes"
        say("gc service restart %s, %s, ended %d: %s" % (SERVICE, why, rc, said[-200:]))
        try:  # before the look at the processes: gc may start the service again by itself, and what is ready is up
            states = self.service_states()
        except subprocess.TimeoutExpired:
            states = ("by no name, it gave no answer",) * 2
        got = {pid: cmd for pid, (_, cmd) in self.adapters().items()}
        own = next((pid for pid, cmd in got.items() if cmd == self.binary(frm)), None)
        return own, bool(set(got) - {own}) or own is None and "ready" in states, states[0]

    def takes_its_own(self, to):
        """The last look before the pin moves to a commit whose launcher looks for an installed adapter first. gc starts the
        service once more where the pin still stands, with the settings and the PATH of this moment, and the gate notes that it
        was called. Stop when another program came up. When none did, the way back goes on, for it must not depend on what it
        leaves; a move stops, and not before gc was asked to start the old adapter again, which that look has ended."""
        if not self.looks_first(to):
            return
        frm = self.other(to)
        here = [s for s in (frm, to) if os.path.isdir(os.path.dirname(self.binary(s)))]
        if frm in here and not self.looks_first(frm):
            raise self.one_sided(to, frm)
        bare = [s for s in here if not self.gated(s)]
        try:
            for sha in here:
                self.gate(sha)
                without(self.binary(sha) + CHOSEN)
            own, other, state = self.start_anew(frm, "to see which adapter it takes, before the pin moves")
            came = any(os.path.exists(self.binary(s) + CHOSEN) for s in here)
        finally:
            for sha in bare:
                self.ungate(sha)
        if came and (own or to == self.old):
            return
        unmoved = "The pin has not moved, it stands at %s" % frm[:8]
        log = os.path.join(self.a.city, ".gc", "services", SERVICE, "logs", "service.log")
        if own:
            raise Stop("gc's service %s did not come to the gate in its folder, and process %d from %s runs: which adapter gc starts "
                       "was not seen. %s. gc's answer stands above; when gc can restart the service, run this again" % (
                           SERVICE, own, frm[:8], unmoved))
        if not other and to == self.old:
            return say("nothing runs after that, and gc calls the service %s: the launcher of %s came to no adapter. The way back does "
                       "not need it and goes on" % (state, frm[:8]))
        if not other:
            own, other, state = self.start_anew(frm, "to bring the old adapter back")
        if other:
            raise Stop("gc's service %s did not come to the adapter of its folder. As a rule the adapter's settings or the service's "
                       "PATH then name an installed %s, and that one is started; gc calls the service %s now. %s. Take the installed "
                       "one out, let gc restart the service, then run this again" % (SERVICE, EXE, state, unmoved))
        if own:
            raise Stop("gc ended the old adapter, for this tool to see which one it takes, and did not get it up again at once. Asked "
                       "once more it did: process %d from %s runs again. %s. What kept the first start: gc's first answer above, and "
                       "the service's log, as a rule %s. Then run check, and move again" % (own, frm[:8], unmoved, log))
        raise Stop("NO SLACK ADAPTER RUNS, and Slack is deaf: gc ended the old adapter, for this tool to see which one it takes, and "
                   "did not get it up again, nor when asked once more. %s. What to do: see what keeps it from starting (gc's answers "
                   "above, and the service's log, as a rule %s), mend that, run `%s --city %s service restart %s` until that ends "
                   "well, then check, and move again" % (unmoved, log, self.a.gc, self.a.city, SERVICE))

    # --- check -----------------------------------------------------------------------------------------------------
    def one_healthy(self, sha, before=None):
        got = self.adapters()
        if [cmd for _, cmd in got.values()] != [self.binary(sha)]:
            raise Stop("wanted one adapter, from %s; running: %s" % (
                self.binary(sha), "; ".join("%d %s" % (p, c) for p, (_, c) in got.items()) or "none"))
        pid = list(got)[0]
        page = self.health(pid)
        bad = health_faults(page, before)
        if bad:
            raise Stop("the running adapter, process %d, is not healthy: %s" % (pid, "; ".join(bad)))
        if self.door != page["door"]:  # look again: now one from elsewhere is seen too
            self.door = page["door"]
            return self.one_healthy(sha, before)
        return pid, got[pid][0], page

    def gc_is_free(self):
        p = child(["pgrep", "-fl", r"^([^ ]*/)?gc .*(reload|import (install|add|remove|upgrade))"], timeout=60)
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
        if points(self.files[2], self.old):
            raise Stop("city.toml pins %s at %s too; this tool moves the pin of pack.toml alone" % (PACK, self.old[:8]))
        print("PASS the old folder: %s, %s" % (self.folder(self.old), self.checked(self.folder(self.old), self.old)))
        pid, start, page = self.one_healthy(self.old)
        print("PASS the adapter: process %d since %s UTC, from the old folder, alone; ok, socket_mode=%s" % (pid, start, page["mode"]))
        self.gc_is_free()
        state = self.service_state()
        if state != "ready":
            raise Stop("gc's running controller does not call the service %s ready: %s" % (SERVICE, state))
        print("PASS gc: %s answers, version %s; service %s is ready" % (
            self.a.gc, self.gc("version", timeout=60)[1].split("\n")[0], SERVICE))
        if not os.path.isfile(self.a.log):
            raise Stop("no log of gc's supervisor at %s; name it with --log" % self.a.log)
        with tempfile.TemporaryDirectory() as tmp:  # the commit alone, and of its files those that are asked for
            run(["git", "init", "--quiet", "--bare", tmp])
            git(tmp, "remote", "add", "origin", CLONE)
            git(tmp, "fetch", "--quiet", "--depth", "1", "--filter=blob:none", "origin", self.new, timeout=300)
            tree = git(tmp, "rev-parse", "%s:%s" % (self.new, PACK))
            looks = may_start_an_installed_one(lambda name: git(tmp, "show", "%s:%s/%s" % (self.new, PACK, name)))
            self.launchers(looks)
        print("PASS GitHub shows %s; its %s is %s the old one's, and starts %s" % (
            self.new[:8], PACK, "the same as" if tree == git(self.folder(self.old), "rev-parse", "HEAD:" + PACK) else "not byte for byte",
            "an installed adapter first: move restarts the service once, before the pin moves, to see that it takes the folder's own"
            if looks else "its folder's own adapter"))
        print("PASS Go: %s" % run([self.go(), "version"]))
        state, final = "NEXT", self.folder(self.new)
        said = "is not there yet: run build"
        if os.path.exists(final):
            self.checkout(final, self.new)
            try:
                state, said = "PASS", self.checked(final, self.new)
            except Stop as e:
                state, said = "NEXT", "%s: run build" % e
        print("%s the new folder: %s, %s" % (state, final, said))
        return "CHECK IS GOOD: nothing was changed"

    # --- build -----------------------------------------------------------------------------------------------------
    def compile(self, folder, sha, out):
        """The adapter of the checkout in folder, as out: built, stamped with its commit, and started once. The first start is
        slow on a Mac, and gc gives a start five seconds. Without settings the adapter ends at once, by itself."""
        run([self.go(), "build", "-buildvcs=true", "-o", without(out), "."], 1800, cwd=os.path.join(folder, PACK, "adapter"))
        self.first_start(out)
        if not self.stamped(out, sha):
            raise Stop("Go put no stamp of its commit into %s" % out)

    def first_start(self, path):
        p = subprocess.run([path], capture_output=True, text=True, timeout=120, cwd=self.home, env={"PATH": "/usr/bin:/bin"})
        if p.returncode <= 0:
            raise Stop("the adapter %s, started without settings, ended %d: %s" % (path, p.returncode, p.stderr.strip()[-300:]))

    def fill(self, folder):
        """Build the new adapter in its checkout; the gate goes in last."""
        b = os.path.join(folder, PACK, "adapter", EXE)
        self.compile(folder, self.new, b + ".build.new")
        os.replace(b + ".build.new", b + READY)
        write_new(without(b + ".build.gate"), self.gate_text(self.new), 0o755)
        os.replace(b + ".build.gate", b)

    def build(self):
        final, t = self.folder(self.new), time.time()
        if not os.path.isdir(self.folder(self.old)):
            raise Stop("gc's folder of the old commit is not at %s: another cache, or another gc" % self.folder(self.old))
        for path in self.files:
            if points(path, self.new):
                raise Stop("%s points at %s of %s already: build is for before the move" % (path, PACK, self.new[:8]))
        if self.of(self.new):
            raise Stop("an adapter out of %s runs already, so something points at it" % final)
        with tempfile.TemporaryDirectory() as tmp:  # the commits of main alone, without their files
            run(["git", "init", "--quiet", "--bare", tmp])
            git(tmp, "fetch", "--quiet", "--filter=tree:0", CLONE, "main")
            if child(["git", "-C", tmp, "merge-base", "--is-ancestor", self.new, "FETCH_HEAD"]).returncode != 0:
                raise Stop("%s is not on GitHub's main" % self.new[:8])
        for name in os.listdir(self.a.cache):
            if name.startswith(".slack-pin-move-"):
                say("left over from a build that was cut off, may be deleted: %s" % os.path.join(self.a.cache, name))
        os.makedirs(self.home, exist_ok=True)
        said = ""
        if os.path.exists(final):
            self.checkout(final, self.new)
            b = self.binary(self.new)
            if self.gated(self.new) and read(b) == self.gate_text(self.new) and not os.access(b, os.X_OK):
                os.chmod(b, 0o755)
                say("the gate at %s has its mode again" % b)
            try:
                said = "BUILT already: %s, %s" % (final, self.checked(final, self.new))
            except Stop as e:
                say("%s; build in the checkout that is there" % e)
                self.fill(final)
        else:
            tmp = os.path.join(self.a.cache, ".slack-pin-move-%d" % os.getpid())
            say("clone %s" % CLONE)
            run(["git", "clone", "--quiet", CLONE, tmp], 1800)
            git(tmp, "checkout", "--quiet", self.new)
            say("build, %.0f s after the start" % (time.time() - t))
            self.fill(tmp)
            self.checked(tmp, self.new)
            os.rename(tmp, final)
        self.keep_old()
        return said or "BUILT in %.0f s: %s, %s; the pin does not point at it yet" % (
            time.time() - t, final, self.checked(final, self.new))

    # --- the old program, for the way back ---------------------------------------------------------------------------
    def kept(self):
        """{sha256: path} of the old commit's programs kept beside the record. The name holds the sha256; a damaged one is none."""
        names = os.listdir(self.home) if os.path.isdir(self.home) else []
        found = {n[-64:]: os.path.join(self.home, n) for n in names if re.fullmatch(r"%s\.%s\.[0-9a-f]{64}" % (EXE, self.old), n)}
        return {sha256: path for sha256, path in found.items() if digest(path) == sha256}

    def keep_old(self):
        """A copy of the old commit's program; one without a stamp is not copied but built again from its checkout."""
        folder, tmp = self.folder(self.old), os.path.join(self.home, "gc-slack-adapter-new")
        real = self.program(folder, self.old)
        if self.stamped(real, self.old):
            if digest(real) in self.kept():
                return
            shutil.copyfile(real, without(tmp))
        elif self.kept():
            return
        else:
            self.compile(folder, self.old, tmp)
        os.chmod(tmp, 0o755)
        path = os.path.join(self.home, "%s.%s.%s" % (EXE, self.old, digest(tmp)))
        os.replace(tmp, path)
        say("kept for the way back: %s" % path)

    def restore_old(self):
        """Put the old commit's own program into its folder when it is not there: the kept one, else one built from the checkout."""
        folder, b, kept = self.folder(self.old), self.binary(self.old), self.kept()
        self.checkout(folder, self.old)
        try:
            real = self.program(folder, self.old)
            if digest(real) in kept or not kept and self.stamped(real, self.old):
                return "clean checkout of %s with the old adapter" % self.old[:8]
            why = "the adapter at %s is not the one kept for the way back" % real
        except Stop as e:
            why = str(e)
        new = b + ".build.back"
        if kept:
            shutil.copyfile(list(kept.values())[0], without(new))
            os.chmod(new, 0o755)
            self.first_start(new)
        else:
            self.compile(folder, self.old, new)
        os.replace(new, b)
        return "%s; %s is in its place" % (why, "the kept one" if kept else "one built again")

    # --- move and back ---------------------------------------------------------------------------------------------
    def follow(self, to):
        """Waits for the other adapter's end, starts this one, waits until it is healthy, takes the gate out."""
        frm, begin = self.other(to), time.time()
        seen, gone, asked, last, served = bool(self.of(frm)), None, 0, 0.0, None
        another = "gc's service %s runs another program than the adapter of %s: %%s" % (SERVICE, to[:8])
        while True:
            if self.quit.is_set():
                return
            got = {pid: cmd for pid, (_, cmd) in self.adapters().items()}
            f, t = ([p for p, c in got.items() if c == self.binary(s)] for s in (frm, to))
            if to == self.new and len(got) > len(f + t):
                raise Stop(another % "; ".join(got.values()))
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
                    if self.service_state() != "ready":  # one that gc started itself, and that runs, is not started again
                        asked, served = asked + 1, None
                        rc, said = self.gc("service", "restart", SERVICE, timeout=120)
                        last = time.time()
                        say("gc service restart %s ended %d: %s" % (SERVICE, rc, said[-200:]))
                    elif not served:  # what answers gc may be this adapter, just come up
                        served = time.time()
                    elif time.time() - served > 5 and not self.of(to):
                        raise Stop(another % "gc calls it ready, and none runs out of %s" % self.folder(to))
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
        say("healthy, and connected as before, %.0f s after the other one was found gone" % (time.time() - gone))
        if self.of(frm):
            raise Stop("TWO ADAPTERS: one from %s runs again" % frm[:8])
        self.ungate(to)

    def settled(self, to, before):
        """After gc's last step, which may have started the adapter once more: one runs, from the right folder, healthy, and gc
        calls it ready. A start and an end take a moment, so it is asked for a minute."""
        end = time.time() + 60
        while True:
            try:
                pid = self.one_healthy(to, before)[0]
                state = self.service_state(max(1, end - time.time()))
                if state == "ready" and self.of(to) == [pid]:
                    return "one adapter runs, process %d, from %s" % (pid, to[:8])
                why = "gc calls the service %s" % state
            except (Stop, OSError, http.client.HTTPException, subprocess.TimeoutExpired) as e:
                why = str(e)
            if time.time() >= end:
                raise Stop("after gc's last step: %s" % why)
            time.sleep(0.5)

    def record(self):
        path = os.path.join(self.home, "record.json")
        got = json.loads(read(path)) if os.path.exists(path) else {}
        return got if (got.get("old"), got.get("new")) == (self.old, self.new) else {}

    def write_record(self, rec):
        path = os.path.join(self.home, "record.json")
        (replace if os.path.exists(path) else lambda p, text: write_new(p, text, 0o600))(path, json.dumps(rec))

    def log_mark(self):
        """Where gc's log ends now, and what stands before that point: gc archives the log and begins the same file again."""
        with open(self.a.log, "rb") as f:
            size = os.fstat(f.fileno()).st_size
            f.seek(max(0, size - 4096))
            return {"size": size, "tail": hashlib.sha256(f.read(min(size, 4096))).hexdigest()}

    def log_since(self, mark):
        """The log's text after mark, or None when the log is not the same one any more."""
        with open(self.a.log, "rb") as f:
            f.seek(max(0, mark["size"] - 4096))
            if hashlib.sha256(f.read(min(mark["size"], 4096))).hexdigest() != mark["tail"]:
                return None
            return f.read().decode("utf-8", "replace")

    def copies_end(self):
        """The end of the names of the three files' copies: the time, and a number when a run of the same second has that name."""
        base = ".bak-slack-pin-%s" % time.strftime("%Y%m%dT%H%M%SZ", time.gmtime())
        return next(end for end in [base] + ["%s-%d" % (base, n) for n in range(2, 100)] if not any(
            os.path.lexists(f + end) for f in self.files))

    def write_pin(self, to, end):
        text = read(self.toml)
        new = moved(text, self.other(to), to)
        self.edit = end
        for f in self.files:
            write_new(f + end, read(f), os.stat(f).st_mode & 0o777)
        if read(self.toml) != text:
            raise Stop("pack.toml changed while the backup was made: nothing moved; look first")
        replace(self.toml, new)
        for n, (x, y) in enumerate(zip(text.split("\n"), new.split("\n")), 1):
            if x != y:
                print("pack.toml:%d\n  - %s\n  + %s" % (n, x.strip(), y.strip()), flush=True)
        say("the pin is at %s; pack.toml, packs.lock and city.toml are kept as *%s" % (to[:8], end))

    def as_they_were(self):
        """The lines that name the three files' copies: those from before the move, and apart from them those that this run made."""
        end, out = self.record().get("backup"), ""
        for what, e in (("the move", end), ("this run's own edit of the pin", self.edit if self.edit != end else None)):
            there = [f + e for f in self.files if e and os.path.exists(f + e)]
            if there:
                out += "\nThe files from before %s: %s" % (what, ", ".join(there))
                if len(there) < len(self.files):
                    out += "\nNot there: %s" % ", ".join(f + e for f in self.files if f + e not in there)
        return out

    def reload(self):
        """gc reload --soft until gc says it is done, for --minutes in all. gc busy, or out of time, is asked again: its own round
        would take the pin without the soft flag, and a reload that ran out of time may still go on."""
        end, n, last = time.time() + self.a.minutes * 60, 0, "gc was not asked"
        while end - time.time() >= 5:
            n, left = n + 1, end - time.time()
            try:  # gc ends its own wait a little before, so that it can still say what it knows
                rc, got, said = self.gc_json("reload", "--soft", "--json", "--timeout", "%ds" % (left - 2), timeout=left)
            except subprocess.TimeoutExpired:
                rc, got, said = 1, {"outcome": "timeout"}, "no answer in %d s" % left
            sessions = ["session %s: %s" % (c.get("name"), c.get("action")) for c in got.get("changes") or [] if c.get("kind") != "service"]
            say("gc reload --soft, try %d, ended %d: %s" % (n, rc, "\n  ".join([got.get("message") or said[-1500:]] + sessions)))
            if rc == 0 and got.get("outcome") in ("applied", "no_change") and got.get("revision"):
                return {"revision": got["revision"], "outcome": got["outcome"], "accepted": got.get("accepted_drift_count"),
                        "sessions": sessions}
            last = ("the last one may still go on inside gc, whose log tells when it is done" if got.get("outcome") == "timeout"
                    else "gc refused the last one")
            time.sleep(max(0, min(3, end - time.time())))
        raise Stop("no finished soft reload of gc in %d minutes, %d tries; %s" % (self.a.minutes, n, last))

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
        rec, end = self.record(), self.copies_end()
        ready = self.checked(self.folder(to), to) if to == self.new else ""
        first = to == self.new and pin == self.old  # a first move, not the rest of one that was cut off
        if first:
            if lock != [self.old]:
                raise Stop("packs.lock is at %s, not at %s" % (", ".join(c[:8] for c in lock) or "nothing", self.old[:8]))
            page = self.one_healthy(self.old)[2]
            self.checked(self.folder(self.old), self.old)
            self.launchers(self.looks_first(to))
            self.keep_old()
        else:
            say("the pin stands at %s, packs.lock at %s, running: %s" % (pin[:8], ", ".join(c[:8] for c in lock) or "nothing", (
                "; ".join("%d from %s" % (p, c.split("/")[-4][:8]) for p, (_, c) in self.adapters().items()) or "none")))
        say(ready or self.restore_old())
        self.door = self.door or rec.get("health", {}).get("door")
        if pin != to:
            self.takes_its_own(to)
        if first:
            rec = {"old": self.old, "new": self.new, "health": page, "log": self.log_mark(), "backup": end}
            self.write_record(rec)
        elif rec and to == self.new:  # also when this run fails: what Slack sent before it says nothing of it
            self.write_record(dict(rec, since=int(time.time())))
        if not self.of(to):
            self.gate(to)
        trouble = []

        def follower():
            try:
                self.follow(to)
            except Exception as e:  # noqa: BLE001  told by the main thread
                trouble.append(e)

        thread = threading.Thread(target=follower, daemon=True)
        thread.start()
        try:
            if pin != to:
                self.write_pin(to, end)
            rc, said = self.gc("import", "install")
            say("gc import install ended %d: %s" % (rc, said[-600:]))
            if rc != 0:
                raise Stop("gc import install failed; gc keeps the running adapter")
            finished = self.reload()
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
        done = self.settled(to, rec.get("health"))
        if rec and to == self.new:
            self.write_record(dict(rec, reload=finished, since=int(time.time())))
        return "%s: %s" % ("MOVED" if to == self.new else "BACK", done)

    def move(self):
        try:
            return self.shift(self.new) + "; now run readback"
        except (Stop, OSError, ValueError, subprocess.SubprocessError) as e:
            raise Stop("%s\nWhen the pin has moved and Slack stays deaf, the way back is this same command with `back` in the "
                       "place of `move`.%s" % (e, self.as_they_were()))

    def back(self):
        try:
            return self.shift(self.old) + self.as_they_were()
        except (Stop, OSError, ValueError, subprocess.SubprocessError) as e:
            raise Stop("%s%s" % (e, self.as_they_were()))

    # --- readback --------------------------------------------------------------------------------------------------
    def readback(self):
        pin, rows = self.files_at()[0], [r for _, r in lock_rows(read(self.lock))]
        bad, rec, unfinished = [], self.record(), "the adapter was not asked"
        self.door = rec.get("health", {}).get("door")

        def line(ok, name, said):
            print("%s %s: %s" % ("PASS" if ok else "FAIL", name, said), flush=True)
            if not ok:
                bad.append(name)

        line(pin == self.new, "pack.toml", "the pin is at %s" % pin)
        faults = lock_faults(rows[0], self.new) if len(rows) == 1 else ["%d rows of %s, not one" % (len(rows), PACK)]
        line(not faults, "packs.lock", "; ".join(faults) + "\n" + "\n".join(rows))
        rc, said = self.gc("import", "check", timeout=300)
        line(rc == 0, "gc import check", said[-600:])
        rc, got, said = self.gc_json("import", "status", "--json", timeout=300)
        mine = [i for i in got.get("imports") or [] if str(i.get("source")).endswith("/" + PACK)]
        shown = [[str(i.get(k)) for k in ("source", "constraint", "kind")] + [
            str((i.get("pin") or {}).get(k)) for k in ("version", "commit")] for i in mine]
        line(rc == 0 and shown == [[source(self.new), "sha:" + self.new, "remote", "sha:" + self.new, self.new]],
             "gc import status", "\n".join(" ".join(s) for s in shown) or said[-300:])
        got = self.adapters()
        line([c for _, c in got.values()] == [self.binary(pin)], "one adapter, from the pin's folder", "; ".join(
            "%d since %s UTC %s" % (p, s, c) for p, (s, c) in got.items()) or "none runs")
        state = self.service_state()
        line(state == "ready", "gc's service %s" % SERVICE, state)
        for pid, (start, _) in list(got.items())[:1]:
            try:
                page = self.health(pid)
            except (Stop, OSError, http.client.HTTPException) as e:
                line(False, "its health", str(e))
                continue
            worse = health_faults(page, rec.get("health"))
            line(not worse, "its health", "; ".join(worse) or "ok, socket_mode=%s" % page["mode"])
            unfinished = self.line_check(rec, start, page)
        self.read_log(rec, line)
        if bad:
            print("NOT GOOD: %s" % ", ".join(bad))
            return 1
        if unfinished:
            print("NOT FINISHED. %s" % unfinished)
            return 3
        return "READ BACK IS GOOD"

    def line_check(self, rec, start, page):
        """What is shown and what is not; nothing when the test line is shown. The adapter's page gives the time of its last event
        alone, and a reaction, an older line that Slack sends again and the assistant's own lines are events too. So the line is
        shown only by the word of the one who wrote it and saw the answer: --answered."""
        # The adapter keeps the time of its last event on the disk: one from before its start is no sign that it hears.
        after = max(calendar.timegm(time.strptime(start)), rec.get("since", 0), when(rec.get("health", {}).get("last")))
        last, line = when(page["last"]), self.a.answered
        what = "Write one line where the assistant reads, see its answer in Slack, then"
        hears = last > after
        print("%s Slack reaches the adapter: its last event %s, %s after %s (the last move, or the adapter's start)" % (
            "PASS" if hears else "WAIT", "came in at %s" % utc(last) if last else "is not known", "which is" if hears else "none yet",
            utc(after)))
        if line is None:
            why = "you have not said that the assistant answered one" + (
                ". The event above may be a reaction, an older line that Slack sent again or a robot's line: this tool reads no "
                "message" if hears else "")
        elif line <= after:
            why = "the one you name was written at %s, not after %s" % (utc(line), utc(after))
        elif line > last:
            why = "the one you name was written at %s, and the adapter's page shows no event at or after that second" % utc(line)
            what = ("The page counts only what comes in by the Slack app that this adapter itself listens with, and no direct message "
                    "to an assistant that has a Slack app of its own. If your line was answered, do not send it again there. See "
                    "that this machine's clock is right, write one line in a channel where the adapter's own app is, see its "
                    "answer, then")
        else:
            print("PASS your test line: written at %s, and answered by your word (--answered); the tool itself has not seen the "
                  "answer" % utc(line))
            return ""
        print("WAIT your test line: %s. %s run readback again with --answered 'LINK', the link of that line" % (why, what))
        return "%s: that the assistant answered a line of yours from after %s" % (
            "Shown: Slack reaches the adapter. Not shown" if hears else "Not shown: that Slack reaches the adapter. Not shown", utc(after))

    def read_log(self, rec, line):
        """gc's log since the move: it must show the reload that `move` saw end, with its whole plan, and every session accepted."""
        name, done = "gc's log since the move", rec.get("reload")
        log = self.log_since(rec["log"]) if rec else ""
        if not rec or not done:
            return line(False, name, "no record of %s between these two commits" % ("a finished move" if rec else "a move"))
        if log is None:
            return line(False, name, "%s was begun again since; the lines are in %s.archive-*.gz" % (self.a.log, self.a.log))
        lines = [l.rstrip() for l in log.split("\n")]
        sessions = [l.strip() for l in lines if re.match(r"  session \S+: ", l)]
        against = [l.strip() for l in lines if "Draining session" in l or "soft reload: failed to accept" in l] + [
            l for l in sessions if ": accept" not in l]
        whole = shows_reload(lines, done)
        line(not against and whole, name, "%d session lines, %d of them not accepted or Draining%s%s" % (
            len(sessions), len(against), "".join("\n  " + l for l in against), "" if whole else
            "\n  not in the log, whole and in one piece: the reload to rev %s that `move` saw end (gc's answer: %s, sessions accepted: %s), "
            "with its plan, every session of it, the revision and the acceptance.\n  Lines of another reload between ours give this "
            "result too, also after a good move, and then at every run. The lines printed below settle it by eye: that reload is whole "
            "when each of its parts stands among them" % (
                done["revision"][:12], done.get("outcome", "not kept"), done.get("accepted", "not kept"))))
        for l in lines:
            if re.search(r"^reload plan: |(Config|Orders) reloaded: |accepted config drift", l) or (
                    not whole and re.match(r"  session \S+: ", l)):
                print("  " + l.strip()[:200])


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--old", required=True, help="the commit the pin stands at, 40 hex")
    ap.add_argument("--new", required=True, help="the commit it moves to, 40 hex")
    ap.add_argument("--city", required=True, help="the city's folder, with pack.toml and packs.lock")
    ap.add_argument("--cache", required=True, help="gc's pack cache, as a rule ~/.gc/cache/repos")
    ap.add_argument("--gc", required=True, help="the gc the city runs on")
    ap.add_argument("--go", help="Go; else the one on PATH")
    ap.add_argument("--log", help="the log of gc's supervisor; else supervisor.log two folders above the cache")
    ap.add_argument("--minutes", type=int, default=15, help="how long to wait at most for the running adapter's end, and "
                    "for gc's reload with all its tries")
    ap.add_argument("--answered", metavar="LINK", help="for readback, your own word that the assistant answered your test line: the "
                    "link of that line, as Slack's Copy link gives it, in quotes")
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
        a.answered = None if a.answered is None else line_time(a.answered)
        out = getattr(PinMove(a), a.command)()
    except (Stop, OSError, ValueError, KeyError, subprocess.SubprocessError) as e:
        say("STOP: %s" % e)
        return 2
    if isinstance(out, int):
        return out
    say(out)
    return 0


if __name__ == "__main__":
    sys.exit(main())
