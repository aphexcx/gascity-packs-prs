from __future__ import annotations

from dataclasses import dataclass
import json
import os
from pathlib import Path
import re
import shlex
import shutil
import subprocess
import sys
import textwrap

import pytest


REPO_ROOT = Path(__file__).resolve().parents[1]
GASCITY_CORE_SOURCE = (
    "https://github.com/gastownhall/gascity.git//internal/bootstrap/packs/core"
)


@dataclass(frozen=True)
class PromptWorkspace:
    city_dir: Path
    rig_dir: Path
    env: dict[str, str]


@pytest.fixture(scope="session")
def gc_test_bin() -> Path:
    configured = os.environ.get("GC_TEST_BIN")
    if not configured:
        pytest.skip("set GC_TEST_BIN to run real Gas City CLI integration tests")

    binary = Path(configured).expanduser().resolve()
    if not binary.is_file() or not os.access(binary, os.X_OK):
        pytest.fail(f"GC_TEST_BIN is not an executable file: {binary}")
    return binary


def _write_workspace_scaffold(
    root: Path,
    *,
    workspace_name: str,
    pack_toml: str,
    city_toml: str,
    extra_env: dict[str, str] | None = None,
) -> PromptWorkspace:
    """Build the hermetic fixture city every integration fixture here shares.

    Fixtures differ only in their pack.toml/city.toml contents and in env
    deltas; the directory layout, the site.toml rig registration, and the
    isolating env base are identical, so they live here once.
    """
    city_dir = root / "city"
    rig_dir = root / "fixture"
    gc_home = root / "gc-home"
    home = root / "home"
    (city_dir / ".gc").mkdir(parents=True)
    rig_dir.mkdir()
    gc_home.mkdir()
    home.mkdir()

    city_dir.joinpath("pack.toml").write_text(pack_toml, encoding="utf-8")
    city_dir.joinpath("city.toml").write_text(city_toml, encoding="utf-8")
    city_dir.joinpath(".gc", "site.toml").write_text(
        textwrap.dedent(
            f"""\
            workspace_name = {json.dumps(workspace_name)}

            [[rig]]
            name = "fixture"
            path = {json.dumps(str(rig_dir))}
            """
        ),
        encoding="utf-8",
    )

    env = {
        **os.environ,
        "HOME": str(home),
        "GC_HOME": str(gc_home),
        "GC_CITY": str(city_dir),
        "GC_CITY_PATH": str(city_dir),
        "GC_CITY_ROOT": str(city_dir),
        "GC_RIG": "fixture",
        **(extra_env or {}),
    }
    return PromptWorkspace(city_dir=city_dir, rig_dir=rig_dir, env=env)


def write_prompt_workspace(
    root: Path,
    *,
    city_binding: str,
    city_pack: Path,
) -> PromptWorkspace:
    roles_source = (REPO_ROOT / "gascity" / "roles").resolve()
    city_pack = city_pack.resolve()
    return _write_workspace_scaffold(
        root,
        workspace_name="prompt-integration",
        pack_toml=textwrap.dedent(
            f"""\
            [pack]
            name = "prompt-integration"
            schema = 2

            [imports.{city_binding}]
            source = {json.dumps(str(city_pack))}
            """
        ),
        city_toml=textwrap.dedent(
            f"""\
            [workspace]
            provider = "codex"

            [providers.codex]
            base = "builtin:codex"

            [[rigs]]
            name = "fixture"

            [rigs.imports.gc]
            source = {json.dumps(str(roles_source))}
            """
        ),
    )


def write_gastown_sling_workspace(root: Path) -> PromptWorkspace:
    gastown_source = (REPO_ROOT / "gastown").resolve()
    workspace = _write_workspace_scaffold(
        root,
        workspace_name="gastown-sling-integration",
        pack_toml=textwrap.dedent(
            f"""\
            [pack]
            name = "gastown-sling-integration"
            schema = 2

            [imports.core]
            source = {json.dumps(GASCITY_CORE_SOURCE)}
            """
        ),
        city_toml=textwrap.dedent(
            f"""\
            [workspace]
            provider = "opencode"

            [providers.opencode]
            base = "builtin:opencode"

            [beads]
            provider = "file"

            [[rigs]]
            name = "fixture"
            prefix = "gc"
            default_branch = "main"

            [rigs.imports.gastown]
            source = {json.dumps(str(gastown_source))}
            """
        ),
        extra_env={"GC_BEADS": "file"},
    )
    # The rig has a file store of its own, as a rig that gc added has. Without one
    # the slung bead lands in the city's store, and gc 1.6.0, which names a bead
    # after its store, refuses to route it to the rig's agent.
    (workspace.rig_dir / ".gc").mkdir()
    (workspace.rig_dir / ".gc" / "beads.json").write_text('{"seq": 0, "beads": []}', encoding="utf-8")
    return workspace


def run_gc(
    gc_test_bin: Path,
    workspace: PromptWorkspace,
    *args: str,
    cwd: Path | None = None,
    env: dict[str, str] | None = None,
) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        [str(gc_test_bin), *args],
        cwd=cwd or workspace.rig_dir,
        env=env or workspace.env,
        text=True,
        capture_output=True,
        timeout=30,
    )


def discover_provenance_binding(
    gc_test_bin: Path, workspace: PromptWorkspace, prompt: str, tmp_path: Path,
) -> subprocess.CompletedProcess[str]:
    """Run the rendered close discovery with real gc, without touching a store."""
    script = "PROVENANCE_PACK_ALIAS=" + prompt.split(
        "```bash\nPROVENANCE_PACK_ALIAS=", 1
    )[1].split("```", 1)[0]
    binary_dir = tmp_path / "real-gc-bin"
    binary_dir.mkdir()
    (binary_dir / "gc").symlink_to(gc_test_bin)
    return subprocess.run(
        ["sh", "-c", script],
        cwd=workspace.rig_dir,
        env={**workspace.env, "PATH": str(binary_dir) + os.pathsep + os.environ["PATH"]},
        text=True, capture_output=True, timeout=30,
    )


def assert_clean_worker_render(prompt: str, persona_heading: str) -> None:
    assert persona_heading in prompt
    assert prompt.count("# GC Role Worker") == 1
    assert '{{ template "gc-role-worker" . }}' not in prompt
    assert "gc hook --claim --drain-ack --json" in prompt
    assert "gc gc claim" not in prompt
    assert "CLAIMED_BEAD_ID" in prompt
    assert "CLAIMED_ROOT_BEAD_ID" in prompt
    assert "CLAIMED_CONTINUATION_GROUP" in prompt
    assert 'gc bd update "$CLAIMED_BEAD_ID"' in prompt
    assert "An absent key is an empty value, never a failed claim." in prompt
    # Keep the guard-tested commands intact when the worker role is rendered.
    for block, after, before in (
        (RENDERED_BOUNDARY, "Prove the lane before you write", "After the claim, compare the bead's"),
        (RENDERED_CAPTURE, "On `action=work`, read", "While you hold the bead"),
    ):
        fenced_block = "```bash\n" + block + "```"
        assert prompt.count(fenced_block) == 1, block
        assert prompt.index(after) < prompt.index(fenced_block) < prompt.index(before), block
    assert prompt.count("BOUNDED WAIT") == 1
    # The guard-block fragment (gp-ghtr) renders once, through gc-role-worker,
    # in one paragraph with the role's redaction sentence, just before the
    # bounded wait.
    assert prompt.count(GUARD_BLOCK_WORDS) == 1
    guard_tail, after_guard = prompt.split(GUARD_BLOCK_WORDS, 1)[1].split("\n\n", 1)
    assert " ".join(guard_tail.split()) == GUARD_BLOCK_REDACT
    assert after_guard.startswith("BOUNDED WAIT:")
    assert '{{ template "guard-block" . }}' not in prompt
    wait = " ".join(prompt.split("BOUNDED WAIT", 1)[1].split("\n\n", 1)[0].split())
    for instruction in (
        "takes precedence over the immediate-close instruction above",
        "resolve the recipient from the bead's escalation contract in its description or metadata",
        "If that contract names a recipient, use it; otherwise use `mayor` as the fallback",
        "Send that recipient a BLOCKED message naming the wall and the staged state",
        "If `gc mail send` fails (not exit 4), pause 5 seconds and retry once to the same recipient",
        "If the second attempt fails, record the failed notification (recipient and both errors) in the eventual close reason",
        "still run the wait and keep the lease as below",
        "Never close on send failure alone or retry again",
        "the retry does not restart the clock",
        "keep the claimed bead open and the session active",
        "at most 20 minutes from the first send attempt",
        'gc bd heartbeat "$CLAIMED_BEAD_ID"',
        "every 2 minutes",
        "gc mail inbox --json",
        'gc bd show "$CLAIMED_BEAD_ID" --json --include-comments',
        "a ruling for this bead is the next step",
        "continue, re-scope, or close as ruled",
        "unrelated messages do not restart the clock",
        "gc.work_outcome=blocked",
        "reason naming the wait and its elapsed length",
        "forbids a silent idle",
    ):
        assert instruction in wait
    assert wait.index("resolve the recipient") < wait.index("Send that recipient")
    assert wait.index("Send that recipient") < wait.index("then keep the claimed bead open")
    assert "mail `mayor` a BLOCKED message" not in wait
    close = " ".join(prompt.split("## Close", 1)[1].split("## Continue", 1)[0].split())
    assert "perform the remaining acts of the bead's escalation contract after the bounded wait of the BLOCKED paragraph" in close
    assert "The recipient notification happens at the start of that wait; do not repeat it at close" in close
    assert "include any failed notification recorded by that paragraph in the close reason" in close
    assert (
        "A shell guard block the ticket cannot finish without closes `blocked` once its mail "
        "to the mayor is sent, with no wait, and the close reason (and any report the step "
        "still writes) cites that mail instead of naming the block again. If that send fails (not exit 4), "
        "pause 5 seconds and retry once; if the retry fails too, close `blocked` the same way, "
        "with the block and both errors in the close reason."
    ) in close
    # The postmortem note (gp-kdqx) renders once, as written, at the end of the
    # blocked or abandoned bullet: after the guard-block clause, and the blank
    # line after it ends the bullet list.
    assert prompt.count(POSTMORTEM_LINES) == 1
    assert ("  and both errors in the close reason.\n" + POSTMORTEM_LINES
            + "\nA bead that names any other `gc.work_outcome` word") in prompt
    blocked = close.split("- `blocked` or `abandoned`:", 1)[1].split(" A bead that names any other", 1)[0]
    assert blocked.endswith(" ".join(POSTMORTEM_LINES.split()))
    # The five gc.work_outcome words the close gate accepts, one bullet each
    # (blocked and abandoned share one), and the recorder's ran and artifact forms.
    for bullet in ("- `shipped`:", "- `ran`:", "- `no-op`:", "- `blocked` or `abandoned`:"):
        assert prompt.count(bullet) == 1, bullet
    assert "shipped|no-op|blocked|abandoned" not in prompt
    assert "sets `gc.work_commit` to that path instead (no `gc.work_branch` is needed)" in close
    assert "It records all five words" in close
    # staged renders once, as a paragraph after the five bullets and never as a
    # bullet: the work is done and the bead is handed back open, not closed.
    assert prompt.count("`staged` is not one of the five and closes nothing.") == 1
    assert prompt.count("- `staged`") == 0
    assert close.index("- `blocked` or `abandoned`:") < close.index(
        "`staged` is not one of the five and closes nothing.")
    assert '"$CLAIMED_BEAD_ID" --outcome staged`' in close
    assert "Close nothing unless the bead's own contract says close; then close as it says." in close
    assert "--unset-metadata gc.routed_to" in close
    # A staged bead goes back only to a named session: a pool, or a recipient
    # the worker cannot place, goes to `mayor` with a line saying so. The pool
    # way of the round before renders nowhere.
    named_only = ("A staged bead goes back only to a named session: when the recipient the bead "
                  "names is a pool, or one you cannot tell to be a named session (a role, a route, "
                  "a name you cannot place), or when the give-back form the bead names does not "
                  "give the bead to a named session (a form that would leave the bead open and "
                  "unassigned, or on a pool's route), the recipient is `mayor`, the bead goes back "
                  "by the form below and not by its own, and the hand-back message says so, "
                  "naming the recipient or the form the bead named.")
    pool_sentence = ("If the recipient is a pool, not a named session, leave the assignee empty "
                     "and set `gc.routed_to` to that pool, as pool dispatch does:")
    assert " ".join(prompt.split()).count(named_only) == 1
    assert named_only in close
    assert " ".join(prompt.split()).count(pool_sentence) == 0
    assert "gc.routed_to=<pool>" not in prompt
    assert "The staged hand-back is the second exception to this end-of-turn rule" in " ".join(prompt.split())
    # The wait hand-back (gp-cds2): the third exception, its paragraph once in
    # Close after the staged one, and the returning session's paragraph once in
    # Claim; the bead is blocked before it is given back.
    flat_prompt = " ".join(prompt.split())
    assert flat_prompt.count("The wait hand-back is the third exception to this end-of-turn rule") == 1
    assert prompt.count("`waits` is not one of the five and closes nothing either.") == 1
    assert close.index("`staged` is not one of the five and closes nothing.") < close.index(
        "`waits` is not one of the five and closes nothing either.") < close.index(
        "Do not substitute `gc.outcome` for `gc.work_outcome`.")
    raw_close = prompt.split("## Close", 1)[1].split("## Continue", 1)[0]
    waits = " ".join(raw_close.split("`waits` is not one of the five and closes nothing either.", 1)[1]
                     .split("\n\n", 1)[0].split())
    assert waits.index("(c) Block the bead before you let go of it") < waits.index(
        '--status open --assignee ""')
    # The route is read before the assignee is cleared (gp-f4g8 R3).
    assert waits.index("read the bead's `gc.routed_to`") < waits.index('--status open --assignee ""')
    assert '"$CLAIMED_BEAD_ID" --outcome waits`' in waits
    # A card's wait goes the mail road, once, in that paragraph.
    card_road = ("For a card, take the same road: mail `mayor` one mail naming the card id, the "
                 "bead and the gate, asking that whoever answers the card put the answer on the "
                 "bead as a comment and then run `gc bd gate resolve <gate id>`.")
    assert flat_prompt.count(card_road) == 1
    assert card_road in waits
    assert flat_prompt.count("A claimed bead whose metadata carries `wait.gate` comes back from a wait") == 1
    assert "gc.parked_at" not in prompt
    assert '--outcome shipped --artifact "$ARTIFACT_PATH" --sha256 "$ARTIFACT_SHA256"' in close
    assert "(for example `prepared` or `investigated`)" in close
    held = " ".join(prompt.split("## Claim", 1)[1].split("BOUNDED WAIT", 1)[0].split())
    assert 'keep its 5-minute claim lease alive with `gc bd heartbeat "$CLAIMED_BEAD_ID"` every few minutes' in held
    assert 'gc bd show "$CLAIMED_BEAD_ID" --json --include-comments' in held
    assert 'add your own with `gc bd comment "$CLAIMED_BEAD_ID" --file /abs/path`' in held
    assert "if it does not exist there, name it in your READY or close reason and never guess another" in held
    assert prompt.count("## Workspace") == 1
    assert "--set-metadata 'gc.outcome=pass'" in prompt
    assert "--set-metadata 'gc.work_outcome=shipped'" in prompt
    assert 'gc.work_commit=$WORK_COMMIT' in prompt
    assert 'gc.work_branch=$WORK_BRANCH' in prompt
    assert "Refusing to write an empty gc.work_branch." in prompt
    assert "An empty continuation group is a hard session boundary" in prompt
    assert "Never merge a pull request yourself unless the bead explicitly" in prompt
    assert "`gc.failure_class=pr_handoff_failed`" in prompt
    assert "gc mail send mayor" not in prompt
    assert '"$GC_CITY_PATH/assets/ops/mayor-tools/codex-gate.sh" review' in prompt
    assert "--model" not in prompt
    assert "The helper picks the model" in prompt
    assert not re.search(r"gpt-\d", prompt)


def test_city_scoped_gascity_registers_claim_command_from_rig(
    tmp_path: Path, gc_test_bin: Path
) -> None:
    workspace = write_prompt_workspace(
        tmp_path,
        city_binding="gc",
        city_pack=REPO_ROOT / "gascity",
    )

    result = run_gc(gc_test_bin, workspace, "gc", "claim", "--help")

    assert result.returncode == 0, result.stderr
    assert "Atomically claim one routed workflow bead" in result.stdout
    assert "Usage:\n  gc gc claim" in result.stdout
    assert "Gas City CLI — orchestration-builder" not in result.stdout


def test_plain_gastown_polecat_sling_starts_default_graph_workflow(
    tmp_path: Path, gc_test_bin: Path
) -> None:
    workspace = write_gastown_sling_workspace(tmp_path)

    result = run_gc(
        gc_test_bin,
        workspace,
        "--city",
        str(workspace.city_dir),
        "--rig",
        "fixture",
        "sling",
        "fixture/gastown.polecat",
        "Exercise the default polecat workflow",
        "--json",
    )

    assert result.returncode == 0, result.stderr
    payload = json.loads(result.stdout)
    assert payload["target"] == "fixture/gastown.polecat"
    assert payload["method"] == "default-on-formula"
    assert payload["formula"] == "mol-polecat-work"
    assert payload["workflow_id"]
    assert payload["bead_id"] == payload["workflow_id"]
    assert "molecule_id" not in payload
    stored = json.loads((workspace.rig_dir / ".gc" / "beads.json").read_text(encoding="utf-8"))
    assert payload["bead_id"] in {bead["id"] for bead in stored["beads"]}


@pytest.mark.parametrize(
    ("city_binding", "pack_path", "agent", "persona_heading"),
    (
        ("gc", "gascity", "gc.implementation-worker", "# GC Role Worker"),
        ("gascity", "gascity", "gc.implementation-worker", "# GC Role Worker"),
        ("custom", "gascity", "gc.implementation-worker", "# GC Role Worker"),
        ("bmad", "bmad", "bmad.story-implementer", "# BMAD Story Implementer"),
        (
            "superpowers",
            "superpowers",
            "superpowers.implementer",
            "# Superpowers Implementer",
        ),
        ("gstack", "gstack", "gstack.implementer", "# gstack Implementer"),
        (
            "compound-engineering",
            "compound-engineering",
            "compound-engineering.ce-work",
            "# Compound Engineering Worker",
        ),
        ("profiler", "profiler", "profiler.profile-analyst", "# Profile Analyst"),
    ),
)
def test_role_prompts_render_public_worker_fragment(
    tmp_path: Path,
    gc_test_bin: Path,
    city_binding: str,
    pack_path: str,
    agent: str,
    persona_heading: str,
) -> None:
    workspace = write_prompt_workspace(
        tmp_path,
        city_binding=city_binding,
        city_pack=REPO_ROOT / pack_path,
    )

    result = run_gc(
        gc_test_bin,
        workspace,
        "--city",
        str(workspace.city_dir),
        "prime",
        "--strict",
        f"fixture/{agent}",
        cwd=workspace.city_dir,
    )

    assert result.returncode == 0, result.stderr
    assert_clean_worker_render(result.stdout, persona_heading)

    prompt = " ".join(result.stdout.split())
    claim, rest = prompt.split("## Claim", 1)[1].split("## Workspace", 1)
    workspace_text, continuation = rest.split("## Continue", 1)
    assert "Before your first write, read this start's entries in `$GC_PRESTART_LOG`" in workspace_text
    own = ("If the `Recovery:` notice says `own ticket's work`, first verify that you own the lane "
           "and hold the bead's branch, then carry staged, unstaged and untracked work from the aside "
           "into the lane or explain in your READY which changes you left there and why.")
    other = ("If it says `another ticket's work`, leave the aside untouched, copy nothing from it, "
             "and name its directory and branch in one sentence in your READY (or your close note "
             "if the contract has no READY) so the mayor can route it.")
    assert f"{own} {other}" in workspace_text
    assert "The held-branch handoff is an exception to this end-of-turn rule" in claim
    assert "open PR or inconclusive PR records" in claim
    assert 'the “end this turn” instruction in Continue' in claim
    assert "a held one closed above" not in workspace_text
    handoff, after_close = continuation.split("After close,", 1)
    assert "end this turn with the claim still assigned" in handoff
    assert "gc runtime drain-ack" not in handoff
    assert "gc runtime drain-ack" in after_close

    # The city command binding may differ from the rig role binding. Exercise
    # the command actually rendered, without claiming work in the fixture.
    claim = result.stdout.split("```bash\n", 1)[1].split("\n", 1)[0]
    command = shlex.split(claim)
    assert command == ["gc", "hook", "--claim", "--drain-ack", "--json"]
    help_result = run_gc(gc_test_bin, workspace, *command[1:], "--help")
    assert help_result.returncode == 0, help_result.stderr
    assert "--claim" in help_result.stdout
    assert "--drain-ack" in help_result.stdout

    discovery = discover_provenance_binding(gc_test_bin, workspace, result.stdout, tmp_path)
    assert discovery.returncode == 0, discovery.stderr
    expected_binding = city_binding if pack_path == "gascity" else "gc"
    assert discovery.stdout.strip() == f"Provenance binding: {expected_binding}"
    provenance_help = run_gc(gc_test_bin, workspace, expected_binding, "provenance", "--help")
    assert provenance_help.returncode == 0, provenance_help.stderr
    assert "Record or summarize a normal worker's typed close trail" in provenance_help.stdout


def test_worker_provenance_discovery_fails_without_city_command_import(
    tmp_path: Path, gc_test_bin: Path,
) -> None:
    workspace = write_prompt_workspace(
        tmp_path, city_binding="gc", city_pack=REPO_ROOT / "gascity",
    )
    # Keep the rig roles while removing the city command import entirely.
    (workspace.city_dir / "pack.toml").write_text(
        '[pack]\nname = "no-command-import"\nschema = 2\n', encoding="utf-8",
    )
    prompt = run_gc(gc_test_bin, workspace, "prime", "--strict", "fixture/gc.implementation-worker")
    assert prompt.returncode == 0, prompt.stderr
    discovery = discover_provenance_binding(gc_test_bin, workspace, prompt.stdout, tmp_path)
    assert discovery.returncode != 0
    assert "No gc binding serves provenance: check gc import list and the Gas City pack pin." in discovery.stderr
    assert not discovery.stdout


def test_registered_claim_command_dispatches_store_aware_show_and_normalizes_json(
    tmp_path: Path, gc_test_bin: Path
) -> None:
    workspace = write_prompt_workspace(
        tmp_path,
        city_binding="gc",
        city_pack=REPO_ROOT / "gascity",
    )
    fake_bin = tmp_path / "fake-bin"
    fake_bin.mkdir()
    calls = tmp_path / "nested-gc-calls"
    nested_gc = fake_bin / "gc"
    nested_gc.write_text(
        textwrap.dedent(
            """\
            #!/bin/sh
            printf '%s\n' "$*" >>"$GC_TEST_CALLS"
            if [ "$1" = hook ] && [ "$2" = --claim ] && [ "$3" = --drain-ack ] && [ "$4" = --json ]; then
              printf '%s\n' '{"action":"work","bead_id":"bd-123","assignee":"worker","route":"gc.implementation-worker"}'
            elif [ "$1" = b""d ] && [ "$2" = show ] && [ "$3" = bd-123 ] && [ "$4" = --json ]; then
              printf '%s\n' '{"id":"bd-123","status":"in_progress","assignee":"worker","metadata":{"gc.routed_to":"gc.implementation-worker","gc.root_bead_id":"root-1","gc.continuation_group":"group-1"}}'
            else
              printf 'unexpected nested gc invocation: %s\n' "$*" >&2
              exit 2
            fi
            """
        ),
        encoding="utf-8",
    )
    nested_gc.chmod(0o755)
    env = {
        **workspace.env,
        "BEADS_ACTOR": "worker",
        "GC_AGENT": "gc.implementation-worker",
        "GC_TEST_CALLS": str(calls),
        "PATH": f"{fake_bin}:/usr/bin:/bin",
    }

    result = run_gc(gc_test_bin, workspace, "gc", "claim", env=env)

    assert result.returncode == 0, result.stderr
    payload = json.loads(result.stdout)
    assert payload["bead_id"] == "bd-123"
    assert payload["root_bead_id"] == "root-1"
    assert payload["continuation_group"] == "group-1"
    assert payload["bead"]["id"] == "bd-123"
    assert calls.read_text(encoding="utf-8").splitlines() == [
        "hook --claim --drain-ack --json",
        " ".join(("b" + "d", "show", "bd-123", "--json")),
    ]


@pytest.mark.parametrize('binding', ['gc', 'gascity', 'custom'])
def test_provenance_command_is_available_under_city_import_alias(tmp_path: Path, gc_test_bin: Path, binding: str) -> None:
    workspace = write_prompt_workspace(tmp_path, city_binding=binding, city_pack=REPO_ROOT / 'gascity')
    help_result = run_gc(gc_test_bin, workspace, binding, 'provenance', '--help')
    assert help_result.returncode == 0, help_result.stderr
    assert "Record or summarize a normal worker's typed close trail" in help_result.stdout
    result = run_gc(gc_test_bin, workspace, binding, 'provenance', 'record', 'fixture-1', '--outcome', 'shipped', '--commit', 'invalid')
    assert result.returncode != 0
    assert 'commit must be a full' in result.stderr


@pytest.mark.parametrize(('binding', 'pack_path', 'scope_form'), [
    (binding, pack_path, scope_form)
    for binding, pack_path in [
    ('gc', 'gascity'), ('gascity', 'gascity'), ('custom', 'gascity'),
    ('bmad', 'bmad'), ('superpowers', 'superpowers'), ('gstack', 'gstack'),
    ('compound-engineering', 'compound-engineering'), ('profiler', 'profiler'),
    ] for scope_form in [
    'environment', 'post-rig', 'post-rig-equals', 'pre-city', 'front-city',
    'env-city', 'env-city-rig', 'folder-city-rig',
    ]
] + [('custom', 'gascity', 'dropped-recipe')])
def test_provenance_record_and_summary_preserve_explicit_scope(
    tmp_path: Path, gc_test_bin: Path, binding: str, pack_path: str, scope_form: str,
) -> None:
    """Real pack dispatch AND nested gc routing; only the bd store is a fake.

    Every form here passes on gc 1.5.3 and on 1.6.0. A --city behind the command,
    and --city with --rig before it, do not: 1.6.0 refuses both from another city.
    """
    selected_root = tmp_path / 'selected'
    selected_root.mkdir()
    workspace = write_prompt_workspace(
        selected_root, city_binding=binding, city_pack=REPO_ROOT / pack_path,
    )
    other_rig = selected_root / 'other'
    other_rig.mkdir()
    with (workspace.city_dir / 'city.toml').open('a') as config:
        config.write('\n[[rigs]]\nname = "other"\n')
    with (workspace.city_dir / '.gc/site.toml').open('a') as site:
        site.write('\n[[rig]]\nname = "other"\npath = ' + json.dumps(str(other_rig)) + '\n')
    for scope in (workspace.city_dir, workspace.rig_dir, other_rig):
        (scope / '.beads').mkdir()

    ambient = workspace
    if 'city' in scope_form:
        ambient_root = tmp_path / 'ambient'
        ambient_root.mkdir()
        ambient = write_prompt_workspace(
            ambient_root, city_binding=binding, city_pack=REPO_ROOT / pack_path,
        )

    binary_dir = tmp_path / 'bin'
    binary_dir.mkdir()
    (binary_dir / 'gc').symlink_to(gc_test_bin)
    store = binary_dir / ('b' + 'd')
    state = tmp_path / 'store.json'
    state.write_text(json.dumps({'calls': [], 'events': []}))
    store.write_text(f'#!{sys.executable}\n' + textwrap.dedent('''\
        import json, os, sys
        from pathlib import Path
        path = Path(os.environ['PROVENANCE_TEST_STATE'])
        state = json.loads(path.read_text())
        args = sys.argv[1:]
        state['calls'].append({'args': args, 'cwd': str(Path.cwd()),
                               'city': os.environ.get('GC_CITY'),
                               'city_path': os.environ.get('GC_CITY_PATH'),
                               'city_name': os.environ.get('GC_CITY_NAME')})
        if args == ['show', 'work-1', '--json']:
            print('[{"id":"work-1"}]')
        elif args == ['provenance', 'log', 'work-1', '--json']:
            print(json.dumps(state['events']))
        elif args[:2] == ['provenance', 'record']:
            options = dict(zip(args[2::2], args[3::2]))
            assert options['--issue'] == 'work-1'
            event = {key: options['--' + key.replace('_', '-')]
                     for key in ['kind', 'source', 'ref', 'ref_kind', 'payload']}
            event.update(id=str(len(state['events'])), occurred_at=options['--at'])
            inserted = os.environ.get('DROP_PROVENANCE') != '1'
            if inserted:
                state['events'].append(event)
            if '--json' in args:
                print(json.dumps({'id': event['id'], 'inserted': inserted}))
        elif args[:2] == ['close', 'work-1']:
            state['closed'] = True
        elif args[:2] != ['update', 'work-1']:
            sys.exit('unexpected store argv: ' + repr(args))
        path.write_text(json.dumps(state))
    '''))
    store.chmod(0o755)
    # Do not inherit live worker store/auth/API routing. Every store process
    # must be this fixture executable, including recursive gc calls.
    env = {key: value for key, value in ambient.env.items()
           if not key.startswith(('GC_', 'BEADS_', 'BD_'))}
    env.update({
        'GC_HOME': ambient.env['GC_HOME'], 'GC_CITY': str(ambient.city_dir),
        'GC_CITY_PATH': str(ambient.city_dir), 'GC_CITY_ROOT': str(ambient.city_dir),
        'GC_RIG': 'other', 'GC_BEADS': 'bd',
        'GC_BIN': str(gc_test_bin), 'GC_NO_API': '1',
        'PATH': str(binary_dir) + os.pathsep + os.environ['PATH'],
        'PROVENANCE_TEST_STATE': str(state),
    })
    cwd = ambient.rig_dir
    if scope_form.startswith('env-city'):
        # GC_CITY alone: GC_CITY_PATH and GC_CITY_ROOT still name the caller's city.
        env['GC_CITY'] = str(workspace.city_dir)
    elif scope_form == 'folder-city-rig':
        for key in ('GC_CITY', 'GC_CITY_PATH', 'GC_CITY_ROOT', 'GC_RIG'):
            del env[key]
        cwd = workspace.city_dir
    if scope_form == 'dropped-recipe':
        # Execute the shipped recipe through the real gc dispatcher. Only bd
        # storage is fake: a successful-but-unretained append must prevent
        # compatibility updates, branch release, and close.
        subprocess.run(['git', 'init', '-b', 'work-1', str(workspace.rig_dir)], check=True,
                       capture_output=True)
        subprocess.run(['git', '-C', str(workspace.rig_dir), '-c', 'user.name=Fixture',
                        '-c', 'user.email=fixture@example.test', 'commit', '--allow-empty',
                        '-m', 'fixture'], check=True, capture_output=True)
        reviews = tmp_path / 'reviews.json'
        reviews.write_text('[]')
        env.update(DROP_PROVENANCE='1', CLAIMED_BEAD_ID='work-1',
                   GC_DIR=str(workspace.rig_dir), GC_RIG='fixture',
                   PR_URL='https://github.com/owner/repo/pull/123',
                   REVIEW_RECORDS=str(reviews), EVIDENCE_DIR=str(tmp_path))
        template = (REPO_ROOT / 'gascity/template-fragments/gc-role-worker.template.md').read_text()
        discovery = 'PROVENANCE_PACK_ALIAS=' + template.split(
            '```bash\nPROVENANCE_PACK_ALIAS=', 1)[1].split('```', 1)[0]
        guard = '[ -n "${PROVENANCE_PACK_ALIAS:-}" ]'
        close = guard + template.split('```bash\n' + guard, 1)[1].split('```', 1)[0]
        result = subprocess.run(['sh', '-c', discovery + '\n' + close],
                                cwd=workspace.rig_dir, env=env, text=True, capture_output=True)
        assert result.returncode != 0
        assert 'store did not retain provenance for work-1' in result.stderr
        stored = json.loads(state.read_text())
        assert not stored['events']
        assert not stored.get('closed')
        assert not any(call['args'][0] in ('update', 'close') for call in stored['calls'])
        assert subprocess.check_output(['git', '-C', str(workspace.rig_dir), 'branch',
                                        '--show-current'], text=True).strip() == 'work-1'
        return
    city_flags = ['--city', str(workspace.city_dir)]
    command_binding = binding if pack_path == 'gascity' else 'gc'
    prefix = [command_binding, 'provenance']
    if scope_form == 'post-rig-equals':
        prefix += ['--rig=fixture']
    elif 'rig' in scope_form:
        prefix += ['--rig', 'fixture']
    elif scope_form == 'pre-city':
        prefix = [command_binding, *city_flags, 'provenance']
    elif scope_form == 'front-city':
        prefix = [*city_flags, *prefix]

    commit = 'a' * 40
    for args in (
        ['record', 'work-1', '--outcome', 'shipped', '--commit', commit,
         '--pr', 'https://github.com/owner/repo/pull/123'],
        ['summary', 'work-1'],
    ):
        result = run_gc(gc_test_bin, ambient, *prefix, *args, env=env, cwd=cwd)
        assert result.returncode == 0, result.stderr
    assert result.stdout.strip() == f'PR 123 at {commit}, gate unknown, read unknown'
    calls = json.loads(state.read_text())['calls']
    assert len(calls) == 10
    # A --city flag alone selects the city's own store. With no flag at all GC_RIG,
    # which names the rig `other`, still routes, in whichever city was selected.
    expected_scope = (workspace.rig_dir if 'rig' in scope_form else
                      workspace.city_dir if scope_form in ('pre-city', 'front-city') else other_rig)
    assert all(Path(call['cwd']) == expected_scope.resolve() for call in calls)
    # Pack dispatch pins these city anchors, whichever way the city was selected.
    assert all(Path(call['city']).resolve() == workspace.city_dir.resolve() for call in calls)
    assert all(Path(call['city_path']).resolve() == workspace.city_dir.resolve() for call in calls)


@pytest.mark.parametrize('option', ['--city', '--rig', '--city=', '--rig='])
def test_provenance_explicit_scope_missing_value_is_named(
    tmp_path: Path, gc_test_bin: Path, option: str,
) -> None:
    workspace = write_prompt_workspace(
        tmp_path, city_binding='custom', city_pack=REPO_ROOT / 'gascity',
    )
    result = run_gc(gc_test_bin, workspace, 'custom', 'provenance', option)
    # gc 1.6.0 refuses an empty scope flag itself. An older gc hands it on to the
    # recorder, whose own exit 2 gascity/tests/test_worker_provenance.py holds.
    assert result.returncode in (1, 2), result.stderr
    name = option.rstrip('=')
    assert name in result.stderr
    assert (f'missing value for {name}' in result.stderr
            or 'empty --city or --rig value' in result.stderr), result.stderr


@pytest.mark.parametrize('command', [
    ['bind-company-agent', '--room', 'orchestrator-team'], ['bind-company-dm'],
], ids=lambda command: command[0])
def test_company_binding_names_a_session_of_another_city(
    tmp_path: Path, gc_test_bin: Path, command: list[str],
) -> None:
    """gc must hand the city's name to the script and not take it for its own scope."""
    workspace = write_prompt_workspace(
        tmp_path, city_binding='slack', city_pack=REPO_ROOT / 'slack-full',
    )
    # The directory as an import leaves it. The bind command only reads and writes files.
    registry = workspace.city_dir / '.gc' / 'slack'
    registry.mkdir()
    (registry / 'company_directory.json').write_text(json.dumps({
        'schema_version': 1, 'agents': [{'name': 'ollie'}],
        'rooms': [{'name': 'orchestrator-team', 'members': ['ollie']}],
    }))
    env = {key: value for key, value in workspace.env.items() if not key.startswith('SLACK_')}
    result = run_gc(
        gc_test_bin, workspace, 'slack', *command, '--agent', 'ollie',
        '--session', 'ollie-main', '--session-city', 'orchestration', env=env,
    )
    assert result.returncode == 0, result.stderr
    assert json.loads(result.stdout)['city'] == 'orchestration'


# gp-rj21: the standing notes and the code-ownership sentence each reach a lane
# through their own call line in the CITY's own lane prompt, after its
# gc-role-worker call, written with templateFirst as the README says. These
# render that city lane with real gc: the text after the role text, no change
# for a city that does not add the line, and what each call form does on an
# import of this pack that predates the fragments.
ROLE_CALL = '{{ template "gc-role-worker" . }}'
STANDING_NOTES_CALL = '{{ templateFirst . "gc-standing-notes" }}'
CODE_OWNERSHIP_CALL = '{{ templateFirst . "gc-code-ownership" }}'
# A template comment without trim markers renders nothing (provenance only).
TEMPLATE_COMMENT = re.compile(r"\{\{/\*.*?\*/\}\}", re.S)
# The bead-id prefixes of the stores this pack is built against; no bead id
# reaches a prompt through these fragments.
BEAD_ID = re.compile(r"\b(?:ci|cp|cs|dy|gf|gp|hw)-[a-z0-9]{3,}")
FRAGMENTS_DIR = REPO_ROOT / "gascity" / "template-fragments"
STANDING_NOTES_FRAGMENT = FRAGMENTS_DIR / "gc-standing-notes.template.md"
CODE_OWNERSHIP_FRAGMENT = FRAGMENTS_DIR / "gc-code-ownership.template.md"
# The mayor's words the guard-block fragment carries (gp-ghtr), byte for byte;
# gascity/tests/test_guard_block_fragment.py pins the fragment to them.
GUARD_BLOCK_WORDS = (
    "When the shell guard blocks a command, nobody will approve it: no person "
    "watches this session. Reach the goal a safer way, starting with the "
    "alternatives the block itself lists. Never disguise the same act to get it "
    "past the guard, and never ask a person to run the command by hand. If no "
    "safer way exists, stop that step and say so in your report: the command, "
    "the rule that blocked it, and why no alternative works. Mail the mayor only "
    "if the ticket cannot finish without it."
)
# gc-role-worker's own sentence after the call (outside the mayor's words).
GUARD_BLOCK_REDACT = (
    "That report is your READY or close reason, never a file or comment the "
    "step publishes. In that report or mail, and in any error text it quotes, "
    "write any secret or private message text in the blocked command (a token, "
    "a key, a password, a signed URL, the words of a message) as a placeholder."
)
RENDERED_BOUNDARY = r"""printf '%s\n' "$GC_DIR" "$GC_RIG_ROOT"
pwd -P
git -C /work/lane rev-parse --show-toplevel
git -C /work/lane rev-parse --git-common-dir
git -C /work/lane branch --show-current
"""
RENDERED_CAPTURE = """mkdir -p /abs/literal
gc bd show ID --json | dcg create-new /abs/literal/claim.json
jq -er '.[0] | select(.id == "ID") | .description' /abs/literal/claim.json
"""

# The postmortem note's lines at the end of the blocked or abandoned bullet
# (gp-kdqx), byte for byte, with the two phrases the mayor's ruling changed
# and the RULE head that names a check first (gp-rhgs);
# tests/test_gc_role_worker_fragment.py pins the fragment to them.
POSTMORTEM_LINES = (
    "  Before a blocked or abandoned close, write one postmortem note\n"
    "  of at most 1,500 characters\n"
    "  under six heads: WHAT HAPPENED (UTC times and ids), WHAT IT COST, THE CAUSE\n"
    '  (or "not known" and the read that would tell), WHAT CHANGED (a fix, a\n'
    '  ticket, a papercut, or "nothing yet"), RULE (first `CHECK: <path> <the\n'
    "  lint, hook, guard refusal, spec-lint row or test in it that now fails\n"
    "  on this mistake>`, the path first: a city file as\n"
    "  `$GC_CITY_PATH/<its path under the city>`, never the expanded path, or\n"
    "  a repository file as `<owner/repo>:<path>@<40-hex sha>`; with one line\n"
    "  on how it was shown to fail on the mistake, or `not proven` and the\n"
    "  read that would tell; else `PROPOSED:` one sentence of manner for the\n"
    "  mayor, only when no check can catch the mistake, with\n"
    "  `JUDGMENT: <why no check can>` on its own line; or `none, because ...`),\n"
    "  and SOURCES. Its first line\n"
    "  is `POSTMORTEM <bead id>`. Write it to a file outside your lane worktree\n"
    "  (your evidence folder when you have one) and add it to the bead as one\n"
    '  comment: `gc bd comments add "$CLAIMED_BEAD_ID" -f <note file>`. When your\n'
    "  city's prompt names a postmortem home, also copy it there as\n"
    "  `<UTC YYYYMMDD-HHMMZ>-<slug>-<bead id>.md` and name that path in the close\n"
    "  reason. The note is a record, not a rule: add no rule, memory or prompt\n"
    "  line for it. A guard-block close with no wait writes the same note, with any\n"
    "  secret or private message text from the blocked command written as a\n"
    "  placeholder.\n"
)
CODE_OWNERSHIP_SENTENCE = (
    "This codebase is yours: what it's for and how it's built are your call, "
    "and you'll keep building on it."
)


def render_city_lane(
    gc_test_bin: Path, root: Path, *, gascity_pack: Path, prompt: str, binding: str = "gascity",
    strict: bool = True,
) -> subprocess.CompletedProcess[str]:
    """Render a city-side lane: a city agent whose prompt.template.md calls
    the fragments of the Gas City pack the city imports under `binding`."""
    workspace = _write_workspace_scaffold(
        root,
        workspace_name="standing-notes",
        pack_toml=textwrap.dedent(
            f"""\
            [pack]
            name = "standing-notes"
            schema = 2

            [imports.{binding}]
            source = {json.dumps(str(gascity_pack.resolve()))}
            """
        ),
        city_toml=textwrap.dedent(
            """\
            [workspace]
            provider = "codex"

            [providers.codex]
            base = "builtin:codex"

            [[rigs]]
            name = "fixture"
            """
        ),
    )
    lane = workspace.city_dir / "agents" / "lane"
    lane.mkdir(parents=True)
    lane.joinpath("agent.toml").write_text('scope = "city"\nprovider = "codex"\n', encoding="utf-8")
    lane.joinpath("prompt.template.md").write_text(prompt, encoding="utf-8")
    return run_gc(
        gc_test_bin, workspace, "--city", str(workspace.city_dir), "prime",
        *(["--strict"] if strict else []), "lane",
        cwd=workspace.city_dir,
    )


def gascity_pack_without_new_fragments(root: Path) -> Path:
    """This pack as it was before gp-rj21: the same tree, minus both fragments."""
    pack = root / "gascity"
    shutil.copytree(REPO_ROOT / "gascity", pack, ignore=shutil.ignore_patterns("tests", "__pycache__"))
    for fragment in (STANDING_NOTES_FRAGMENT, CODE_OWNERSHIP_FRAGMENT):
        pack.joinpath("template-fragments", fragment.name).unlink()
    return pack


def fragment_text(fragment: Path) -> str:
    """A fragment's body as text/template emits it: `-}}` and `{{-` trim the
    whitespace next to them, an untrimmed comment emits nothing, and these
    bodies hold no other template action."""
    text = fragment.read_text(encoding="utf-8")
    body = text.split("-}}", 1)[1].rsplit("{{-", 1)[0]
    return TEMPLATE_COMMENT.sub("", body).strip(" \t\r\n")


def standing_notes_text() -> str:
    return fragment_text(STANDING_NOTES_FRAGMENT)


@pytest.mark.parametrize("binding", ["gascity", "gc", "custom"])
def test_city_lane_renders_the_standing_notes_once_after_the_role_text(
    tmp_path: Path, gc_test_bin: Path, binding: str,
) -> None:
    role_only = render_city_lane(
        gc_test_bin, tmp_path / "role-only", gascity_pack=REPO_ROOT / "gascity",
        prompt=f"{ROLE_CALL}\n", binding=binding,
    )
    both = render_city_lane(
        gc_test_bin, tmp_path / "both", gascity_pack=REPO_ROOT / "gascity",
        prompt=f"{ROLE_CALL}\n\n{STANDING_NOTES_CALL}\n", binding=binding,
    )

    for result in (role_only, both):
        assert result.returncode == 0, result.stderr
        assert "gc: prompt template" not in result.stderr, result.stderr
    assert_clean_worker_render(both.stdout, "# GC Role Worker")
    # The role text, unchanged, then the notes, once: byte for byte.
    assert both.stdout == role_only.stdout + "\n" + standing_notes_text() + "\n"
    assert both.stdout.count("# Standing Notes") == 1
    assert both.stdout.count("THE DEEPENING NOTE") == 1
    assert both.stdout.index("## Invariants") < both.stdout.index("# Standing Notes")
    assert "{{" not in both.stdout
    # The bead of record sits in a template comment: no bead id renders.
    notes = both.stdout[len(role_only.stdout):]
    assert BEAD_ID.search(notes) is None, BEAD_ID.search(notes)
    assert "gp-gsww" not in both.stdout


# gp-hdn2: the standing notes' second note, THE PR BODY LINES. Its labels in
# the order a PR body carries them, and the particulars of one city that no
# rendered note may carry: a path (any slash, so a relative one too), a date,
# a bead id.
PR_BODY_LABELS = ("Testing:", "Risk:", "How to revert:")
# The three lines as the note shows them, each label with its own
# instruction: text swapped between two labels fails.
PR_BODY_LINES = (
    "Testing: <the exact commands you ran, each with its counts and exit code>",
    "Risk: <the tier and the path that set it>",
    "How to revert: <the one command that undoes the change once merged>",
)
RENDERED_PARTICULARS = (
    (re.compile(r"/"), "a path"),
    (re.compile(r"\b20\d\d-\d\d-\d\d\b|\b\d{1,2}/\d{1,2}\b"), "a date"),
    (BEAD_ID, "a bead id"),
)


def test_city_lane_renders_the_pr_body_lines_once_each_in_order(
    tmp_path: Path, gc_test_bin: Path,
) -> None:
    role_only = render_city_lane(
        gc_test_bin, tmp_path / "role-only", gascity_pack=REPO_ROOT / "gascity",
        prompt=f"{ROLE_CALL}\n",
    )
    both = render_city_lane(
        gc_test_bin, tmp_path / "both", gascity_pack=REPO_ROOT / "gascity",
        prompt=f"{ROLE_CALL}\n\n{STANDING_NOTES_CALL}\n",
    )

    for result in (role_only, both):
        assert result.returncode == 0, result.stderr
        assert "gc: prompt template" not in result.stderr, result.stderr
    assert_clean_worker_render(both.stdout, "# GC Role Worker")
    assert both.stdout.startswith(role_only.stdout)
    notes = both.stdout[len(role_only.stdout):]
    # The second note follows the first, and its three labels appear once
    # each, each with its own instruction, as three consecutive whole lines
    # of it in the order a PR body carries them.
    assert notes.count("THE PR BODY LINES") == 1
    assert notes.index("THE DEEPENING NOTE") < notes.index("THE PR BODY LINES")
    for label in PR_BODY_LABELS:
        assert notes.count(label) == 1, label
    assert all(line.startswith(f"{label} ") for line, label in zip(PR_BODY_LINES, PR_BODY_LABELS))
    lines = "\n".join(PR_BODY_LINES)
    block = re.findall(rf"(?m)^{re.escape(lines)}$", notes)
    assert len(block) == 1, block
    assert notes.index(block[0]) > notes.index("THE PR BODY LINES")
    for pattern, what in RENDERED_PARTICULARS:
        match = pattern.search(notes)
        assert match is None, f"the rendered notes name {what}: {match.group(0)!r}"
    assert "gp-hdn2" not in both.stdout


@pytest.mark.parametrize("binding", ["gascity", "custom"])
def test_city_lane_renders_the_code_ownership_sentence_once_where_called(
    tmp_path: Path, gc_test_bin: Path, binding: str,
) -> None:
    head = REPO_ROOT / "gascity"
    assert fragment_text(CODE_OWNERSHIP_FRAGMENT) == CODE_OWNERSHIP_SENTENCE
    renders = {
        name: render_city_lane(gc_test_bin, tmp_path / name, gascity_pack=head, prompt=prompt, binding=binding)
        for name, prompt in (
            ("role", f"{ROLE_CALL}\n"),
            ("ownership", f"{ROLE_CALL}\n\n{CODE_OWNERSHIP_CALL}\n"),
            ("notes", f"{ROLE_CALL}\n\n{STANDING_NOTES_CALL}\n"),
            ("all", f"{ROLE_CALL}\n\n{STANDING_NOTES_CALL}\n\n{CODE_OWNERSHIP_CALL}\n"),
        )
    }
    for result in renders.values():
        assert result.returncode == 0, result.stderr
        assert "gc: prompt template" not in result.stderr, result.stderr
        assert_clean_worker_render(result.stdout, "# GC Role Worker")
    role = renders["role"].stdout
    assert renders["ownership"].stdout == role + "\n" + CODE_OWNERSHIP_SENTENCE + "\n"
    assert renders["all"].stdout == (
        role + "\n" + standing_notes_text() + "\n\n" + CODE_OWNERSHIP_SENTENCE + "\n"
    )
    # Two separate switches: the sentence only where its own line calls it.
    assert renders["all"].stdout.count(CODE_OWNERSHIP_SENTENCE) == 1
    for name in ("role", "notes"):
        assert "This codebase is yours" not in renders[name].stdout, name
    assert "THE DEEPENING NOTE" not in renders["ownership"].stdout


def test_city_lane_without_the_calls_renders_byte_identical_to_the_pack_without_the_fragments(
    tmp_path: Path, gc_test_bin: Path,
) -> None:
    prompt = f"{ROLE_CALL}\n"
    with_fragments = render_city_lane(
        gc_test_bin, tmp_path / "with", gascity_pack=REPO_ROOT / "gascity", prompt=prompt,
    )
    without_fragments = render_city_lane(
        gc_test_bin, tmp_path / "without",
        gascity_pack=gascity_pack_without_new_fragments(tmp_path / "base-pack"), prompt=prompt,
    )

    for result in (with_fragments, without_fragments):
        assert result.returncode == 0, result.stderr
        assert "gc: prompt template" not in result.stderr, result.stderr
    # Anchored to a real render: two raw-source fallbacks would also be equal.
    assert_clean_worker_render(with_fragments.stdout, "# GC Role Worker")
    assert with_fragments.stdout == without_fragments.stdout
    assert "Standing Notes" not in with_fragments.stdout
    assert "This codebase is yours" not in with_fragments.stdout


@pytest.mark.parametrize("name", ["gc-standing-notes", "gc-code-ownership"])
def test_city_lane_calling_a_new_fragment_with_template_on_a_pack_without_it_falls_back_to_raw_source(
    tmp_path: Path, gc_test_bin: Path, name: str,
) -> None:
    """Why the README says never to write the plain call: gc renders an
    undefined template call by returning the prompt's raw source with one
    stderr line, so the lane loses its role text. `--strict` exits 0 on it
    through gc v1.5.1 and fails it with no output from
    gastownhall/gascity#8316 on."""
    prompt = f'{ROLE_CALL}\n\n{{{{ template "{name}" . }}}}\n'
    old_pin = gascity_pack_without_new_fragments(tmp_path / "base-pack")

    rendered = render_city_lane(
        gc_test_bin, tmp_path / "render", gascity_pack=old_pin, prompt=prompt, strict=False,
    )
    assert rendered.returncode == 0, rendered.stderr
    assert rendered.stdout == prompt
    assert "# GC Role Worker" not in rendered.stdout
    assert f'template "{name}" not defined' in rendered.stderr

    strict = render_city_lane(
        gc_test_bin, tmp_path / "strict", gascity_pack=old_pin, prompt=prompt,
    )
    assert f'template "{name}" not defined' in strict.stderr
    assert (strict.returncode, strict.stdout) in ((0, prompt), (1, "")), (strict.returncode, strict.stdout)


@pytest.mark.parametrize("call", [STANDING_NOTES_CALL, CODE_OWNERSHIP_CALL])
def test_city_lane_calling_a_new_fragment_with_templatefirst_on_a_pack_without_it_keeps_its_role_text(
    tmp_path: Path, gc_test_bin: Path, call: str,
) -> None:
    """The README's form: on an import below the fragment's commit the call
    renders nothing, silently, and the lane renders its role text."""
    old_pin = gascity_pack_without_new_fragments(tmp_path / "base-pack")
    role_only = render_city_lane(
        gc_test_bin, tmp_path / "role-only", gascity_pack=old_pin, prompt=f"{ROLE_CALL}\n",
    )
    rendered = render_city_lane(
        gc_test_bin, tmp_path / "render", gascity_pack=old_pin, prompt=f"{ROLE_CALL}\n\n{call}\n",
    )

    for result in (role_only, rendered):
        assert result.returncode == 0, result.stderr
        assert "gc: prompt template" not in result.stderr, result.stderr
    assert_clean_worker_render(rendered.stdout, "# GC Role Worker")
    # The role text, then the blank line and the empty call's line end.
    assert rendered.stdout == role_only.stdout + "\n\n"
    assert "Standing Notes" not in rendered.stdout
    assert "This codebase is yours" not in rendered.stdout
