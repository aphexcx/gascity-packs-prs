#!/usr/bin/env python3
"""profile_collect.py — assemble a formula-run profile capture from durable sources.

Retroactive: works on any workflow root bead id, including runs that crashed
or were never marked for profiling. Every source is read-only; failures are
recorded in the manifest and not fatal, save those of the rig lookup and the
bead store, without which there is no run to profile.

Usage:
  profile_collect.py <root-bead-id> [--rig <name|path>] [--city <path>] [--out <dir>]

Env (provided by the gc pack-command harness):
  GC_CITY_PATH    city directory (fallback for --city)
  GC_FRONT_SCOPE  lists "rig" when gc kept a --rig from in front of the command;
                  GC_RIG is then its name (fallback for --rig)
  GC_RIG_ROOT     rig directory (the next fallback, before the working folder)

Output: <city>/.gc/runtime/profiles/<root-id>/ with manifest.json,
beads.json, session-beads.json, events.window.jsonl.gz, transcripts/*.jsonl.gz,
usage.window.jsonl, formula-provenance.json, git.json.

Capture schema: gc.profile.capture.v1
"""
import argparse
import glob
import gzip
import hashlib
import json
import os
import re
import shutil
import subprocess
import sys
from datetime import datetime, timedelta, timezone

SCHEMA = "gc.profile.capture.v1"
WINDOW_MARGIN_S = 120

# Metadata keys whose values link a bead into a run's closure.
# gc.var.convoy_id matters because gc.input_convoy_id gets repointed as a
# build progresses (e.g. to the implementation convoy) — the launch-time
# input convoy survives only in the runtime vars.
LINK_KEYS = (
    "gc.root_bead_id", "gc.parent_bead_id", "gc.source_bead_id",
    "gc.drain_control_id", "gc.drain_member_id", "gc.input_convoy_id",
    "gc.var.convoy_id", "gc.var.issue",
)


def parse_ts(s):
    if not s:
        return None
    try:
        return datetime.fromisoformat(s.replace("Z", "+00:00")).astimezone(timezone.utc)
    except ValueError:
        return None


def run_json(cmd, cwd=None):
    out = subprocess.run(cmd, cwd=cwd, capture_output=True, text=True, timeout=300)
    if out.returncode != 0:
        raise RuntimeError(f"{' '.join(cmd)} failed: {out.stderr.strip()[:400]}")
    return json.loads(out.stdout)


def bd_json(args, cwd):
    """Read a bead store through `gc bd`.

    Bare `bd` would bypass store-aware routing (and the repo gate that enforces
    it), so every read goes through gc. The arguments name the store, with
    --city for the city's own and --city and --rig for a rig's: without them
    gc bd takes the store that GC_RIG or the folder points to.
    """
    return run_json(["gc", "bd", *args], cwd)


def one_line(text):
    return " ".join(str(text).split())[:400]


def list_rigs(city):
    """The rigs of the city that have a folder here, as rows of name and path."""
    try:
        answer = run_json(["gc", "--city", city, "rig", "list", "--json"])
    except ValueError as e:
        raise SystemExit(f"cannot read the rigs of {city}: gc rig list --json is not JSON: {one_line(e)}")
    except (OSError, RuntimeError, subprocess.SubprocessError) as e:
        raise SystemExit(f"cannot read the rigs of {city}: {one_line(e)}")
    rows = answer.get("rigs") if isinstance(answer, dict) else None
    if not isinstance(rows, list):
        raise SystemExit(f"cannot read the rigs of {city}: gc rig list --json has no list of rigs")
    return [r for r in rows if isinstance(r, dict) and not r.get("hq")
            and isinstance(r.get("path"), str) and os.path.isdir(r["path"])]


def find_rig(given, city):
    """The rig to profile, as (folder, name, asked): `gc bd --rig` takes a name alone.

    `given` is a rig's name or a folder, in the order gc tries them. Without it
    the rig is the one that gc says stood in front of the command (GC_RIG, when
    GC_FRONT_SCOPE lists a rig), then the one of GC_RIG_ROOT, and then the one of
    the working folder. A GC_RIG_ROOT that is no rig of this city was left by
    another one and is passed over. The name is None for a folder that belongs to
    no rig of the city.

    `asked` is the folder that led to the rig. It may be a checkout of its own
    inside the rig's folder, so the Git history is read there.
    """
    rigs = list_rigs(city)

    def holder(folder):
        """The deepest rig that holds the folder."""
        here = os.path.realpath(folder)
        while True:
            for r in rigs:
                if os.path.samefile(here, r["path"]):
                    return r
            if here == os.path.dirname(here):
                return None
            here = os.path.dirname(here)

    def rig_of(folder):
        """The rig that holds the folder, or the checkout it is a git worktree of."""
        rig = holder(folder)
        if rig or os.path.samefile(folder, city):
            return rig
        unknown = f"cannot tell whether {folder} is a git worktree of a rig"
        try:
            git = subprocess.run(["git", "-C", folder, "rev-parse", "--git-common-dir"],
                                 env={**os.environ, "LC_ALL": "C"}, capture_output=True, text=True, timeout=60)
        except (OSError, subprocess.SubprocessError) as e:
            raise SystemExit(f"{unknown}: {one_line(e)}")
        if git.returncode != 0:
            if git.stderr.startswith("fatal: not a git repository (or any "):
                return None
            raise SystemExit(f"{unknown}: {one_line(git.stderr)}")
        return holder(os.path.dirname(os.path.realpath(os.path.join(folder, git.stdout.strip()))))

    if not given and "rig" in os.environ.get("GC_FRONT_SCOPE", "").split(","):
        given = os.environ.get("GC_RIG", "")
    root = os.environ.get("GC_RIG_ROOT", "")
    rig = next((r for r in rigs if r.get("name") == given), None) if given else None
    if rig:
        asked = rig["path"]
    elif given:
        if not os.path.isdir(given):
            raise SystemExit(f"--rig {given}: no such folder, and no rig of {city} with that name has a folder here")
        asked, rig = given, rig_of(given)
    elif os.path.isdir(root) and (rig := rig_of(root)):
        asked = root
    else:
        try:
            asked = os.getcwd()
        except OSError:
            raise SystemExit("cannot tell which rig is meant: there is no --rig, and the working folder is gone")
        rig = rig_of(asked)
    if not rig:
        return os.path.abspath(asked), None, os.path.realpath(asked)
    if not isinstance(rig.get("name"), str) or not rig["name"]:
        raise SystemExit(f"cannot read the rigs of {city}: gc rig list --json has no name for the rig at {rig['path']}")
    return rig["path"], rig["name"], os.path.realpath(asked)


def closure(all_beads, root_id, store="rig store"):
    """Beads reachable from root via linkage metadata or dependency edges.

    Two kinds of reach. A bead that names a member of the run (linkage metadata
    pointing at it, or a dependency on it) is IN the run's hierarchy and is
    expanded from in turn: steps, children, a child run sourced from one of
    this run's own beads. A bead a member names OUT of the hierarchy (the
    source issue a run was cut from, an input convoy, a dependency) is captured
    as context but is a leaf: nothing is expanded from it. Expanding from it
    followed run A -> shared source issue -> run B -> B's steps, so a sibling
    run's steps and usage landed in A's report.
    """
    by_id = {b["id"]: b for b in all_beads}
    if root_id not in by_id:
        raise SystemExit(f"root bead {root_id} not found in {store}")
    hierarchy = {root_id}  # expanded from
    known = {root_id}      # hierarchy plus the leaves it references
    changed = True
    while changed:
        changed = False
        for b in all_beads:
            if b["id"] in hierarchy:
                continue
            md = b.get("metadata") or {}
            linked = any(md.get(k) in hierarchy for k in LINK_KEYS)
            if not linked:
                for d in b.get("dependencies") or []:
                    other = d.get("depends_on_id") or d.get("id")
                    if other in hierarchy:
                        linked = True
                        break
            if linked:
                hierarchy.add(b["id"])
                known.add(b["id"])
                changed = True
        # reverse edges: hierarchy beads may link OUT to beads outside it —
        # captured as leaves, never expanded from.
        for bid in list(hierarchy):
            b = by_id.get(bid)
            if not b:
                continue
            md = b.get("metadata") or {}
            for k in LINK_KEYS:
                v = md.get(k)
                if v and v in by_id and v not in known:
                    known.add(v)
                    changed = True
            for d in b.get("dependencies") or []:
                other = d.get("depends_on_id") or d.get("id")
                if other in by_id and other not in known:
                    known.add(other)
                    changed = True
    # Sorted, not set order: the manifest hashes beads.json, so two collects of
    # the same run have to produce byte-identical output.
    return [{**by_id[i], "profile_role": "hierarchy" if i in hierarchy else "context"}
            for i in sorted(known)]


def project_slug(path):
    # Claude Code's slug rule: '/' AND '.' both become '-'.
    return path.replace("/", "-").replace(".", "-")


def slug_candidates(work_dir):
    absd = os.path.abspath(work_dir)
    cands = {project_slug(work_dir), project_slug(absd)}
    for pre in ("/tmp", "/var"):
        if absd.startswith(pre):
            cands.add(project_slug("/private" + absd))
        if absd.startswith("/private" + pre):
            cands.add(project_slug(absd[len("/private"):]))
    return cands


# A Claude Code session key is a UUID, so anything that is not a single safe path
# component is not a key we could resolve anyway. session_key arrives from BEAD
# METADATA, which the profiler does not author — concatenating it into a path lets
# that metadata escape the transcript root and pull any .jsonl on the machine into
# the capture (and an ABSOLUTE key makes os.path.join discard `base` outright).
# Rejected rather than sanitized: a mangled key cannot name the right transcript,
# so silently rewriting it would only produce a confidently wrong join.
SAFE_SESSION_KEY = re.compile(r"^[A-Za-z0-9_-]+$")


def contained_path(base, *parts):
    """os.path.join constrained to `base`, or None. Resolves symlinks first, so a
    link inside the transcript root cannot point out of it either. Same containment
    idiom as discord_intake_service.rig_workdir."""
    base_abs = os.path.realpath(base)
    try:
        candidate = os.path.realpath(os.path.join(base_abs, *parts))
    except ValueError:  # embedded NUL
        return None
    if candidate == base_abs or candidate.startswith(base_abs + os.sep):
        return candidate
    return None


def find_transcript(work_dir, session_key, session_id=None, w0=None, w1=None):
    """Resolve a session's transcript.

    Preferred: work_dir + session_key -> <slug>/<key>.jsonl (1:1).
    Fallback (session beads often lack session_key): scan the slug dir for
    transcripts whose mtime falls in the session window and whose CONTENT
    mentions the gc session id — sessions reference their own id in env/
    claim output, making content-match the reliable join.
    """
    if not work_dir:
        return None, None
    base = os.path.expanduser("~/.claude/projects")
    for slug in slug_candidates(work_dir):
        if session_key and SAFE_SESSION_KEY.match(session_key):
            p = contained_path(base, slug, session_key + ".jsonl")
            if p and os.path.exists(p):
                return p, "session_key"
    if not (session_id and w0 and w1):
        return None, None
    needle = session_id.encode()
    for slug in slug_candidates(work_dir):
        d = os.path.join(base, slug)
        if not os.path.isdir(d):
            continue
        for p in glob.glob(os.path.join(d, "*.jsonl")):
            m = datetime.fromtimestamp(os.path.getmtime(p), tz=timezone.utc)
            if not (w0 <= m <= w1 + timedelta(hours=1)):
                continue
            try:
                with open(p, "rb") as f:
                    if needle in f.read():
                        return p, "content-match"
            except OSError:
                continue
    return None, None


def usage_fact_belongs(fact, ids, sess_ids, w0, w1):
    """Whether a usage fact (gascity usage.Fact) is this run's.

    A fact that names a run id is that run's and no other's: a matching session
    never overrides it (a reused worker's facts for its next run used to land
    in the previous run's report). A fact that is session-scoped — it names no
    run, or its run id is gascity's fallback to the session bead itself
    (beadmeta.ResolveRunID: workflow_id || molecule_id || gc.root_bead_id ||
    the bead's own id, so a pooled session's facts outside any workflow carry
    run_id == session_id) — is this run's only while the session was serving
    it: bounded to the run's window by the fact's own `at` (unix millis). A
    session-scoped fact without one cannot be placed and is not captured.
    """
    run_id = fact.get("run_id")
    if run_id in ids:
        return True
    if run_id and run_id not in sess_ids:
        return False
    if run_id not in sess_ids and fact.get("session_id") not in sess_ids:
        return False
    at = fact.get("at")
    if not isinstance(at, (int, float)) or isinstance(at, bool):
        return False
    when = datetime.fromtimestamp(at / 1000, tz=timezone.utc)
    return w0 <= when <= w1


def sha256(path):
    h = hashlib.sha256()
    with open(path, "rb") as f:
        for chunk in iter(lambda: f.read(1 << 20), b""):
            h.update(chunk)
    return "sha256:" + h.hexdigest()


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("root")
    ap.add_argument("--rig", default="")
    ap.add_argument("--city", default=os.environ.get("GC_CITY_PATH", ""))
    ap.add_argument("--out", default="")
    args = ap.parse_args()

    if not args.city:
        raise SystemExit("no city: pass --city or run via gc (GC_CITY_PATH)")
    city = os.path.abspath(args.city)
    rig, rig_name, checkout = find_rig(args.rig, city)
    out = args.out or os.path.join(city, ".gc", "runtime", "profiles", args.root)
    os.makedirs(out, exist_ok=True)
    os.makedirs(os.path.join(out, "transcripts"), exist_ok=True)

    manifest = {
        "schema": SCHEMA,
        "root": args.root,
        "rig": rig,
        "city": city,
        "collected_at": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
        "sources": {},
        "gaps": [],
    }

    # ---- beads (rig store) ----
    city_store = ["--city", city]
    if rig_name:
        rig_store, store = [*city_store, "--rig", rig_name], f"rig store ({rig_name})"
    else:
        rig_store, store = city_store, "the city's own store"
        if not os.path.samefile(rig, city):
            store += f" ({rig} belongs to no rig of {city})"
            manifest["gaps"].append(f"beads come from {store}")
    all_beads = bd_json([*rig_store, "list", "--all", "--limit", "0", "--flat", "--json"], cwd=rig)
    run_beads = closure(all_beads, args.root, store)
    run_beads.sort(key=lambda b: b.get("created_at") or "")
    with open(os.path.join(out, "beads.json"), "w") as f:
        json.dump(run_beads, f, indent=1)
    ids = {b["id"] for b in run_beads}
    root = next(b for b in run_beads if b["id"] == args.root)
    manifest["sources"]["beads"] = {"count": len(run_beads), "store_total": len(all_beads)}

    t0 = parse_ts(root.get("created_at"))
    t1 = parse_ts(root.get("closed_at"))
    if not t1:
        t1 = datetime.now(timezone.utc)
        manifest["gaps"].append("root not closed; window ends at collection time")
    w0 = t0 - timedelta(seconds=WINDOW_MARGIN_S)
    w1 = t1 + timedelta(seconds=WINDOW_MARGIN_S)
    manifest["window"] = {"start": w0.isoformat(), "end": w1.isoformat()}

    # ---- session + nudge beads (city store) ----
    rig_name = (root.get("metadata") or {}).get("gc.var.rig_name") or rig_name or os.path.basename(rig)
    session_beads, sess_ids = [], set()
    try:
        city_beads = bd_json(
            [*city_store, "list", "--all", "--limit", "0", "--include-infra", "--flat", "--json"], cwd=city)
        prefix = f"agent:{rig_name}/"
        for b in city_beads:
            labs = b.get("labels") or []
            if not any(l.startswith(prefix) for l in labs):
                continue
            c = parse_ts(b.get("created_at"))
            if c and w0 <= c <= w1:
                session_beads.append(b)
                if b.get("issue_type") == "session":
                    sess_ids.add(b["id"])
        session_beads.sort(key=lambda b: b.get("created_at") or "")
        with open(os.path.join(out, "session-beads.json"), "w") as f:
            json.dump(session_beads, f, indent=1)
        manifest["sources"]["session_beads"] = {
            "count": len(session_beads),
            "sessions": len(sess_ids),
        }
    except Exception as e:  # noqa: BLE001 - best-effort by design
        manifest["gaps"].append(f"city session beads: {e}")

    # ---- events (city log; active file + archives note) ----
    ev_path = os.path.join(city, ".gc", "events.jsonl")
    n_ev = 0
    try:
        with gzip.open(os.path.join(out, "events.window.jsonl.gz"), "wt") as ez:
            with open(ev_path) as f:
                for line in f:
                    try:
                        e = json.loads(line)
                    except json.JSONDecodeError:
                        continue
                    ts = parse_ts(e.get("ts"))
                    if not ts or not (w0 <= ts <= w1):
                        continue
                    subj = e.get("subject", "")
                    if (subj in ids or subj in sess_ids
                            or e.get("run_id") in ids
                            or e.get("session_id") in sess_ids):
                        ez.write(line)
                        n_ev += 1
        manifest["sources"]["events"] = {"count": n_ev, "path": ev_path}
        if glob.glob(ev_path + ".archive-*.gz"):
            manifest["gaps"].append(
                "event archives exist but were not scanned (v0 reads the active log only)")
    except FileNotFoundError:
        manifest["gaps"].append(f"events log missing: {ev_path}")

    # ---- transcripts ----
    found, missed, how = 0, [], {}
    for b in session_beads:
        if b.get("issue_type") != "session":
            continue
        md = b.get("metadata") or {}
        s0 = parse_ts(b.get("created_at")) or w0
        s1 = parse_ts(b.get("closed_at")) or w1
        p, method = find_transcript(md.get("work_dir"), md.get("session_key"),
                                    b["id"], s0 - timedelta(minutes=5), s1)
        if p:
            dst = os.path.join(out, "transcripts", f"{b['id']}.jsonl.gz")
            with open(p, "rb") as src, gzip.open(dst, "wb") as dz:
                shutil.copyfileobj(src, dz)
            found += 1
            how[method] = how.get(method, 0) + 1
        else:
            missed.append(b["id"])
    manifest["sources"]["transcripts"] = {"found": found, "by": how, "missing": missed}
    if missed:
        manifest["gaps"].append(
            f"{len(missed)} session transcripts unresolved (no work_dir/session_key or file gone)")

    # ---- usage facts ----
    # Fact shape: gascity usage.Fact (internal/usage/usage.go). run_id and
    # session_id are the only bead-id-valued keys on it; step_id holds a formula
    # step id (gc.step_id), never a bead id, so it cannot be matched against the
    # closure. profile_report.py joins step_id through each step bead's
    # gc.step_id metadata instead. Membership: usage_fact_belongs.
    usage_path = os.path.join(city, ".gc", "usage.jsonl")
    n_use, n_unplaced = 0, 0
    try:
        with open(usage_path) as f, open(os.path.join(out, "usage.window.jsonl"), "w") as uo:
            for line in f:
                try:
                    u = json.loads(line)
                except json.JSONDecodeError:
                    continue
                if usage_fact_belongs(u, ids, sess_ids, w0, w1):
                    uo.write(line)
                    n_use += 1
                elif (u.get("run_id") in sess_ids or (not u.get("run_id") and u.get("session_id") in sess_ids)) \
                        and u.get("at") is None:
                    n_unplaced += 1
        manifest["sources"]["usage"] = {"count": n_use}
        if n_unplaced:
            manifest["gaps"].append(
                f"{n_unplaced} session-scoped usage fact(s) carry no timestamp and could not be placed in the run's window")
    except FileNotFoundError:
        manifest["gaps"].append("usage.jsonl not found")

    # ---- formula provenance ----
    md = root.get("metadata") or {}
    prov = {
        "formula": md.get("gc.formula") or root.get("title"),
        "graphv2_root_key": md.get("gc.graphv2_root_key"),
        "vars": md.get("gc.graphv2_vars.v1"),
    }
    lock = os.path.join(city, "packs.lock")
    if os.path.exists(lock):
        prov["packs_lock"] = open(lock).read()
    with open(os.path.join(out, "formula-provenance.json"), "w") as f:
        json.dump(prov, f, indent=1)

    # ---- git ----
    try:
        log = subprocess.run(
            ["git", "log", "--all", "--format=%H|%aI|%cI|%s"],
            cwd=checkout, capture_output=True, text=True, timeout=60)
        if log.returncode != 0:
            manifest["gaps"].append(f"git: {checkout}: {one_line(log.stderr)}")
        commits = [dict(zip(("hash", "author_at", "commit_at", "subject"), l.split("|", 3)))
                   for l in log.stdout.strip().splitlines() if l]
        with open(os.path.join(out, "git.json"), "w") as f:
            json.dump({"commits": commits}, f, indent=1)
        manifest["sources"]["git"] = {"commits": len(commits), "path": checkout}
    except Exception as e:  # noqa: BLE001
        manifest["gaps"].append(f"git: {e}")

    # ---- seal ----
    files = {}
    for p in sorted(glob.glob(os.path.join(out, "**", "*"), recursive=True)):
        if os.path.isfile(p) and os.path.basename(p) != "manifest.json":
            files[os.path.relpath(p, out)] = {
                "bytes": os.path.getsize(p), "hash": sha256(p)}
    manifest["files"] = files
    with open(os.path.join(out, "manifest.json"), "w") as f:
        json.dump(manifest, f, indent=1)

    print(f"capture: {out}")
    print(f"  beads={len(run_beads)} sessions={len(sess_ids)} events={n_ev} "
          f"transcripts={found} usage={n_use} gaps={len(manifest['gaps'])}")
    for g in manifest["gaps"]:
        print(f"  gap: {g}")


if __name__ == "__main__":
    main()
