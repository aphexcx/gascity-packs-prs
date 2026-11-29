"""Static checks on the `guard-block` template fragment (gp-ghtr).

When the shell guard blocks a command, no person is there to approve it. The
fragment carries the mayor's words for that moment, and every role prompt that
composes `gc-role-worker` reads them through that fragment. These checks run
everywhere. The render through a real gc, the words once in each pack's role
prompt, is in tests/test_gc_role_prompt_integration.py (GC_TEST_BIN).
"""

from __future__ import annotations

import re
import subprocess
import tomllib
from pathlib import Path

PACK = Path(__file__).resolve().parents[1]
REPO_ROOT = PACK.parent
FRAGMENT = PACK / "template-fragments" / "guard-block.template.md"
ROLE_FRAGMENT = PACK / "template-fragments" / "gc-role-worker.template.md"
CHANGELOG = PACK / "CHANGELOG.md"
GUARD_CALL = '{{ template "guard-block" . }}'
ROLE_CALL = '{{ template "gc-role-worker" . }}'
# The mayor's words, byte for byte (straight ASCII punctuation).
WORDS = (
    "When the shell guard blocks a command, nobody will approve it: no person "
    "watches this session. Reach the goal a safer way, starting with the "
    "alternatives the block itself lists. Never disguise the same act to get it "
    "past the guard, and never ask a person to run the command by hand. If no "
    "safer way exists, stop that step and say so in your report: the command, "
    "the rule that blocked it, and why no alternative works. Mail the mayor only "
    "if the ticket cannot finish without it."
)
BOUNDED_WAIT_CLAUSE = "a shell guard block is not an infrastructure wall, and this wait does not apply to it"
TEMPLATE_CALL = re.compile(r'\{\{-?\s*(?:template\s+"([^"]+)"|templateFirst\s+\.\s+"([^"]+)")')
DEFINE = re.compile(r'\{\{-?\s*define\s+"([^"]+)"')

# Every tracked prompt template this ticket leaves without the fragment, with
# the reason. A prompt neither carrying the fragment nor named here fails.
GASTOWN_REASON = (
    "the gastown pack imports no other pack, so the gascity fragment is not in "
    "its prompts' template namespace, and its roles name no ticket or report to "
    "the mayor the way the words do"
)
LEFT_OUT = {
    **{
        f"gastown/agents/{role}/prompt.template.md": GASTOWN_REASON
        for role in ("boot", "deacon", "dog", "mayor", "polecat", "refinery", "witness")
    },
    "oversight-rig/agents/project-lead/prompt.template.md": (
        "the oversight-rig pack imports no other pack, and the project lead "
        "escalates by a rollup bead, not by a report or mail"
    ),
}
# Agent prompt templates outside the `*prompt.template.md` glob: a city names
# them in its own config. Each one is left out, with the reason.
OTHER_AGENT_TEMPLATES = {"gastown/assets/prompts/crew.template.md": GASTOWN_REASON}
# Tracked .template.md files that are neither fragments nor agent prompts.
NOT_PROMPTS = {"oversight-rig/agents/project-lead/project-brief.template.md"}


def tracked(*pathspecs: str) -> list[str]:
    result = subprocess.run(
        ["git", "ls-files", "-z", "--", *pathspecs],
        cwd=REPO_ROOT, check=True, capture_output=True, text=True,
    )
    return sorted(path for path in result.stdout.split("\0") if path)


def calls(text: str) -> list[str]:
    return [plain or first for plain, first in TEMPLATE_CALL.findall(text)]


def flat(text: str) -> str:
    return " ".join(text.split())


def pack_root(prompt: Path) -> Path:
    for parent in prompt.parents:
        if (parent / "pack.toml").is_file():
            return parent
    raise AssertionError(f"no pack.toml above {prompt}")


def reads_gascity_fragments(pack: Path) -> bool:
    """True when the pack is the Gas City pack or imports it by local path:
    then the fragments of gascity/template-fragments share its prompts'
    template namespace."""
    if pack == PACK:
        return True
    manifest = tomllib.loads((pack / "pack.toml").read_text(encoding="utf-8"))
    sources = [entry.get("source", "") for entry in manifest.get("imports", {}).values()]
    return any((pack / source).resolve() == PACK for source in sources if source)


def role_worker_body() -> str:
    text = ROLE_FRAGMENT.read_text(encoding="utf-8")
    return text.split('{{ define "gc-role-worker" -}}', 1)[1].rsplit("{{- end }}", 1)[0]


def test_fragment_is_the_mayors_words_and_nothing_else() -> None:
    assert WORDS.isascii()
    assert FRAGMENT.read_text(encoding="utf-8") == (
        '{{ define "guard-block" -}}\n' + WORDS + "\n{{- end }}\n"
    )


def test_define_name_is_unique_across_every_pack_fragment() -> None:
    """All imported packs' fragments share one template namespace."""
    owners = [
        path
        for path in tracked("*template-fragments/*.template.md")
        if "guard-block" in DEFINE.findall((REPO_ROOT / path).read_text(encoding="utf-8"))
    ]
    assert owners == ["gascity/template-fragments/guard-block.template.md"]


def test_role_worker_calls_the_fragment_once_as_its_own_paragraph_before_the_bounded_wait() -> None:
    body = role_worker_body()
    assert body.count(GUARD_CALL) == 1
    assert f"\n\n{GUARD_CALL}\n\n" in body
    claim = body.split("## Claim", 1)[1].split("## Codex gates", 1)[0]
    assert GUARD_CALL in claim
    before, after = claim.split(GUARD_CALL, 1)
    assert flat(before).endswith(
        "Do not stop for confirmation in a headless workflow. If required task "
        "input is missing, record the bead's failure contract and close it instead of idling."
    )
    assert after.lstrip("\n").startswith("BOUNDED WAIT:")


def test_bounded_wait_says_a_guard_block_is_not_an_infrastructure_wall() -> None:
    body = role_worker_body()
    assert body.count("BOUNDED WAIT") == 1
    wait = flat(body.split("BOUNDED WAIT", 1)[1].split("\n\n", 1)[0])
    assert wait.startswith(
        ": for an infrastructure wall you cannot move (toolchain, host, credential, "
        f"or provider; {BOUNDED_WAIT_CLAUSE}), this path takes precedence over the "
        "immediate-close instruction above"
    )


def test_every_role_prompt_carries_the_fragment_or_is_left_out_with_its_reason() -> None:
    prompts = tracked("*prompt.template.md")
    assert len(prompts) > 70
    assert set(LEFT_OUT) <= set(prompts)
    carriers = [path for path in prompts if path not in LEFT_OUT]
    # Every role of the Gas City pack is among the carriers.
    roles = [path for path in prompts if path.startswith("gascity/roles/agents/")]
    assert len(roles) == 14
    assert set(roles) <= set(carriers)
    assert GUARD_CALL in role_worker_body()
    for path in carriers:
        prompt = REPO_ROOT / path
        names = calls(prompt.read_text(encoding="utf-8"))
        reaching = [name for name in names if name in ("gc-role-worker", "guard-block")]
        assert len(reaching) == 1, f"{path} must compose the fragment exactly once: {names}"
        assert reads_gascity_fragments(pack_root(prompt)), (
            f"{path}: its pack must import the Gas City pack to read the fragment"
        )
    for path, reason in LEFT_OUT.items():
        prompt = REPO_ROOT / path
        names = calls(prompt.read_text(encoding="utf-8"))
        assert not {"gc-role-worker", "guard-block"} & set(names), (
            f"{path} now composes the fragment: move it out of LEFT_OUT"
        )
        assert not reads_gascity_fragments(pack_root(prompt)), (
            f"{path}: its pack now imports the Gas City pack; the reason no longer holds: {reason}"
        )


def test_every_other_agent_prompt_template_is_named_with_its_reason() -> None:
    others = {
        path
        for path in tracked("*.template.md")
        if "template-fragments/" not in path and not path.endswith("prompt.template.md")
    }
    assert others == set(OTHER_AGENT_TEMPLATES) | NOT_PROMPTS
    for path in OTHER_AGENT_TEMPLATES:
        prompt = REPO_ROOT / path
        assert not {"gc-role-worker", "guard-block"} & set(calls(prompt.read_text(encoding="utf-8")))
        assert not reads_gascity_fragments(pack_root(prompt))


def test_changelog_says_what_was_added() -> None:
    unreleased = CHANGELOG.read_text(encoding="utf-8").split("## Unreleased", 1)[1].split("\n## ", 1)[0]
    entries = [line for line in unreleased.splitlines() if "`guard-block`" in line]
    assert len(entries) == 1
    assert "template-fragments/guard-block.template.md" in entries[0]
    assert "`gc-role-worker`" in entries[0]
