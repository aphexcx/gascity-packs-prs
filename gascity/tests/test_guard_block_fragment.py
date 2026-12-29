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
# gc-role-worker's own sentences after the call, outside the mayor's words:
# the report is the READY or close reason (the ticket's own definition), never
# a file or comment a step publishes, and a blocked command can hold a secret
# or a message's words, while the report, the mail and an error are durable.
REDACT = (
    "That report is your READY or close reason, never a file or comment the "
    "step publishes. In that report or mail, and in any error text it quotes, "
    "write any secret or private message text in the blocked command (a token, "
    "a key, a password, a signed URL, the words of a message) as a placeholder."
)
# The Close section's rule for one block: reported or mailed, never both.
CLOSE_CLAUSE = (
    "A shell guard block the ticket cannot finish without closes `blocked` once its "
    "mail to the mayor is sent, with no wait, and the close reason (and any report "
    "the step still writes) cites that mail instead of naming the block again. If "
    "that send fails (not exit 4), pause 5 seconds and retry once; if the retry fails too, close "
    "`blocked` the same way, with the block and both errors in the close reason."
)
TEMPLATE_CALL = re.compile(r'\{\{-?\s*(?:template\s+"([^"]+)"|templateFirst\s+\.\s+"([^"]+)")')
DEFINE = re.compile(r'\{\{-?\s*define\s+"([^"]+)"')

# Every tracked prompt template this ticket leaves without the fragment, with
# the reason. A prompt neither carrying the fragment nor named here fails.
# Each reason opens with the fact the test below re-checks: the pack imports
# no pack, so a city can run it without the Gas City pack. There a plain
# template call renders the prompt's raw source and a templateFirst call
# renders nothing, so whether and how these roles carry the words is a choice
# of reach this ticket leaves to the mayor. A role whose own rules the words
# do not fit says so too.
NO_IMPORT = (
    "its pack imports no pack, so a city can run it without the Gas City pack, "
    "where a plain call renders the raw prompt and a templateFirst call renders "
    "nothing: a choice of reach for the mayor"
)
PATROL = f"{NO_IMPORT}; a patrol role works patrol wisps, not a ticket with a report"
LEFT_OUT = {
    "gastown/agents/boot/prompt.template.md": PATROL,
    "gastown/agents/deacon/prompt.template.md": PATROL,
    "gastown/agents/witness/prompt.template.md": PATROL,
    "gastown/agents/refinery/prompt.template.md": PATROL,
    "gastown/agents/dog/prompt.template.md": NO_IMPORT,
    "gastown/agents/polecat/prompt.template.md": (
        f"{NO_IMPORT}; a polecat escalates to its witness first and never closes "
        "its implementation bead, so its report and its mail need a ruling to fit"
    ),
    "gastown/agents/mayor/prompt.template.md": (
        f"{NO_IMPORT}; the words tell the reader to mail the mayor, which is this role"
    ),
    "oversight-rig/agents/project-lead/prompt.template.md": (
        f"{NO_IMPORT}; the project lead surfaces a human decision as a "
        "severity:escalate rollup bead, not as a report or a mail"
    ),
    "whatsapp-clients/agents/clients/prompt.template.md": (
        f"{NO_IMPORT}; this session answers a business's clients: it has no ticket, "
        "reports to nobody and mails nobody"
    ),
}
# Agent prompt templates outside the `*prompt.template.md` glob: a city names
# them in its own config. Each one is left out, with the reason.
OTHER_AGENT_TEMPLATES = {
    "gastown/assets/prompts/crew.template.md": (
        f"{NO_IMPORT}; a crew member works with its human Overseer, so "
        "'no person watches this session' is not true there"
    ),
}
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


def pack_imports(pack: Path) -> dict:
    """The pack's [imports] table: empty means no pack's fragments reach it
    through the pack itself, directly or transitively."""
    manifest = tomllib.loads((pack / "pack.toml").read_text(encoding="utf-8"))
    return manifest.get("imports", {})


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
    claim = body.split("## Claim", 1)[1].split("## Codex gates", 1)[0]
    assert GUARD_CALL in claim
    before, after = claim.split(GUARD_CALL, 1)
    assert before.endswith("\n\n")
    assert flat(before).endswith(
        "Do not stop for confirmation in a headless workflow. If required task "
        "input is missing, record the bead's failure contract and close it instead of idling."
    )
    # The rest of the paragraph is the redaction sentence; BOUNDED WAIT opens the next.
    paragraph, rest = after.split("\n\n", 1)
    assert flat(paragraph) == REDACT
    assert rest.startswith("BOUNDED WAIT:")


def test_bounded_wait_says_a_guard_block_is_not_an_infrastructure_wall() -> None:
    body = role_worker_body()
    assert body.count("BOUNDED WAIT") == 1
    wait = flat(body.split("BOUNDED WAIT", 1)[1].split("\n\n", 1)[0])
    assert wait.startswith(
        ": for an infrastructure wall you cannot move (toolchain, host, credential, "
        f"or provider; {BOUNDED_WAIT_CLAUSE}), this path takes precedence over the "
        "immediate-close instruction above"
    )


def test_a_guard_block_the_ticket_cannot_finish_without_closes_blocked_citing_its_one_mail() -> None:
    """For one block a worker reports or mails, never both: after the mail to
    the mayor it closes `blocked` with no wait, and the close reason (and any
    report the step still writes) cites the mail instead of naming the block
    again. A send that fails twice leaves the close reason as the report.
    The postmortem note's lines (gp-kdqx) follow the clause at the bullet's
    end; tests/test_gc_role_worker_fragment.py checks them."""
    body = role_worker_body()
    close = flat(body.split("## Close", 1)[1].split("## Continue", 1)[0])
    bullet = close.split("- `blocked` or `abandoned`:", 1)[1].split(" A bead that names", 1)[0]
    before_note = bullet.split(" Before a blocked or abandoned close, write one postmortem note", 1)[0]
    assert before_note.endswith(CLOSE_CLAUSE)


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
        assert not pack_imports(pack_root(prompt)), (
            f"{path}: its pack now imports a pack; the reason no longer holds: {reason}"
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
        assert not pack_imports(pack_root(prompt))


def test_changelog_says_what_was_added() -> None:
    """One entry anywhere in the changelog, so a release can move it."""
    changelog = CHANGELOG.read_text(encoding="utf-8")
    entries = [line for line in changelog.splitlines() if "`guard-block`" in line]
    assert len(entries) == 1
    assert "template-fragments/guard-block.template.md" in entries[0]
    assert "`gc-role-worker`" in entries[0]
