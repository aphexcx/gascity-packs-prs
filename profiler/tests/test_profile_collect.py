from __future__ import annotations

import contextlib
import gzip
import io
import json
import os
import pathlib
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

SCRIPTS = pathlib.Path(__file__).resolve().parents[1] / "scripts"
sys.path.insert(0, str(SCRIPTS))

import profile_collect as collect

ROOT = "ga-root"

FAKE_GC = """#!/bin/sh
# Stand-in for gc with a city that lists no rig. The rig store and the city
# store are told apart by --include-infra.
case "$*" in
  *" rig list --json") echo '{"rigs": []}' ;;
  *--include-infra*) cat "$FAKE_BD_CITY" ;;
  "bd "*) cat "$FAKE_BD_RIG" ;;
  *) echo "unexpected gc invocation: $*" >&2; exit 2 ;;
esac
"""

# A gc with one city, its rigs and a bead store for each. It picks the store as
# `gc bd` does: a named rig, a named city, GC_RIG, the folder, the city. A pack
# command gets a --city or --rig from in front of it as arguments
# (FAKE_GC_FRONT=hands-on) or in its environment alone (FAKE_GC_FRONT=keeps).
#
# What it assumes about gc, and what is therefore no proof of the collector:
# - Both kinds take a --rig in front as a rig's name first and then as a folder,
#   and refuse one that fits no rig or two. They do not look whether the folder of
#   a rig that was given by name is on this machine.
# - One that hands the flag on passes the word as it was typed.
# - One that keeps it takes the rig that lies deepest around the folder. It tells
#   the command that rig (GC_RIG, GC_RIG_ROOT) and not the folder that was typed,
#   and in GC_FRONT_SCOPE which flags stood in front. A real one also clears
#   GC_RIG when a --city alone names another city than that rig's.
ROUTING_GC = f"#!{sys.executable}\n" + r"""
import json, os, sys

def scope(args):
    named, rest = {}, []
    while args:
        if args[0] in ("--city", "--rig"):
            named[args[0]], args = args[1], args[2:]
        else:
            rest.append(args.pop(0))
    return named, rest

def rig_at(folder):
    return next((name for name, path in rigs.items()
                 if (os.path.realpath(folder) + os.sep).startswith(os.path.realpath(path) + os.sep)), None)

def chosen(value):
    if value in rigs:
        return value
    here = os.path.realpath(value) + os.sep
    around = {n: len(os.path.realpath(p)) for n, p in rigs.items() if here.startswith(os.path.realpath(p) + os.sep)}
    deepest = [n for n in around if around[n] == max(around.values())]
    if len(deepest) != 1:
        sys.exit("gc: rig %r fits %s" % (value, " and ".join(deepest) or "no rig"))
    return deepest[0]

argv, front = sys.argv[1:], {}
while argv[0] in ("--city", "--rig"):
    front[argv[0]], argv = argv[1], argv[2:]
city = front.get("--city") or os.environ["GC_CITY"]
with open(os.path.join(city, "rigs.json")) as f:
    rigs = json.load(f)

if argv == ["rig", "list", "--json"]:
    rows = [{"name": "town", "path": city, "hq": True}]
    print(json.dumps({"rigs": rows + [{"name": n, "path": p, "hq": False} for n, p in rigs.items()]}))
elif argv[:2] == ["profiler", "collect"]:
    env = {**os.environ, "GC_CITY": city, "GC_CITY_PATH": city, "GC_PACK_DIR": os.environ["PROFILER_PACK"]}
    handed = []
    name = chosen(front["--rig"]) if "--rig" in front else None
    if os.environ["FAKE_GC_FRONT"] == "hands-on":
        handed = [word for pair in front.items() for word in pair]
    else:
        env["GC_FRONT_SCOPE"] = ",".join(flag[2:] for flag in sorted(front))
        if name:
            env.update(GC_RIG=name, GC_RIG_ROOT=rigs[name])
    script = os.path.join(env["GC_PACK_DIR"], "commands", "collect.sh")
    os.execve(script, [script, *handed, *argv[2:]], env)
elif argv[:1] == ["bd"]:
    if os.environ.get("FAKE_GC_LOG"):
        with open(os.environ["FAKE_GC_LOG"], "a") as f:
            f.write(json.dumps(sys.argv[1:]) + "\n")
    named, rest = scope(argv[1:])
    named = {**front, **named}
    if named.get("--rig", next(iter(rigs))) not in rigs:
        sys.exit("gc bd: rig %r not found" % named["--rig"])
    ambient = os.environ.get("GC_RIG") if os.environ.get("GC_RIG") in rigs else rig_at(os.getcwd())
    rig = named.get("--rig") or (None if "--city" in named else ambient)
    with open(os.path.join(rigs[rig] if rig else city, "beads.json")) as f:
        print(f.read())
else:
    sys.exit("unexpected gc invocation: %r" % sys.argv[1:])
"""


def bead(bid, **kw):
    b = {"id": bid, "title": kw.pop("title", bid), "issue_type": kw.pop("issue_type", "task")}
    b.update(kw)
    return b


class ClosureTests(unittest.TestCase):
    """closure() is the pure heart of collect: which beads belong to this run."""

    def test_unknown_root_is_a_hard_error(self) -> None:
        with self.assertRaises(SystemExit) as ctx:
            collect.closure([bead("ga-other")], ROOT)
        self.assertIn("not found in rig store", str(ctx.exception))

    def test_a_lone_root_closes_over_itself(self) -> None:
        self.assertEqual([b["id"] for b in collect.closure([bead(ROOT)], ROOT)], [ROOT])

    def test_linkage_metadata_pulls_children_in(self) -> None:
        beads = [
            bead(ROOT),
            bead("ga-s1", metadata={"gc.root_bead_id": ROOT}),
            bead("ga-s2", metadata={"gc.parent_bead_id": "ga-s1"}),
            bead("ga-unrelated", metadata={"gc.root_bead_id": "ga-somebody-else"}),
        ]
        got = {b["id"] for b in collect.closure(beads, ROOT)}
        self.assertEqual(got, {ROOT, "ga-s1", "ga-s2"})

    def test_launch_convoy_survives_only_in_the_runtime_var(self) -> None:
        # gc.input_convoy_id is repointed mid-run, so the launch convoy is
        # reachable only through gc.var.convoy_id. This is the collector bug the
        # PR's own reference validation caught; keep it caught.
        beads = [
            bead(ROOT, metadata={"gc.input_convoy_id": "ga-late-convoy"}),
            bead("ga-launch-member", metadata={"gc.var.convoy_id": ROOT}),
        ]
        got = {b["id"] for b in collect.closure(beads, ROOT)}
        self.assertIn("ga-launch-member", got)

    def test_dependency_edges_are_followed_in_both_directions(self) -> None:
        beads = [
            bead(ROOT, dependencies=[{"depends_on_id": "ga-downstream"}]),
            bead("ga-downstream"),
            bead("ga-upstream", dependencies=[{"depends_on_id": ROOT}]),
            bead("ga-island"),
        ]
        got = {b["id"] for b in collect.closure(beads, ROOT)}
        self.assertEqual(got, {ROOT, "ga-downstream", "ga-upstream"})

    def test_closure_runs_to_fixpoint_regardless_of_input_order(self) -> None:
        # A chain listed backwards must still resolve fully.
        beads = [
            bead("ga-s3", metadata={"gc.parent_bead_id": "ga-s2"}),
            bead("ga-s2", metadata={"gc.parent_bead_id": "ga-s1"}),
            bead("ga-s1", metadata={"gc.root_bead_id": ROOT}),
            bead(ROOT),
        ]
        got = {b["id"] for b in collect.closure(beads, ROOT)}
        self.assertEqual(got, {ROOT, "ga-s1", "ga-s2", "ga-s3"})

    def test_beads_missing_metadata_and_dependencies_are_skipped_cleanly(self) -> None:
        beads = [bead(ROOT), bead("ga-x", metadata=None, dependencies=None)]
        self.assertEqual([b["id"] for b in collect.closure(beads, ROOT)], [ROOT])

    def test_a_shared_source_reference_does_not_pull_in_a_sibling_run(self) -> None:
        # gf-c7n finding 3k (the gf-xid vs-main gate's Major at
        # profile_collect.py:81): run A and run B both name the same source
        # issue. Following A -> issue -> B -> B's steps put B's steps (and
        # their usage) in A's report. A reference the run makes OUT of its
        # hierarchy is captured as context, never expanded from.
        beads = [
            bead(ROOT, metadata={"gc.source_bead_id": "ga-issue"}),
            bead("ga-issue", title="the shared source issue",
                 dependencies=[{"depends_on_id": "ga-issue-dep"}]),
            bead("ga-issue-dep"),
            bead("ga-s1", metadata={"gc.root_bead_id": ROOT}),
            bead("ga-run-b", metadata={"gc.source_bead_id": "ga-issue"}),
            bead("ga-run-b-step", metadata={"gc.root_bead_id": "ga-run-b"}),
            bead("ga-run-c", dependencies=[{"depends_on_id": "ga-issue"}]),
            bead("ga-run-c-step", metadata={"gc.parent_bead_id": "ga-run-c"}),
        ]
        got = {b["id"] for b in collect.closure(beads, ROOT)}
        self.assertEqual(got, {ROOT, "ga-issue", "ga-s1"})

    def test_a_child_run_sourced_from_this_runs_own_step_is_part_of_it(self) -> None:
        # The hierarchy is what a bead names INTO the run: a run whose source
        # is one of this run's own steps is this run's child, not a sibling.
        beads = [
            bead(ROOT),
            bead("ga-s1", metadata={"gc.root_bead_id": ROOT}),
            bead("ga-child-run", metadata={"gc.source_bead_id": "ga-s1"}),
            bead("ga-child-step", metadata={"gc.root_bead_id": "ga-child-run"}),
        ]
        got = {b["id"] for b in collect.closure(beads, ROOT)}
        self.assertEqual(got, {ROOT, "ga-s1", "ga-child-run", "ga-child-step"})

    def test_closure_order_is_deterministic(self) -> None:
        # beads.json is hashed in the manifest, so set-iteration order will not do.
        beads = [bead(ROOT), bead("ga-b", metadata={"gc.root_bead_id": ROOT}),
                 bead("ga-a", metadata={"gc.root_bead_id": ROOT})]
        ids = [b["id"] for b in collect.closure(beads, ROOT)]
        self.assertEqual(ids, sorted(ids))
        self.assertEqual(ids, [b["id"] for b in collect.closure(list(reversed(beads)), ROOT)])


class SlugTests(unittest.TestCase):
    def test_claude_code_slug_replaces_slashes_and_dots(self) -> None:
        self.assertEqual(collect.project_slug("/home/u/work.git"), "-home-u-work-git")

    def test_slug_candidates_cover_the_private_tmp_alias(self) -> None:
        cands = collect.slug_candidates("/tmp/rig")
        self.assertIn("-tmp-rig", cands)
        self.assertIn("-private-tmp-rig", cands)

    def test_no_work_dir_resolves_no_transcript(self) -> None:
        self.assertEqual(collect.find_transcript("", "key"), (None, None))


# session_key comes from bead metadata, which the profiler does not author. Before this
# was constrained it was concatenated straight into a path, so a crafted key could read
# any .jsonl on the machine INTO the capture — and captures get shared.
class SessionKeyContainmentTests(unittest.TestCase):
    def test_a_uuid_shaped_key_is_accepted(self) -> None:
        self.assertTrue(collect.SAFE_SESSION_KEY.match("0b9f4c2e-7a11-4d3b-9f21-2c8e5a6d1234"))

    def test_traversal_and_absolute_keys_are_rejected(self) -> None:
        for hostile in (
            "../../../../etc/hosts",
            "..",
            "/etc/hosts",
            "a/b",
            "a\\b",
            "key with spaces",
            "key\x00",
            "",
        ):
            self.assertFalse(
                collect.SAFE_SESSION_KEY.match(hostile),
                f"{hostile!r} must not be accepted as a session key",
            )

    def test_contained_path_keeps_a_normal_join(self) -> None:
        with tempfile.TemporaryDirectory() as base:
            os.makedirs(os.path.join(base, "slug"))
            got = collect.contained_path(base, "slug", "abc.jsonl")
            self.assertEqual(got, os.path.join(os.path.realpath(base), "slug", "abc.jsonl"))

    def test_contained_path_refuses_escapes(self) -> None:
        with tempfile.TemporaryDirectory() as base:
            self.assertIsNone(collect.contained_path(base, "..", "outside.jsonl"))
            # An ABSOLUTE component makes os.path.join discard base entirely.
            self.assertIsNone(collect.contained_path(base, "/etc", "hosts.jsonl"))

    def test_contained_path_refuses_a_symlink_pointing_out(self) -> None:
        with tempfile.TemporaryDirectory() as base, tempfile.TemporaryDirectory() as outside:
            target = os.path.join(outside, "secret.jsonl")
            with open(target, "w") as f:
                f.write("{}\n")
            os.symlink(outside, os.path.join(base, "slug"))
            # The join looks contained; only resolving symlinks reveals it is not.
            self.assertIsNone(collect.contained_path(base, "slug", "secret.jsonl"))

    def test_find_transcript_does_not_read_through_a_hostile_key(self) -> None:
        # HOME is redirected so this is hermetic AND so the slug directory really exists:
        # traversal through a MISSING component fails on Linux regardless of the guard, so a
        # test against a non-existent slug dir would pass even on the vulnerable join.
        with tempfile.TemporaryDirectory() as home, tempfile.TemporaryDirectory() as outside:
            secret = os.path.join(outside, "stolen.jsonl")
            with open(secret, "w") as f:
                f.write('{"secret":true}\n')
            work_dir = "/tmp/rig"
            slug = collect.project_slug(work_dir)
            slug_dir = os.path.join(home, ".claude", "projects", slug)
            os.makedirs(slug_dir)
            # The exact traversal from the slug dir to the planted file, minus the suffix
            # find_transcript appends. Computed, not counted — a wrong depth is how this
            # test silently stopped exercising anything the first time.
            key = os.path.relpath(secret[: -len(".jsonl")], slug_dir)

            prior = os.environ.get("HOME")
            os.environ["HOME"] = home
            try:
                # Sanity: the traversal genuinely resolves to the planted file, so a failure
                # below means the guard declined it rather than the path being unreachable.
                self.assertTrue(
                    os.path.exists(os.path.join(slug_dir, key + ".jsonl")),
                    "fixture is wrong: the traversal target must exist for this test to bite",
                )
                path, method = collect.find_transcript(work_dir, key)
            finally:
                if prior is None:
                    os.environ.pop("HOME", None)
                else:
                    os.environ["HOME"] = prior
            self.assertIsNone(path, f"session_key traversal resolved to {path}")
            self.assertIsNone(method)


class UsageFactMembershipTests(unittest.TestCase):
    """usage_fact_belongs(): which usage facts are this run's (gf-c7n finding 3k,
    the gf-xid vs-main gate's Major at profile_collect.py:333). A fact that names
    a run id is that run's and no other's; a fact that names only a session is
    this run's only while the session was serving it — a reused worker's later
    facts for another run, or its facts from before the run, are not."""

    W0 = collect.parse_ts("2026-07-01T09:58:00Z")
    W1 = collect.parse_ts("2026-07-01T12:02:00Z")
    IDS = {ROOT, "ga-s1"}
    SESS = {"ga-sess1"}

    def at(self, ts):
        return int(collect.parse_ts(ts).timestamp() * 1000)

    def belongs(self, fact):
        return collect.usage_fact_belongs(fact, self.IDS, self.SESS, self.W0, self.W1)

    def test_a_fact_naming_this_run_belongs(self) -> None:
        self.assertTrue(self.belongs({"run_id": ROOT}))
        self.assertTrue(self.belongs({"run_id": "ga-s1", "session_id": "ga-other"}))

    def test_an_explicit_other_run_id_wins_over_a_matching_session(self) -> None:
        # The gate's reproduction: a run B fact on a reused worker added $12 to
        # run A's implement step.
        self.assertFalse(self.belongs({"run_id": "ga-run-b", "session_id": "ga-sess1",
                                       "at": self.at("2026-07-01T10:30:00Z")}))

    def test_a_session_only_fact_belongs_inside_the_runs_window(self) -> None:
        self.assertTrue(self.belongs({"session_id": "ga-sess1", "at": self.at("2026-07-01T10:30:00Z")}))
        self.assertTrue(self.belongs({"session_id": "ga-sess1", "at": self.at("2026-07-01T09:58:00Z")}))
        self.assertTrue(self.belongs({"session_id": "ga-sess1", "at": self.at("2026-07-01T12:02:00Z")}))

    def test_a_session_only_fact_outside_the_window_is_not_this_runs(self) -> None:
        self.assertFalse(self.belongs({"session_id": "ga-sess1", "at": self.at("2026-07-01T13:00:00Z")}))
        self.assertFalse(self.belongs({"session_id": "ga-sess1", "at": self.at("2026-07-01T09:00:00Z")}))

    def test_a_session_only_fact_without_a_timestamp_cannot_be_placed(self) -> None:
        self.assertFalse(self.belongs({"session_id": "ga-sess1"}))
        self.assertFalse(self.belongs({"session_id": "ga-sess1", "at": "soon"}))

    def test_a_run_id_that_is_gascitys_session_fallback_is_session_scoped(self) -> None:
        # The lane's codex round 1 (P1): gascity resolves a fact's run_id through
        # beadmeta.ResolveRunID, which falls back to the acting bead's own id, so a
        # pooled session's facts outside any workflow carry run_id == session_id.
        # That is not "another run": it is session-scoped, and takes the window check.
        self.assertTrue(self.belongs({"run_id": "ga-sess1", "session_id": "ga-sess1",
                                      "at": self.at("2026-07-01T10:30:00Z")}))
        self.assertTrue(self.belongs({"run_id": "ga-sess1", "at": self.at("2026-07-01T10:30:00Z")}))
        self.assertFalse(self.belongs({"run_id": "ga-sess1", "session_id": "ga-sess1",
                                       "at": self.at("2026-07-01T13:00:00Z")}))
        self.assertFalse(self.belongs({"run_id": "ga-sess1", "session_id": "ga-sess1"}))
        # Another session's fallback run id is another session's.
        self.assertFalse(self.belongs({"run_id": "ga-sess-other", "session_id": "ga-sess1",
                                       "at": self.at("2026-07-01T10:30:00Z")}))

    def test_a_fact_naming_neither_is_not_this_runs(self) -> None:
        self.assertFalse(self.belongs({"session_id": "ga-other", "at": self.at("2026-07-01T10:30:00Z")}))
        self.assertFalse(self.belongs({}))


class CollectEndToEndTests(unittest.TestCase):
    """A real collect run against a fixture rig + city, with gc stubbed."""

    @classmethod
    def setUpClass(cls) -> None:
        cls.tmp = tempfile.TemporaryDirectory()
        base = pathlib.Path(cls.tmp.name)
        cls.home = base / "home"
        cls.rig = base / "rig"
        cls.city = base / "city"
        cls.out = base / "capture"
        for d in (cls.home, cls.rig, cls.city / ".gc", base / "bin"):
            d.mkdir(parents=True, exist_ok=True)

        rig_beads = [
            bead(ROOT, title="build from requirements", issue_type="workflow",
                 created_at="2026-07-01T10:00:00Z", closed_at="2026-07-01T12:00:00Z",
                 metadata={"gc.var.rig_name": "product", "gc.formula": "build-from-requirements",
                           "gc.graphv2_root_key": "k1"}),
            bead("ga-s1", title="plan the work",
                 created_at="2026-07-01T10:00:00Z", started_at="2026-07-01T10:05:00Z",
                 closed_at="2026-07-01T10:35:00Z",
                 metadata={"gc.root_bead_id": ROOT, "gc.step_id": "plan"}),
            bead("ga-nope", title="another run's step",
                 created_at="2026-07-01T10:00:00Z",
                 metadata={"gc.root_bead_id": "ga-somebody-else"}),
        ]
        # Two sessions: one resolvable by session_key, one that cannot be resolved.
        city_beads = [
            bead("ga-sess1", issue_type="session", labels=["agent:product/run-operator-1"],
                 created_at="2026-07-01T10:04:00Z", closed_at="2026-07-01T10:36:00Z",
                 metadata={"work_dir": str(cls.rig), "session_key": "abc123"}),
            bead("ga-sess2", issue_type="session", labels=["agent:product/planner-1"],
                 created_at="2026-07-01T10:10:00Z", closed_at="2026-07-01T10:20:00Z",
                 metadata={}),
            bead("ga-nudge1", issue_type="nudge", labels=["agent:product/run-operator-1"],
                 created_at="2026-07-01T10:05:00Z"),
            bead("ga-other-rig", issue_type="session", labels=["agent:platform/run-operator-1"],
                 created_at="2026-07-01T10:05:00Z"),
            bead("ga-out-of-window", issue_type="session",
                 labels=["agent:product/run-operator-2"],
                 created_at="2026-06-01T10:05:00Z"),
        ]
        (base / "rig-beads.json").write_text(json.dumps(rig_beads), encoding="utf-8")
        (base / "city-beads.json").write_text(json.dumps(city_beads), encoding="utf-8")

        gc_stub = base / "bin" / "gc"
        gc_stub.write_text(FAKE_GC, encoding="utf-8")
        gc_stub.chmod(0o755)

        (cls.city / ".gc" / "events.jsonl").write_text("\n".join([
            json.dumps({"ts": "2026-07-01T10:05:00Z", "subject": "ga-s1", "type": "bead.started"}),
            json.dumps({"ts": "2026-07-01T10:06:00Z", "session_id": "ga-sess1", "type": "session.woke"}),
            json.dumps({"ts": "2026-07-01T10:07:00Z", "subject": "ga-nope", "type": "bead.updated"}),
            json.dumps({"ts": "2026-06-01T10:07:00Z", "subject": "ga-s1", "type": "bead.created"}),
            "{ this is not json",
        ]) + "\n", encoding="utf-8")

        (cls.city / ".gc" / "usage.jsonl").write_text("\n".join([
            json.dumps({"kind": "model", "run_id": ROOT, "step_id": "plan",
                        "input_tokens": 1000, "output_tokens": 200,
                        "cost_usd_estimate": 0.5, "idempotency_key": "k1"}),
            json.dumps({"kind": "compute", "session_id": "ga-sess1", "wall_seconds": 60.0,
                        "at": 1782900000000,  # 2026-07-01T10:40:00Z, inside the window
                        "idempotency_key": "k2"}),
            json.dumps({"kind": "model", "run_id": "ga-somebody-else", "input_tokens": 9,
                        "idempotency_key": "k3"}),
            # The reused worker's fact for ANOTHER run, inside this run's window:
            # its explicit run id wins over the session match.
            json.dumps({"kind": "model", "run_id": "ga-somebody-else", "session_id": "ga-sess1",
                        "cost_usd_estimate": 12.0, "at": 1782900600000, "idempotency_key": "k4"}),
            # The same worker's session-only fact from after the run closed.
            json.dumps({"kind": "compute", "session_id": "ga-sess1", "wall_seconds": 600.0,
                        "at": 1782910000000, "idempotency_key": "k5"}),
            # gascity's run_id fallback to the session bead itself (no workflow
            # metadata): session-scoped, inside the window — captured.
            json.dumps({"kind": "compute", "run_id": "ga-sess1", "session_id": "ga-sess1",
                        "wall_seconds": 0.0, "at": 1782900600000, "idempotency_key": "k6"}),
            "{ not json either",
        ]) + "\n", encoding="utf-8")

        (cls.city / "packs.lock").write_text("profiler = 0.1.0\n", encoding="utf-8")

        transcript_dir = cls.home / ".claude" / "projects" / collect.project_slug(str(cls.rig))
        transcript_dir.mkdir(parents=True)
        (transcript_dir / "abc123.jsonl").write_text(
            json.dumps({"type": "assistant", "uuid": "u1"}) + "\n", encoding="utf-8")

        subprocess.run(["git", "init", "-q", str(cls.rig)], check=True)
        (cls.rig / "README.md").write_text("rig\n", encoding="utf-8")
        subprocess.run(["git", "-C", str(cls.rig), "add", "."], check=True)
        subprocess.run(["git", "-C", str(cls.rig), "-c", "user.email=t@example.com",
                        "-c", "user.name=T", "commit", "-q", "-m", "seed"], check=True)

        env = {
            "PATH": f"{base / 'bin'}:{os.environ.get('PATH', '/usr/bin:/bin')}",
            "HOME": str(cls.home),
            "FAKE_BD_RIG": str(base / "rig-beads.json"),
            "FAKE_BD_CITY": str(base / "city-beads.json"),
        }
        cls.proc = subprocess.run(
            [sys.executable, str(SCRIPTS / "profile_collect.py"), ROOT,
             "--rig", str(cls.rig), "--city", str(cls.city), "--out", str(cls.out)],
            capture_output=True, text=True, env=env)
        cls.manifest = json.loads((cls.out / "manifest.json").read_text(encoding="utf-8")) \
            if (cls.out / "manifest.json").exists() else {}

    @classmethod
    def tearDownClass(cls) -> None:
        cls.tmp.cleanup()

    def test_collect_succeeds(self) -> None:
        self.assertEqual(self.proc.returncode, 0, self.proc.stderr)
        self.assertIn("capture:", self.proc.stdout)

    def test_manifest_declares_its_schema_and_window(self) -> None:
        self.assertEqual(self.manifest["schema"], "gc.profile.capture.v1")
        self.assertEqual(self.manifest["root"], ROOT)
        # 2 min of margin either side of the root's own span.
        self.assertTrue(self.manifest["window"]["start"].startswith("2026-07-01T09:58:00"))
        self.assertTrue(self.manifest["window"]["end"].startswith("2026-07-01T12:02:00"))

    def test_bead_closure_excludes_other_runs(self) -> None:
        beads = json.loads((self.out / "beads.json").read_text(encoding="utf-8"))
        self.assertEqual([b["id"] for b in beads], [ROOT, "ga-s1"])
        self.assertEqual(self.manifest["sources"]["beads"], {"count": 2, "store_total": 3})

    def test_session_beads_are_filtered_by_rig_and_window(self) -> None:
        sessions = json.loads((self.out / "session-beads.json").read_text(encoding="utf-8"))
        ids = [b["id"] for b in sessions]
        self.assertEqual(sorted(ids), ["ga-nudge1", "ga-sess1", "ga-sess2"])
        self.assertNotIn("ga-other-rig", ids, "another rig's sessions are not this run's")
        self.assertNotIn("ga-out-of-window", ids)
        self.assertEqual(self.manifest["sources"]["session_beads"],
                         {"count": 3, "sessions": 2})

    def test_event_slice_keeps_only_this_runs_subjects_in_window(self) -> None:
        with gzip.open(self.out / "events.window.jsonl.gz", "rt") as f:
            events = [json.loads(l) for l in f if l.strip()]
        self.assertEqual([e["type"] for e in events], ["bead.started", "session.woke"])
        self.assertEqual(self.manifest["sources"]["events"]["count"], 2)

    def test_usage_slice_keeps_only_this_runs_facts(self) -> None:
        lines = (self.out / "usage.window.jsonl").read_text(encoding="utf-8").splitlines()
        keys = [json.loads(l)["idempotency_key"] for l in lines if l.strip()]
        self.assertEqual(keys, ["k1", "k2", "k6"], "another run's facts must not be captured")
        self.assertEqual(self.manifest["sources"]["usage"], {"count": 3})

    def test_transcripts_resolve_by_session_key_and_gaps_are_disclosed(self) -> None:
        self.assertEqual(self.manifest["sources"]["transcripts"]["found"], 1)
        self.assertEqual(self.manifest["sources"]["transcripts"]["by"], {"session_key": 1})
        self.assertEqual(self.manifest["sources"]["transcripts"]["missing"], ["ga-sess2"])
        with gzip.open(self.out / "transcripts" / "ga-sess1.jsonl.gz", "rt") as f:
            self.assertIn("assistant", f.read())
        self.assertTrue(any("transcripts unresolved" in g for g in self.manifest["gaps"]))

    def test_formula_provenance_and_git_are_captured(self) -> None:
        prov = json.loads((self.out / "formula-provenance.json").read_text(encoding="utf-8"))
        self.assertEqual(prov["formula"], "build-from-requirements")
        self.assertEqual(prov["graphv2_root_key"], "k1")
        self.assertEqual(prov["packs_lock"], "profiler = 0.1.0\n")
        self.assertEqual(self.manifest["sources"]["git"]["commits"], 1)

    def test_every_captured_file_is_hashed(self) -> None:
        files = self.manifest["files"]
        self.assertIn("beads.json", files)
        self.assertNotIn("manifest.json", files, "the manifest cannot hash itself")
        for name, meta in files.items():
            self.assertTrue(meta["hash"].startswith("sha256:"), name)
            self.assertEqual(meta["bytes"], (self.out / name).stat().st_size, name)

    def test_the_capture_reports_cleanly(self) -> None:
        # The point of collect: report must be able to read what it wrote.
        proc = subprocess.run(
            [sys.executable, str(SCRIPTS / "profile_report.py"), ROOT,
             "--capture", str(self.out)],
            capture_output=True, text=True)
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertIn("total: 120.0m", proc.stdout)
        self.assertIn("plan the work", proc.stdout)
        self.assertIn("tokens: in 1000 out 200", proc.stdout)
        self.assertIn("runtime wall: 60.0s", proc.stdout)
        self.assertIn("est cost: $0.5000", proc.stdout)


class CollectFailureTests(unittest.TestCase):
    def test_no_city_is_a_usage_error(self) -> None:
        proc = subprocess.run(
            [sys.executable, str(SCRIPTS / "profile_collect.py"), ROOT],
            capture_output=True, text=True,
            env={"PATH": os.environ.get("PATH", "/usr/bin:/bin")})
        self.assertEqual(proc.returncode, 1)
        self.assertIn("no city", proc.stderr)

    def test_missing_optional_sources_are_gaps_not_failures(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            base = pathlib.Path(tmp)
            rig, city, out, home, binder = (base / "rig", base / "city", base / "out",
                                            base / "home", base / "bin")
            for d in (rig, city / ".gc", home, binder):
                d.mkdir(parents=True)
            (base / "beads.json").write_text(json.dumps([
                bead(ROOT, created_at="2026-07-01T10:00:00Z")]), encoding="utf-8")
            (base / "empty.json").write_text("[]", encoding="utf-8")
            gc_stub = binder / "gc"
            gc_stub.write_text(FAKE_GC, encoding="utf-8")
            gc_stub.chmod(0o755)
            proc = subprocess.run(
                [sys.executable, str(SCRIPTS / "profile_collect.py"), ROOT,
                 "--rig", str(rig), "--city", str(city), "--out", str(out)],
                capture_output=True, text=True,
                env={"PATH": f"{binder}:{os.environ.get('PATH', '/usr/bin:/bin')}",
                     "HOME": str(home),
                     "FAKE_BD_RIG": str(base / "beads.json"),
                     "FAKE_BD_CITY": str(base / "empty.json")})
            self.assertEqual(proc.returncode, 0, proc.stderr)
            manifest = json.loads((out / "manifest.json").read_text(encoding="utf-8"))
            gaps = manifest["gaps"]
            self.assertTrue(any("root not closed" in g for g in gaps), gaps)
            self.assertTrue(any("events log missing" in g for g in gaps), gaps)
            self.assertTrue(any("usage.jsonl not found" in g for g in gaps), gaps)
            # No usage file means report says the dimension is missing, not zero.
            self.assertFalse((out / "usage.window.jsonl").exists())

    def test_a_bd_failure_surfaces_rather_than_writing_a_hollow_capture(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            base = pathlib.Path(tmp)
            rig, city, binder = base / "rig", base / "city", base / "bin"
            for d in (rig, city / ".gc", binder):
                d.mkdir(parents=True)
            gc_stub = binder / "gc"
            rigs = json.dumps({"rigs": [{"name": "rig", "path": str(rig)}]})
            gc_stub.write_text(
                "#!/bin/sh\n"
                'case "$*" in\n'
                f"  '--city {city} rig list --json') echo '{rigs}' ;;\n"
                f"  *' --city {city} --rig rig list '*) echo 'store is locked' >&2; exit 1 ;;\n"
                '  *) echo "unexpected gc invocation: $*" >&2; exit 2 ;;\n'
                "esac\n", encoding="utf-8")
            gc_stub.chmod(0o755)
            proc = subprocess.run(
                [sys.executable, str(SCRIPTS / "profile_collect.py"), ROOT,
                 "--rig", str(rig), "--city", str(city), "--out", str(base / "out")],
                capture_output=True, text=True,
                env={"PATH": f"{binder}:{os.environ.get('PATH', '/usr/bin:/bin')}",
                     "HOME": str(base)})
            self.assertNotEqual(proc.returncode, 0)
            self.assertIn("store is locked", proc.stderr)
            self.assertFalse((base / "out" / "manifest.json").exists())


class NamedStoreTests(unittest.TestCase):
    """Which rig a capture is of, and which store each query reads. The rig comes
    from a flag in front of the command or behind it, and gc hands a flag from in
    front on or keeps it for itself."""

    @classmethod
    def setUpClass(cls) -> None:
        cls.tmp = tempfile.TemporaryDirectory()
        base = pathlib.Path(cls.tmp.name).resolve()
        cls.base, cls.city = base, base / "town"
        cls.product, cls.other, cls.nested = base / "code", base / "other", base / "code" / "nested"
        cls.elsewhere = base / "elsewhere"
        for d in (cls.city / ".gc", cls.product / "src", cls.nested / "below", cls.other, cls.elsewhere, base / "bin"):
            d.mkdir(parents=True)
        cls.rigs()
        gc = base / "bin" / "gc"
        gc.write_text(ROUTING_GC, encoding="utf-8")
        gc.chmod(0o755)

        def run_of(name):
            return [bead(f"{name}-root", created_at="2026-07-01T10:00:00Z", closed_at="2026-07-01T12:00:00Z")]

        def session(name):
            return bead(f"{name}-session", issue_type="session", labels=[f"agent:{name}/worker-1"],
                        created_at="2026-07-01T10:05:00Z")

        for folder, beads in ((cls.product, run_of("product")), (cls.other, run_of("other")),
                              (cls.nested, run_of("nested")),
                              (cls.city, run_of("town") + [session(n) for n in ("product", "other", "nested", "town", "twin")])):
            (folder / "beads.json").write_text(json.dumps(beads), encoding="utf-8")
            git = ["git", "-C", str(folder), "-c", "user.email=t@example.com", "-c", "user.name=T"]
            subprocess.run([*git, "init", "-q"], check=True)
            subprocess.run([*git, "commit", "-q", "--allow-empty", "-m", f"history of {folder.name}"], check=True)

    @classmethod
    def tearDownClass(cls) -> None:
        cls.tmp.cleanup()

    @classmethod
    def rigs(cls, **more) -> None:
        # A rig whose folder is not on this machine must not get in the way.
        rigs = {"gone": cls.base / "gone", "product": cls.product, "other": cls.other, **more}
        (cls.city / "rigs.json").write_text(json.dumps({n: str(p) for n, p in rigs.items()}), encoding="utf-8")

    def gc(self, *args, front="keeps", cwd=None, **env):
        out = tempfile.mkdtemp(dir=self.base)
        proc = subprocess.run(
            [str(self.base / "bin" / "gc"), *map(str, args), "--out", out], cwd=cwd or self.elsewhere,
            capture_output=True, text=True,
            env={"PATH": f"{self.base / 'bin'}:{os.environ.get('PATH', '/usr/bin:/bin')}", "HOME": str(self.base),
                 "PROFILER_PACK": str(SCRIPTS.parent), "GC_CITY": str(self.city), "FAKE_GC_FRONT": front,
                 **{k: str(v) for k, v in env.items()}})
        return proc, pathlib.Path(out)

    def capture(self, *args, **kw):
        proc, out = self.gc(*args, **kw)
        self.assertEqual(proc.returncode, 0, proc.stderr)

        def read(name):
            return json.loads((out / name).read_text(encoding="utf-8"))
        manifest = read("manifest.json")
        return {"rig": manifest["rig"], "beads": [b["id"] for b in read("beads.json")],
                "sessions": [b["id"] for b in read("session-beads.json")],
                "git": [c["subject"] for c in read("git.json")["commits"]],
                "strays": [g for g in manifest["gaps"] if "no rig" in g]}

    def of(self, name, folder):
        return {"rig": str(folder), "beads": [f"{name}-root"], "sessions": [f"{name}-session"],
                "git": [f"history of {folder.name}"], "strays": []}

    def test_a_rig_in_front_gives_the_capture_of_the_same_rig_behind(self) -> None:
        want = self.of("product", self.product)
        collect_root = ("profiler", "collect", "product-root")
        for front in ("hands-on", "keeps"):
            for ambient in ({}, {"GC_RIG": "product", "GC_RIG_ROOT": self.product},
                            {"GC_RIG": "other", "GC_RIG_ROOT": self.other}):
                for rig in (self.product, "product"):
                    with self.subTest(gc=front, ambient=ambient.get("GC_RIG"), rig=str(rig)):
                        self.assertEqual(self.capture("--rig", rig, *collect_root, front=front, **ambient), want)
                        self.assertEqual(self.capture(*collect_root, "--rig", rig, front=front, **ambient), want)
            with self.subTest(gc=front, city="in front too"):
                self.assertEqual(self.capture("--city", self.city, "--rig", "product", *collect_root, front=front), want)
                self.assertEqual(self.capture("--city", self.city, *collect_root, "--rig", "product", front=front), want)

    def test_without_a_flag_the_rig_of_the_environment_comes_before_the_folder(self) -> None:
        product = {"GC_RIG": "product", "GC_RIG_ROOT": self.product}
        self.assertEqual(self.capture("profiler", "collect", "product-root", cwd=self.other, **product),
                         self.of("product", self.product))
        self.assertEqual(self.capture("profiler", "collect", "other-root", cwd=self.other),
                         self.of("other", self.other))
        # GC_RIG alone names no folder, so the folder decides for both.
        self.assertEqual(self.capture("profiler", "collect", "other-root", cwd=self.other, GC_RIG="product"),
                         self.of("other", self.other))

    def test_a_rig_of_another_city_in_the_environment_is_passed_over(self) -> None:
        self.assertEqual(self.capture("profiler", "collect", "other-root", cwd=self.other,
                                      GC_RIG="stranger", GC_RIG_ROOT=self.elsewhere),
                         self.of("other", self.other))

    def test_a_folder_below_a_rig_means_the_deepest_rig_that_holds_it(self) -> None:
        self.assertEqual(self.capture("profiler", "collect", "product-root", "--rig", self.product / "src"),
                         self.of("product", self.product))
        self.addCleanup(self.rigs)
        self.rigs(nested=self.nested)
        self.assertEqual(self.capture("profiler", "collect", "nested-root", "--rig", self.nested),
                         self.of("nested", self.nested))

    def test_a_checkout_of_its_own_inside_a_rig_keeps_its_own_history(self) -> None:
        # The beads come from the rig that holds the folder, the Git history from
        # the folder that was asked for. "nested" is no rig of the city here.
        link, visitor = self.base / "inner-link", self.product / "visitor"
        link.symlink_to(self.nested / "below")
        subprocess.run(["git", "-C", str(self.other), "worktree", "add", "-q", "--detach", str(visitor)], check=True)
        self.addCleanup(subprocess.run, ["git", "-C", str(self.other), "worktree", "remove", str(visitor)], check=True)
        collect_root = ("profiler", "collect", "product-root")
        for folder, history in ((self.nested, "nested"), (self.nested / "below", "nested"), (link, "nested"),
                                (visitor, "other")):
            want = {**self.of("product", self.product), "git": [f"history of {history}"]}
            for front, way, args, cwd in (("hands-on", "behind", (*collect_root, "--rig", folder), None),
                                          ("keeps", "behind", (*collect_root, "--rig", folder), None),
                                          ("hands-on", "in front", ("--rig", folder, *collect_root), None),
                                          ("keeps", "no flag", collect_root, folder)):
                with self.subTest(gc=front, folder=folder.name, flag=way):
                    self.assertEqual(self.capture(*args, front=front, cwd=cwd), want)

    def test_a_gc_that_keeps_the_flag_gives_the_rigs_own_history_and_the_manifest_says_so(self) -> None:
        # Such a gc names the rig and not the folder, so the command cannot tell.
        def path(*args, front):
            proc, out = self.gc(*args, front=front)
            self.assertEqual(proc.returncode, 0, proc.stderr)
            return json.loads((out / "manifest.json").read_text(encoding="utf-8"))["sources"]["git"]["path"]
        args = ("--rig", self.nested, "profiler", "collect", "product-root")
        self.assertEqual(self.capture(*args, front="keeps"), self.of("product", self.product))
        self.assertEqual(path(*args, front="keeps"), str(self.product))
        self.assertEqual(path(*args, front="hands-on"), str(self.nested))

    def test_the_help_says_whose_history_a_capture_holds(self) -> None:
        text = (SCRIPTS.parent / "commands" / "collect" / "help.md").read_text(encoding="utf-8")
        text = " ".join(text.replace("`", "").split())
        self.assertIn("A checkout of its own inside a rig, or a worktree of another repository there, keeps its own "
                      "Git history: the beads come from the rig that holds the folder, git.json from the folder.", text)
        self.assertIn("A gc that keeps a --rig in front of the command names the rig alone and not the folder that was "
                      "typed, and GC_RIG_ROOT is the rig's folder too: the capture then holds the Git history of the "
                      "rig's own folder. For the inner checkout's, put --rig behind the command.", text)

    def test_a_rig_inside_a_rig_is_meant_in_front_as_behind(self) -> None:
        self.addCleanup(self.rigs)
        self.rigs(nested=self.nested)
        want = self.of("nested", self.nested)
        for front in ("hands-on", "keeps"):
            for rig in (self.nested, self.nested / "below", "nested"):
                with self.subTest(gc=front, rig=str(rig)):
                    self.assertEqual(self.capture("--rig", rig, "profiler", "collect", "nested-root", front=front), want)
                    self.assertEqual(self.capture("profiler", "collect", "nested-root", "--rig", rig, front=front), want)

    def test_of_two_rigs_with_one_folder_the_named_one_is_meant(self) -> None:
        self.addCleanup(self.rigs)
        self.rigs(twin=self.product)
        first, twin = self.of("product", self.product), {**self.of("product", self.product), "sessions": ["twin-session"]}
        tail = ("profiler", "collect", "product-root")
        for front in ("hands-on", "keeps"):
            for name, want in (("product", first), ("twin", twin)):
                with self.subTest(gc=front, rig=name):
                    self.assertEqual(self.capture("--rig", name, *tail, front=front), want)
                    self.assertEqual(self.capture(*tail, "--rig", name, front=front), want)
            # Behind the command the collector takes the first of them for the
            # folder. In front gc refuses the folder, and the collector never runs.
            self.assertEqual(self.capture(*tail, "--rig", self.product, front=front), first)
            proc, _ = self.gc("--rig", self.product, *tail, front=front)
            self.assertEqual((proc.returncode, proc.stderr), (1, f"gc: rig '{self.product}' fits product and twin\n"))

    def test_each_query_names_its_store_outright(self) -> None:
        city = ["--city", str(self.city)]
        for root, folder, rig in (("product-root", self.product, ["--rig", "product"]), ("town-root", self.city, [])):
            with self.subTest(folder=folder.name):
                log = pathlib.Path(tempfile.mkdtemp(dir=self.base)) / "calls"
                self.capture("profiler", "collect", root, "--rig", folder, GC_RIG="other", FAKE_GC_LOG=log)
                calls = [json.loads(line) for line in log.read_text(encoding="utf-8").splitlines()]
                self.assertEqual([c[1:c.index("list")] for c in calls], [[*city, *rig], city])
                self.assertEqual(["--include-infra" in c for c in calls], [False, True])

    def test_a_rigs_name_comes_before_a_folder_of_that_name(self) -> None:
        # As in gc: a checkout may hold a folder that is called like another rig.
        (self.product / "other").mkdir()
        self.addCleanup((self.product / "other").rmdir)
        for front in ("hands-on", "keeps"):
            with self.subTest(gc=front):
                want = self.of("other", self.other)
                self.assertEqual(self.capture("--rig", "other", "profiler", "collect", "other-root",
                                              front=front, cwd=self.product), want)
                self.assertEqual(self.capture("profiler", "collect", "other-root", "--rig", "other",
                                              front=front, cwd=self.product), want)

    def test_a_link_and_a_git_worktree_mean_the_rig_they_belong_to(self) -> None:
        want = self.of("product", self.product)
        link, lane = self.base / "link", self.base / "lane"
        link.symlink_to(self.product / "src")
        subprocess.run(["git", "-C", str(self.product), "worktree", "add", "-q", "--detach", str(lane)], check=True)
        self.assertEqual(self.capture("profiler", "collect", "product-root", "--rig", link), want)
        self.assertEqual(self.capture("profiler", "collect", "product-root", "--rig", ".", cwd=lane), want)
        self.assertEqual(self.capture("profiler", "collect", "product-root", cwd=lane, GC_RIG="other"), want)
        # The city may know the rig by a link too.
        by_link = self.base / "code-link"
        by_link.symlink_to(self.product)
        self.addCleanup(self.rigs)
        self.rigs(product=by_link)
        self.assertEqual(self.capture("profiler", "collect", "product-root", "--rig", self.product),
                         {**want, "rig": str(by_link)})

    def test_the_citys_own_folder_means_the_citys_own_store(self) -> None:
        for args, cwd in ((("--rig", self.city), None), ((), self.city)):
            self.assertEqual(self.capture("profiler", "collect", "town-root", *args, cwd=cwd, GC_RIG="product"),
                             self.of("town", self.city))

    def test_a_folder_in_no_rig_reads_the_citys_own_store_and_says_so(self) -> None:
        got = self.capture("profiler", "collect", "town-root", GC_RIG="product")
        self.assertEqual((got["rig"], got["beads"]), (str(self.elsewhere), ["town-root"]))
        self.assertEqual(len(got["strays"]), 1)
        self.assertIn(str(self.elsewhere), got["strays"][0])
        proc, _ = self.gc("profiler", "collect", "product-root", GC_RIG="product")
        self.assertEqual(proc.returncode, 1)
        self.assertIn(f"{self.elsewhere} belongs to no rig", proc.stderr)
        # The Git history is the folder's own here too.
        stranger = self.base / "stranger"
        git = ["git", "-C", str(stranger), "-c", "user.email=t@example.com", "-c", "user.name=T"]
        stranger.mkdir()
        subprocess.run([*git, "init", "-q"], check=True)
        subprocess.run([*git, "commit", "-q", "--allow-empty", "-m", "history of stranger"], check=True)
        got = self.capture("profiler", "collect", "town-root", "--rig", stranger)
        self.assertEqual((got["beads"], got["git"]), (["town-root"], ["history of stranger"]))

    def test_an_unknown_rig_is_one_plain_error(self) -> None:
        # From inside a rig a mistyped name must not pass for a folder below it.
        # In front gc refuses the mistyped name itself, but not a rig whose folder
        # is gone.
        tail = ("profiler", "collect", "product-root")
        for name, front, args in (("prodct", "keeps", (*tail, "--rig", "prodct")), ("gone", "keeps", (*tail, "--rig", "gone")),
                                  ("gone", "hands-on", ("--rig", "gone", *tail)), ("gone", "keeps", ("--rig", "gone", *tail))):
            with self.subTest(gc=front, args=args):
                proc, out = self.gc(*args, cwd=self.product, front=front)
                self.assertEqual(proc.returncode, 1)
                self.assertIn(f"--rig {name}: no such folder, and no rig of", proc.stderr)
                self.assertIn("with that name has a folder here", proc.stderr)
                self.assertEqual(len(proc.stderr.splitlines()), 1, proc.stderr)
                self.assertFalse((out / "manifest.json").exists())


class RigLookupFaultTests(unittest.TestCase):
    """The rigs come from gc and a worktree's rig from git. Without the first there
    is no capture; without the second there is one when the store is known."""

    GC = """#!/bin/sh
case "$*" in
  *" rig list --json") printf '%s\\n' "$FAKE_ANSWER"; printf "$FAKE_STDERR" >&2; exit "$FAKE_EXIT" ;;
  *--include-infra*) echo '[]' ;;
  *) echo '[{"id": "ga-root", "created_at": "2026-07-01T10:00:00Z", "closed_at": "2026-07-01T11:00:00Z"}]' ;;
esac
"""

    def setUp(self) -> None:
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.base = pathlib.Path(tmp.name).resolve()
        self.rig, self.city, self.away = self.base / "rig", self.base / "city", self.base / "away"
        self.out, self.bin = self.base / "out", self.base / "bin"
        for d in (self.rig, self.city / ".gc", self.away, self.bin):
            d.mkdir(parents=True)
        (self.bin / "gc").write_text(self.GC, encoding="utf-8")
        (self.bin / "gc").chmod(0o755)
        self.rows = [{"name": "rig", "path": str(self.rig)}]

    def collect(self, folder, answer=None, code=0, stderr="", path=None):
        return subprocess.run(
            [sys.executable, str(SCRIPTS / "profile_collect.py"), ROOT,
             "--rig", str(folder), "--city", str(self.city), "--out", str(self.out)],
            capture_output=True, text=True, cwd=self.base,
            env={"PATH": path or f"{self.bin}:{os.environ.get('PATH', '/usr/bin:/bin')}", "HOME": str(self.base),
                 "FAKE_ANSWER": json.dumps({"rigs": self.rows}) if answer is None else answer,
                 "FAKE_STDERR": stderr, "FAKE_EXIT": str(code)})

    def refused(self, proc, *words):
        self.assertEqual(proc.returncode, 1, proc.stderr)
        self.assertEqual(len(proc.stderr.splitlines()), 1, proc.stderr)
        for word in words:
            self.assertIn(word, proc.stderr)
        self.assertFalse((self.out / "manifest.json").exists())

    def gaps(self, proc):
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(proc.stderr, "")
        return json.loads((self.out / "manifest.json").read_text(encoding="utf-8"))["gaps"]

    def test_a_rig_list_that_fails_is_one_plain_line(self) -> None:
        lookup = f"cannot read the rigs of {self.city}"
        self.refused(self.collect(self.rig, code=3, stderr="city.toml: line 4\\nbad key\\n"), lookup, "line 4 bad key")
        self.refused(self.collect(self.rig, answer="Warning: old city"), lookup, "not JSON")
        for answer in ("{}", '{"rigs": null}', '{"rigs": {"rig": 1}}', "[]", "null"):
            with self.subTest(answer=answer):
                self.refused(self.collect(self.rig, answer=answer), lookup, "no list of rigs")
        self.refused(self.collect(self.rig, path=str(self.base)), lookup, "No such file or directory: 'gc'")

    def test_a_row_without_a_name_or_a_path_does_not_stop_another_rig(self) -> None:
        self.rows[:0] = [{"path": str(self.away)}, {"name": "pathless"}, {"name": None, "path": None}, "rig", None]
        self.assertFalse([g for g in self.gaps(self.collect(self.rig)) if "beads" in g])
        self.assertEqual(self.collect("rig").returncode, 0)
        # The rig that has no name cannot be asked for its beads.
        (self.out / "manifest.json").unlink()
        self.refused(self.collect(self.away), f"no name for the rig at {self.away}")

    def test_without_git_a_known_store_is_captured_and_the_gaps_name_git(self) -> None:
        for folder in (self.rig, self.city):
            with self.subTest(folder=folder.name):
                gaps = self.gaps(self.collect(folder, path=str(self.bin)))
                self.assertEqual([g for g in gaps if "git" in g], ["git: [Errno 2] No such file or directory: 'git'"])

    def test_without_git_a_folder_in_no_rig_is_one_plain_line(self) -> None:
        # It may be a git worktree of a rig, so its store is not known.
        self.refused(self.collect(self.away, path=str(self.bin)), str(self.away), "No such file or directory: 'git'")
        (self.bin / "git").write_text("#!/bin/sh\necho 'fatal: detected dubious ownership' >&2\nexit 128\n", encoding="utf-8")
        (self.bin / "git").chmod(0o755)
        self.refused(self.collect(self.away), str(self.away), "fatal: detected dubious ownership")

    def test_a_working_folder_that_is_gone_is_one_plain_line(self) -> None:
        lost = self.base / "lost"
        lost.mkdir()
        proc = subprocess.run(
            ["/bin/sh", "-c", 'rmdir "$PWD" && exec "$0" "$@"', sys.executable, str(SCRIPTS / "profile_collect.py"), ROOT,
             "--city", str(self.city), "--out", str(self.out)], capture_output=True, text=True, cwd=lost,
            env={"PATH": f"{self.bin}:{os.environ.get('PATH', '/usr/bin:/bin')}", "HOME": str(self.base),
                 "FAKE_ANSWER": json.dumps({"rigs": self.rows}), "FAKE_STDERR": "", "FAKE_EXIT": "0"})
        self.refused(proc, "no --rig, and the working folder is gone")

    def test_a_git_that_refuses_the_folder_is_named_in_the_gaps(self) -> None:
        gaps = self.gaps(self.collect(self.rig))
        self.assertEqual(len([g for g in gaps if g.startswith(f"git: {self.rig}: fatal: not a git repository")]), 1, gaps)

    def test_a_lookup_that_runs_into_its_limit(self) -> None:
        run = subprocess.run

        def main(folder, slow):
            def limited(cmd, **kw):
                if cmd[:len(slow)] == slow:
                    raise subprocess.TimeoutExpired(cmd, kw["timeout"])
                return run(cmd, **kw)
            env = {"PATH": f"{self.bin}:{os.environ.get('PATH', '/usr/bin:/bin')}", "HOME": str(self.base),
                   "FAKE_ANSWER": json.dumps({"rigs": self.rows}), "FAKE_STDERR": "", "FAKE_EXIT": "0"}
            argv = ["collect", ROOT, "--rig", str(folder), "--city", str(self.city), "--out", str(self.out)]
            with mock.patch.dict(os.environ, env, clear=True), mock.patch.object(sys, "argv", argv), \
                    mock.patch.object(collect.subprocess, "run", side_effect=limited), \
                    contextlib.redirect_stdout(io.StringIO()):
                collect.main()

        for folder, slow, limit in ((self.rig, ["gc", "--city", str(self.city), "rig", "list"], 300),
                                    (self.away, ["git", "-C", str(self.away)], 60)):
            with self.subTest(slow=slow[0]):
                with self.assertRaises(SystemExit) as ctx:
                    main(folder, slow)
                self.assertIn(f"timed out after {limit} seconds", str(ctx.exception))
                self.assertEqual(len(str(ctx.exception).splitlines()), 1)
                self.assertFalse((self.out / "manifest.json").exists())
        main(self.rig, ["git"])
        gaps = json.loads((self.out / "manifest.json").read_text(encoding="utf-8"))["gaps"]
        self.assertEqual(len([g for g in gaps if g.startswith("git: ") and "timed out after 60 seconds" in g]), 1, gaps)


class UnlimitedCaptureTests(unittest.TestCase):
    def test_both_queries_request_every_row(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = bead(ROOT, created_at="2026-07-01T10:00:00Z", closed_at="2026-07-01T11:00:00Z")
            rig = [bead(f"unrelated-{i}") for i in range(55)] + [root]
            sessions = [bead(f"session-{i}", issue_type="session", labels=["agent:rig/worker"],
                             created_at="2026-07-01T10:05:00Z") for i in range(56)]
            queries = []
            def fake_bd(args, cwd):
                queries.append(args)
                rows = sessions if "--include-infra" in args else rig
                return rows if "--limit" in args and args[args.index("--limit") + 1] == "0" else rows[:50]
            argv = ["collect", ROOT, "--rig", tmp + "/rig", "--city", tmp + "/city", "--out", tmp + "/out"]
            with mock.patch.object(collect, "bd_json", side_effect=fake_bd), \
                    mock.patch.object(collect, "find_rig", return_value=(tmp + "/rig", "rig", tmp + "/rig")), \
                    mock.patch.object(sys, "argv", argv):
                collect.main()
            captured = json.loads(pathlib.Path(tmp, "out", "session-beads.json").read_text())
            self.assertEqual(len(captured), 56)
            self.assertEqual(len(queries), 2)

    def test_closure_marks_context_without_mutating_source(self):
        source = bead("source", created_at="2026-06-01T00:00:00Z")
        run = bead(ROOT, metadata={"gc.source_bead_id": "source"})
        captured = {b["id"]: b for b in collect.closure([source, run], ROOT)}
        self.assertEqual(captured["source"].get("profile_role"), "context")
        self.assertEqual(captured[ROOT].get("profile_role"), "hierarchy")
        self.assertNotIn("profile_role", source)


if __name__ == "__main__":
    unittest.main()
