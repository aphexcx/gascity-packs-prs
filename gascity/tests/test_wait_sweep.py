"""The wait-sweep order's script, on a throwaway store.

Every test runs twice: on a small in-memory store whose JSON has the shapes
the Beads CLI prints, and on a real Beads store made for the test when
GC_TEST_BEADS_BIN names that CLI (about four minutes, so it is opt-in, as
GC_TEST_BIN is for the real gc). A fake `gc` routes `gc bd` to the right store the
way gc does (--rig, or the bead's prefix), lists the rigs, and logs mail; a
fake `gh` answers `gh pr view` from a table. Nothing touches a live store.
"""

from __future__ import annotations

from datetime import datetime, timedelta, timezone
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys

import pytest

ROOT = Path(__file__).resolve().parents[2]
PACK = ROOT / "gascity"
SCRIPT = PACK / "assets" / "scripts" / "wait_sweep.py"
ORDER = PACK / "orders" / "wait-sweep.toml"
NOW = datetime(2026, 12, 3, 12, 0, 0, tzinfo=timezone.utc)
REPO = "example-owner/example-repo"


def stamp(moment: datetime) -> str:
    return moment.strftime("%Y-%m-%dT%H:%M:%SZ")


# --- the fake gc and gh ------------------------------------------------------------------

FAKE_GC = r'''
import json, os, subprocess, sys
from pathlib import Path

cfg = json.loads(Path(os.environ["WS_CONFIG"]).read_text())
args = sys.argv[1:]
with open(cfg["calls"], "a") as log:
    log.write(json.dumps(args) + "\n")

if args[:2] == ["rig", "list"]:
    print(json.dumps({"rigs": cfg["rigs"]}))
    sys.exit(0)
if args[:2] == ["mail", "send"]:
    if cfg.get("real_gc"):
        # The case that proves the send against gc's own rule: the real gc, in a scratch city.
        real = cfg["real_gc"]
        sent = subprocess.run([real["bin"], *args], env=real["env"], capture_output=True, text=True)
        sys.stdout.write(sent.stdout)
        sys.stderr.write(sent.stderr)
        if sent.returncode == 0:
            with open(cfg["mail"], "a") as log:
                log.write(json.dumps(args[2:]) + "\n")
        sys.exit(sent.returncode)
    # gc's sender rule: --from takes "human", "controller", or a real session, named
    # target or mailbox; an order's name is none of those (reservedMailSenderIdentity).
    sender = args[args.index("--from") + 1] if "--from" in args else "human"
    if sender not in ("human", "controller"):
        print("gc mail send: invalid sender \"\": session not found: " + json.dumps(sender), file=sys.stderr)
        sys.exit(1)
    with open(cfg["mail"], "a") as log:
        log.write(json.dumps(args[2:]) + "\n")
    sys.exit(int(os.environ.get("WS_MAIL_EXIT", "0")))
if args[:1] != ["bd"]:
    print("fake gc: unsupported " + " ".join(args), file=sys.stderr)
    sys.exit(2)

rest, scope = [], None
i = 1
while i < len(args):
    if args[i] == "--rig":
        scope = args[i + 1]
        i += 2
        continue
    rest.append(args[i])
    i += 1
if scope is None and rest[:1] == ["show"]:
    # gc routes a bare show by the bead's prefix.
    scope = cfg["prefixes"].get(rest[1].split("-")[0], "city")
scope = scope or "city"

if cfg["backend"] == "real":
    store = cfg["stores"][scope]
    env = {"PATH": os.environ["PATH"], "HOME": cfg["home"], "BEADS_ACTOR": "order:wait-sweep"}
    sys.exit(subprocess.call([cfg["beads_cli"], *rest], cwd=store, env=env))

state_path = Path(cfg["state"])
state = json.loads(state_path.read_text())
issues = state["stores"][scope]

def gate_view(issue):
    view = {k: v for k, v in issue.items() if k not in ("deps",)}
    return view

def show_view(issue):
    view = {k: v for k, v in issue.items() if k != "deps"}
    deps = []
    for dep_id, dep_type in issue.get("deps", []):
        target = issues.get(dep_id)
        if target is None:
            continue
        row = gate_view(target)
        row["dependency_type"] = dep_type
        deps.append(row)
    if deps:
        view["dependencies"] = deps
    return view

verb = rest[0]
if verb == "show":
    issue = issues.get(rest[1])
    if issue is None:
        print("Issue " + rest[1] + " not found", file=sys.stderr)
        sys.exit(1)
    print(json.dumps([show_view(issue)]))
elif verb == "list":
    key = rest[rest.index("--has-metadata-key") + 1]
    status = rest[rest.index("--status") + 1]
    # WS_STALE_LIST: a list read before a status change (the sweep must re-read).
    stale = os.environ.get("WS_STALE_LIST") == "1"
    # bd hides ephemeral (wisp-plane) rows from a list unless it is asked for them.
    shown = "--include-ephemeral" in rest
    rows = [show_view(issue) for issue in issues.values()
            if key in issue.get("metadata", {}) and (stale or issue["status"] == status)
            and (shown or not issue.get("ephemeral"))]
    print(json.dumps(rows))
elif verb == "gate" and rest[1] == "resolve":
    issue = issues[rest[2]]
    issue["status"] = "closed"
    issue["close_reason"] = rest[rest.index("--reason") + 1]
    state["writes"] += 1
    state_path.write_text(json.dumps(state))
    print("Gate resolved: " + rest[2])
elif verb == "update":
    issue = issues[rest[1]]
    for j, word in enumerate(rest):
        if word == "--set-metadata":
            key, value = rest[j + 1].split("=", 1)
            issue.setdefault("metadata", {})[key] = value
    state["writes"] += 1
    state_path.write_text(json.dumps(state))
else:
    print("fake gc: unsupported bd " + " ".join(rest), file=sys.stderr)
    sys.exit(2)
'''

FAKE_GH = r'''
import json, os, sys
from pathlib import Path
cfg = json.loads(Path(os.environ["WS_CONFIG"]).read_text())
args = sys.argv[1:]
with open(cfg["gh_calls"], "a") as log:
    log.write(json.dumps(args) + "\n")
assert args[:2] == ["pr", "view"], args
number = args[2]
repo = args[args.index("--repo") + 1]
prs = json.loads(Path(cfg["prs"]).read_text())
state = prs.get(repo + "#" + number)
if state is None:
    print("GraphQL: Could not resolve to a PullRequest", file=sys.stderr)
    sys.exit(1)
print(json.dumps({"state": state}))
'''


# --- the two stores ----------------------------------------------------------------------

class Stores:
    """Two stores (the city's and rig `rigb`), a PR table, and the fake binaries."""

    SCOPES = {"city": "zc", "rigb": "zr"}

    def __init__(self, root: Path, backend: str, template: Path | None):
        self.root = root
        self.backend = backend
        self.bin = root / "bin"
        self.bin.mkdir()
        self.prs = root / "prs.json"
        self.prs.write_text("{}")
        self.config = root / "config.json"
        cfg = {
            "backend": backend,
            "rigs": [{"name": "city-hq", "hq": True}, {"name": "rigb"}],
            "prefixes": {prefix: scope for scope, prefix in self.SCOPES.items()},
            "calls": str(root / "calls.log"),
            "mail": str(root / "mail.log"),
            "gh_calls": str(root / "gh.log"),
            "prs": str(self.prs),
            "state": str(root / "state.json"),
            "home": str(root / "home"),
            "beads_cli": beads_cli() or "",
            "stores": {},
        }
        for name in ("calls.log", "mail.log", "gh.log"):
            (root / name).write_text("")
        if backend == "real":
            for scope in self.SCOPES:
                shutil.copytree(template / scope, root / scope, symlinks=True)
                cfg["stores"][scope] = str(root / scope)
            shutil.copytree(template / "home", root / "home", symlinks=True)
        else:
            (root / "state.json").write_text(json.dumps(
                {"stores": {scope: {} for scope in self.SCOPES}, "writes": 0, "next": 1}))
        self.config.write_text(json.dumps(cfg))
        for name, body in (("gc", FAKE_GC), ("gh", FAKE_GH)):
            path = self.bin / name
            path.write_text(f"#!{sys.executable}\n" + body)
            path.chmod(0o755)

    # The store writes a test makes before a run go straight to the store.
    def _bd(self, scope: str, *args: str) -> str:
        env = {"PATH": os.environ["PATH"], "HOME": str(self.root / "home"), "BEADS_ACTOR": "zzworker"}
        result = subprocess.run([beads_cli(), *args], cwd=self.root / scope, env=env,
                                capture_output=True, text=True, check=True)
        return result.stdout

    def _state(self) -> dict:
        return json.loads((self.root / "state.json").read_text())

    def _save(self, state: dict) -> None:
        (self.root / "state.json").write_text(json.dumps(state))

    def ticket(self, scope: str, title: str, *, ephemeral: bool = False, **metadata: str) -> str:
        if self.backend == "real":
            extra = ["--ephemeral"] if ephemeral else []
            bead = json.loads(self._bd(scope, "create", title, "-t", "task", "-p", "2", *extra, "--json"))["id"]
            for key, value in metadata.items():
                self._bd(scope, "update", bead, "--set-metadata", f"{key}={value}")
            return bead
        state = self._state()
        bead = f"{self.SCOPES[scope]}-{state['next']:03d}"
        state["next"] += 1
        state["stores"][scope][bead] = {"id": bead, "title": title, "status": "open",
                                         "issue_type": "task", "metadata": dict(metadata), "deps": []}
        if ephemeral:
            state["stores"][scope][bead]["ephemeral"] = True
        self._save(state)
        return bead

    def gate(self, scope: str, blocks: str, kind: str = "human", await_id: str = "", title: str = "") -> str:
        if self.backend == "real":
            args = ["gate", "create", "--blocks", blocks, "--json"]
            if kind != "human":
                args += ["--type", kind]
            if await_id:
                args += ["--await-id", await_id]
            if title:
                args += ["--title", title]
            return json.loads(self._bd(scope, *args))["id"]
        state = self._state()
        gate = f"{self.SCOPES[scope]}-{state['next']:03d}"
        state["next"] += 1
        record = {"id": gate, "title": title or f"Gate: {kind} {await_id}".strip(), "status": "open",
                  "issue_type": "gate", "await_type": kind, "await_id": await_id}
        repo = state["stores"][scope][blocks]["metadata"].get("repo")
        if kind.startswith("gh:") and repo:
            record["metadata"] = {"repo": repo}
        state["stores"][scope][gate] = record
        state["stores"][scope][blocks]["deps"].append([gate, "blocks"])
        self._save(state)
        return gate

    def set_meta(self, scope: str, bead: str, key: str, value: str) -> None:
        if self.backend == "real":
            self._bd(scope, "update", bead, "--set-metadata", f"{key}={value}")
            return
        state = self._state()
        state["stores"][scope][bead].setdefault("metadata", {})[key] = value
        self._save(state)

    def blocked_by(self, scope: str, bead: str, blocker: str) -> None:
        """A plain `blocks` edge from a bead that is not a gate."""
        if self.backend == "real":
            self._bd(scope, "dep", "add", bead, blocker)
            return
        state = self._state()
        state["stores"][scope][bead]["deps"].append([blocker, "blocks"])
        self._save(state)

    def claim(self, scope: str, bead: str) -> None:
        if self.backend == "real":
            self._bd(scope, "update", bead, "--claim")
            return
        state = self._state()
        state["stores"][scope][bead]["status"] = "in_progress"
        state["stores"][scope][bead]["assignee"] = "zzworker"
        self._save(state)

    def read_calls(self) -> list[list[str]]:
        return [json.loads(line) for line in (self.root / "calls.log").read_text().splitlines()]

    def resolve(self, scope: str, gate: str) -> None:
        """Whoever answers a card or a mail resolves its gate."""
        if self.backend == "real":
            self._bd(scope, "gate", "resolve", gate, "--reason", "answered on the bead")
            return
        state = self._state()
        state["stores"][scope][gate]["status"] = "closed"
        self._save(state)

    def assign(self, scope: str, bead: str, who: str) -> None:
        if self.backend == "real":
            self._bd(scope, "update", bead, "--assignee", who)
            return
        state = self._state()
        state["stores"][scope][bead]["assignee"] = who
        self._save(state)

    def close(self, scope: str, bead: str) -> None:
        if self.backend == "real":
            self._bd(scope, "close", bead, "--reason", "done")
            return
        state = self._state()
        state["stores"][scope][bead]["status"] = "closed"
        self._save(state)

    def show(self, scope: str, bead: str) -> dict:
        if self.backend == "real":
            return json.loads(self._bd(scope, "show", bead, "--json"))[0]
        state = self._state()
        issue = dict(state["stores"][scope][bead])
        return issue

    def snapshot(self, scope: str, beads: list[str]) -> dict:
        keep = ("status", "metadata", "assignee", "close_reason", "updated_at", "closed_at")
        return {bead: {k: self.show(scope, bead).get(k) for k in keep} for bead in beads}

    def pr(self, number: int, state: str, repo: str = REPO) -> None:
        table = json.loads(self.prs.read_text())
        table[f"{repo}#{number}"] = state
        self.prs.write_text(json.dumps(table))

    def sweep(self, now: datetime = NOW, **extra: str) -> subprocess.CompletedProcess:
        env = {"PATH": f"{self.bin}{os.pathsep}{os.environ['PATH']}", "WS_CONFIG": str(self.config),
               "WAIT_SWEEP_NOW": str(int(now.timestamp())), "HOME": str(self.root / "home"), **extra}
        return subprocess.run([sys.executable, "-I", str(SCRIPT)], env=env, capture_output=True,
                              text=True, cwd=self.root, timeout=120)

    def mails(self) -> list[list[str]]:
        return [json.loads(line) for line in (self.root / "mail.log").read_text().splitlines()]

    def mail_through_real_gc(self, binary: str, env: dict[str, str]) -> None:
        """Hand every `gc mail send` to the real gc, with only the env given here."""
        cfg = json.loads(self.config.read_text())
        cfg["real_gc"] = {"bin": binary, "env": env}
        self.config.write_text(json.dumps(cfg))

    def gh_calls(self) -> list[list[str]]:
        return [json.loads(line) for line in (self.root / "gh.log").read_text().splitlines()]

    def blocked_by_open_gate(self, scope: str, bead: str) -> bool:
        record = self.show(scope, bead)
        if self.backend == "real":
            return any(dep.get("dependency_type") == "blocks" and dep.get("status") != "closed"
                       for dep in record.get("dependencies") or [])
        state = self._state()["stores"][scope]
        return any(kind == "blocks" and state[dep]["status"] != "closed" for dep, kind in record["deps"])

    def ready(self, scope: str) -> list[str]:
        """The ready list a pool's default demand query reads (route ignored here)."""
        if self.backend == "real":
            return [row["id"] for row in json.loads(self._bd(scope, "ready", "--json", "--limit", "0"))]
        state = self._state()["stores"][scope]
        return [bead for bead, issue in state.items()
                if issue["status"] == "open" and issue["issue_type"] != "gate"
                and not self.blocked_by_open_gate(scope, bead)]


def beads_cli() -> str | None:
    configured = os.environ.get("GC_TEST_BEADS_BIN")
    if not configured:
        return None
    return shutil.which(configured) or configured


@pytest.fixture(scope="session")
def real_template(tmp_path_factory) -> Path | None:
    cli = beads_cli()
    if cli is None:
        return None
    if not os.access(cli, os.X_OK):
        pytest.fail(f"GC_TEST_BEADS_BIN is not an executable file: {cli}")
    root = tmp_path_factory.mktemp("wait-sweep-template")
    home = root / "home"
    home.mkdir()
    env = {"PATH": os.environ["PATH"], "HOME": str(home), "BEADS_ACTOR": "zzworker"}
    for scope, prefix in Stores.SCOPES.items():
        store = root / scope
        store.mkdir()
        subprocess.run(["git", "init", "-q", "."], cwd=store, check=True)
        subprocess.run([cli, "init", "--prefix", prefix, "--quiet"], cwd=store, env=env,
                       check=True, capture_output=True)
        subprocess.run([cli, "metrics", "off"], cwd=store, env=env, capture_output=True)
    return root


@pytest.fixture(params=["real-store", "shaped-store"])
def stores(request, tmp_path, real_template) -> Stores:
    if request.param == "real-store":
        if real_template is None:
            pytest.skip("set GC_TEST_BEADS_BIN to run these cases on a real Beads store too")
        return Stores(tmp_path, "real", real_template)
    return Stores(tmp_path, "shaped", None)


def waiting_ticket(stores: Stores, scope: str, kind: str, await_id: str = "", title: str = "",
                   since: datetime = NOW - timedelta(hours=1), repo: str | None = REPO,
                   ephemeral: bool = False, routed: bool = True) -> tuple[str, str]:
    """A ticket given back to wait by the role's steps: repo first, then the gate, then the keys."""
    meta = {"gc.routed_to": "fixture/worker"} if routed else {}
    if kind == "gh:pr" and repo:
        meta["repo"] = repo
    bead = stores.ticket(scope, f"waits for {kind} {await_id}".strip(), ephemeral=ephemeral, **meta)
    gate = stores.gate(scope, bead, kind, await_id, title)
    stores.set_meta(scope, bead, "wait.gate", gate)
    stores.set_meta(scope, bead, "wait.since", stamp(since))
    return bead, gate


# --- the cases the ticket names ------------------------------------------------------------

def test_a_waiting_ticket_whose_pr_merged_is_unblocked(stores: Stores) -> None:
    stores.pr(143, "MERGED")
    bead, gate = waiting_ticket(stores, "rigb", "gh:pr", "143")
    assert bead not in stores.ready("rigb")
    result = stores.sweep()
    assert result.returncode == 0, result.stderr
    assert stores.show("rigb", gate)["status"] == "closed"
    assert not stores.blocked_by_open_gate("rigb", bead)
    assert bead in stores.ready("rigb")
    assert f"resolved gate {gate}" in result.stdout
    assert stores.mails() == []
    # The ticket itself is not written: its next session ends the wait.
    assert stores.show("rigb", bead)["status"] == "open"
    assert "wait.missed_at" not in (stores.show("rigb", bead).get("metadata") or {})


def test_a_waiting_ticket_whose_pr_is_open_stays_blocked(stores: Stores) -> None:
    stores.pr(139, "OPEN")
    bead, gate = waiting_ticket(stores, "rigb", "gh:pr", "139")
    before = stores.snapshot("rigb", [bead, gate])
    result = stores.sweep()
    assert result.returncode == 0, result.stderr
    assert stores.blocked_by_open_gate("rigb", bead)
    assert bead not in stores.ready("rigb")
    assert stores.snapshot("rigb", [bead, gate]) == before
    assert f"{bead}: waits, pr {REPO}#139 is open" in result.stdout
    assert stores.mails() == []


@pytest.mark.parametrize("shape", ["no repository", "gate not blocking", "no such gate", "a blocker, not a gate"])
def test_a_waiting_ticket_that_names_no_event_is_reported_and_left_blocked(stores: Stores, shape: str) -> None:
    if shape == "no repository":
        bead, gate = waiting_ticket(stores, "rigb", "gh:pr", "143", repo=None)
        stores.pr(143, "MERGED")
        blocking = gate
    else:
        bead, blocking = waiting_ticket(stores, "rigb", "human", title="waits for card 7")
        other = stores.ticket("rigb", "an unrelated ticket")
        if shape == "gate not blocking":
            named = stores.gate("rigb", other, "human")
        elif shape == "a blocker, not a gate":
            # wait.gate names a ticket that blocks the bead: an edge, but no gate and no event.
            stores.blocked_by("rigb", bead, other)
            named = other
        else:
            named = "zr-nosuch"
        stores.set_meta("rigb", bead, "wait.gate", named)
    result = stores.sweep()
    assert result.returncode == 0, result.stderr
    assert stores.show("rigb", blocking)["status"] == "open"
    assert stores.blocked_by_open_gate("rigb", bead)
    assert stores.gh_calls() == []
    mails = stores.mails()
    assert len(mails) == 1 and mails[0][0] == "mayor"
    subject = mails[0][mails[0].index("-s") + 1]
    assert bead in subject
    assert ("names no" in subject) or ("does not name a gate" in subject)
    assert "wait.missed_at" in stores.show("rigb", bead)["metadata"]


def test_a_ticket_that_does_not_wait_is_never_touched(stores: Stores) -> None:
    stores.pr(143, "MERGED")
    # Routed, blocked by a merged PR's gate, overdue by any clock, but never given back to wait.
    bead = stores.ticket("rigb", "blocked, not waiting", repo=REPO, **{"gc.routed_to": "fixture/worker"})
    gate = stores.gate("rigb", bead, "gh:pr", "143")
    card = stores.ticket("city", "blocked on a card, not waiting", **{"gc.routed_to": "fixture/worker"})
    card_gate = stores.gate("city", card, "human", title="CARD WAIT")
    before = (stores.snapshot("rigb", [bead, gate]), stores.snapshot("city", [card, card_gate]))
    result = stores.sweep(NOW + timedelta(days=30))
    assert result.returncode == 0, result.stderr
    assert (stores.snapshot("rigb", [bead, gate]), stores.snapshot("city", [card, card_gate])) == before
    assert stores.gh_calls() == []
    assert stores.mails() == []
    assert result.stdout == ""
    # Not even read: the only store calls are the lists filtered on wait.gate.
    bd_calls = [call for call in stores.read_calls() if call and call[0] == "bd"]
    assert bd_calls and all(call[1] == "list" and "wait.gate" in call for call in bd_calls), bd_calls


def test_a_bead_still_in_progress_is_never_touched(stores: Stores) -> None:
    # A worker between steps (c) and (d): the gate blocks the bead and the keys are set,
    # but the bead is still in progress under its claim. The sweep runs now, with a list
    # read before that status, and must leave the bead to its worker.
    stores.pr(143, "MERGED")
    bead = stores.ticket("rigb", "mid hand-back", repo=REPO, **{"gc.routed_to": "fixture/worker"})
    stores.claim("rigb", bead)
    gate = stores.gate("rigb", bead, "gh:pr", "143")
    stores.set_meta("rigb", bead, "wait.gate", gate)
    stores.set_meta("rigb", bead, "wait.since", stamp(NOW - timedelta(days=2)))
    before = stores.snapshot("rigb", [bead, gate])
    result = stores.sweep(WS_STALE_LIST="1")
    assert result.returncode == 0, result.stderr
    assert stores.snapshot("rigb", [bead, gate]) == before
    assert stores.gh_calls() == []
    assert stores.mails() == []


def test_a_second_run_changes_nothing(stores: Stores) -> None:
    stores.pr(143, "MERGED")
    stores.pr(139, "OPEN")
    merged, merged_gate = waiting_ticket(stores, "rigb", "gh:pr", "143")
    still, still_gate = waiting_ticket(stores, "rigb", "gh:pr", "139")
    late, late_gate = waiting_ticket(stores, "city", "human", title="waits for card 9",
                                     since=NOW - timedelta(hours=30))
    first = stores.sweep()
    assert first.returncode == 0, first.stderr
    beads = {"rigb": [merged, merged_gate, still, still_gate], "city": [late, late_gate]}
    after_first = {scope: stores.snapshot(scope, ids) for scope, ids in beads.items()}
    mails_first = stores.mails()
    assert len(mails_first) == 1
    second = stores.sweep(NOW + timedelta(minutes=2))
    assert second.returncode == 0, second.stderr
    assert {scope: stores.snapshot(scope, ids) for scope, ids in beads.items()} == after_first
    assert stores.mails() == mails_first
    assert f"{merged}: gate {merged_gate} is already closed" in second.stdout
    assert f"{late}: " in second.stdout and "already mailed at" in second.stdout


def test_a_waiting_ticket_past_the_limit_is_mailed_once_and_not_twice(stores: Stores) -> None:
    late, late_gate = waiting_ticket(stores, "rigb", "human", title='waits for mail "ruling on X"',
                                     since=NOW - timedelta(hours=24, minutes=1))
    young, _ = waiting_ticket(stores, "rigb", "human", title="waits for card 3",
                              since=NOW - timedelta(hours=23))
    first = stores.sweep()
    assert first.returncode == 0, first.stderr
    mails = stores.mails()
    assert len(mails) == 1
    recipient, rest = mails[0][0], mails[0][1:]
    assert recipient == "mayor"
    assert late in rest[rest.index("-s") + 1]
    assert young not in json.dumps(mails)
    assert stores.show("rigb", late)["metadata"]["wait.missed_at"] == stamp(NOW)
    assert stores.show("rigb", late_gate)["status"] == "open"
    second = stores.sweep(NOW + timedelta(hours=5))
    assert second.returncode == 0, second.stderr
    # The young one crossed the limit since; the late one is not mailed again.
    mails = stores.mails()
    assert len(mails) == 2
    assert young in mails[1][mails[1].index("-s") + 1]
    assert late not in mails[1][mails[1].index("-s") + 1]


# --- the other events and failures --------------------------------------------------------

def test_a_ticket_close_in_another_store_ends_a_bead_wait(stores: Stores) -> None:
    awaited = stores.ticket("city", "the awaited ticket")
    bead, gate = waiting_ticket(stores, "rigb", "bead", awaited)
    first = stores.sweep()
    assert first.returncode == 0, first.stderr
    assert stores.show("rigb", gate)["status"] == "open"
    stores.close("city", awaited)
    second = stores.sweep()
    assert second.returncode == 0, second.stderr
    assert stores.show("rigb", gate)["status"] == "closed"
    assert bead in stores.ready("rigb")
    assert f"ticket {awaited} closed; resolved gate {gate}" in second.stdout


def test_a_pr_closed_without_a_merge_is_mailed_once_and_left_blocked(stores: Stores) -> None:
    stores.pr(150, "CLOSED")
    bead, gate = waiting_ticket(stores, "rigb", "gh:pr", "150")
    assert stores.sweep().returncode == 0
    assert stores.sweep().returncode == 0
    assert stores.show("rigb", gate)["status"] == "open"
    mails = stores.mails()
    assert len(mails) == 1
    assert "closed without a merge" in mails[0][mails[0].index("-s") + 1]


def test_an_unreadable_event_past_24_hours_is_mailed_once_and_left_blocked(stores: Stores) -> None:
    # gh cannot read the PR (a mistyped number, expired auth): the age is read first, so a
    # wait three days old is mailed once naming the read error; nothing is resolved, and the
    # run still exits 1 so the controller logs the failure.
    bead, gate = waiting_ticket(stores, "rigb", "gh:pr", "404", since=NOW - timedelta(days=3))
    first = stores.sweep()
    assert first.returncode == 1
    assert f"{bead}: gh pr view 404" in first.stderr
    assert stores.show("rigb", gate)["status"] == "open"
    mails = stores.mails()
    assert len(mails) == 1 and mails[0][0] == "mayor"
    subject = mails[0][mails[0].index("-s") + 1]
    assert bead in subject and "could not be read" in subject and "gh pr view 404" in subject
    assert stores.show("rigb", bead)["metadata"]["wait.missed_at"] == stamp(NOW)
    second = stores.sweep(NOW + timedelta(minutes=2))
    assert second.returncode == 1
    assert f"{bead}: gh pr view 404" in second.stderr
    assert stores.mails() == mails
    assert stores.show("rigb", gate)["status"] == "open"


def test_an_unreadable_event_under_24_hours_is_not_mailed(stores: Stores) -> None:
    bead, gate = waiting_ticket(stores, "rigb", "gh:pr", "404", since=NOW - timedelta(hours=23))
    result = stores.sweep()
    assert result.returncode == 1
    assert f"{bead}: gh pr view 404" in result.stderr
    assert stores.show("rigb", gate)["status"] == "open"
    assert stores.mails() == []
    assert "wait.missed_at" not in (stores.show("rigb", bead).get("metadata") or {})


@pytest.mark.parametrize("owner", ["no assignee and no route", "an assignee, no route", "a route, no assignee"])
def test_an_unrouted_bead_whose_gate_closed_is_mailed_once(stores: Stores, owner: str) -> None:
    # A bead given back with no gc.routed_to: once its gate closes no pool takes it up, and gc
    # releases only a routed bead's stale assignee, so a kept assignee does not end the wait
    # either. The sweep tells the mayor once, whatever the assignee, instead of logging it
    # forever. A routed bead is left to its next session, as before.
    bead, gate = waiting_ticket(stores, "rigb", "human", title="waits for card 4",
                                routed=owner == "a route, no assignee")
    if owner == "an assignee, no route":
        stores.assign("rigb", bead, "fixture-session")
    stores.resolve("rigb", gate)
    first = stores.sweep()
    assert first.returncode == 0, first.stderr
    second = stores.sweep(NOW + timedelta(minutes=2))
    assert second.returncode == 0, second.stderr
    mails = stores.mails()
    if owner == "a route, no assignee":
        assert mails == []
        assert f"{bead}: gate {gate} is already closed; its next session ends the wait" in second.stdout
        return
    assert len(mails) == 1 and mails[0][0] == "mayor"
    subject = mails[0][mails[0].index("-s") + 1]
    assert bead in subject and "no gc.routed_to" in subject
    assert stores.show("rigb", bead)["metadata"]["wait.missed_at"] == stamp(NOW)
    assert "already mailed at" in second.stdout
    assert stores.show("rigb", bead)["status"] == "open"


def test_an_ephemeral_waiting_ticket_whose_pr_merged_is_unblocked(stores: Stores) -> None:
    # A waiting bead in bd's ephemeral (wisp) plane is still a waiting bead: bd's list hides
    # those rows unless asked, so the sweep must ask for them.
    stores.pr(143, "MERGED")
    bead, gate = waiting_ticket(stores, "rigb", "gh:pr", "143", ephemeral=True)
    result = stores.sweep()
    assert result.returncode == 0, result.stderr
    assert f"{bead}: pr {REPO}#143 merged; resolved gate {gate}" in result.stdout
    assert stores.show("rigb", gate)["status"] == "closed"
    assert not stores.blocked_by_open_gate("rigb", bead)


def test_a_missing_gh_fails_its_bead_and_the_run_goes_on(stores: Stores) -> None:
    # gh is not on the order's PATH: that PR wait fails and is counted, and the beads and
    # stores after it are still swept (the city store is swept before the rig's).
    bead, gate = waiting_ticket(stores, "city", "gh:pr", "143")
    late, _ = waiting_ticket(stores, "rigb", "human", title="waits for card 2",
                             since=NOW - timedelta(days=2))
    result = stores.sweep(GH_BIN=str(stores.root / "no-such-gh"))
    assert result.returncode == 1
    assert "Traceback" not in result.stderr
    assert f"wait-sweep: city: {bead}: " in result.stderr and "no-such-gh" in result.stderr
    assert stores.show("city", gate)["status"] == "open"
    mails = stores.mails()
    assert len(mails) == 1 and late in mails[0][mails[0].index("-s") + 1]


def test_a_failed_miss_mail_is_not_recorded_and_fails_the_run(stores: Stores) -> None:
    late, _ = waiting_ticket(stores, "rigb", "human", title="waits for card 1",
                             since=NOW - timedelta(days=2))
    result = stores.sweep(WS_MAIL_EXIT="1")
    assert result.returncode == 1
    assert "gc mail send mayor" in result.stderr
    assert "wait.missed_at" not in stores.show("rigb", late)["metadata"]


# --- the miss mail against the real gc's sender rule ----------------------------------------

# The only GC_ values the real gc gets: the scratch city's, as gc's own mail testscript sets them.
SCRATCH_GC_KEYS = {"GC_HOME", "GC_CITY", "GC_BEADS", "GC_DOLT", "GC_SESSION"}


@pytest.fixture
def scratch_city(tmp_path) -> tuple[str, dict[str, str], Path]:
    """A city the real gc (GC_TEST_BIN) makes for the test: a file store and a mayor, no controller."""
    configured = os.environ.get("GC_TEST_BIN")
    if not configured:
        pytest.skip("set GC_TEST_BIN to send the miss mail through the real gc")
    binary = shutil.which(configured) or configured
    if not os.access(binary, os.X_OK):
        pytest.fail(f"GC_TEST_BIN is not an executable file: {binary}")
    root = tmp_path / "scratch-gc"
    city = root / "city"
    for name in ("home", "gc-home"):
        (root / name).mkdir(parents=True)
    # Built from nothing: no value of the outer environment but PATH reaches the real gc.
    env = {"PATH": os.environ["PATH"], "HOME": str(root / "home"), "GC_HOME": str(root / "gc-home"),
           "GC_CITY": str(city), "GC_BEADS": "file", "GC_DOLT": "skip", "GC_SESSION": "fake"}
    made = subprocess.run([binary, "init", "--template", "minimal", "--default-provider", "claude",
                           "--no-start", "--skip-provider-readiness", str(city)],
                          env=env, capture_output=True, text=True, timeout=120)
    assert (city / ".gc" / "beads.json").is_file(), made.stdout + made.stderr
    return binary, env, city


def test_the_miss_mail_reaches_a_real_gc_mayor(tmp_path, scratch_city) -> None:
    # The sweep's own argv (its sender, --dedup, -s and -m), sent by the real gc in a scratch
    # city: gc takes only "human", "controller" or a real session, target or mailbox as --from.
    binary, env, city = scratch_city
    assert {key for key in env if key.startswith("GC_")} == SCRATCH_GC_KEYS
    (tmp_path / "store").mkdir()
    stores = Stores(tmp_path / "store", "shaped", None)
    stores.mail_through_real_gc(binary, env)
    late, gate = waiting_ticket(stores, "rigb", "human", title="waits for card 5",
                                since=NOW - timedelta(days=2))

    def inbox() -> list[dict]:
        read = subprocess.run([binary, "mail", "inbox", "mayor", "--json"], env=env,
                              capture_output=True, text=True, timeout=60)
        assert read.returncode == 0, read.stderr
        return json.loads(read.stdout)["messages"]

    first = stores.sweep()
    assert first.returncode == 0, first.stderr
    messages = inbox()
    assert len(messages) == 1
    assert messages[0]["from"] == "controller"
    assert late in messages[0]["subject"] and messages[0]["to"] == "mayor"
    # It landed in the scratch city's own store, and the bead records the mail.
    assert late in (city / ".gc" / "beads.json").read_text()
    assert stores.show("rigb", late)["metadata"]["wait.missed_at"] == stamp(NOW)
    assert stores.show("rigb", gate)["status"] == "open"
    second = stores.sweep(NOW + timedelta(minutes=2))
    assert second.returncode == 0, second.stderr
    assert len(inbox()) == 1


# --- the order ------------------------------------------------------------------------------

def test_the_order_runs_the_script_once_per_city_on_a_cooldown() -> None:
    import tomllib
    order = tomllib.loads(ORDER.read_text(encoding="utf-8"))["order"]
    assert order["scope"] == "city"
    assert order["trigger"] == "cooldown"
    assert order["interval"] == "2m"
    assert order["exec"] == 'python3 -I "$PACK_DIR/assets/scripts/wait_sweep.py"'
    assert "timeout" in order


def test_the_script_never_writes_gcs_own_park_keys() -> None:
    text = SCRIPT.read_text(encoding="utf-8")
    for key in ("gc.parked_at", "gc.park_reason", "gc.park_failures", "gc.start_backoff_until"):
        assert key not in text
