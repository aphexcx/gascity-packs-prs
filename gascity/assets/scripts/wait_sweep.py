#!/usr/bin/env python3
"""wait-sweep: end a waiting bead's wait when its event came.

A worker whose only next step is an event that is not its to make gives its
bead back open with one gate that blocks it, and stamps the bead with
`wait.gate` (that gate's id) and `wait.since` (UTC, RFC 3339). See the
`waits` paragraph of the `gc-role-worker` fragment and the README, Waiting
beads.

Each run reads the city store and every rig's store for open beads that carry
`wait.gate`, and for each one:

* reads the gate `wait.gate` names, only when it is a gate that blocks the bead;
* resolves that gate when its event came: a `gh:pr` gate whose PR merged, or a
  `bead` gate whose ticket closed;
* mails the mayor once about a bead still waiting 24 hours after `wait.since`,
  one whose PR closed without a merge, one that names no event this sweep
  can check, or one whose gate closed while it has no `gc.routed_to` (no pool
  takes it up, whatever its assignee), and records that mail in
  `wait.missed_at` so no later run sends another.

It writes nothing else: a bead without `wait.gate` is never read, and a human
gate (a card or a mail) is closed by whoever answers the card or the mail.
Read failures are printed and make the run exit 1, so the controller logs
them; they never count as an event. The age is read before the event, so a
bead whose event cannot be read is still mailed once 24 hours after
`wait.since`, naming the read error.
"""

from __future__ import annotations

from datetime import datetime, timedelta, timezone
import json
import os
import re
import subprocess
import sys

GC_BIN = os.environ.get("GC_BIN") or "gc"
GH_BIN = os.environ.get("GH_BIN") or "gh"
RECIPIENT = "mayor"
LIMIT = timedelta(hours=24)
KEY_GATE = "wait.gate"
KEY_SINCE = "wait.since"
KEY_MISSED = "wait.missed_at"
KEY_ROUTE = "gc.routed_to"
REPO = re.compile(r"^(?:[A-Za-z0-9._-]+/)?[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$")
PR_NUMBER = re.compile(r"^[1-9][0-9]*$")


class ReadFailed(Exception):
    """A store, GitHub or mail call failed; the bead is left as it is."""


def now() -> datetime:
    fixed = os.environ.get("WAIT_SWEEP_NOW")
    if fixed:
        return datetime.fromtimestamp(int(fixed), tz=timezone.utc)
    return datetime.now(timezone.utc)


def stamp(moment: datetime) -> str:
    return moment.astimezone(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def parse_time(value: object) -> datetime | None:
    if not isinstance(value, str) or not value:
        return None
    try:
        moment = datetime.fromisoformat(value.replace("Z", "+00:00"))
    except ValueError:
        return None
    if moment.tzinfo is None:
        return None
    return moment


def run(argv: list[str]) -> subprocess.CompletedProcess:
    return subprocess.run(argv, capture_output=True, text=True, stdin=subprocess.DEVNULL)


def gc_bd(scope: str | None, *args: str) -> subprocess.CompletedProcess:
    rig = ["--rig", scope] if scope else []
    return run([GC_BIN, "bd", *args, *rig])


def read_json(scope: str | None, *args: str):
    result = gc_bd(scope, *args, "--json")
    if result.returncode != 0:
        raise ReadFailed(f"gc bd {' '.join(args)}: exit {result.returncode}: {result.stderr.strip()[:300]}")
    try:
        return json.loads(result.stdout)
    except ValueError as error:
        raise ReadFailed(f"gc bd {' '.join(args)}: unreadable JSON: {error}") from None


def show(scope: str | None, bead_id: str) -> dict:
    data = read_json(scope, "show", bead_id)
    rows = data if isinstance(data, list) else [data]
    for row in rows:
        if isinstance(row, dict) and row.get("id") == bead_id:
            return row
    raise ReadFailed(f"gc bd show {bead_id}: no record with that id")


def scopes() -> list[str | None]:
    """The city store (None) and each rig that is not the city's own."""
    result = run([GC_BIN, "rig", "list", "--json"])
    if result.returncode != 0:
        raise ReadFailed(f"gc rig list: exit {result.returncode}: {result.stderr.strip()[:300]}")
    try:
        rigs = json.loads(result.stdout).get("rigs") or []
    except (ValueError, AttributeError) as error:
        raise ReadFailed(f"gc rig list: unreadable JSON: {error}") from None
    names = [rig["name"] for rig in rigs
             if isinstance(rig, dict) and rig.get("hq") is not True and isinstance(rig.get("name"), str)]
    return [None, *names]


def waiting(scope: str | None) -> list[dict]:
    rows = read_json(scope, "list", "--has-metadata-key", KEY_GATE, "--status", "open", "--limit", "0", "--include-ephemeral")
    if not isinstance(rows, list):
        raise ReadFailed("gc bd list: expected a JSON array")
    return [row for row in rows if isinstance(row, dict) and isinstance(row.get("id"), str)]


def blocking_gate(bead: dict, gate_id: str) -> dict | None:
    for dep in bead.get("dependencies") or []:
        if (isinstance(dep, dict) and dep.get("id") == gate_id
                and dep.get("dependency_type") == "blocks" and dep.get("issue_type") == "gate"):
            return dep
    return None


def pr_state(repo: str, number: str) -> str:
    result = run([GH_BIN, "pr", "view", number, "--repo", repo, "--json", "state"])
    if result.returncode != 0:
        raise ReadFailed(f"gh pr view {number} --repo {repo}: exit {result.returncode}: {result.stderr.strip()[:300]}")
    try:
        state = json.loads(result.stdout).get("state")
    except (ValueError, AttributeError) as error:
        raise ReadFailed(f"gh pr view {number}: unreadable JSON: {error}") from None
    if not isinstance(state, str):
        raise ReadFailed(f"gh pr view {number}: no state")
    return state


def verdict(scope: str | None, bead: dict, gate: dict | None) -> tuple[str, str]:
    """One decision per bead: (came|waits|miss|no-event|closed, words for the mail and log)."""
    if gate is None:
        return "no-event", f"{KEY_GATE} does not name a gate that blocks it"
    if gate.get("status") == "closed":
        return "closed", f"gate {gate['id']} is already closed"
    kind = gate.get("await_type") or ""
    await_id = str(gate.get("await_id") or "")
    if kind == "gh:pr":
        repo = (gate.get("metadata") or {}).get("repo") or (bead.get("metadata") or {}).get("repo") or ""
        if not PR_NUMBER.match(await_id) or not isinstance(repo, str) or not REPO.match(repo):
            return "no-event", f"gh:pr gate {gate['id']} names no PR number and repository"
        event = f"pr {repo}#{await_id}"
        state = pr_state(repo, await_id)
        if state == "MERGED":
            return "came", f"{event} merged"
        if state == "CLOSED":
            return "miss", f"{event} closed without a merge"
        return "waits", f"{event} is {state.lower()}"
    if kind == "bead":
        if not await_id:
            return "no-event", f"bead gate {gate['id']} names no ticket"
        target = show(None, await_id)
        if target.get("status") == "closed":
            return "came", f"ticket {await_id} closed"
        return "waits", f"ticket {await_id} is {target.get('status')}"
    if kind in ("", "human"):
        return "waits", f"human gate {gate['id']} ({gate.get('title') or 'untitled'})"
    return "waits", f"{kind} gate {gate['id']}, left to its own sweep"


def mail_once(scope: str | None, bead: dict, reason: str, moment: datetime, step: str | None = None) -> str:
    bead_id = bead["id"]
    since = (bead.get("metadata") or {}).get(KEY_SINCE) or "unknown"
    where = f" in rig {scope}" if scope else ""
    subject = f"[wait-sweep] {bead_id} waits: {reason}"[:300]
    body = (f"Bead {bead_id}{where} was given back to wait at {since} and still waits: {reason}.\n"
            f"Its newest WAITS comment names the event and the next step "
            f"(gc bd show {bead_id} --include-comments). "
            + (step or "To end the wait by hand, resolve its gate: "
               f"gc bd gate resolve {(bead.get('metadata') or {}).get(KEY_GATE)}.") + "\n"
            f"This sweep mails once per wait; {KEY_MISSED} on the bead records this mail.")
    sent = run([GC_BIN, "mail", "send", RECIPIENT, "--from", "controller",
                "--dedup", f"wait-sweep:{bead_id}:{since}", "-s", subject, "-m", body])
    if sent.returncode != 0:
        raise ReadFailed(f"gc mail send {RECIPIENT} for {bead_id}: exit {sent.returncode}: {sent.stderr.strip()[:300]}")
    marked = gc_bd(scope, "update", bead_id, "--set-metadata", f"{KEY_MISSED}={stamp(moment)}")
    if marked.returncode != 0:
        raise ReadFailed(f"mailed {RECIPIENT} about {bead_id} but could not set {KEY_MISSED}: {marked.stderr.strip()[:300]}")
    return f"mailed {RECIPIENT} once"


def sweep_bead(scope: str | None, listed: dict, moment: datetime) -> str:
    bead_id = listed["id"]
    bead = show(scope, bead_id)
    meta = bead.get("metadata") or {}
    if bead.get("status") != "open" or not meta.get(KEY_GATE):
        return f"{bead_id}: no longer waits, left as it is"
    gate_id = str(meta[KEY_GATE])
    # The age is read before the event, so an event that cannot be read still gets its mail.
    since = parse_time(meta.get(KEY_SINCE))
    overdue = since is None or moment - since >= LIMIT
    try:
        decision, words = verdict(scope, bead, blocking_gate(bead, gate_id))
    except ReadFailed as error:
        if not overdue:
            raise
        if meta.get(KEY_MISSED):
            raise ReadFailed(f"{error}; already mailed at {meta[KEY_MISSED]}") from None
        mailed = mail_once(scope, bead, f"its event could not be read: {error}", moment)
        raise ReadFailed(f"{error}; {mailed}") from None
    if decision == "came":
        resolved = gc_bd(scope, "gate", "resolve", gate_id, "--reason", f"wait-sweep: {words}")
        if resolved.returncode != 0:
            raise ReadFailed(f"gc bd gate resolve {gate_id}: exit {resolved.returncode}: {resolved.stderr.strip()[:300]}")
        return f"{bead_id}: {words}; resolved gate {gate_id}"
    if decision == "closed":
        if meta.get(KEY_ROUTE):
            return f"{bead_id}: {words}; its next session ends the wait"
        # No route: no pool takes it up, and gc releases only a routed bead's stale
        # assignee, so whatever its assignee, tell the mayor once.
        reason = f"{words}, and it has no {KEY_ROUTE}, so no pool takes it up"
        if meta.get(KEY_MISSED):
            return f"{bead_id}: {reason}; already mailed at {meta[KEY_MISSED]}"
        step = (f"Give it an owner that will take it up (gc bd update {bead_id} --assignee <session>) "
                f"or set {KEY_ROUTE} to the route that should take it.")
        return f"{bead_id}: {reason}; {mail_once(scope, bead, reason, moment, step)}"
    if decision in ("miss", "no-event") or overdue:
        reason = words if decision != "waits" else (
            f"{words}, past 24 hours" if since is not None else f"{words}, and {KEY_SINCE} is missing or unreadable")
        if meta.get(KEY_MISSED):
            return f"{bead_id}: {reason}; already mailed at {meta[KEY_MISSED]}"
        return f"{bead_id}: {reason}; {mail_once(scope, bead, reason, moment)}"
    return f"{bead_id}: waits, {words}"


def main(argv: list[str]) -> int:
    if argv[1:]:
        print("usage: wait_sweep.py", file=sys.stderr)
        return 2
    moment = now()
    failures = 0
    try:
        all_scopes = scopes()
    except ReadFailed as error:
        print(f"wait-sweep: {error}", file=sys.stderr)
        return 1
    for scope in all_scopes:
        label = scope or "city"
        try:
            rows = waiting(scope)
        except ReadFailed as error:
            print(f"wait-sweep: {label}: {error}", file=sys.stderr)
            failures += 1
            continue
        for row in rows:
            try:
                print(f"wait-sweep: {label}: {sweep_bead(scope, row, moment)}")
            except (ReadFailed, OSError) as error:
                print(f"wait-sweep: {label}: {row['id']}: {error}", file=sys.stderr)
                failures += 1
    return 1 if failures else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
