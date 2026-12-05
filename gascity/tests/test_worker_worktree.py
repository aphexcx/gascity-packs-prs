"""Contract tests for gascity/assets/scripts/worker-worktree.sh.

Each test builds a throwaway "remote" (bare repo) plus a rig checkout, then
runs the script the way gc runs a pre_start command: cwd = the work dir,
GC_DIR / GC_RIG_ROOT / GC_TRIGGER_BEAD_ID in the environment. One row per
contract line in the script header; the rig root is checked untouched after
every case.
"""

from __future__ import annotations

import json
import os
import pathlib
import shutil
import subprocess
import tempfile
import time
import unittest


SCRIPT = pathlib.Path(__file__).resolve().parents[1] / "assets" / "scripts" / "worker-worktree.sh"

# gc 72aeaaffa: template_resolve.go (settings/scripts), cmd_start.go
# (stageHookFiles), skill_integration.go (skillSnapshotFilePath), and
# internal/bootstrap/packs/core/overlay/per-provider (including Kiro).
STAGED_START_FILES = (
    ".gc/settings.json",
    ".gc/scripts/worker-worktree.sh",
    ".gc/scripts/nested/.helper",
    ".gc/tmp/skill-catalog-rig_worker.b64",
    ".gc/tmp/skill-catalog-rig_worker-2.b64",
    "hooks/claude.json",
    ".gemini/settings.json",
    ".codex/hooks.json",
    ".agents/hooks.json",
    ".opencode/plugins/gascity.js",
    ".mimocode/plugin/gascity.js",
    ".github/hooks/gascity.json",
    ".github/copilot-instructions.md",
    ".cursor/hooks.json",
    ".pi/extensions/gc-hooks.js",
    ".omp/hooks/gc-hook.ts",
    ".kimi/config.toml",
    ".kimi/hooks/gascity-session-start.py",
    ".kiro/agents/gascity.json",
    "AGENTS.md",
)


# The lane's own identities, as gc exports them to a session's pre_start.
# GC_SESSION_ID is set only on the case that tests it: on a host running a
# city, a process that carries a session id the city does not know can be
# sent SIGTERM while it runs, which would cut a long fixture short.
SESSION_ID = "ci-test-sid"
LANE_IDENTITY = {
    "GC_SESSION_NAME": "rig--worker-sname",
    "GC_ALIAS": "rig/worker-alias",
    "GC_AGENT": "rig/worker-agent",
    "GC_TEMPLATE": "rig/worker",
}

# A stand-in for `gc bd show ID --json`. A bead written by Fixture.set_bead is
# answered as written; any other id is an open ticket routed to this lane's
# template, the premise of every case that does not test the bead's status.
# FAKE_GC_MODE makes the read fail the ways a real one can.
FAKE_GC = r'''
import json, os, sys, time
args = sys.argv[1:]
# The argv tail gc receives for its bead read; this fake never runs a store command.
if len(args) != 4 or args[0] != "bd" or args[1] != "show" or args[3] != "--json":
    sys.exit(64)
bead = args[2]
mode = os.environ.get("FAKE_GC_MODE", "")
with open(os.path.join(os.environ["FAKE_GC_DIR"], "calls"), "a", encoding="utf-8") as calls:
    calls.write(bead + "\n")
with open(os.path.join(os.environ["FAKE_GC_DIR"], "cwd"), "a", encoding="utf-8") as cwd:
    cwd.write(os.getcwd() + "\n")
if mode == "exit":
    sys.stderr.write("Error: no issue found matching %s\n" % bead)
    sys.exit(1)
if mode == "badjson":
    print("not json")
    sys.exit(0)
if mode == "sleep":
    time.sleep(30)
with open(os.path.join(os.environ["FAKE_GC_DIR"], "beads.json"), encoding="utf-8") as f:
    beads = json.load(f)
row = beads.get(bead) or {
    "id": bead, "status": "open", "assignee": "",
    "metadata": {"gc.routed_to": os.environ.get("GC_TEMPLATE", "")},
}
if mode == "wrong-id":
    row = dict(row, id=bead + "x")
print(json.dumps([row]), flush=True)
if mode == "orphan":
    # gc answers and exits at once, but a child in its own session keeps
    # gc's stdout and stderr open for longer than the read's bound.
    import subprocess
    subprocess.Popen([sys.executable, "-c", "import time; time.sleep(6)"], start_new_session=True)
'''


def git(cwd: pathlib.Path, *args: str) -> str:
    return subprocess.run(
        ["git", "-C", str(cwd), *args],
        check=True,
        capture_output=True,
        text=True,
    ).stdout.strip()


def commit(repo: pathlib.Path, name: str, content: str, message: str) -> str:
    (repo / name).write_text(content, encoding="utf-8")
    git(repo, "add", name)
    git(
        repo,
        "-c", "user.name=t", "-c", "user.email=t@example.invalid",
        "commit", "--quiet", "-m", message,
    )
    return git(repo, "rev-parse", "HEAD")


class Fixture:
    def __init__(self, root: pathlib.Path) -> None:
        self.root = root
        self.remote = root / "remote.git"
        self.rig = root / "rig"
        self.city = root / "city"
        self.city.mkdir()
        subprocess.run(["git", "init", "--quiet", "--bare", "-b", "main", str(self.remote)], check=True)
        subprocess.run(["git", "init", "--quiet", "-b", "main", str(self.rig)], check=True)
        git(self.rig, "remote", "add", "origin", str(self.remote))
        self.main_sha = commit(self.rig, "README.md", "hello\n", "init")
        git(self.rig, "push", "--quiet", "-u", "origin", "main")
        git(self.rig, "remote", "set-head", "origin", "main")
        self.rig_status_before = self.rig_snapshot()
        self.fake_gc_dir = root / "fake-gc"
        self.fake_gc_dir.mkdir()
        (self.fake_gc_dir / "fake_gc.py").write_text(FAKE_GC, encoding="utf-8")
        (self.fake_gc_dir / "beads.json").write_text("{}", encoding="utf-8")
        self.gc = self.fake_gc_dir / "gc"
        self.gc.write_text(f'#!/bin/sh\nexec python3 -I "{self.fake_gc_dir}/fake_gc.py" "$@"\n', encoding="utf-8")
        self.gc.chmod(0o755)

    def set_bead(self, bead: str, status: str, assignee: str = "", routed_to: str | None = None) -> None:
        """What `gc bd show BEAD --json` answers for BEAD from now on."""
        path = self.fake_gc_dir / "beads.json"
        beads = json.loads(path.read_text(encoding="utf-8"))
        metadata = {} if routed_to is None else {"gc.routed_to": routed_to}
        beads[bead] = {"id": bead, "status": status, "assignee": assignee, "metadata": metadata}
        path.write_text(json.dumps(beads), encoding="utf-8")

    def bead_reads(self) -> list[str]:
        calls = self.fake_gc_dir / "calls"
        return calls.read_text(encoding="utf-8").split() if calls.exists() else []

    def bead_read_dirs(self) -> list[str]:
        cwd = self.fake_gc_dir / "cwd"
        return cwd.read_text(encoding="utf-8").splitlines() if cwd.exists() else []

    def rig_snapshot(self) -> tuple[str, str, str]:
        return (
            git(self.rig, "rev-parse", "--abbrev-ref", "HEAD"),
            git(self.rig, "rev-parse", "HEAD"),
            git(self.rig, "status", "--porcelain"),
        )

    def push_branch(self, name: str, filename: str = "feature.txt") -> str:
        """Create a branch on the remote (not present locally in the rig)."""
        scratch = self.root / f"scratch-{name.replace('/', '_')}"
        subprocess.run(["git", "clone", "--quiet", str(self.remote), str(scratch)], check=True)
        git(scratch, "switch", "--quiet", "-c", name)
        sha = commit(scratch, filename, f"{name}\n", f"work on {name}")
        git(scratch, "push", "--quiet", "origin", name)
        return sha

    def push_branch_on(self, remote: str, name: str, filename: str) -> str:
        sha = self.push_branch(name, filename)
        git(self.rig, "fetch", "--quiet", remote)
        return sha

    def script_env(self, workdir: pathlib.Path, env_extra: dict[str, str] | None = None) -> dict[str, str]:
        """The script's environment, as gc gives a pre_start. The session running
        these tests is itself a gc worker: none of its trigger, identity or
        bead-read settings reach the script, and the bead read goes to the fake gc."""
        inherited = {
            key: value for key, value in os.environ.items()
            if key not in ("GC_TRIGGER_BEAD_ID", "WORKER_WORKTREE_BEAD_READ_WAIT", "FAKE_GC_MODE", "GC_SESSION_ID")
        }
        return {
            **inherited,
            "GC_DIR": str(workdir),
            "GC_RIG_ROOT": str(self.rig),
            "GC_CITY": str(self.city),
            "WORKER_WORKTREE_LOCK_WAIT": "10",
            "WORKER_WORKTREE_GC": str(self.gc),
            "FAKE_GC_DIR": str(self.fake_gc_dir),
            **LANE_IDENTITY,
            **(env_extra or {}),
        }

    def run(self, workdir: pathlib.Path, bead: str | None, *extra: str, check: bool = True, mkdir: bool = True, env_extra: dict[str, str] | None = None) -> subprocess.CompletedProcess[str]:
        env = self.script_env(workdir, env_extra)
        if bead is not None:
            env["GC_TRIGGER_BEAD_ID"] = bead
        if mkdir:
            workdir.mkdir(parents=True, exist_ok=True)  # gc MkdirAll's work_dir before pre_start
        proc = subprocess.run(
            ["sh", str(SCRIPT), *extra],
            cwd=str(workdir) if workdir.is_dir() else str(self.city),
            env=env,
            capture_output=True,
            text=True,
        )
        if check:
            assert proc.returncode == 0, f"stdout={proc.stdout!r}\nstderr={proc.stderr!r}"
        return proc


class WorkerWorktreeTests(unittest.TestCase):
    def setUp(self) -> None:
        self._tmp = tempfile.TemporaryDirectory()
        self.fx = Fixture(pathlib.Path(self._tmp.name).resolve())
        self.lane = self.fx.city / ".worktrees" / "rig" / "lane-worker"

    def tearDown(self) -> None:
        # The rig root's working tree is never touched, whatever the case.
        self.assertEqual(self.fx.rig_snapshot(), self.fx.rig_status_before)
        self._tmp.cleanup()

    def branch_of(self, path: pathlib.Path) -> str:
        return git(path, "rev-parse", "--abbrev-ref", "HEAD")

    def assert_is_worktree(self, path: pathlib.Path) -> None:
        common = pathlib.Path(git(path, "rev-parse", "--git-common-dir"))
        if not common.is_absolute():
            common = path / common
        self.assertEqual(common.resolve(), (self.fx.rig / ".git").resolve())

    def asides(self, lane: pathlib.Path | None = None) -> list[pathlib.Path]:
        lane = lane or self.lane
        return sorted(lane.parent.glob(f"{lane.name}.aside-*"))

    def seed_start_files(self, lane: pathlib.Path) -> dict[str, tuple[bytes, int, int]]:
        for name in STAGED_START_FILES:
            path = lane / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(f"staged {name}\n".encode())
            path.chmod(0o700 if "/scripts/" in name else 0o600)
        return self.start_file_snapshot(lane)

    def start_file_snapshot(self, lane: pathlib.Path) -> dict[str, tuple[bytes, int, int]]:
        return {
            name: ((lane / name).read_bytes(), (lane / name).stat().st_mode, (lane / name).stat().st_ino)
            for name in STAGED_START_FILES
        }

    # --- fresh work dir -----------------------------------------------------------

    def test_empty_workdir_new_bead_creates_branch_from_base(self) -> None:
        proc = self.fx.run(self.lane, "gp-abc1")
        self.assert_is_worktree(self.lane)
        self.assertEqual(self.branch_of(self.lane), "gp-abc1")
        self.assertEqual(git(self.lane, "rev-parse", "HEAD"), self.fx.main_sha)
        self.assertTrue((self.lane / "README.md").is_file())
        self.assertEqual(proc.stdout.split(), ["WORKTREE", str(self.lane), "gp-abc1", self.fx.main_sha[:7]])

    def test_staged_start_files_survive_fresh_worktree_in_place(self) -> None:
        seeds = self.seed_start_files(self.lane)
        inode = self.lane.stat().st_ino
        self.fx.run(self.lane, "gp-abc1")
        self.assert_is_worktree(self.lane)
        self.assertEqual(self.branch_of(self.lane), "gp-abc1")
        self.assertEqual(self.start_file_snapshot(self.lane), seeds)
        self.assertEqual(self.lane.stat().st_ino, inode)
        self.assertEqual((self.lane / "README.md").read_text(), "hello\n")
        self.assertEqual(self.asides(), [])
        self.assertEqual(list(self.lane.parent.iterdir()), [self.lane])
        registration = git(self.fx.rig, "worktree", "list", "--porcelain")
        self.assertIn(f"worktree {self.lane}\n", registration)
        # Repair both directions: commands in the lane AND from the rig work.
        git(self.fx.rig, "worktree", "lock", str(self.lane))
        git(self.fx.rig, "worktree", "unlock", str(self.lane))

    def test_staged_start_files_on_existing_worktree_are_left_alone(self) -> None:
        self.fx.run(self.lane, "gp-abc1")
        seeds = self.seed_start_files(self.lane)
        metadata = (self.lane / ".git").read_bytes()
        first = git(self.lane, "rev-parse", "HEAD")
        self.fx.run(self.lane, "gp-abc1")
        self.assertEqual(self.start_file_snapshot(self.lane), seeds)
        self.assertEqual((self.lane / ".git").read_bytes(), metadata)
        self.assertEqual(git(self.lane, "rev-parse", "HEAD"), first)
        self.assertEqual(self.asides(), [])

    def test_staged_start_files_plus_stray_content_still_go_aside(self) -> None:
        for index, stray in enumerate((
            "stray.txt", ".hidden", ".gc/unknown", ".gc/tmp/other.b64",
            ".gc/tmp/skill-catalog-worker.tmp", ".codex/config.toml",
            ".agents/skills/custom/SKILL.md", ".github/hooks/other.json",
            ".gc/tmp/skill-catalog-worker.b64/stray",
        )):
            with self.subTest(stray=stray):
                lane = self.lane.with_name(f"lane-stray-{index}")
                seeds = self.seed_start_files(lane)
                path = lane / stray
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_text("keep stray\n")
                self.fx.run(lane, f"gp-stray{index}")
                asides = self.asides(lane)
                self.assertEqual(len(asides), 1)
                self.assertRegex(asides[0].name, rf"^{lane.name}\.aside-\d{{8}}T\d{{6}}Z(?:-\d+)?$")
                self.assertEqual(self.start_file_snapshot(asides[0]), seeds)
                self.assertEqual((asides[0] / stray).read_text(), "keep stray\n")
                self.assertEqual((lane / ".gc/settings.json").read_bytes(), seeds[".gc/settings.json"][0])
                self.assertFalse((lane / stray).exists())
                self.assert_is_worktree(lane)

    def test_staged_start_file_symlink_is_not_treated_as_empty(self) -> None:
        external = self.fx.root / "external"
        external.write_text("keep external\n")
        (self.lane / ".gc").mkdir(parents=True)
        (self.lane / ".gc/settings.json").symlink_to(external)
        self.fx.run(self.lane, "gp-link1")
        self.assertEqual(len(self.asides()), 1)
        self.assertTrue((self.asides()[0] / ".gc/settings.json").is_symlink())
        self.assertFalse((self.lane / ".gc/settings.json").is_symlink())
        self.assertFalse((self.lane / ".gc/settings.json").exists())
        self.assertEqual(external.read_text(), "keep external\n")

    def test_staged_start_files_do_not_copy_a_nested_checkout(self) -> None:
        nested = self.lane / ".gc/scripts/project"
        nested.mkdir(parents=True)
        git(nested, "init", "--quiet")
        commit(nested, "source", "repository content\n", "local work")
        self.fx.run(self.lane, "gp-nested1")
        aside, = self.asides()
        self.assertEqual((aside / ".gc/scripts/project/source").read_text(), "repository content\n")
        self.assertFalse(nested.exists())

    def test_staged_start_files_survive_detached_and_local_branch_creation(self) -> None:
        for index, bead in enumerate((None, "gp-local1")):
            with self.subTest(bead=bead):
                lane = self.lane.with_name(f"lane-mode-{index}")
                if bead:
                    git(self.fx.rig, "branch", bead, "HEAD")
                seeds = self.seed_start_files(lane)
                self.fx.run(lane, bead)
                self.assert_is_worktree(lane)
                self.assertEqual(self.branch_of(lane), bead or "HEAD")
                self.assertEqual(self.start_file_snapshot(lane), seeds)
                self.assertEqual(self.asides(lane), [])

    def test_staged_start_file_collision_fails_without_overwriting_ignored_seed(self) -> None:
        self.fx.push_branch("gp-collision1")
        scratch = self.fx.root / "scratch-gp-collision1"
        (scratch / ".gc").mkdir()
        commit(scratch, ".gc/settings.json", "tracked settings\n", "track settings")
        git(scratch, "push", "--quiet", "origin", "gp-collision1")
        # Shared excludes make the seed ignored, but it must still be protected.
        (self.fx.rig / ".git/info/exclude").write_text(".gc/\n")
        seeds = self.seed_start_files(self.lane)
        proc = self.fx.run(self.lane, "gp-collision1", check=False)
        self.assertNotEqual(proc.returncode, 0)
        self.assertIn("already exists", proc.stderr)
        self.assertEqual(self.start_file_snapshot(self.lane), seeds)
        self.assertEqual(self.asides(), [])

    def test_invalid_bead_does_not_move_seeds_or_leave_temporary_directory(self) -> None:
        seeds = self.seed_start_files(self.lane)
        proc = self.fx.run(self.lane, "invalid..branch", check=False)
        self.assertNotEqual(proc.returncode, 0)
        self.assertEqual(self.start_file_snapshot(self.lane), seeds)
        self.assertFalse((self.lane / ".git").exists())
        self.assertEqual(list(self.lane.parent.iterdir()), [self.lane])

    def test_unexpected_empty_directory_alongside_seeds_still_goes_aside(self) -> None:
        seeds = self.seed_start_files(self.lane)
        (self.lane / ".gc/not-staged").mkdir()
        self.fx.run(self.lane, "gp-empty1")
        self.assertEqual(len(self.asides()), 1)
        self.assertEqual(self.start_file_snapshot(self.asides()[0]), seeds)
        self.assertTrue((self.asides()[0] / ".gc/not-staged").is_dir())

    def test_workdir_that_does_not_exist_yet_is_created_when_its_parent_does(self) -> None:
        self.lane.parent.mkdir(parents=True)
        proc = self.fx.run(self.lane, "gp-abc1", mkdir=False)
        self.assert_is_worktree(self.lane)
        self.assertEqual(self.branch_of(self.lane), "gp-abc1")
        self.assertEqual(proc.stdout.split()[1], str(self.lane))

    def test_rerun_is_idempotent(self) -> None:
        self.fx.run(self.lane, "gp-abc1")
        first = git(self.lane, "rev-parse", "HEAD")
        proc = self.fx.run(self.lane, "gp-abc1")
        self.assertEqual(self.branch_of(self.lane), "gp-abc1")
        self.assertEqual(git(self.lane, "rev-parse", "HEAD"), first)
        self.assertNotIn("WARN", proc.stderr)
        self.assertEqual(self.asides(), [])

    def test_new_branch_tracks_fresh_remote_tip_not_stale_local_main(self) -> None:
        # The rig checkout lags: origin/main moves on, local main does not.
        newer = self.fx.push_branch("main-advance", "newer.txt")
        scratch = self.fx.root / "scratch-main-advance"
        git(scratch, "push", "--quiet", "origin", "main-advance:main")
        self.fx.run(self.lane, "gp-abc1")
        self.assertEqual(git(self.lane, "rev-parse", "HEAD"), newer)
        self.assertEqual(git(self.fx.rig, "rev-parse", "main"), self.fx.main_sha)

    # --- bead branch resolution -------------------------------------------------------

    def test_existing_remote_branch_named_for_bead_is_checked_out_and_tracked(self) -> None:
        sha = self.fx.push_branch("fix/gp-def2-resume-me")
        self.fx.run(self.lane, "gp-def2")
        self.assertEqual(self.branch_of(self.lane), "fix/gp-def2-resume-me")
        self.assertEqual(git(self.lane, "rev-parse", "HEAD"), sha)
        self.assertEqual(git(self.lane, "rev-parse", "--abbrev-ref", "@{upstream}"), "origin/fix/gp-def2-resume-me")
        self.assertTrue((self.lane / "feature.txt").is_file())

    def test_bead_id_must_match_as_a_whole_token(self) -> None:
        # gp-abc10 and xgp-abc1 are other beads; gp-abc1 has no branch yet.
        self.fx.push_branch("fix/gp-abc10-unrelated", "a.txt")
        self.fx.push_branch("xgp-abc1-unrelated", "b.txt")
        self.fx.push_branch("gp-abc1x", "c.txt")
        self.fx.run(self.lane, "gp-abc1")
        self.assertEqual(self.branch_of(self.lane), "gp-abc1")
        self.assertEqual(git(self.lane, "rev-parse", "HEAD"), self.fx.main_sha)

    def test_bead_id_matches_with_slash_dash_and_dot_boundaries(self) -> None:
        for name, filename in (("feat/gp-tok1", "a.txt"),):
            sha = self.fx.push_branch(name, filename)
        self.fx.run(self.lane, "gp-tok1")
        self.assertEqual(self.branch_of(self.lane), "feat/gp-tok1")
        self.assertEqual(git(self.lane, "rev-parse", "HEAD"), sha)

    def test_bead_id_with_regex_characters_is_matched_literally(self) -> None:
        self.fx.push_branch("gp-dotxx-other", "a.txt")  # would match 'gp-dot.x' as a regex
        self.fx.run(self.lane, "gp-dot.x")
        self.assertEqual(self.branch_of(self.lane), "gp-dot.x")
        self.assertEqual(git(self.lane, "rev-parse", "HEAD"), self.fx.main_sha)

    def test_ambiguous_bead_branches_fail_closed(self) -> None:
        self.fx.push_branch("gp-amb1-first", "a.txt")
        self.fx.push_branch("gp-amb1-second", "b.txt")
        proc = self.fx.run(self.lane, "gp-amb1", check=False)
        self.assertNotEqual(proc.returncode, 0)
        self.assertIn("several branches", proc.stderr)
        self.assertIn("gp-amb1-first", proc.stderr)
        self.assertIn("gp-amb1-second", proc.stderr)
        self.assertFalse((self.lane / ".git").exists())

    def test_fresh_lane_prefers_exact_bead_branch_over_upstream_twin(self) -> None:
        git(self.fx.rig, "branch", "gp-twin1", "HEAD")
        git(self.fx.rig, "branch", "gp-twin1-upstream", "HEAD")
        seeds = self.seed_start_files(self.lane)
        proc = self.fx.run(self.lane, "gp-twin1")
        self.assertEqual(self.branch_of(self.lane), "gp-twin1")
        self.assertIn("exact bead branch", proc.stderr)
        self.assertEqual(self.start_file_snapshot(self.lane), seeds)
        self.assertEqual(self.asides(), [])

    def test_fresh_lane_prefers_remote_exact_branch_over_local_twin(self) -> None:
        sha = self.fx.push_branch("gp-twin2")
        git(self.fx.rig, "branch", "gp-twin2-upstream", "HEAD")
        self.seed_start_files(self.lane)
        proc = self.fx.run(self.lane, "gp-twin2")
        self.assertEqual(self.branch_of(self.lane), "gp-twin2")
        self.assertEqual(git(self.lane, "rev-parse", "HEAD"), sha)
        self.assertEqual(git(self.lane, "rev-parse", "--abbrev-ref", "@{upstream}"), "origin/gp-twin2")
        self.assertIn("exact bead branch", proc.stderr)
        self.assertEqual(self.asides(), [])

    def test_clean_lane_on_upstream_twin_keeps_its_branch_even_with_exact_name(self) -> None:
        git(self.fx.rig, "branch", "gp-twin3-upstream", "HEAD")
        self.fx.run(self.lane, "gp-twin3")
        git(self.fx.rig, "branch", "gp-twin3", "HEAD")
        seeds = self.seed_start_files(self.lane)
        metadata = (self.lane / ".git").read_bytes()
        proc = self.fx.run(self.lane, "gp-twin3")
        self.assertEqual(self.branch_of(self.lane), "gp-twin3-upstream")
        self.assertIn("clean lane candidate", proc.stderr)
        self.assertEqual(self.start_file_snapshot(self.lane), seeds)
        self.assertEqual((self.lane / ".git").read_bytes(), metadata)
        self.assertEqual(self.asides(), [])

    def test_clean_lane_candidate_breaks_tie_without_exact_name(self) -> None:
        git(self.fx.rig, "branch", "gp-twin4-a", "HEAD")
        self.fx.run(self.lane, "gp-twin4")
        git(self.fx.rig, "branch", "gp-twin4-b", "HEAD")
        proc = self.fx.run(self.lane, "gp-twin4")
        self.assertEqual(self.branch_of(self.lane), "gp-twin4-a")
        self.assertIn("clean lane candidate", proc.stderr)
        self.assertEqual(self.asides(), [])

    def test_dirty_lane_candidate_is_moved_aside_before_exact_branch_selection(self) -> None:
        git(self.fx.rig, "branch", "gp-twin5-upstream", "HEAD")
        self.fx.run(self.lane, "gp-twin5")
        git(self.fx.rig, "branch", "gp-twin5", "HEAD")
        (self.lane / "README.md").write_text("keep dirty\n")
        self.fx.run(self.lane, "gp-twin5")
        self.assertEqual(self.branch_of(self.lane), "gp-twin5")
        self.assertEqual(len(self.asides()), 1)
        self.assertEqual((self.asides()[0] / "README.md").read_text(), "keep dirty\n")

    def test_bead_branch_checked_out_elsewhere_is_not_stolen(self) -> None:
        other = self.fx.root / "other worktree"  # a space: the porcelain parser must keep it
        git(self.fx.rig, "worktree", "add", "--quiet", "-b", "gp-ghi3-elsewhere", str(other), "origin/main")
        sha = commit(other, "elsewhere.txt", "x\n", "elsewhere work")
        proc = self.fx.run(self.lane, "gp-ghi3")
        self.assertEqual(self.branch_of(self.lane), "HEAD")  # detached
        self.assertEqual(git(self.lane, "rev-parse", "HEAD"), sha)
        self.assertIn("WARN", proc.stderr)
        self.assertIn(str(other), proc.stderr)
        self.assertNotIn("work in that worktree", proc.stderr)
        self.assertEqual(self.branch_of(other), "gp-ghi3-elsewhere")
        self.assertEqual(proc.stdout.split()[2], "detached")

    def test_existing_local_branch_left_by_a_detached_lane_is_checked_out(self) -> None:
        # The do-work handoff: the run operator's lane created the item's branch,
        # committed on it, then detached (git allows one worktree per branch).
        # The next role's lane reuses that LOCAL branch, which was never pushed:
        # nothing is created from the base, no WARN, the operator's lane is untouched.
        operator = self.fx.city / ".worktrees" / "rig" / "lane-operator"
        self.fx.run(operator, "gp-hand1")
        sha = commit(operator, "item.txt", "prepared\n", "item branch work")
        git(operator, "switch", "--detach")
        proc = self.fx.run(self.lane, "gp-hand1")
        self.assertEqual(self.branch_of(self.lane), "gp-hand1")
        self.assertEqual(git(self.lane, "rev-parse", "HEAD"), sha)
        self.assertTrue((self.lane / "item.txt").is_file())
        self.assertNotIn("WARN", proc.stderr)
        self.assertEqual(proc.stdout.split()[2], "gp-hand1")
        self.assertEqual(self.branch_of(operator), "HEAD")  # the operator's lane stays detached
        self.assertEqual(git(operator, "rev-parse", "HEAD"), sha)
        self.assertEqual(self.asides(), [])

    def test_tag_with_the_bead_branch_name_neither_hides_the_branch_nor_fails_the_start(self) -> None:
        # gp-d6gd (codex r3/r4): a tag `gp-tag1` beside the branch `gp-tag1` makes
        # `%(refname:short)` and `rev-parse --abbrev-ref HEAD` print `heads/gp-tag1`.
        # The listing and the verification use full ref names, so the branch is
        # found under its name, checked out, and the run reports it.
        operator = self.fx.city / ".worktrees" / "rig" / "lane-operator"
        self.fx.run(operator, "gp-tag1")
        sha = commit(operator, "item.txt", "prepared\n", "item branch work")
        git(operator, "switch", "--detach")
        git(self.fx.rig, "tag", "gp-tag1", self.fx.main_sha)
        self.assertEqual(git(self.fx.rig, "for-each-ref", "--format=%(refname:short)", "refs/heads/gp-tag1"), "heads/gp-tag1")
        proc = self.fx.run(self.lane, "gp-tag1")
        self.assertEqual(git(self.lane, "symbolic-ref", "HEAD"), "refs/heads/gp-tag1")
        self.assertEqual(git(self.lane, "rev-parse", "HEAD"), sha)
        self.assertEqual(proc.stdout.split()[2], "gp-tag1")
        self.assertNotIn("WARN", proc.stderr)
        # Re-running on the lane already on the branch is the idempotent no-op.
        proc = self.fx.run(self.lane, "gp-tag1")
        self.assertEqual(proc.stdout.split()[2], "gp-tag1")
        self.assertEqual(self.asides(), [])

    def test_tag_named_like_the_remote_branch_neither_redirects_nor_fails_the_tracked_start(self) -> None:
        # gp-d6gd round 2 (codex r5): a `--track` start point is a commit-ish, so
        # with a tag `origin/<branch>` at the base the bare start point is
        # ambiguous and git refuses ("ambiguous object name"); the script starts
        # from `refs/remotes/<remote>/<branch>`, which is the branch, on both the
        # fresh-lane path (worktree add) and the existing-lane path (switch).
        sha = self.fx.push_branch("fix/gp-def2-resume-me")
        git(self.fx.rig, "tag", "origin/fix/gp-def2-resume-me", self.fx.main_sha)
        proc = self.fx.run(self.lane, "gp-def2")
        self.assertEqual(git(self.lane, "symbolic-ref", "HEAD"), "refs/heads/fix/gp-def2-resume-me")
        self.assertEqual(git(self.lane, "rev-parse", "HEAD"), sha)
        self.assertEqual(git(self.lane, "rev-parse", "--symbolic-full-name", "@{upstream}"), "refs/remotes/origin/fix/gp-def2-resume-me")
        self.assertTrue((self.lane / "feature.txt").is_file())
        self.assertNotIn("WARN", proc.stderr)
        # The existing-lane path: a lane on another bead moves onto the remote-only branch.
        other = self.fx.city / ".worktrees" / "rig" / "lane-other"
        self.fx.run(other, "gp-zzz9")
        sha_3 = self.fx.push_branch("fix/gp-def3-resume-me", "third.txt")
        git(self.fx.rig, "tag", "origin/fix/gp-def3-resume-me", self.fx.main_sha)
        proc = self.fx.run(other, "gp-def3")
        self.assertEqual(git(other, "symbolic-ref", "HEAD"), "refs/heads/fix/gp-def3-resume-me")
        self.assertEqual(git(other, "rev-parse", "HEAD"), sha_3)
        self.assertEqual(git(other, "rev-parse", "--symbolic-full-name", "@{upstream}"), "refs/remotes/origin/fix/gp-def3-resume-me")
        self.assertNotIn("WARN", proc.stderr)
        self.assertEqual(self.asides(other), [])
        # The tags never moved and still answer the base by bare name.
        self.assertEqual(git(self.fx.rig, "rev-parse", "refs/tags/origin/fix/gp-def2-resume-me"), self.fx.main_sha)

    def test_tag_named_like_origin_main_does_not_move_the_base(self) -> None:
        # gp-d6gd round 2 (codex r5): with no origin/HEAD the fallback base was the
        # bare `origin/main`, which a tag `origin/main` at an older commit shadows;
        # the generated base is a full ref on every path (symbolic ref, main, master).
        newer = self.fx.push_branch("main-advance", "newer.txt")
        scratch = self.fx.root / "scratch-main-advance"
        git(scratch, "push", "--quiet", "origin", "main-advance:main")
        git(self.fx.rig, "tag", "origin/main", self.fx.main_sha)
        git(self.fx.rig, "remote", "set-head", "origin", "--delete")
        self.fx.run(self.lane, "gp-abc1")
        self.assertEqual(self.branch_of(self.lane), "gp-abc1")
        self.assertEqual(git(self.lane, "rev-parse", "HEAD"), newer)
        git(self.fx.rig, "remote", "set-head", "origin", "main")
        other = self.fx.city / ".worktrees" / "rig" / "lane-other"
        self.fx.run(other, "gp-abc2")
        self.assertEqual(git(other, "rev-parse", "HEAD"), newer)
        detached = self.fx.city / ".worktrees" / "rig" / "lane-detached"
        self.fx.run(detached, None)
        self.assertEqual(self.branch_of(detached), "HEAD")
        self.assertEqual(git(detached, "rev-parse", "HEAD"), newer)
        self.assertEqual(git(self.fx.rig, "rev-parse", "refs/tags/origin/main"), self.fx.main_sha)

    def test_rerun_under_a_path_with_spaces_keeps_its_own_branch(self) -> None:
        lane = self.fx.city / "lanes with spaces" / "lane worker"
        self.fx.run(lane, "gp-spc1")
        self.assertEqual(self.branch_of(lane), "gp-spc1")
        proc = self.fx.run(lane, "gp-spc1")
        self.assertEqual(self.branch_of(lane), "gp-spc1")  # not mis-detected as "elsewhere" and detached
        self.assertNotIn("WARN", proc.stderr)

    # --- existing lane ------------------------------------------------------------------

    def test_clean_lane_on_old_bead_switches_to_new_bead(self) -> None:
        self.fx.run(self.lane, "gp-old1")
        commit(self.lane, "old.txt", "old\n", "old bead work")
        # Untracked files (staged skills, hooks, node_modules) never count as dirt.
        (self.lane / ".agents").mkdir()
        (self.lane / ".agents" / "skills.txt").write_text("x", encoding="utf-8")
        proc = self.fx.run(self.lane, "gp-new2")
        self.assertEqual(self.branch_of(self.lane), "gp-new2")
        self.assertEqual(git(self.lane, "rev-parse", "HEAD"), self.fx.main_sha)
        self.assertFalse((self.lane / "old.txt").exists())
        self.assertTrue((self.lane / ".agents" / "skills.txt").is_file())
        self.assertEqual(self.asides(), [])
        # The old bead's branch and commit survive.
        self.assertTrue(git(self.fx.rig, "rev-parse", "--verify", "gp-old1"))

    def test_dirty_lane_is_moved_aside_never_reset(self) -> None:
        self.fx.run(self.lane, "gp-old1")
        (self.lane / "README.md").write_text("uncommitted edit\n", encoding="utf-8")
        proc = self.fx.run(self.lane, "gp-new2")
        self.assertIn("moved aside", proc.stderr)
        asides = self.asides()
        self.assertEqual(len(asides), 1)
        self.assertEqual((asides[0] / "README.md").read_text(encoding="utf-8"), "uncommitted edit\n")
        self.assertEqual(self.branch_of(asides[0]), "gp-old1")
        self.assertEqual(self.branch_of(self.lane), "gp-new2")
        self.assertIn(f"Recovery: another ticket's work at {asides[0]} (branch: gp-old1)", proc.stderr)
        self.assertEqual((self.lane / "README.md").read_text(encoding="utf-8"), "hello\n")
        # git still knows both worktrees.
        listing = git(self.fx.rig, "worktree", "list", "--porcelain")
        self.assertIn(str(asides[0]), listing)
        self.assertIn(str(self.lane), listing)

    def test_switch_that_would_overwrite_an_ignored_file_moves_the_lane_aside(self) -> None:
        # The target branch tracks build/out.txt; the lane has an ignored local
        # file at that path. git switch would silently clobber it.
        sha = self.fx.push_branch("gp-ign2-tracks-build", "build-out.txt")
        scratch = self.fx.root / "scratch-gp-ign2-tracks-build"
        (scratch / "build").mkdir()
        (scratch / "build" / "out.txt").write_text("tracked\n", encoding="utf-8")
        git(scratch, "add", "build/out.txt")
        git(scratch, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "--quiet", "-m", "track build/out.txt")
        git(scratch, "push", "--quiet", "origin", "gp-ign2-tracks-build")
        self.fx.run(self.lane, "gp-old1")
        # per-worktree exclude lives in the worktree's git dir (.git here is a file)
        exclude = pathlib.Path(git(self.lane, "rev-parse", "--git-path", "info/exclude"))
        if not exclude.is_absolute():
            exclude = self.lane / exclude
        exclude.parent.mkdir(parents=True, exist_ok=True)
        exclude.write_text("build/\n.gc/\n", encoding="utf-8")
        (self.lane / ".gc").mkdir()
        (self.lane / ".gc/settings.json").write_bytes(b"ignored settings\n")
        (self.lane / "build").mkdir()
        (self.lane / "build" / "out.txt").write_text("local artifact, ignored\n", encoding="utf-8")
        self.assertEqual(git(self.lane, "status", "--porcelain"), "")
        proc = self.fx.run(self.lane, "gp-ign2")
        self.assertIn("moved aside", proc.stderr)
        asides = self.asides()
        self.assertEqual(len(asides), 1)
        self.assertEqual((asides[0] / "build" / "out.txt").read_text(encoding="utf-8"), "local artifact, ignored\n")
        for tree in (self.lane, asides[0]):
            self.assertEqual((tree / ".gc/settings.json").read_bytes(), b"ignored settings\n")
        self.assertEqual(self.branch_of(self.lane), "gp-ign2-tracks-build")
        self.assertEqual((self.lane / "build" / "out.txt").read_text(encoding="utf-8"), "tracked\n")
        self.assertNotEqual(sha, "")

    def test_locked_worktree_that_needs_moving_fails_closed(self) -> None:
        self.fx.run(self.lane, "gp-old1")
        (self.lane / "README.md").write_text("uncommitted edit\n", encoding="utf-8")
        git(self.fx.rig, "worktree", "lock", str(self.lane))
        proc = self.fx.run(self.lane, "gp-new2", check=False)
        self.assertNotEqual(proc.returncode, 0)
        self.assertIn("refused to move", proc.stderr)
        self.assertEqual(self.asides(), [])
        self.assertEqual(self.branch_of(self.lane), "gp-old1")
        self.assertEqual((self.lane / "README.md").read_text(encoding="utf-8"), "uncommitted edit\n")

    def test_nonempty_non_worktree_dir_is_moved_aside(self) -> None:
        self.lane.mkdir(parents=True)
        (self.lane / "junk.txt").write_text("keep me\n", encoding="utf-8")
        proc = self.fx.run(self.lane, "gp-abc1")
        self.assertIn("moved aside", proc.stderr)
        asides = self.asides()
        self.assertEqual(len(asides), 1)
        self.assertEqual((asides[0] / "junk.txt").read_text(encoding="utf-8"), "keep me\n")
        self.assertIn(f"Recovery: another ticket's work at {asides[0]} (branch: unknown)", proc.stderr)
        self.assert_is_worktree(self.lane)
        self.assertEqual(self.branch_of(self.lane), "gp-abc1")

    # --- no bead ----------------------------------------------------------------------------

    def test_no_bead_leaves_a_detached_worktree_at_base(self) -> None:
        proc = self.fx.run(self.lane, None)
        self.assert_is_worktree(self.lane)
        self.assertEqual(self.branch_of(self.lane), "HEAD")
        self.assertEqual(git(self.lane, "rev-parse", "HEAD"), self.fx.main_sha)
        self.assertEqual(proc.stdout.split()[2], "detached")

    def test_no_bead_detaches_a_lane_that_was_on_a_branch_and_keeps_the_branch(self) -> None:
        self.fx.run(self.lane, "gp-old1")
        sha = commit(self.lane, "old.txt", "old\n", "old bead work")
        self.fx.run(self.lane, None)
        self.assertEqual(self.branch_of(self.lane), "HEAD")
        self.assertEqual(git(self.lane, "rev-parse", "HEAD"), self.fx.main_sha)
        self.assertEqual(git(self.fx.rig, "rev-parse", "gp-old1"), sha)
        self.assertEqual(self.asides(), [])

    def test_no_bead_rerun_on_a_detached_lane_is_a_no_op(self) -> None:
        self.fx.run(self.lane, None)
        proc = self.fx.run(self.lane, None)
        self.assertEqual(self.branch_of(self.lane), "HEAD")
        self.assertNotIn("WARN", proc.stderr)
        self.assertEqual(self.fx.bead_reads(), [])

    # --- the trigger bead must be an open ticket of this lane (gp-9jdf) -------------------------
    # gc can hand a session start the id of a ticket that has since closed (the session keeps its
    # last trigger stamp). The branch that names such a ticket makes the claim bind to it and skip
    # the ticket the lane was woken for, so the lane must not be put on it.

    def warn_lines(self, proc: subprocess.CompletedProcess[str]) -> list[str]:
        return [line for line in proc.stderr.splitlines() if "WARN" in line]

    def assert_detached_at_base(self, proc: subprocess.CompletedProcess[str], lane: pathlib.Path | None = None) -> None:
        lane = lane or self.lane
        self.assert_is_worktree(lane)
        self.assertEqual(self.branch_of(lane), "HEAD")
        self.assertEqual(git(lane, "rev-parse", "HEAD"), self.fx.main_sha)
        self.assertEqual(proc.stdout.split()[2], "detached")

    def test_closed_last_ticket_is_not_checked_out_again(self) -> None:
        # Shape 1: the lane worked gp-old1; gp-old1 closed; a new ticket is routed to the lane;
        # the next start still carries gp-old1.
        self.fx.set_bead("gp-old1", "in_progress", assignee="rig--worker-sname", routed_to="rig/worker")
        self.fx.run(self.lane, "gp-old1")
        sha = commit(self.lane, "old.txt", "old\n", "old bead work")
        self.fx.set_bead("gp-old1", "closed", assignee="rig--worker-sname", routed_to="rig/worker")
        self.fx.set_bead("gp-new2", "open", routed_to="rig/worker")
        proc = self.fx.run(self.lane, "gp-old1")
        self.assert_detached_at_base(proc)
        # The closed ticket's branch and commit are kept; nothing was moved aside.
        self.assertEqual(git(self.fx.rig, "rev-parse", "refs/heads/gp-old1"), sha)
        self.assertEqual(self.asides(), [])
        warns = self.warn_lines(proc)
        self.assertEqual(len(warns), 1, proc.stderr)
        self.assertIn("gp-old1", warns[0])
        self.assertIn("closed", warns[0])
        self.assertIn("detached", warns[0])

    def test_closed_ticket_with_no_branch_gets_no_branch(self) -> None:
        # Shape 2: the lane was left detached; the start carries a ticket that closed before any
        # start made its branch. No branch may be made for it.
        self.fx.run(self.lane, None)
        self.fx.set_bead("gp-old1", "closed", routed_to="rig/worker")
        proc = self.fx.run(self.lane, "gp-old1")
        self.assert_detached_at_base(proc)
        self.assertEqual(git(self.fx.rig, "for-each-ref", "--format=%(refname)", "refs/heads/gp-old1"), "")
        self.assertEqual(len(self.warn_lines(proc)), 1, proc.stderr)

    def test_closed_ticket_on_a_fresh_lane_gets_no_branch(self) -> None:
        self.fx.set_bead("gp-old1", "closed", routed_to="rig/worker")
        proc = self.fx.run(self.lane, "gp-old1")
        self.assert_detached_at_base(proc)
        self.assertEqual(git(self.fx.rig, "for-each-ref", "--format=%(refname)", "refs/heads/gp-old1"), "")

    def test_reassigned_open_ticket_assigned_to_the_lane_takes_its_branch(self) -> None:
        # The singleton lane's shape: `gc sling AGENT BEAD --reassign` leaves no gc.routed_to,
        # and the ticket is OPEN and assigned to the lane's session.
        self.fx.run(self.lane, None)
        self.fx.set_bead("gp-read1", "open", assignee="rig--worker-sname")
        proc = self.fx.run(self.lane, "gp-read1")
        self.assertEqual(self.branch_of(self.lane), "gp-read1")
        self.assertEqual(git(self.lane, "rev-parse", "HEAD"), self.fx.main_sha)
        self.assertNotIn("WARN", proc.stderr)
        self.assertEqual(self.fx.bead_reads(), ["gp-read1"])

    def test_every_lane_identity_owns_an_assigned_ticket(self) -> None:
        identities = {"GC_SESSION_ID": SESSION_ID, **LANE_IDENTITY}
        for n, key in enumerate(("GC_SESSION_ID", "GC_SESSION_NAME", "GC_ALIAS", "GC_AGENT"), start=1):
            with self.subTest(identity=key):
                lane = self.fx.city / ".worktrees" / "rig" / f"lane-own{n}"
                bead = f"gp-own{n}"
                self.fx.set_bead(bead, "in_progress", assignee=identities[key], routed_to="rig/other")
                proc = self.fx.run(lane, bead, env_extra={"GC_SESSION_ID": SESSION_ID})
                self.assertEqual(self.branch_of(lane), bead)
                self.assertNotIn("WARN", proc.stderr)

    def test_open_ticket_routed_to_the_lanes_template_takes_its_branch(self) -> None:
        self.fx.set_bead("gp-route1", "open", routed_to="rig/worker")
        proc = self.fx.run(self.lane, "gp-route1")
        self.assertEqual(self.branch_of(self.lane), "gp-route1")
        self.assertNotIn("WARN", proc.stderr)

    def test_in_progress_ticket_of_this_session_resumes_its_branch_and_commit(self) -> None:
        self.fx.set_bead("gp-old1", "in_progress", assignee="rig--worker-sname", routed_to="rig/worker")
        self.fx.run(self.lane, "gp-old1")
        sha = commit(self.lane, "old.txt", "old\n", "old bead work")
        self.fx.run(self.lane, None)
        proc = self.fx.run(self.lane, "gp-old1")
        self.assertEqual(self.branch_of(self.lane), "gp-old1")
        self.assertEqual(git(self.lane, "rev-parse", "HEAD"), sha)
        self.assertNotIn("WARN", proc.stderr)

    def test_open_ticket_of_another_lane_is_not_checked_out(self) -> None:
        self.fx.set_bead("gp-other1", "open", assignee="ci-other-sid", routed_to="rig/other")
        proc = self.fx.run(self.lane, "gp-other1")
        self.assert_detached_at_base(proc)
        self.assertEqual(git(self.fx.rig, "for-each-ref", "--format=%(refname)", "refs/heads/gp-other1"), "")
        warns = self.warn_lines(proc)
        self.assertEqual(len(warns), 1, proc.stderr)
        self.assertIn("gp-other1", warns[0])
        self.assertIn("ci-other-sid", warns[0])

    def test_open_ticket_with_neither_assignee_nor_route_is_not_this_lanes(self) -> None:
        self.fx.set_bead("gp-loose1", "open")
        proc = self.fx.run(self.lane, "gp-loose1")
        self.assert_detached_at_base(proc)

    def test_a_ticket_that_is_neither_open_nor_in_progress_is_not_checked_out(self) -> None:
        for status in ("closed", "blocked", "deferred"):
            with self.subTest(status=status):
                lane = self.fx.city / ".worktrees" / "rig" / f"lane-{status}"
                bead = f"gp-{status}1"
                self.fx.push_branch(bead, f"{status}.txt")  # its branch exists on the remote
                self.fx.set_bead(bead, status, assignee="rig--worker-sname", routed_to="rig/worker")
                proc = self.fx.run(lane, bead)
                self.assert_detached_at_base(proc, lane)
                self.assertIn(status, self.warn_lines(proc)[0])

    def test_dirty_lane_whose_ticket_is_closed_stays_where_it_is(self) -> None:
        self.fx.set_bead("gp-old1", "in_progress", assignee="rig--worker-sname")
        self.fx.run(self.lane, "gp-old1")
        sha = git(self.lane, "rev-parse", "HEAD")
        (self.lane / "README.md").write_text("uncommitted edit\n", encoding="utf-8")
        (self.lane / "staged.txt").write_text("staged\n", encoding="utf-8")
        git(self.lane, "add", "staged.txt")
        (self.lane / "untracked.txt").write_text("rides along\n", encoding="utf-8")
        self.fx.set_bead("gp-old1", "closed", assignee="rig--worker-sname")
        proc = self.fx.run(self.lane, "gp-old1")
        self.assertEqual(proc.returncode, 0)
        self.assertEqual(self.branch_of(self.lane), "gp-old1")
        self.assertEqual(git(self.lane, "rev-parse", "HEAD"), sha)
        self.assertEqual((self.lane / "README.md").read_text(encoding="utf-8"), "uncommitted edit\n")
        self.assertEqual(git(self.lane, "diff", "--cached", "--name-only"), "staged.txt")
        self.assertTrue((self.lane / "untracked.txt").is_file())
        self.assertEqual(self.asides(), [])
        self.assertEqual(proc.stdout.split()[2], "gp-old1")
        warns = self.warn_lines(proc)
        self.assertEqual(len(warns), 1, proc.stderr)
        self.assertRegex(warns[0], r"^worker-worktree: WARN ")
        self.assertIn("gp-old1", warns[0])
        self.assertIn("closed", warns[0])
        self.assertIn("2 modified files", warns[0])

    def test_dirty_lane_whose_ticket_is_open_is_still_moved_aside(self) -> None:
        # The open-ticket path is unchanged: a dirty lane goes aside, nothing is lost.
        self.fx.run(self.lane, "gp-old1")
        (self.lane / "README.md").write_text("uncommitted edit\n", encoding="utf-8")
        proc = self.fx.run(self.lane, "gp-new2")
        self.assertIn("moved aside", proc.stderr)
        self.assertEqual(self.branch_of(self.lane), "gp-new2")
        self.assertEqual(len(self.asides()), 1)

    def test_a_failed_bead_read_leaves_the_lane_detached_with_one_warn(self) -> None:
        cases = {
            "exit": ({"FAKE_GC_MODE": "exit"}, "exited 1"),
            "badjson": ({"FAKE_GC_MODE": "badjson"}, "JSON"),
            "wrong-id": ({"FAKE_GC_MODE": "wrong-id"}, "gp-fail1x"),
            "timeout": ({"FAKE_GC_MODE": "sleep", "WORKER_WORKTREE_BEAD_READ_WAIT": "1"}, "1 s"),
            "no-gc": ({"WORKER_WORKTREE_GC": str(self.fx.root / "no-such-gc")}, "no-such-gc"),
        }
        for name, (env_extra, why) in cases.items():
            with self.subTest(case=name):
                lane = self.fx.city / ".worktrees" / "rig" / f"lane-{name}"
                self.fx.run(lane, None)
                started = time.monotonic()
                proc = self.fx.run(lane, "gp-fail1", env_extra=env_extra)
                self.assertLess(time.monotonic() - started, 15)
                self.assert_detached_at_base(proc, lane)
                warns = self.warn_lines(proc)
                self.assertEqual(len(warns), 1, proc.stderr)
                self.assertIn("gp-fail1", warns[0])
                self.assertIn("not read", warns[0])
                self.assertIn(why, warns[0])
        self.assertEqual(git(self.fx.rig, "for-each-ref", "--format=%(refname)", "refs/heads/gp-fail1"), "")

    def test_the_bead_is_read_from_the_rig_root(self) -> None:
        self.fx.run(self.lane, "gp-abc1")
        self.assertEqual(self.fx.bead_read_dirs(), [str(self.fx.rig)])

    def test_an_answer_whose_child_outlives_gc_is_still_read(self) -> None:
        # gc answers and exits; a child it started in its own session holds the
        # pipes past the bound. The answer counts: the lane takes its own branch.
        self.fx.set_bead("gp-own1", "open", routed_to="rig/worker")
        started = time.monotonic()
        proc = self.fx.run(self.lane, "gp-own1", env_extra={"FAKE_GC_MODE": "orphan", "WORKER_WORKTREE_BEAD_READ_WAIT": "2"})
        self.assertLess(time.monotonic() - started, 5)
        self.assertEqual(self.branch_of(self.lane), "gp-own1")
        self.assertNotIn("WARN", proc.stderr)

    def test_a_zero_read_wait_in_any_spelling_uses_the_default(self) -> None:
        for wait in ("0", "00", "abc", ""):
            with self.subTest(wait=wait):
                lane = self.fx.city / ".worktrees" / "rig" / f"lane-wait{len(wait)}{wait[:1] or 'e'}"
                proc = self.fx.run(lane, f"gp-wait{len(wait)}", env_extra={"WORKER_WORKTREE_BEAD_READ_WAIT": wait})
                self.assertEqual(self.branch_of(lane), f"gp-wait{len(wait)}")
                self.assertNotIn("WARN", proc.stderr)

    def test_a_relative_gc_path_is_taken_from_the_lane(self) -> None:
        # pre_start runs in the lane; the read runs from the rig root. A relative
        # WORKER_WORKTREE_GC names a path from where the start began.
        self.lane.mkdir(parents=True)
        tools = self.lane.parent / "lane-tools"
        tools.mkdir()
        (tools / "gc").symlink_to(self.fx.gc)
        proc = self.fx.run(self.lane, "gp-abc1", env_extra={"WORKER_WORKTREE_GC": "../lane-tools/gc"})
        self.assertEqual(self.branch_of(self.lane), "gp-abc1")
        self.assertNotIn("WARN", proc.stderr)

    def test_no_gc_on_path_is_a_failed_read(self) -> None:
        tools = self.fx.root / "tools"
        tools.mkdir()
        for name in ("git", "python3"):
            found = shutil.which(name)
            self.assertIsNotNone(found)
            (tools / name).symlink_to(found)
        self.fx.run(self.lane, None)
        env = {"PATH": f"{tools}:/usr/bin:/bin", "WORKER_WORKTREE_GC": ""}
        proc = self.fx.run(self.lane, "gp-abc1", env_extra=env)
        self.assert_detached_at_base(proc)
        warns = self.warn_lines(proc)
        self.assertEqual(len(warns), 1, proc.stderr)
        self.assertIn("no gc on PATH", warns[0])

    def test_a_dirty_lane_stays_put_whatever_says_the_ticket_is_not_its_own(self) -> None:
        cases = {
            "failed read": ({"FAKE_GC_MODE": "exit"}, None, "status unknown"),
            "another lane": ({}, ("open", "ci-other-sid", "rig/other"), "assigned to ci-other-sid"),
        }
        for name, (env_extra, bead, why) in cases.items():
            with self.subTest(case=name):
                lane = self.fx.city / ".worktrees" / "rig" / f"lane-{name.replace(' ', '-')}"
                ticket = f"gp-dirty{len(name)}"
                self.fx.run(lane, ticket)
                sha = git(lane, "rev-parse", "HEAD")
                (lane / "README.md").write_text("uncommitted edit\n", encoding="utf-8")
                if bead is not None:
                    self.fx.set_bead(ticket, bead[0], assignee=bead[1], routed_to=bead[2])
                proc = self.fx.run(lane, ticket, env_extra=env_extra)
                self.assertEqual(self.branch_of(lane), ticket)
                self.assertEqual(git(lane, "rev-parse", "HEAD"), sha)
                self.assertEqual((lane / "README.md").read_text(encoding="utf-8"), "uncommitted edit\n")
                self.assertEqual(self.asides(lane), [])
                warns = self.warn_lines(proc)
                self.assertEqual(len(warns), 1, proc.stderr)
                self.assertIn(why, warns[0])
                self.assertIn("1 modified file,", warns[0])

    def test_a_dirty_detached_lane_whose_ticket_is_closed_stays_detached(self) -> None:
        self.fx.run(self.lane, None)
        (self.lane / "README.md").write_text("uncommitted edit\n", encoding="utf-8")
        self.fx.set_bead("gp-old1", "closed")
        proc = self.fx.run(self.lane, "gp-old1")
        self.assertEqual(self.branch_of(self.lane), "HEAD")
        self.assertEqual(git(self.lane, "rev-parse", "HEAD"), self.fx.main_sha)
        self.assertEqual((self.lane / "README.md").read_text(encoding="utf-8"), "uncommitted edit\n")
        self.assertEqual(self.asides(), [])
        self.assertEqual(proc.stdout.split()[2], "detached")
        self.assertIn("stays exactly where it is (detached)", self.warn_lines(proc)[0])

    # --- foreign checkouts and the lock -----------------------------------------------------------

    def test_checkout_of_another_repository_at_the_lane_is_refused_not_moved(self) -> None:
        self.lane.mkdir(parents=True)
        subprocess.run(["git", "init", "--quiet", str(self.lane)], check=True)
        (self.lane / "theirs.txt").write_text("someone else's repo\n", encoding="utf-8")
        proc = self.fx.run(self.lane, "gp-abc1", check=False)
        self.assertNotEqual(proc.returncode, 0)
        self.assertIn("another repository", proc.stderr)
        self.assertEqual(self.asides(), [])
        self.assertEqual((self.lane / "theirs.txt").read_text(encoding="utf-8"), "someone else's repo\n")

    def lock_dir(self) -> pathlib.Path:
        return self.fx.rig / ".git" / "worker-worktree.lock"

    def test_lock_is_taken_and_released(self) -> None:
        self.fx.run(self.lane, "gp-abc1")
        self.assertFalse(self.lock_dir().exists())

    def test_stale_lock_from_a_dead_pid_is_cleared(self) -> None:
        self.lock_dir().mkdir()
        (self.lock_dir() / "pid").write_text("999999\n", encoding="utf-8")
        proc = self.fx.run(self.lane, "gp-abc1")
        self.assertIn("clearing stale lock", proc.stderr)
        self.assertEqual(self.branch_of(self.lane), "gp-abc1")
        self.assertFalse(self.lock_dir().exists())

    def orphan_sleep(self, seconds: int) -> int:
        """Start `sleep` reparented to init so the OS reaps it when it exits."""
        out = subprocess.run(["sh", "-c", f"sleep {seconds} >/dev/null 2>&1 & echo $!"], check=True, capture_output=True, text=True).stdout
        return int(out.strip())

    def test_live_lock_is_waited_for(self) -> None:
        pid = self.orphan_sleep(3)
        self.lock_dir().mkdir()
        (self.lock_dir() / "pid").write_text(f"{pid}\n", encoding="utf-8")
        started = time.monotonic()
        proc = self.fx.run(self.lane, "gp-abc1")
        elapsed = time.monotonic() - started
        self.assertGreaterEqual(elapsed, 2.0)
        self.assertIn("waiting for another run", proc.stderr)
        self.assertEqual(self.branch_of(self.lane), "gp-abc1")
        self.assertFalse(self.lock_dir().exists())

    def test_live_lock_held_too_long_fails_closed(self) -> None:
        pid = self.orphan_sleep(8)
        self.lock_dir().mkdir()
        (self.lock_dir() / "pid").write_text(f"{pid}\n", encoding="utf-8")
        proc = self.fx.run(self.lane, "gp-abc1", check=False, env_extra={"WORKER_WORKTREE_LOCK_WAIT": "2"})
        self.assertNotEqual(proc.returncode, 0)
        self.assertIn("has held", proc.stderr)
        self.assertFalse((self.lane / ".git").exists())
        self.assertTrue(self.lock_dir().exists())  # not ours to clear while its owner lives
        os.kill(pid, 15)

    def test_zombie_lock_owner_counts_as_dead(self) -> None:
        holder = subprocess.Popen(["sleep", "0"])  # exits at once; not reaped until wait()
        time.sleep(0.5)
        self.lock_dir().mkdir()
        (self.lock_dir() / "pid").write_text(f"{holder.pid}\n", encoding="utf-8")
        try:
            proc = self.fx.run(self.lane, "gp-abc1")
        finally:
            holder.wait()
        self.assertIn("clearing stale lock", proc.stderr)
        self.assertEqual(self.branch_of(self.lane), "gp-abc1")

    def test_dirty_lane_on_the_same_bead_reclaims_its_branch_at_the_tip(self) -> None:
        self.check_dirty_restart(second_edit=False)

    def test_dirty_restart_preserves_and_reports_both_tracked_edits(self) -> None:
        self.check_dirty_restart(second_edit=True)

    def test_dirty_restart_logs_the_recovery_path(self) -> None:
        self.fx.run(self.lane, "gp-old1")
        for i in range(80):
            (self.lane / f"{i:02d}-{'x' * 64}").write_text("unfinished\n")
        git(self.lane, "add", ".")
        proc = self.fx.run(self.lane, "gp-old1")
        aside, = self.asides()
        self.assertGreater(len(proc.stderr), 4096)
        self.assertIn(f"Recovery: own ticket's work at {aside} (branch: gp-old1)", proc.stderr[-4096:])

    def test_detached_lane_reports_another_tickets_work_even_at_target_tip(self) -> None:
        self.fx.run(self.lane, "gp-old1")
        git(self.lane, "switch", "--detach")
        (self.lane / "README.md").write_text("unfinished\n")
        proc = self.fx.run(self.lane, "gp-old1")
        aside, = self.asides()
        self.assertIn(f"Recovery: another ticket's work at {aside} (branch: unknown)", proc.stderr)

    def test_dirty_restart_copies_effective_start_files(self) -> None:
        self.fx.run(self.lane, "gp-old1")
        self.seed_start_files(self.lane)
        (self.lane / ".codex/hooks.json").write_bytes(b'{"worker_key": true, "hooks": {}}\n')
        (self.lane / ".gc/scripts/local helper").write_bytes(b"worker script\n")
        (self.lane / ".gc/scripts/empty").mkdir()
        directory_modes = {".codex": 0o700, ".gc": 0o750, ".gc/scripts": 0o710,
                           ".gc/scripts/nested": 0o750, ".gc/scripts/empty": 0o500}
        for name, mode in directory_modes.items():
            (self.lane / name).chmod(mode)
        (self.lane / ".gc/tmp/notes").write_bytes(b"private notes\n")
        (self.lane / "README.md").write_text("unfinished\n")
        seeds = self.start_file_snapshot(self.lane)
        self.fx.run(self.lane, "gp-old1")
        aside, = self.asides()
        self.assertEqual(self.branch_of(self.lane), "gp-old1")
        self.assertEqual(self.start_file_snapshot(aside), seeds)
        for name, (data, mode, inode) in seeds.items():
            with self.subTest(name=name):
                copy = self.lane / name
                self.assertEqual(copy.read_bytes(), data)
                self.assertEqual(copy.stat().st_mode, mode)
                self.assertNotEqual(copy.stat().st_ino, inode)
        for name, mode in directory_modes.items():
            with self.subTest(directory=name):
                self.assertEqual((aside / name).stat().st_mode & 0o7777, mode)
                self.assertEqual((self.lane / name).stat().st_mode, (aside / name).stat().st_mode)
        self.assertEqual((self.lane / ".gc/scripts/local helper").read_bytes(), b"worker script\n")
        self.assertTrue((self.lane / ".gc/scripts/empty").is_dir())
        self.assertFalse((self.lane / ".gc/tmp/notes").exists())
        self.assertEqual((aside / ".gc/tmp/notes").read_bytes(), b"private notes\n")

    def test_dirty_restart_can_retry_a_failed_start_file_copy(self) -> None:
        self.fx.run(self.lane, "gp-old1")
        seeds = self.seed_start_files(self.lane)
        (self.lane / "README.md").write_text("unfinished\n")
        tools = self.fx.root / "tools"
        tools.mkdir()
        copy = tools / "cp"
        copy.write_text("#!/bin/sh\nexit 1\n")
        copy.chmod(0o755)
        failed = self.fx.run(self.lane, "gp-old1", check=False, env_extra={"PATH": f"{tools}:{os.environ['PATH']}"})
        self.assertNotEqual(failed.returncode, 0)
        self.assertEqual(self.start_file_snapshot(self.lane), seeds)
        self.assertEqual(self.asides(), [])
        self.fx.run(self.lane, "gp-old1")
        aside, = self.asides()
        self.assertEqual(self.start_file_snapshot(aside), seeds)
        self.assertEqual((self.lane / ".gc/settings.json").read_bytes(), seeds[".gc/settings.json"][0])

    def test_dirty_restart_keeps_tracked_start_file_changes_only_in_aside(self) -> None:
        self.fx.run(self.lane, "gp-old1")
        commit(self.lane, "AGENTS.md", "committed\n", "track instructions")
        git(self.lane, "rm", "--cached", "AGENTS.md")
        (self.lane / "AGENTS.md").write_text("after staged deletion\n")
        new = ".github/copilot-instructions.md"
        (self.lane / ".github").mkdir()
        (self.lane / new).write_text("staged addition\n")
        git(self.lane, "add", new)
        self.fx.run(self.lane, "gp-old1")
        aside, = self.asides()
        self.assertEqual((self.lane / "AGENTS.md").read_text(), "committed\n")
        self.assertFalse((self.lane / new).exists())
        self.assertEqual((aside / "AGENTS.md").read_text(), "after staged deletion\n")
        self.assertEqual(git(aside, "show", f":{new}"), "staged addition")

    def test_dirty_restart_checks_out_tracked_files_in_read_only_start_directory(self) -> None:
        self.fx.run(self.lane, "gp-old1")
        scripts = self.lane / ".gc/scripts"
        scripts.mkdir(parents=True)
        commit(self.lane, ".gc/scripts/tracked.sh", "committed\n", "track script")
        (scripts / "local.sh").write_text("preserve\n")
        scripts.chmod(0o500)
        (self.lane / "README.md").write_text("unfinished\n")
        self.fx.run(self.lane, "gp-old1")
        aside, = self.asides()
        for tree in (aside, self.lane):
            self.assertEqual((tree / ".gc/scripts").stat().st_mode & 0o7777, 0o500)
            self.assertEqual((tree / ".gc/scripts/tracked.sh").read_text(), "committed\n")
            self.assertEqual((tree / ".gc/scripts/local.sh").read_text(), "preserve\n")

    def test_dirty_restart_refuses_target_colliding_with_start_file(self) -> None:
        self.fx.run(self.lane, "gp-old1")
        self.fx.push_branch("gp-next1", "AGENTS.md")
        scripts = self.lane / ".gc/scripts"
        scripts.mkdir(parents=True)
        scripts.chmod(0o500)
        (self.lane / "AGENTS.md").write_text("local instructions\n")
        (self.lane / "README.md").write_text("unfinished\n")
        proc = self.fx.run(self.lane, "gp-next1", check=False)
        self.assertNotEqual(proc.returncode, 0)
        aside, = self.asides()
        self.assertEqual((aside / "AGENTS.md").read_text(), "local instructions\n")
        self.assertEqual(scripts.stat().st_mode & 0o7777, 0o500)
        self.assertNotIn("WORKTREE ", proc.stdout)

    def test_dirty_restart_disables_checkout_hooks_in_the_aside(self) -> None:
        self.check_dirty_restart_hooks(seeded=False)

    def test_dirty_restart_with_start_files_runs_the_fresh_checkout_hook(self) -> None:
        self.check_dirty_restart_hooks(seeded=True)

    def check_dirty_restart_hooks(self, *, seeded: bool) -> None:
        self.fx.run(self.lane, "gp-old1")
        (self.lane / "README.md").write_text("unfinished\n")
        if seeded:
            (self.lane / ".gc").mkdir()
            (self.lane / ".gc/settings.json").write_text("{}\n")
        hooks = self.fx.root / "checkout-hooks"
        hooks.mkdir()
        hook = hooks / "post-checkout"
        hook.write_text('#!/bin/sh\nprintf "%s\\n" "$@" >> hook-ran\n')
        hook.chmod(0o755)
        git(self.fx.rig, "config", "core.hooksPath", str(hooks))
        self.fx.run(self.lane, "gp-old1")
        aside, = self.asides()
        self.assertEqual(self.branch_of(aside), "HEAD")
        self.assertFalse((aside / "hook-ran").exists())
        head = git(self.lane, "rev-parse", "HEAD")
        self.assertEqual((self.lane / "hook-ran").read_text().splitlines(), ["0" * len(head), head, "1"])

    def check_dirty_restart(self, *, second_edit: bool) -> None:
        self.fx.run(self.lane, "gp-old1")
        sha = commit(self.lane, "build.lock", "initial\n", "bead work")
        (self.lane / "build.lock").write_text("regenerated\n")
        if second_edit:
            (self.lane / "README.md").write_text("staged edit\n")
            git(self.lane, "add", "README.md")
            (self.lane / "README.md").write_text("further edit\n")
        (self.lane / "notes").write_text("untracked\n")
        proc = self.fx.run(self.lane, "gp-old1")
        aside, = self.asides()
        self.assertEqual(self.branch_of(self.lane), "gp-old1")
        self.assertEqual(git(self.lane, "rev-parse", "HEAD"), sha)
        self.assertEqual((self.lane / "build.lock").read_text(), "initial\n")
        self.assertEqual(self.branch_of(aside), "HEAD")
        self.assertEqual(git(aside, "rev-parse", "HEAD"), sha)
        self.assertEqual((aside / "build.lock").read_text(), "regenerated\n")
        self.assertEqual((aside / "notes").read_text(), "untracked\n")
        self.assertIn(f"detached {aside}", proc.stderr)
        self.assertIn("build.lock", proc.stderr)
        if second_edit:
            self.assertEqual(git(aside, "show", ":README.md"), "staged edit")
            self.assertEqual((aside / "README.md").read_text(), "further edit\n")
            self.assertIn("README.md", proc.stderr)

    def test_preexisting_asides_holding_the_branch_are_left_alone(self) -> None:
        for name in ("other-lane.aside-old", f"{self.lane.name}.aside-old"):
            with self.subTest(name=name):
                holder = self.lane.parent / name
                self.fx.run(holder, "gp-old1")
                proc = self.fx.run(self.lane, "gp-old1")
                self.assertEqual(self.branch_of(self.lane), "HEAD")
                self.assertEqual(self.branch_of(holder), "gp-old1")
                self.assertIn(f"checked out at {holder}", proc.stderr)
                git(holder, "switch", "--detach")

    def test_dirty_restart_preserves_a_merge_that_refuses_to_detach(self) -> None:
        feature = self.fx.push_branch("feature")
        self.fx.run(self.lane, "gp-old1")
        git(self.lane, "-c", "user.name=t", "-c", "user.email=t@example.invalid",
            "merge", "--no-commit", "--no-ff", feature)
        proc = self.fx.run(self.lane, "gp-old1")
        aside, = self.asides()
        self.assertEqual(self.branch_of(self.lane), "HEAD")
        self.assertEqual(self.branch_of(aside), "gp-old1")
        self.assertEqual(git(aside, "rev-parse", "MERGE_HEAD"), feature)
        self.assertEqual(git(aside, "show", ":feature.txt"), "feature")
        self.assertIn(f"checked out at {aside}", proc.stderr)

    def test_detached_commit_in_an_older_aside_is_left_alone(self) -> None:
        self.fx.run(self.lane, "gp-old1")
        tip = git(self.lane, "rev-parse", "HEAD")
        aside = self.lane.with_name(f"{self.lane.name}.aside-old")
        git(self.fx.rig, "worktree", "add", "--detach", str(aside), tip)
        ahead = commit(aside, "notes", "aside only\n", "detached work")
        holder = self.lane.parent / "other-lane"
        git(self.fx.rig, "worktree", "move", str(self.lane), str(holder))
        proc = self.fx.run(self.lane, "gp-old1")
        self.assertIn("checked out at", proc.stderr)
        self.assertEqual(self.branch_of(self.lane), "HEAD")
        self.assertEqual(git(self.lane, "rev-parse", "HEAD"), tip)
        self.assertEqual(self.branch_of(holder), "gp-old1")
        self.assertEqual(self.branch_of(aside), "HEAD")
        self.assertEqual(git(aside, "rev-parse", "HEAD"), ahead)

    def test_base_head_fallback_means_the_rig_head_not_the_lane_head(self) -> None:
        # No usable remote: BASE falls back to HEAD, which must be the rig's.
        self.fx.run(self.lane, "gp-old1")
        commit(self.lane, "ahead.txt", "x\n", "lane moved ahead")
        proc = self.fx.run(self.lane, None, "--remote", "nosuch", "--no-fetch")
        self.assertIn("new branches start at the rig root's HEAD", proc.stderr)
        self.assertEqual(self.branch_of(self.lane), "HEAD")
        self.assertEqual(git(self.lane, "rev-parse", "HEAD"), self.fx.main_sha)
        proc = self.fx.run(self.lane, "gp-new2", "--remote", "nosuch", "--no-fetch")
        self.assertEqual(self.branch_of(self.lane), "gp-new2")
        self.assertEqual(git(self.lane, "rev-parse", "HEAD"), self.fx.main_sha)

    def test_ownerless_old_lock_is_reclaimed_but_a_fresh_one_is_respected(self) -> None:
        self.lock_dir().mkdir()  # no pid file: a run died between mkdir and publishing
        proc = self.fx.run(self.lane, "gp-abc1", check=False, env_extra={"WORKER_WORKTREE_LOCK_WAIT": "2"})
        self.assertNotEqual(proc.returncode, 0)  # fresh: respected
        os.utime(self.lock_dir(), (time.time() - 300, time.time() - 300))
        proc = self.fx.run(self.lane, "gp-abc1")
        self.assertIn("clearing stale lock", proc.stderr)
        self.assertEqual(self.branch_of(self.lane), "gp-abc1")
        self.assertFalse(self.lock_dir().exists())
        self.assertEqual(sorted(self.fx.rig.joinpath(".git").glob("worker-worktree.lock*")), [])

    def test_two_contenders_reclaiming_one_stale_lock_do_not_run_concurrently(self) -> None:
        """B observes the stale lock and pauses before taking the reclaim lock; A
        observes it, reclaims, acquires and holds. B must then find A's live lock
        under its own re-check, leave it alone, and wait for A to release."""
        self.lock_dir().mkdir()
        (self.lock_dir() / "pid").write_text("999999\n", encoding="utf-8")
        lane_a = self.fx.city / "lane-a"
        lane_b = self.fx.city / "lane-b"
        for lane in (lane_a, lane_b):
            lane.mkdir(parents=True)
        base_env = self.fx.script_env(lane_a, {"WORKER_WORKTREE_LOCK_WAIT": "20"})
        b = subprocess.Popen(
            ["sh", str(SCRIPT), "--no-fetch", "--bead", "gp-bbb1"],
            cwd=str(lane_b), env={**base_env, "GC_DIR": str(lane_b), "WORKER_WORKTREE_TEST_PAUSE_BEFORE_RECLAIM": "3"},
            stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
        )
        # Start A only once B has observed the stale lock and entered its pause.
        marker = b.stderr.readline()
        self.assertIn("TEST pausing before reclaim", marker)
        a_started = time.monotonic()
        a = subprocess.run(
            ["sh", str(SCRIPT), "--no-fetch", "--bead", "gp-aaa1"],
            cwd=str(lane_a), env={**base_env, "GC_DIR": str(lane_a), "WORKER_WORKTREE_TEST_PAUSE_AFTER_ACQUIRE": "4"},
            capture_output=True, text=True,
        )
        a_elapsed = time.monotonic() - a_started
        b_out, b_err = b.communicate(timeout=60)
        self.assertEqual(a.returncode, 0, a.stderr)
        self.assertEqual(b.returncode, 0, b_err)
        # A cleared the stale lock (B was paused before its reclaim); B never did.
        self.assertIn("clearing stale lock", a.stderr)
        self.assertNotIn("clearing stale lock", b_err)
        # B saw A's live lock under re-check and waited for it instead of removing it.
        self.assertIn("waiting for another run", b_err)
        self.assertGreater(a_elapsed, 3.5)  # A really held the lock across B's resume
        self.assertEqual(self.branch_of(lane_a), "gp-aaa1")
        self.assertEqual(self.branch_of(lane_b), "gp-bbb1")
        self.assertFalse(self.lock_dir().exists())
        self.assertFalse((self.fx.rig / ".git" / "worker-worktree.lock.reclaim").exists())

    def test_stuck_reclaim_lock_bounds_the_wait_then_fails_closed_when_old(self) -> None:
        self.lock_dir().mkdir()
        (self.lock_dir() / "pid").write_text("999999\n", encoding="utf-8")
        reclaim = self.fx.rig / ".git" / "worker-worktree.lock.reclaim"
        reclaim.mkdir()
        proc = self.fx.run(self.lane, "gp-abc1", check=False, env_extra={"WORKER_WORKTREE_LOCK_WAIT": "2"})
        self.assertNotEqual(proc.returncode, 0)  # fresh reclaim lock: bounded wait, not an infinite loop
        self.assertIn("has held", proc.stderr)
        os.utime(reclaim, (time.time() - 300, time.time() - 300))
        proc = self.fx.run(self.lane, "gp-abc1", check=False)
        self.assertNotEqual(proc.returncode, 0)  # old reclaim lock: fail closed, never auto-removed
        self.assertIn("stale reclaim lock", proc.stderr)
        self.assertTrue(reclaim.exists())
        self.assertFalse((self.lane / ".git").exists())

    def test_remote_name_with_metacharacters_still_matches_remote_bead_branches(self) -> None:
        git(self.fx.rig, "remote", "rename", "origin", "team|origin")
        git(self.fx.rig, "remote", "set-head", "team|origin", "main")
        sha = self.fx.push_branch_on("team|origin", "fix/gp-meta1-x", "m.txt")
        self.fx.run(self.lane, "gp-meta1", "--remote", "team|origin")
        self.assertEqual(self.branch_of(self.lane), "fix/gp-meta1-x")
        self.assertEqual(git(self.lane, "rev-parse", "HEAD"), sha)

    # --- refusals ----------------------------------------------------------------------------

    def test_workdir_inside_rig_root_is_refused_even_if_it_does_not_exist(self) -> None:
        inside = self.fx.rig / "nested"
        proc = self.fx.run(inside, "gp-abc1", check=False, mkdir=False)
        self.assertNotEqual(proc.returncode, 0)
        self.assertIn("inside the rig root", proc.stderr)
        self.assertFalse(inside.exists())
        proc = self.fx.run(self.fx.rig, "gp-abc1", check=False)
        self.assertNotEqual(proc.returncode, 0)
        self.assertIn("is the rig root", proc.stderr)

    def test_workdir_whose_parent_does_not_exist_is_refused(self) -> None:
        deep = self.fx.city / "missing" / "deeper" / "lane"
        proc = self.fx.run(deep, "gp-abc1", check=False, mkdir=False)
        self.assertNotEqual(proc.returncode, 0)
        self.assertIn("parent of work dir does not exist", proc.stderr)
        self.assertFalse((self.fx.city / "missing").exists())

    def test_dot_dot_cannot_reach_into_the_rig_root(self) -> None:
        via_existing = self.fx.rig / ".." / "rig" / "nested"
        proc = self.fx.run(via_existing, "gp-abc1", check=False, mkdir=False)
        self.assertNotEqual(proc.returncode, 0)
        self.assertIn("inside the rig root", proc.stderr)
        self.assertFalse((self.fx.rig / "nested").exists())
        via_missing = self.fx.root / "nope" / ".." / "rig" / "nested"
        proc = self.fx.run(via_missing, "gp-abc1", check=False, mkdir=False)
        self.assertNotEqual(proc.returncode, 0)
        self.assertFalse((self.fx.rig / "nested").exists())
        trailing_dots = self.fx.city / "lane" / ".."
        proc = self.fx.run(trailing_dots, "gp-abc1", check=False, mkdir=False)
        self.assertNotEqual(proc.returncode, 0)

    def test_workdir_that_is_an_ancestor_of_the_rig_root_is_refused(self) -> None:
        proc = self.fx.run(self.fx.root, "gp-abc1", check=False)
        self.assertNotEqual(proc.returncode, 0)
        self.assertIn("ancestor of the rig root", proc.stderr)
        self.assertEqual(self.asides(self.fx.root), [])
        self.assertTrue(self.fx.rig.is_dir())

    def test_symlink_alias_of_the_rig_root_is_refused(self) -> None:
        alias = self.fx.root / "rig-alias"
        alias.symlink_to(self.fx.rig)
        proc = self.fx.run(alias / "nested", "gp-abc1", check=False, mkdir=False)
        self.assertNotEqual(proc.returncode, 0)
        self.assertIn("inside the rig root", proc.stderr)

    def test_symlink_then_dot_dot_resolves_physically(self) -> None:
        # city/tunnel -> rig/sub; "city/tunnel/../nested" is rig/nested on disk,
        # which is where the kernel (and gc's MkdirAll) would put the session.
        (self.fx.rig / "sub").mkdir()
        (self.fx.city / "tunnel").symlink_to(self.fx.rig / "sub")
        proc = self.fx.run(self.fx.city / "tunnel" / ".." / "nested", "gp-abc1", check=False, mkdir=False)
        self.assertNotEqual(proc.returncode, 0)
        self.assertIn("inside the rig root", proc.stderr)
        self.assertFalse((self.fx.rig / "nested").exists())
        self.assertFalse((self.fx.city / "nested").exists())

    def test_flags_override_environment(self) -> None:
        lane = self.fx.city / "elsewhere"
        proc = self.fx.run(self.lane, "gp-env1", "--workdir", str(lane), "--bead", "gp-flag2", "--no-fetch")
        self.assertEqual(self.branch_of(lane), "gp-flag2")
        self.assertFalse((self.lane / ".git").exists())
        self.assertEqual(proc.stdout.split()[1], str(lane))


if __name__ == "__main__":
    unittest.main()
