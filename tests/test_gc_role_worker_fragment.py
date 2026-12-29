"""Static checks on the shared `gc-role-worker` template fragment.

The rendered-prompt integration tests need a real gc binary (GC_TEST_BIN);
these run everywhere and pin the fragment text every role worker inherits.
"""

from __future__ import annotations

import ast
import json
import os
import re
import subprocess
import tomllib
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parents[1]
FRAGMENT = REPO_ROOT / "gascity" / "template-fragments" / "gc-role-worker.template.md"
RECORDER = REPO_ROOT / "gascity" / "assets" / "scripts" / "worker_provenance.py"
README = REPO_ROOT / "gascity" / "README.md"
REVIEW_FORMULA = REPO_ROOT / "gascity" / "formulas" / "review.formula.toml"
WAIT_SWEEP = REPO_ROOT / "gascity" / "assets" / "scripts" / "wait_sweep.py"


def fragment() -> str:
    return FRAGMENT.read_text(encoding="utf-8")


def test_fragment_defines_exactly_one_template() -> None:
    text = fragment()
    assert text.count('{{ define "gc-role-worker" -}}') == 1
    assert text.count("{{- end }}") == 1
    assert text.count("# GC Role Worker") == 1


def test_claim_section_tolerates_omitted_lifecycle_keys() -> None:
    text = fragment()
    claim = text.split("## Claim", 1)[1].split("## Workspace", 1)[0]
    assert "CLAIMED_ROOT_BEAD_ID" in claim
    assert "CLAIMED_CONTINUATION_GROUP" in claim
    assert "An absent key is an empty value, never a failed claim." in claim


def test_claim_evidence_uses_a_fresh_literal_path_after_lane_checks() -> None:
    claim = fragment().split("## Claim", 1)[1].split("## Codex gates", 1)[0]
    capture = "gc bd show ID --json | dcg create-new /abs/literal/claim.json"
    assert claim.index("prove and pin your lane") < claim.index("mkdir -p /abs/literal") < claim.index(capture)
    assert "choose a fresh literal filename" in claim
    assert not re.search(r'gc bd show [^\n]*>\s*"?\$', fragment())


def blocked_wait_paragraph() -> str:
    text = fragment()
    assert text.count("BOUNDED WAIT") == 1
    return " ".join(text.split("BOUNDED WAIT", 1)[1].split("\n\n", 1)[0].split())


def test_blocked_wait_notifies_the_beads_escalation_recipient_before_waiting() -> None:
    wait = blocked_wait_paragraph()
    assert "resolve the recipient from the bead's escalation contract in its description or metadata" in wait
    assert "If that contract names a recipient, use it" in wait
    assert "Send that recipient a BLOCKED message" in wait
    assert wait.index("resolve the recipient") < wait.index("Send that recipient")
    assert wait.index("Send that recipient") < wait.index("then keep the claimed bead open")
    assert "mail `mayor` a BLOCKED message" not in wait


def test_blocked_wait_defaults_to_mayor_only_without_a_named_recipient() -> None:
    wait = blocked_wait_paragraph()
    assert "If that contract names a recipient, use it; otherwise use `mayor` as the fallback" in wait


def test_blocked_wait_notification_failure_is_recorded_without_skipping_the_wait() -> None:
    wait = blocked_wait_paragraph()
    assert "If `gc mail send` fails (not exit 4), pause 5 seconds and retry once to the same recipient" in wait
    assert "If the second attempt fails, record the failed notification (recipient and both errors) in the eventual close reason" in wait
    assert "still run the wait as below" in wait
    assert "Never close on send failure alone or retry again" in wait
    assert "the retry does not restart the clock" in wait
    assert wait.index("If the second attempt fails") < wait.index("then keep the claimed bead open")


# gc's exit 4 for a mail: stored, and only the recipient's wake was not queued. A
# second send would put the same mail in the mailbox twice.
MAIL_EXIT_4 = (
    "MAIL EXIT 4: a `gc mail send` or `gc mail reply` with `--notify` that exits 4 has stored "
    "the mail; only the recipient's wake was not queued. That send did not fail: never send it "
    "again, and never record or report it as failed. Run the `gc session nudge` command from the "
    "last line of its standard error once, whatever that command answers, and go on. Wherever "
    "this prompt speaks of a send that fails, it means an exit that is neither 0 nor 4."
)


def test_a_mail_that_exits_4_is_stored_and_never_sent_again() -> None:
    body = " ".join(fragment().split())
    assert body.count(MAIL_EXIT_4) == 1
    assert body.index(MAIL_EXIT_4) < body.index("BOUNDED WAIT:")


def test_every_place_that_speaks_of_a_failed_send_leaves_out_exit_4() -> None:
    body = " ".join(fragment().split()).replace(MAIL_EXIT_4, "")
    places = re.findall(r"(?:`gc mail send`|that send|that mail|hand-back message) fails(?: to send)?(.{13})", body)
    assert places == [" (not exit 4)"] * 5


def test_blocked_wait_close_performs_remaining_escalation_without_notifying_twice() -> None:
    close = " ".join(fragment().split("## Close", 1)[1].split("## Continue", 1)[0].split())
    assert "perform the remaining acts of the bead's escalation contract after the bounded wait of the BLOCKED paragraph" in close
    assert "The recipient notification happens at the start of that wait; do not repeat it at close" in close
    assert "include any failed notification recorded by that paragraph in the close reason" in close


# The words `gc bd close` accepts for gc.work_outcome (gascity
# internal/workrecord ValidOutcome, in this order in its warning text). The
# pack's recorder (gascity/assets/scripts/worker_provenance.py OUTCOMES) takes
# all five, with a ran form and an artifact form; the Close section must say so.
GATE_OUTCOMES = ("shipped", "ran", "no-op", "blocked", "abandoned")


def close_section() -> str:
    return fragment().split("## Close", 1)[1].split("## Continue", 1)[0]


def flat(text: str) -> str:
    return " ".join(text.split())


def test_close_lists_the_five_work_outcome_words_the_close_gate_accepts() -> None:
    bullets = re.findall(r"^- `([a-z-]+)`(?: or `([a-z-]+)`)?:", close_section(), re.M)
    assert [word for pair in bullets for word in pair if word] == list(GATE_OUTCOMES)
    assert "one of the five words `gc bd close` accepts" in flat(close_section())
    assert "shipped|no-op|blocked|abandoned" not in fragment()


def test_close_shipped_names_the_commit_keys_and_the_artifact_path() -> None:
    close = flat(close_section())
    assert ("For a commit, set `gc.work_commit` to its full 40-character SHA and "
            "`gc.work_branch` to a branch containing it") in close
    # A lane is reset at its next start, so a path inside it does not identify
    # what was delivered; a durable uncommitted file elsewhere does, outside a
    # Git work tree or ignored inside one.
    assert ("An artifact, a file the bead asked for that is not committed, at a durable "
            "absolute path outside your lane worktree (never a temporary directory), sets "
            "`gc.work_commit` to that path instead (no `gc.work_branch` is needed); say so in "
            "the close reason.") in close


def test_close_ran_no_op_blocked_and_abandoned_carry_their_result_in_the_close_reason() -> None:
    close = flat(close_section())
    assert "`ran`: a completed run with no deliverable; its result goes in the close reason." in close
    assert "`no-op`: no change was needed (already satisfied or duplicate); say why in the close reason." in close
    assert "name the blocker (`blocked`) or the reason (`abandoned`) in the close reason" in close


def test_close_maps_a_bead_word_outside_the_five_to_one_of_them() -> None:
    close = flat(close_section())
    assert ("A bead that names any other `gc.work_outcome` word, one that is neither these five "
            "nor `staged` (for example `prepared` or `investigated`), sets `gc.work_outcome` to the "
            "one of these five that fits and follows that word's close below; say so in the close "
            "reason. A bead that names `staged` keeps it, by the paragraph below. A file the bead "
            "asked for that is not committed is a shipped artifact; a result that lives only in the "
            "close reason is `ran`.") in close


def test_close_says_the_recorder_takes_all_five_words() -> None:
    close = flat(close_section())
    assert ("It records all five words: `shipped` with a commit or an artifact, `ran`, `no-op`, "
            "`blocked`, and `abandoned`.") in close
    assert "Before any close write for one of the five, discover its binding once." in close
    assert "all four outcomes" not in close
    assert "It has no `ran`" not in close
    # The words hold only while the recorder's own list has all five.
    # It has one word more, staged, which the Close section names apart from them.
    assert set(re.findall(r'"([a-z-]+)"', re.search(r"OUTCOMES = \(([^)]*)\)",
               RECORDER.read_text(encoding="utf-8")).group(1))) == set(GATE_OUTCOMES) | {"staged", "waits"}


# staged is a work outcome of its own kind: recorded, and left open. It is not
# a closing word, so it is a paragraph after the five bullets, never a bullet.
STAGED_OPENER = "`staged` is not one of the five and closes nothing."


def staged_paragraph() -> str:
    close = close_section()
    paras = [para for para in paragraphs(close) if para.startswith(STAGED_OPENER)]
    assert len(paras) == 1, "exactly one staged paragraph in Close"
    return flat(paras[0])


# Facts (a) to (d) of the staged hand-back, in the order a worker meets them.
STAGED_HAND_BACK = (
    # (a) what staged means, and the close it does not make
    "A bead that asks for `gc.work_outcome=staged` hands finished work back open: the work "
    "the bead asked for is done, and the bead goes back open for a read or an act by the "
    "recipient it names.",
    "Close nothing unless the bead's own contract says close; then close as it says.",
    # where an enforcing gate refuses a staged close, a closing word that fits
    "Where the close gate refuses a close with `staged` (a gc build that enforces the work "
    "record), close with the one of the five that fits instead, after recording it with its "
    "facts, and say so in the close reason.",
    # (b) the order: record, keys, hand-back message, give the bead back
    '`gc "$PROVENANCE_PACK_ALIAS" provenance record "$CLAIMED_BEAD_ID" --outcome staged`',
    "add every known commit, PR, review and evidence flag",
    "When the recorder's `provenance --help` lists `shipped|staged|ran` for files, use "
    "`--artifact` and `--sha256` for a staged file and omit `--commit`.",
    # a delivered file outlives the lane, as a shipped artifact does
    "keep a delivered file at a durable absolute path outside your lane worktree, never a "
    "temporary directory, and name its directory with `--evidence-dir` and its path in the "
    "hand-back message",
    "set `gc.outcome` as the bead's result contract asks and `gc.work_outcome=staged`",
    # a staged branch is released for the next round, as a shipped one is
    "(with a commit, `gc.work_branch` too); release the branch as the shipped recipe does;",
    # with no close reason, the PR's URL and state go in the hand-back message
    "send the bead's hand-back message, naming any PR with its URL and state",
    "then give the bead back in the form the bead names, or close it when its contract says close.",
    # (c) the form when the bead names none
    'When it names neither, give it back with `gc bd update "$CLAIMED_BEAD_ID" --status open '
    "--assignee <recipient> --unset-metadata gc.routed_to`: status open, the assignee the "
    "named session it goes back to (`mayor` when the bead names none), and the routing key "
    "cleared, so the pool does not hand the finished bead to another worker.",
    # two failed sends on a give-back: a comment, and the bead still given back
    # (only a bead whose contract says close takes the PR handoff's failure
    # close; see FAILURE_PATHS)
    "add a bead comment naming the recipient and both errors",
    "and still give the bead back: the PR handoff's failure close below is for a close, not "
    "for a hand-back.",
    "From then on the bead is not yours: no update or close.",
    # (d) the turn ends by Continue
    "Then end the turn by the Continue section, as after a close.",
)


def test_close_staged_paragraph_hands_finished_work_back_open() -> None:
    staged = staged_paragraph()
    at = 0
    for row in STAGED_HAND_BACK:
        assert row in staged, row
        assert staged.index(row) >= at, row
        at = staged.index(row)
    assert fragment().count(STAGED_OPENER) == 1
    assert fragment().count("--outcome staged") == 1
    assert "gc bd close" not in staged
    # Each step of the order is named once, so no second mention can move one.
    steps = ("record it with", "set `gc.outcome` as the bead's result contract asks",
             "send the bead's hand-back message", "then give the bead back")
    for step in steps:
        assert staged.count(step) == 1, step
    assert [staged.index(step) for step in steps] == sorted(staged.index(step) for step in steps)


# A staged bead goes back only to a named session, which has a mailbox and is
# reached by its assignee. A pool has neither: an assignee on pool work is not
# pool demand (gastown/agents/mayor/prompt.template.md), and a route the worker
# writes by hand must match the pool's own spelling exactly. So a pool, a
# recipient the worker cannot tell to be a named session, and a give-back form
# of the bead's own that would leave it unassigned or on a pool's route all
# send the bead to `mayor` by the named form, with the hand-back message saying
# so. One recipient for the message and the bead: the rule stands before the
# order, so it settles the recipient of the send as well as of the give-back.
NAMED_GIVE_BACK = ('`gc bd update "$CLAIMED_BEAD_ID" --status open --assignee <recipient> '
                   "--unset-metadata gc.routed_to`")
NAMED_ONLY = ("A staged bead goes back only to a named session: when the recipient the bead "
              "names is a pool, or one you cannot tell to be a named session (a role, a route, "
              "a name you cannot place), or when the give-back form the bead names does not give "
              "the bead to a named session (a form that would leave the bead open and "
              "unassigned, or on a pool's route), the recipient is `mayor`, the bead goes back "
              "by the form below and not by its own, and the hand-back message says so, naming "
              "the recipient or the form the bead named.")
# The pool way of the round before, taken out: none of it may come back.
POOL_SENTENCE = ("If the recipient is a pool, not a named session, leave the assignee empty and "
                 "set `gc.routed_to` to that pool, as pool dispatch does:")
POOL_GIVE_BACK = ('`gc bd update "$CLAIMED_BEAD_ID" --status open --assignee "" '
                  "--set-metadata 'gc.routed_to=<pool>'`")
NAMED_KEEPS = "a named session (`mayor` by default) keeps the form above."


def test_staged_give_back_goes_only_to_a_named_session() -> None:
    staged = staged_paragraph()
    # The one give-back form: the assignee set, the routing key cleared. Once.
    assert staged.count(NAMED_GIVE_BACK) == 1
    # Only a named session, said once; the pool way nowhere.
    assert staged.count(NAMED_ONLY) == 1
    for gone in (POOL_SENTENCE, POOL_GIVE_BACK, NAMED_KEEPS, '--assignee ""', "gc.routed_to=<pool>"):
        assert staged.count(gone) == 0, gone
    assert fragment().count(POOL_SENTENCE) == 0
    # The rule stands beside the recipient the bead names, before the order,
    # so it governs the send as well as the give-back.
    assert (staged.index("for a read or an act by the recipient it names.") < staged.index(NAMED_ONLY)
            < staged.index("In this order:") < staged.index("send the bead's hand-back message")
            < staged.index(NAMED_GIVE_BACK))
    # The one form left carries the one assignee and the one routing-key write.
    assert staged.count("--assignee <recipient>") == 1
    assert staged.count("--unset-metadata gc.routed_to") == 1
    assert staged.count("gc.routed_to=") == 0


# When both sends fail, the comment is the only place the hand-back is
# written: the recipient needs what the unsent message said, not only why it
# was not sent.
FALLBACK_COMMENT = ("add a bead comment naming the recipient and both errors and carrying the "
                    "hand-back message's text (every delivered path, the PR URL and its state), "
                    "and still give the bead back")


def test_staged_fallback_comment_carries_the_hand_back_message_text() -> None:
    staged = staged_paragraph()
    assert staged.count(FALLBACK_COMMENT) == 1
    # The comment is written after the retry fails and before the give-back.
    assert (staged.index("if the retry fails too") < staged.index(FALLBACK_COMMENT)
            < staged.index("From then on the bead is not yours"))


# Two failed sends, two dispositions, one failure path each: a give-back takes
# the comment and is still given back; a bead whose contract says close takes
# the PR handoff's failure close and never the comment. That close keeps what
# the comment would have kept: its reason carries the unsent message's text
# and both errors, and the PR URL when there is one (a staged bead may deliver
# files and no PR).
FAILURE_PATHS = {
    "give back": ("and still give the bead back: the PR handoff's failure close below is for a "
                  "close, not for a hand-back."),
    "close": ("When the bead's contract says close, a failed hand-back mail closes it by the PR "
              "handoff's failure close below instead, and its close reason carries the "
              "hand-back message's text and both errors (and the PR URL when there is one); "
              "only a give-back takes the comment road."),
}


def test_staged_hand_back_failure_has_one_path_for_each_disposition() -> None:
    staged = staged_paragraph()
    for disposition, path in FAILURE_PATHS.items():
        assert staged.count(path) == 1, disposition
    assert (staged.index("If the hand-back message fails to send (not exit 4)")
            < staged.index(FAILURE_PATHS["give back"]) < staged.index(FAILURE_PATHS["close"])
            < staged.index("From then on the bead is not yours"))
    # The failure close the close disposition names is the PR handoff's own.
    handoff = flat(close_section().split("PR handoff.", 1)[1])
    assert "`gc.failure_class=pr_handoff_failed`" in handoff
    assert handoff.count("record the failure contract") == 1


def test_staged_paragraph_sits_after_the_five_bullets_and_outside_them() -> None:
    close = close_section()
    assert STAGED_OPENER in close
    last_bullet = close.index("- `blocked` or `abandoned`:")
    opener = close.index(STAGED_OPENER)
    # After the five bullets and the sentence that maps every other word to
    # them, so the bullet list and that sentence read as they did before.
    assert last_bullet < close.index("A bead that names any other") < opener
    assert opener < close.index("Do not substitute `gc.outcome` for `gc.work_outcome`.")
    # A paragraph of its own: a blank line ends the bullet list before it.
    assert close[:opener].endswith("\n\n")
    assert not re.search(r"^- `staged`", fragment(), re.M)
    bullets = re.findall(r"^- `([a-z-]+)`(?: or `([a-z-]+)`)?:", close, re.M)
    assert "staged" not in {word for pair in bullets for word in pair}


def test_end_of_turn_rule_names_the_staged_hand_back_as_an_exception() -> None:
    claim = flat(fragment().split("## Claim", 1)[1].split("## Codex gates", 1)[0])
    exception = ("The staged hand-back is the second exception to this end-of-turn rule: "
                 "when the bead asks for `gc.work_outcome=staged`, end the turn once you "
                 "have handed it back by the staged paragraph in Close, and follow the "
                 "Continue section as after a close.")
    assert exception in claim
    held = claim.index("The held-branch handoff is an exception to this end-of-turn rule")
    staged = claim.index(exception)
    assert claim.index("End the turn only when the claimed bead is closed") < held < staged


def test_other_word_sentence_maps_prepared_and_investigated_and_leaves_staged_alone() -> None:
    close = flat(close_section())
    start = close.index("A bead that names any other `gc.work_outcome` word")
    other = close[start:close.index("A file the bead asked for that is not committed", start)]
    assert ("A bead that names any other `gc.work_outcome` word, one that is neither these five "
            "nor `staged` (for example `prepared` or `investigated`), sets `gc.work_outcome` to "
            "the one of these five that fits and follows that word's close below; say so in the "
            "close reason.") in other
    assert "A bead that names `staged` keeps it, by the paragraph below." in other
    assert close.count("A bead that names any other") == 1


def test_close_says_the_recorder_also_records_staged() -> None:
    close = flat(close_section())
    also_sentence = "It also records `staged`, the hand-back above, which closes nothing."
    assert also_sentence in close
    five = close.index("It records all five words")
    also = close.index(also_sentence)
    binding = close.index("Before any close write for one of the five, discover its binding once.")
    assert five < also < binding
    assert "Discover it the same way before a staged record." in close
    recorder = re.search(r"OUTCOMES = \(([^)]*)\)", RECORDER.read_text(encoding="utf-8")).group(1)
    assert "staged" in re.findall(r'"([a-z-]+)"', recorder)
    assert "prepared" not in recorder


def test_every_flag_on_a_provenance_record_line_is_one_the_recorder_takes() -> None:
    takes = set(re.findall(r'add_argument\("(--[a-z][a-z0-9-]*)"', RECORDER.read_text(encoding="utf-8")))
    assert {"--outcome", "--commit", "--pr", "--reviews", "--evidence-dir"} <= takes
    joined = fragment().replace("\\\n", " ")
    lines = re.findall(r"provenance record [^`\n]*", joined)
    assert len(lines) >= 2
    used = {flag for line in lines for flag in re.findall(r"(?<![\w-])--[a-z][a-z0-9-]*", line)}
    assert "--outcome" in used
    assert used <= takes, used - takes


def ran_and_artifact_close() -> str:
    close = flat(close_section())
    start = close.index("If `gc help bd` does not list `ran`")
    return close[start:close.index("For blocked or abandoned work", start)]


# One path for the ran and artifact closes: each row is a requirement of that
# path, in the order a worker meets it.
RAN_AND_ARTIFACT_CLOSE = (
    # The effective word is chosen first. Upstream gc (v1.5.1 and main) takes
    # four words; there a run or an artifact is a recorded no-op, so its typed
    # record and compatibility keys are the recorder's.
    "If `gc help bd` does not list `ran`, your gc build's gate takes the other four words and "
    "needs a commit and a branch for `shipped`: close a run or an artifact by the `no-op` "
    "close above instead, with `gc.outcome` as the bead's result contract asks, and name the "
    "result or the file in the close reason.",
    # Otherwise both closes go through the recorder, after the binding guard.
    "Otherwise, record a `ran` close or a shipped artifact with the same command: first run "
    "the same non-empty binding guard, then run one of these forms (add known "
    "PR/review/evidence flags).",
    # The ran form, in the words of the recorder's help.
    "Use `ran` for a completed run with no deliverable: "
    '`gc "$PROVENANCE_PACK_ALIAS" provenance record "$CLAIMED_BEAD_ID" --outcome ran`.',
    # Shipped files, staged manifests and run reports use the same verifier.
    "For `shipped`, `staged` or `ran`, pair `--artifact` with `--sha256` and omit `--commit`. "
    "Supply the absolute path to a regular file and the SHA-256 of its contents in 64 lowercase "
    "hex digits. For a staged directory, pass the path to `SHA256SUMS` and hash that file. "
    "When recording `SHA256SUMS`, the recorder verifies each listed file in the folder "
    "against its digest, and the summary reads only the stored records. "
    "Git must ignore files inside a work tree. For a shipped file, run "
    '`gc "$PROVENANCE_PACK_ALIAS" provenance record "$CLAIMED_BEAD_ID" --outcome shipped '
    '--artifact "$ARTIFACT_PATH" --sha256 "$ARTIFACT_SHA256"`',
    "The recorder stores the verified path in `gc.work_commit`.",
    # The step result follows the bead's result contract, never a fixed pass.
    "Then, on the update instead, set `gc.outcome` as the bead's result contract asks and use "
    "`--set-metadata 'gc.work_outcome=ran'`, or `--set-metadata 'gc.work_outcome=shipped'` and "
    "no `gc.work_branch`.",
    # The recorder owns the path; the update never writes it.
    "Never set `gc.work_commit` on that update; it would write over the path the recorder "
    "verified.",
)


def test_close_records_ran_and_artifact_closes_with_the_recorder_forms() -> None:
    path = ran_and_artifact_close()
    at = 0
    for row in RAN_AND_ARTIFACT_CLOSE:
        assert row in path, row
        assert path.index(row) >= at, row
        at = path.index(row)
    assert "skip its discovery and record" not in path
    assert "In the shipped recipe, skip" not in path
    assert "--set-metadata 'gc.outcome=pass'" not in path
    assert "<absolute artifact path>" not in path


def test_artifact_update_never_writes_over_the_path_the_recorder_verified() -> None:
    # The recorder writes gc.work_commit from --artifact once it has verified
    # the file and the typed trail. An update that wrote the key again from a
    # shell variable would write an empty value over that path in a fresh shell
    # where the variable is unset.
    path = ran_and_artifact_close()
    assert ("Never set `gc.work_commit` on that update; it would write over the path the "
            "recorder verified.") in path
    assert "gc.work_commit=" not in path


def test_close_never_closes_on_metadata_alone() -> None:
    close = flat(close_section())
    assert "Do not silently close with metadata alone." in close
    assert "close on metadata alone" not in close
    assert "If an earlier close of this bead wrote a typed record" not in close
    assert close.count("If `gc help bd` does not list `ran`") == 1


def holding_paragraph() -> str:
    claim = flat(fragment().split("## Claim", 1)[1].split("## Codex gates", 1)[0])
    start = claim.index("The bead's comments are part of its spec")
    return claim[start:claim.index("A successful claim is authorization", start)]


def test_the_worker_is_never_told_to_keep_its_own_lease() -> None:
    """gc renews the leases of live holders that are not stuck (gf-lqydd). A loop
    a worker starts outlives its session and makes a dead one look alive."""
    assert re.findall(r"(?i)heartbeat|\blease", fragment()) == []


def still_yours_paragraph() -> str:
    text = fragment()
    assert text.count("STILL YOURS:") == 1
    return flat(text.split("STILL YOURS:", 1)[1].split("\n\n", 1)[0])


STILL_YOURS = (
    "a bead can be released and claimed by another session while you work, and you may not be "
    "told.",
    "Right after your claim, run the `gc bd show` line above that prints status, assignee and "
    "`gc.session_id`, and keep what it prints.",
    "Run it again right before each write that others read, whatever its kind: a report or "
    "another file others read, a comment or an update anywhere (the workflow root and GitHub "
    "too), a bead or a workflow you create or start, a push, a pull request, a merge, a "
    "provenance record, a mail, a hand-back, a close.",
    "Each of these writes takes a look of its own, also when one follows another at once, as "
    "in a recipe or a hand-back of Close.",
    "This look only reads.",
    "The bead is yours while its status is `in_progress` and its assignee and `gc.session_id` "
    "are the ones you kept; a status or an assignee you set yourself in a hand-back or a "
    "close is no mismatch.",
    "When it is not yours, leave that write undone and stop by the reassignment rule of the "
    "bounded wait below, which ends your turn with the bead as it stands.",
    "A look that fails is not a yes: write nothing and look again, and when it keeps failing "
    "take the bounded wait below.",
    "In that wait, go on with your work as soon as a look succeeds and the bead is yours.",
    "A bead that stays unreadable keeps its claim: a failed look does not show that the bead "
    "moved, so run no close and no `gc runtime drain-ack` for it.",
    "The mails of that stop and that wait need no look.",
    "In long work look between its steps too, yourself: never start a loop or a background "
    "job for it.",
)


def test_a_worker_looks_whose_the_bead_is_before_each_write_others_read() -> None:
    """A refused renewal used to tell a worker that its claim had moved. Without it
    the worker looks for itself, and the look renews nothing (gp-885hc)."""
    # The whole paragraph: a phrase alone would not notice an exemption beside it.
    assert still_yours_paragraph() == " ".join(STILL_YOURS)
    # The line it points to stands above it and prints all three.
    look = ("`gc bd show ID --json | jq -r '.[0] | [.id, .status, .assignee, "
            '.metadata["gc.session_id"]] | @tsv\'`')
    text = flat(fragment())
    assert text.count(look) == 1
    assert text.index(look) < text.index("STILL YOURS:") < text.index("BOUNDED WAIT:")
    # Close holds most of these writes, far below the rule, so it opens with it.
    assert flat(close_section().strip().split("\n\n", 1)[0]) == (
        "Every record, comment, update, mail and close in this section is a write that others "
        "read: look before each one, by STILL YOURS in Claim, also when one follows another at "
        "once.")


def test_no_look_covers_more_than_one_write() -> None:
    """The bead can move during the first of two writes that follow each other at
    once, so the second takes a look of its own (gp-berde)."""
    assert not re.search(r"(?i)\b(one|a single|the same) look\b|\blooks?\b[^.]*\bcovers?\b", flat(fragment()))
    rule = still_yours_paragraph()
    assert rule.index("Run it again right before each write that others read") < rule.index(
        "Each of these writes takes a look of its own, also when one follows another at once")


def test_a_bead_that_stays_unreadable_keeps_its_claim() -> None:
    """`gc runtime drain-ack` gives the claim back, so finished work whose bead
    cannot be read would go to another session (gp-berde)."""
    rule = still_yours_paragraph()
    failed = rule[rule.index("A look that fails"):rule.index("The mails of that stop")]
    assert "A bead that stays unreadable keeps its claim" in failed
    assert "run no close and no `gc runtime drain-ack` for it." in failed
    assert failed.count("drain") == 1
    assert not re.search(r"(?i)\b(stop|exit|end your turn|reassign)", failed)
    # The wait it goes to drains only a bead that a read showed to have moved.
    drains = [s for s in blocked_wait_paragraph().split(". ") if "drain-ack" in s]
    assert len(drains) == 1
    assert drains[0].startswith("If reassigned or already closed, stop")
    # No other sentence of the prompt sends a bead that cannot be read to a drain.
    assert [s for s in flat(fragment()).split(". ")
            if "drain" in s and re.search(r"(?i)unread|\blook|\bbe read\b", s)] == [
        "A bead that stays unreadable keeps its claim: a failed look does not show that the bead "
        "moved, so run no close and no `gc runtime drain-ack` for it"]


def shipped_recipe() -> str:
    guard = '[ -n "${PROVENANCE_PACK_ALIAS:-}" ]'
    return guard + fragment().split("```bash\n" + guard, 1)[1].split("```", 1)[0]


# From look number FROM on, `gc bd show` answers THEN; an empty THEN is a failed read.
RECIPE_GC = """#!/bin/sh
printf '%s\\n' "$*" >>"$LOG"
[ "$1 $2" = "bd show" ] || exit 0
[ "$(grep -c '^bd show' "$LOG")" -lt "$FROM" ] || { printf '%s' "$THEN"; [ -n "$THEN" ]; exit; }
printf '%s' "$FIRST"
"""
RECIPE_GIT = """#!/bin/sh
case "$*" in
  "rev-parse HEAD") echo aaaa ;;
  *"switch --detach") : >"$LOG.detached" ;;
  *"branch --show-current") [ -e "$LOG.detached" ] || echo b-1 ;;
esac
"""


def run_shipped_recipe(
    folder: Path, start: int = 9, then: str = "", first: str | None = None,
    session: str | None = "s-1", recipe: str = "",
) -> tuple[int, list[str]]:
    folder.mkdir()
    for name, body in (("gc", RECIPE_GC), ("git", RECIPE_GIT)):
        (folder / name).write_text(body, encoding="utf-8")
        (folder / name).chmod(0o755)
    log = folder / "log"
    env = {"PATH": f"{folder}{os.pathsep}{os.environ['PATH']}", "LOG": str(log), "FROM": str(start),
           "FIRST": first or bead_json(), "THEN": then, "PROVENANCE_PACK_ALIAS": "gc",
           "GC_DIR": str(folder), "CLAIMED_BEAD_ID": "b-1", "KEPT_ASSIGNEE": "pool/worker",
           "PR_URL": "", "REVIEW_RECORDS": "r", "EVIDENCE_DIR": "e"}
    if session is not None:
        env["KEPT_SESSION_ID"] = session
    log.touch()
    result = subprocess.run(["sh", "-c", recipe or shipped_recipe()], env=env, cwd=folder,
                            capture_output=True, text=True, check=False)
    names = {"bd show": "look", "gc provenance": "record", "bd update": "update", "bd close": "close"}
    calls = [" ".join(line.split(" ")[:2]) for line in log.read_text(encoding="utf-8").splitlines()]
    return result.returncode, [names.get(call, call) for call in calls]


def bead_json(status: str = "in_progress", assignee: str = "pool/worker", session: str = "s-1") -> str:
    return json.dumps([{"id": "b-1", "status": status, "assignee": assignee,
                        "metadata": {"gc.session_id": session}}])


def test_the_shipped_recipe_looks_before_each_of_its_writes(tmp_path: Path) -> None:
    """Run it with a stand-in gc: the record, the update and the close follow each
    other in one call, and each has a look of its own right before it (gp-berde)."""
    whole = ["look", "record", "look", "update", "look", "close"]
    assert run_shipped_recipe(tmp_path / "held") == (0, whole)
    # gc stamps the session id by best effort: a bead without one is still held.
    unstamped = json.dumps([{"id": "b-1", "status": "in_progress", "assignee": "pool/worker"}])
    assert run_shipped_recipe(tmp_path / "unstamped", first=unstamped, session="") == (0, whole)
    assert run_shipped_recipe(tmp_path / "stamped-since", session="") == (1, ["look"])
    # A value never set is not an empty one: the recipe stops before its first look.
    code, calls = run_shipped_recipe(tmp_path / "not-kept", session=None)
    assert code != 0 and calls == []
    answers = {
        # Two sessions of one pool share the assignee: only the session id differs.
        "session": bead_json(session="s-2"),
        "session gone": unstamped,
        "assignee": bead_json(assignee="other"),
        "status": bead_json(status="open"),
        "unreadable": "",
    }
    for name, answer in answers.items():
        for look in (1, 2, 3):
            code, calls = run_shipped_recipe(tmp_path / f"{name}-{look}", look, answer)
            assert code != 0, (name, look)
            assert calls == whole[:2 * look - 1], (name, look)
    # jq 1.6 answers a filter over empty input with exit 0, so `-e` alone would
    # take a failed read for a yes. `-s` makes the empty input a list.
    assert "jq -es " in shipped_recipe()


def test_a_later_part_of_the_recipe_run_alone_writes_nothing(tmp_path: Path) -> None:
    """A stopped look ends the shell. In a new one the look and the values are gone,
    and the rest of the recipe must not write empty ones (gp-berde)."""
    parts = shipped_recipe().split("still_yours || exit 1\n")
    assert len(parts) == 4
    for n in (1, 2, 3):
        rest = "".join("still_yours || exit 1\n" + part for part in parts[n:])
        code, calls = run_shipped_recipe(tmp_path / f"part-{n}", recipe=rest)
        assert code != 0, n
        assert calls == [], n


def test_a_bead_with_no_push_and_no_pull_request_is_held_to_the_look_too() -> None:
    """The review formula's report step: a second session that took the bead over
    writes the same report, and nothing refuses the first one's copy."""
    formula = tomllib.loads(REVIEW_FORMULA.read_text(encoding="utf-8"))
    step = next(step for step in formula["steps"] if step["id"] == "write-report")
    contract = (REVIEW_FORMULA.parent / step["description_file"]).read_text(encoding="utf-8")
    assert not re.search(r"(?i)\bpush|pull request|\bPR\b", contract)
    role = step["metadata"]["gc.run_target"].removeprefix("gc.")
    prompt = REPO_ROOT / "gascity" / "roles" / "agents" / role / "prompt.template.md"
    assert '{{ template "gc-role-worker" . }}' in prompt.read_text(encoding="utf-8")
    rule = still_yours_paragraph()
    writes = rule[rule.index("Run it again right before each write"):rule.index("This look only reads.")]
    for written, named in (
        ("$GC_RIG_ROOT/{{report_path}}", "a report or another file others read"),
        ('gc bd update "<workflow-root-id>"', "an update anywhere (the workflow root and GitHub too)"),
        ("Before closing", "a close."),
    ):
        assert written in contract, written
        assert named in writes, named
    # The step makes all three writes one after another.
    assert "Each of these writes takes a look of its own" in writes


def test_bead_comments_are_part_of_its_spec_and_the_comment_verb_is_named() -> None:
    held = holding_paragraph()
    assert "The bead's comments are part of its spec (amendments and rulings arrive as comments)" in held
    assert '`--json` alone omits them: read them with `gc bd show "$CLAIMED_BEAD_ID" --json --include-comments`' in held
    assert ("carry what they change into every review brief you write (state the requirement; never "
            "copy a comment's text into a file a pull request carries)") in held
    # A classed review is never swapped for an unclassed prompt-file run.
    assert "prompt-file form" not in held
    assert ('add your own with `gc bd comment "$CLAIMED_BEAD_ID" --file /abs/path` '
            "(or the text as one quoted argument)") in held
    # A city can serve workflow beads from a store that refuses the comment verbs;
    # a write refused because the claim moved is never a reason to go on.
    # Only a verb the store does not serve is skipped; a failed read or write
    # the bead requires follows the bead's failure contract (codex QUICK r4).
    assert ("When gc refuses the comment read or `gc bd comment` because the bead's store does "
            "not serve it (a city may serve workflow beads from such a store), go on without it, "
            "say so in your close reason, and put a comment the bead requires there instead; any "
            "other failure of a read or write the bead requires follows its failure contract. "
            "A write refused because the bead is no longer yours is not that case: look at once, "
            "by STILL YOURS below.") in held
    assert "refuses one of these verbs" not in held


def test_bead_paths_are_absolute_or_rig_relative_and_a_missing_one_is_reported() -> None:
    held = holding_paragraph()
    assert ("Unless the bead or its formula says where a path is rooted, resolve a path in a bead "
            "as written when it is absolute, and against the rig the bead "
            "names when it is relative (for your own rig, your lane worktree); if it does not exist "
            "there, name it in your READY or close reason and never guess another.") in held


def test_blocked_wait_ruling_resumes_work_before_expiry() -> None:
    wait = blocked_wait_paragraph()
    assert "on entry, every 2 minutes, and once at the deadline" in wait
    assert "gc mail inbox --json" in wait
    assert 'gc bd show "$CLAIMED_BEAD_ID" --json --include-comments' in wait
    assert "a ruling for this bead is the next step" in wait
    assert "continue, re-scope, or close as ruled" in wait
    assert wait.index("a ruling for this bead") < wait.index("Only at expiry")


def test_blocked_wait_expiry_is_bounded_and_records_the_wait() -> None:
    wait = blocked_wait_paragraph()
    assert "keep the claimed bead open and the session active" in wait
    assert "at most 20 minutes from the first send attempt" in wait
    assert "unrelated messages do not restart the clock" in wait
    assert "Only at expiry, after the final reads find no ruling" in wait
    assert "gc.work_outcome=blocked" in wait
    assert "reason naming the wait and its elapsed length" in wait


def test_blocked_wait_reassignment_stops_without_closing_transferred_work() -> None:
    wait = blocked_wait_paragraph()
    assert "At each read and before any close, confirm" in wait
    assert "status is still `in_progress`" in wait
    assert "assignee and `gc.session_id` still match this claim/session" in wait
    assert "If reassigned or already closed" in wait
    assert "no further update or close" in wait
    assert "mail the mayor, run `gc runtime drain-ack`, and exit" in wait
    assert wait.index("If reassigned or already closed") < wait.index("a ruling for this bead is the next step")


def test_workspace_section_sits_between_claim_and_close() -> None:
    text = fragment()
    claim_at = text.index("## Claim")
    workspace_at = text.index("## Workspace")
    close_at = text.index("## Close")
    assert claim_at < workspace_at < close_at
    workspace = text[workspace_at:close_at]
    assert "$GC_DIR" in workspace
    assert "worker-worktree.sh" in workspace
    assert "if `git branch --show-current` prints" in workspace
    assert "restamp it when they differ" in workspace
    assert "--set-metadata 'work_dir=<absolute worktree path>'" in workspace
    assert "--set-metadata 'gc.work_branch=<branch>'" in workspace


def test_workspace_restamp_never_writes_over_a_recorded_item_branch() -> None:
    """Gate r9 on fork #32 (bead gp-d6gd): the claim-time compare-and-restamp
    rule is a writer of `gc.work_branch` too. Codex r1 on the bead: the
    fragment reads its own bead AFTER `gc hook --claim` stamped it, so no
    checkout state can tell a stamp from an item record. The operand is the
    NAME: the bead's branch is the one whose name contains the claimed bead
    id as a whole token (`pre_start` reused or created it), a record naming
    anything else is a stamp and the worker's branch wins, a record naming
    the bead is the branch the lane is on already, a branch the worker
    creates is named for the bead so the next `pre_start` finds it, and an
    empty value is never stamped. The fragment's one switch is the no-trigger
    take (codex r3), after the boundary test."""
    workspace = " ".join(workspace_section().split())
    for clause in (
        "restamp it when they differ (older `gc` builds stamp the rig root's branch)",
        "The bead's branch is the one whose name contains the claimed bead id as a whole token",
        "the branch `pre_start` reused or created for it",
        "a record naming anything else is a claim-time stamp and your branch wins",
        "a record that names the bead is the branch you are on already",
        "Never write a fresh base branch over a recorded item branch",
        "never stamp an empty value",
        "name any branch you create for the claimed bead (`$CLAIMED_BEAD_ID` as a whole token) so the next `pre_start` finds it",
        "a branch of the bead recorded under a name without its id (from before this rule) is one for the mayor to rename, not for you to replace",
        # Codex r2: the pre_start WARN (the bead's branch held elsewhere, the
        # lane detached at its tip) must not produce a second candidate.
        "read that log first",
        "With no trigger bead the lane is detached at the base: take the claimed bead's branch after the claim, by the rule below, before committing anything",
        # Codex r3: a claim after a no-trigger pre_start must take the bead's
        # EXISTING branch by the same name rule, never create a second one.
        "A lane `pre_start` left detached because it had no trigger bead takes that branch itself, after the boundary test, the way `pre_start` would",
        "list every branch naming `$CLAIMED_BEAD_ID` as a whole token by full ref name",
        "`git -C \"$GC_DIR\" for-each-ref --format='%(refname)' refs/heads` with `refs/heads/` removed",
        "`refs/remotes/origin` with `refs/remotes/origin/` removed and `HEAD` dropped",
        'exactly one: `git -C "$GC_DIR" switch --no-overwrite-ignore <branch>`',
        "(`-c <branch> --track refs/remotes/origin/<branch>` when it is only on `origin`",
        "the start point by full ref, since a tag named `origin/<branch>` makes the bare form fail",
        'none: `git -C "$GC_DIR" switch -c "$CLAIMED_BEAD_ID"`',
        "several: close the bead `gc.outcome=fail` and mail the mayor",
        "When the WARN says the bead's branch is checked out in another worktree, do not create a second branch naming the bead",
        "(two would make the next `pre_start` fail closed)",
        "close with `gc.outcome=fail` and `gc.failure_class=branch-held` naming that holder from `git worktree list`",
        "the next session's `pre_start` then reuses the branch and its commits",
    ):
        assert clause in workspace, f"the restamp rule lacks: {clause!r}"
    assert workspace.index("read that log first") < workspace.index("A session outside a gc-made lane")
    assert workspace.index("The bead's branch is the one whose name contains") < workspace.index("'gc.work_branch=<branch>'")
    # No checkout-state discriminator in the restamp rule; its one switch (the
    # no-trigger take) comes after the boundary test paragraph, and the old
    # "create your branch" advice that made a second candidate is gone.
    restamp = workspace[workspace.index("After the claim, compare") : workspace.index("'gc.work_branch=<branch>'")]
    for gone in ("default branch", "rig root's branch or", "rev-parse --verify", "refname:short"):
        assert gone not in restamp, f"the restamp rule consults checkout state: {gone!r}"
    assert workspace.index("Prove the lane before you write") < workspace.index("switch --no-overwrite-ignore <branch>")
    assert "create your branch in this directory" not in workspace


def test_held_branch_keeps_in_progress_work_with_an_open_pr() -> None:
    workspace = " ".join(workspace_section().split())
    before_claim, after_claim = workspace.split("After the claim, compare", 1)
    for clause in (
        "in_progress", "open PR", "`gc.pr`", "mail the mayor",
        "holder path, PR URL and branch head", "stop with the bead open",
        "If the branch has no PR", "`gc.failure_class=branch-held`",
    ):
        assert clause in before_claim
    assert "If another worktree holds the branch, apply the held-branch rule above" in after_claim
    assert "never `--force`" in after_claim


def test_held_branch_handoff_is_an_exception_in_claim_and_continue() -> None:
    claim, rest = fragment().split("## Claim", 1)[1].split("## Workspace", 1)
    workspace, continuation = rest.split("## Continue", 1)
    assert "The held-branch handoff is an exception to this end-of-turn rule" in " ".join(claim.split())
    assert 'the “end this turn” instruction in Continue' in " ".join(claim.split())
    assert "a held one closed above" not in " ".join(workspace.split())
    handoff = " ".join(continuation.strip().split("\n\n", 1)[0].split())
    assert "end this turn with the claim still assigned" in handoff
    assert "gc runtime drain-ack" not in handoff


def test_worker_restart_documents_the_coordinated_update() -> None:
    for path in (README, README.with_name("CHANGELOG.md")):
        text = " ".join(path.read_text(encoding="utf-8").split())
        assert "Update the pack's worker role and the city's copy of `worker-worktree.sh` together" in text


def test_workspace_section_never_names_the_rig_root_as_a_place_to_work() -> None:
    workspace = fragment().split("## Workspace", 1)[1].split("## Close", 1)[0]
    assert "never work in the rig root" in workspace
    assert "the rig root is a human\ncheckout" in workspace
    assert "cd " not in workspace


HUNTING_RULES = (
    ".worktrees/<rig>/<bead>",
    "create your\nown worktree",
    "create your own worktree",
    "create your worktree",
    "If you start in the rig root",
    "If `$GC_DIR` is the rig root",
    "worktree add",
)


def paragraphs(text: str) -> list[str]:
    """Blank-line separated paragraphs of a prompt, whitespace-stripped."""
    return [para.strip() for para in re.split(r"\n[ \t]*\n", text) if para.strip()]


def workspace_section() -> str:
    return fragment().split("## Workspace", 1)[1].split("## Close", 1)[0]


def role_prompts() -> list[Path]:
    return [FRAGMENT, *sorted((REPO_ROOT / "gascity" / "roles" / "agents").glob("*/prompt.template.md"))]


def test_workers_never_choose_or_create_their_workspace() -> None:
    """gc chooses the workspace (agent work_dir + pre_start). No role prompt
    tells a worker to go and make its own worktree, in ANY paragraph: the one
    conditional fallback that rounds 2 to 8 exempted here is gone (round 9,
    see test_session_outside_a_lane_creates_no_worktree_and_fails_closed_no_lane)."""
    workspace = workspace_section()
    assert "You never pick, create, or hunt for\na workspace" in workspace
    prompts = role_prompts()
    assert len(prompts) > 1
    for path in prompts:
        for para in paragraphs(path.read_text(encoding="utf-8")):
            for rule in HUNTING_RULES:
                assert rule not in para, (
                    f"{path.relative_to(REPO_ROOT)} tells the worker to make or hunt for a worktree: "
                    f"{rule!r} in {para[:60]!r}"
                )


def test_session_outside_a_lane_creates_no_worktree_and_fails_closed_no_lane() -> None:
    """Round 9 (Afik, 9/9 22:28 CT: "drop the fallback if we don't use it").
    Rounds 2, 3, 4, 7 and 8 each patched one paragraph that had a role the
    city gave no lane make its own worktree; no citadel dispatch takes that
    path since the city half went live. The fragment now carries NO
    worktree-creating instruction anywhere in its role-session text (no `git
    worktree add` verb, no `.worktrees/...` path to make, no base to resolve),
    and ONE paragraph says what a session outside a gc-made lane does: the
    three-part boundary test, then read by `git show` / `git log -1` only,
    and `gc.outcome=fail` + `gc.failure_class=no-lane` naming the lane the
    city must give the role. Grep-driven over the fragment and the README."""
    text = fragment()
    flat = " ".join(text.split())
    # No worktree-creating verb and no trace of the fallback, anywhere in the fragment.
    for gone in (
        "worktree add",
        ".worktrees/<rig>/<bead>",
        "create your worktree",
        "mail the mayor that this role needs a lane",
        "Resolve the base of a new branch",
        "<remote>/HEAD",
        "<remote>/main",
        "<remote>/master",
        "rev-parse --verify '<base>^{commit}'",
        "This fallback never fails",
        "If `$GC_DIR` is the rig root",
    ):
        assert gone not in flat, f"the fragment still carries the lane-less fallback: {gone!r}"
    # Recipient fallback in Claim is independent of the removed workspace fallback.
    assert "fallback" not in workspace_section().lower()
    assert not any(para.startswith("If ") for para in paragraphs(workspace_section())), (
        "no conditional workspace paragraph: there is no fallback to condition"
    )

    # Check the commands, the comparison and the no-lane rule in order.
    workspace = workspace_section()
    opener = "A session outside a gc-made lane has no lane"
    assert workspace.count(opener) == 1
    assert workspace.index("You never pick, create, or hunt for") < workspace.index(opener)
    para = " ".join(workspace[workspace.index(opener):workspace.index("After the claim, compare")].split())
    probes = (
        "Prove the lane before you write, with the three-part boundary test.",
        "git -C /work/lane rev-parse --show-toplevel",
        "git -C /work/lane rev-parse --git-common-dir",
        "git -C /work/lane branch --show-current",
        "resolve relative paths from the lane and all symlinks before checking",
        "that the first two paths both equal `$GC_DIR`",
        "which must be neither `$GC_RIG_ROOT` nor inside it",
        "and the third equals `$GC_RIG_ROOT/.git`",
        "When any part fails",
        "`gc.failure_class=no-lane`",
    )
    previous = -1
    for probe in probes:
        position = para.find(probe)
        assert position > previous, f"missing or out of order: {probe!r}"
        previous = position
    for clause in (
        "this role has no `work_dir` in your city",
        "When any part fails (`$GC_DIR` is the rig root, a directory inside it, or a checkout of another repository)",
        "create no worktree and write nothing into the rig checkout: no `switch`, no detach, no branch, no commit there",
        'Read the item by `git -C "$GC_DIR" show <commit>:<path>` and `git -C "$GC_DIR" log -1 <commit>` only',
        "a step that needs a checkout closes the item with `gc.outcome=fail` and `gc.failure_class=no-lane`",
        "its close reason says in one line that the city must give this role a lane",
        "`[[patches.agent]]` with `work_dir` and `pre_start` in `city.toml`",
        "README, Worker workspaces",
        "A formula step whose own text creates the item's worktree (`do-work/prepare-worktree` in the rig root) runs unchanged",
    ):
        assert clause in para, f"the no-lane paragraph lacks: {clause!r}"

    # README, Worker workspaces: the same rule, and no fallback left half-removed.
    readme = " ".join(README.read_text(encoding="utf-8").split())
    section = readme[readme.index("## Worker workspaces") : readme.index("## Build Methodology Contract")]
    assert "fallback" not in section.lower()
    assert ".worktrees/<rig>/<bead>" not in section
    for clause in (
        "A role the city gave no `work_dir` still starts in the rig root and has no lane",
        "the role prompt then has it create no worktree and write nothing there",
        "reads by `git show` and `git log` only",
        "closes with `gc.outcome=fail` and `gc.failure_class=no-lane`, naming the fix, a lane for the role",
        "No prompt-side path makes a workspace for an unconfigured role",
    ):
        assert clause in section, f"README Worker workspaces lacks: {clause!r}"


def test_worker_worktree_script_is_shipped_and_executable() -> None:
    script = REPO_ROOT / "gascity" / "assets" / "scripts" / "worker-worktree.sh"
    assert script.is_file()
    assert script.stat().st_mode & 0o111, "worker-worktree.sh must be executable"
    head = script.read_text(encoding="utf-8").splitlines()[0]
    assert head == "#!/bin/sh"


def test_workspace_section_gives_the_lane_to_one_agent_and_pins_it() -> None:
    """One lane, one agent (the per-agent work_dir model): the branch is the
    handoff, a helper session reads the lane and never writes into it, and
    the worker pins the lane with `gc session list` before its first write.
    Stated once, in the Workspace section, after the primary text."""
    workspace = workspace_section()
    opener = "The lane is yours alone"
    paras = [para for para in paragraphs(workspace) if para.startswith(opener)]
    assert len(paras) == 1, "exactly one lane-ownership paragraph"
    para = " ".join(paras[0].split())
    assert workspace.index("You never pick, create, or hunt for") < workspace.index(opener)
    assert workspace.index(opener) < workspace.index("A session outside a gc-made lane has no lane")
    for clause in (
        "one live session writes in a lane",
        "the branch, never the directory, is how work moves between agents",
        "reads this lane and writes nothing into it",
        "runs read-only here",
        "`git show <commit>:<path>`",
        "`gc session list` shows your session as the only live session whose work dir is `$GC_DIR`",
        "write nothing and mail the mayor naming both session ids",
    ):
        assert clause in para, f"lane-ownership paragraph lacks: {clause!r}"
    # README, Worker workspaces: the same rule.
    readme = " ".join(README.read_text(encoding="utf-8").split())
    section = readme.split("## Worker workspaces", 1)[1].split("## Worker toolchain", 1)[0]
    assert "A lane belongs to one live session at a time" in section
    assert "never writes into another agent's lane" in section


def test_readme_worker_toolchain_section_carries_the_recipe_and_the_decisions() -> None:
    """The toolchain wrappers are city runtime state with a pack source of
    record: the README installs both (node three times), keeps per-city
    settings in toolchain.env, records an md5 per file, states the pnpm 11
    measurement and the one-path lane install, says what the machine has and
    what the wrapper selects, and records the codex sandbox decision: the
    skip marker codex sets plus parent evidence, egress rejected."""
    text = README.read_text(encoding="utf-8")
    assert text.count("## Worker toolchain") == 1
    section = text.split("## Worker toolchain", 1)[1].split("## Build Methodology Contract", 1)[0]
    flat = " ".join(section.split())
    for clause in (
        'install -m 0755 path/to/gascity/assets/scripts/toolchain/pnpm "$CITY/.gc/shims/toolchain/pnpm"',
        'install -m 0755 path/to/gascity/assets/scripts/toolchain/node "$CITY/.gc/shims/toolchain/node"',
        'ln -sf node "$CITY/.gc/shims/toolchain/npm"',
        'ln -sf node "$CITY/.gc/shims/toolchain/npx"',
        "NODE_VERSION=24.21.0",
        "PNPM_VERSION=11.20.0",
        "show <pin>:gascity/assets/scripts/toolchain/pnpm > \"$canonical\" && md5 -q \"$canonical\"",
        "show <pin>:gascity/assets/scripts/toolchain/node > \"$canonical\" && md5 -q \"$canonical\"",
        'test "$(md5 -q "$CITY/.gc/shims/toolchain/pnpm")" = <that md5>',
        'test "$(md5 -q "$CITY/.gc/shims/toolchain/node")" = <that md5>',
        "`verify-deps-before-run` defaults to `install`",
        "`pnpm_config_verify_deps_before_run=false`",
        "`--config.verify-deps-before-run=error`",
        "In sync is pnpm's own word, never the wrapper's",
        "`node_modules/.gc-lane-deps.lock`",
        "`pnpm install --frozen-lockfile`",
        "concurrent callers wait for the lock and ask pnpm again",
        "A failed install fails the command",
        "Every change of hands of the lock goes through one gate, `.gc-lane-deps.lock.reclaim`",
        "leaving no lock standing",
        "a failed frozen install fails the command with pnpm's own exit status",
        "only the pid that took a lock releases it",
        "`GC_TOOLCHAIN_LANE_DEPS_INSTALLING=<lane>`",
        "Homebrew `node` is v25.9.0",
        "`toolchain.env` pins 24.21.0",
        "`CODEX_SANDBOX_NETWORK_DISABLED=1`",
        "`sandbox_workspace_write.network_access=true` is the egress switch, which a review must never gain",
        "`network.allow_local_binding=true`",
        "The alternative, network egress for the review, is rejected.",
        "`make test` at the repository root",
        "`make test-gascity`",
    ):
        assert clause in flat, f"README Worker toolchain lacks: {clause!r}"
    # each wrapper the README installs exists, executable, at the path it names
    for name in ("pnpm", "node"):
        path = REPO_ROOT / "gascity" / "assets" / "scripts" / "toolchain" / name
        assert path.is_file(), path
        assert path.stat().st_mode & 0o111, f"{path} is not executable"


def test_make_test_names_the_runner_a_worker_would_otherwise_rediscover() -> None:
    """`make test` / `make test-gascity` run pytest with the interpreter's own
    pytest or through `uv run --with pytest --with pyyaml --with jsonschema`,
    and unset GC_TEMPLATE, which a gc worker session exports."""
    import subprocess

    for target, dirs in (("test", "tests contributing-to-gascity/tests gascity/tests"), ("test-gascity", "tests gascity/tests")):
        out = subprocess.run(
            ["make", "-n", target], cwd=REPO_ROOT, capture_output=True, text=True, check=True
        ).stdout
        assert "env -u GC_TEMPLATE" in out
        assert "python3 -m pytest" in out
        assert "uv run --with pytest --with pyyaml --with jsonschema" in out
        assert dirs in out, out
    root_readme = (REPO_ROOT / "README.md").read_text(encoding="utf-8")
    assert "make test            # every pytest suite CI runs" in root_readme
    assert "make test-gascity" in root_readme


# --- gp-cds2: a bead that only waits is given back, blocked, and its session ends ---------

import hashlib  # noqa: E402

WAITS_OPENER = "`waits` is not one of the five and closes nothing either."
RETURN_OPENER = "A claimed bead whose metadata carries `wait.gate` comes back from a wait"


def waits_paragraph() -> str:
    paras = [para for para in paragraphs(close_section()) if para.startswith(WAITS_OPENER)]
    assert len(paras) == 1, "exactly one waits paragraph in Close"
    return flat(paras[0])


def return_paragraph() -> str:
    claim = fragment().split("## Claim", 1)[1].split("## Codex gates", 1)[0]
    paras = [para for para in paragraphs(claim) if para.startswith(RETURN_OPENER)]
    assert len(paras) == 1, "exactly one returning-session paragraph in Claim"
    return flat(paras[0])


def test_end_of_turn_rule_names_the_wait_hand_back_as_its_third_exception() -> None:
    claim = flat(fragment().split("## Claim", 1)[1].split("## Codex gates", 1)[0])
    third = ("The wait hand-back is the third exception to this end-of-turn rule: when the "
             "bead's only next step is an event that is not yours to make, end the turn once "
             "you have given it back to wait by the `waits` paragraph in Close, and follow the "
             "Continue section as after a close.")
    assert claim.count(third) == 1
    rule = claim.index("End the turn only when the claimed bead is closed")
    held = claim.index("The held-branch handoff is an exception to this end-of-turn rule")
    staged = claim.index("The staged hand-back is the second exception to this end-of-turn rule")
    assert rule < held < staged < claim.index(third)
    assert claim.count("exception to this end-of-turn rule") == 3


def test_waits_paragraph_is_in_close_once_after_the_staged_paragraph() -> None:
    close = close_section()
    assert fragment().count(WAITS_OPENER) == 1
    assert close.index(STAGED_OPENER) < close.index(WAITS_OPENER) < close.index(
        "Do not substitute `gc.outcome` for `gc.work_outcome`.")
    assert close[:close.index(WAITS_OPENER)].endswith("\n\n")
    assert not re.search(r"^- `waits`", fragment(), re.M)


# A card's wait goes the mail road: nothing in a city resolves a card's gate by itself.
CARD_ROAD = (
    "For a card, take the same road: mail `mayor` one mail naming the card id, the bead and the "
    "gate, asking that whoever answers the card put the answer on the bead as a comment and then "
    "run `gc bd gate resolve <gate id>`."
)

# The steps of the wait hand-back, in the order a worker meets them.
WAIT_HAND_BACK = (
    # when a bead waits: all three hold
    "A bead waits, given back open with a gate that blocks it, when all three hold:",
    "its work to this point is handed over (committed and pushed, or staged in a named folder "
    "outside your lane worktree);",
    "its only next step is an event that is not yours to make (a founder's answer on a card, a "
    "merge, a ruling or a reply by mail, another ticket's close);",
    "and no command of yours is still running.",
    # (a) the state comment, a fixed form the next session and a reader can follow
    "(a) add one bead comment in this form, one line each: `WAITS`; `done:` each commit (40 hex), "
    "PR URL and folder; `waits for:` the event, as `pr <PR URL>`, `card <card id>`, `ticket <bead "
    "id>` or `mail \"<subject line>\"`; `first step:` what the next session does first when the "
    "event comes; `held:` what outlives your session (a paused container, a scratch folder, a "
    "background job you stopped), or `none`.",
    # (b) stop what it started
    "(b) Stop or pause what you started (containers, watchers, background jobs), as the `held:` "
    "line says.",
    # (c) block before letting go, one gate per event kind
    "(c) Block the bead before you let go of it, with one gate:",
    '`gc bd update "$CLAIMED_BEAD_ID" --set-metadata repo=<OWNER/REPO>` and then '
    '`gc bd gate create --type=gh:pr --await-id <PR number> --blocks "$CLAIMED_BEAD_ID"`;',
    "for another ticket's close, `--type=bead --await-id <bead id>` instead;",
    "for a card or a mail, a human gate (no `--type`) with `--title 'waits for card <card id>'` "
    "or `--title 'waits for mail \"<subject line>\"'`.",
    '`gc bd update "$CLAIMED_BEAD_ID" --set-metadata wait.gate=<gate id> --set-metadata '
    "wait.since=<now, UTC, RFC 3339>`.",
    "A mail to your session has no reader once the session ends, so for a mail, send its "
    "recipient one mail naming the bead and the gate, asking for the answer as a comment on the "
    "bead followed by `gc bd gate resolve <gate id>`. " + CARD_ROAD,
    # (d) record, release, give back open on its own route
    "(d) After the same non-empty binding guard that opens the shipped recipe below, record the wait",
    '`gc "$PROVENANCE_PACK_ALIAS" provenance record "$CLAIMED_BEAD_ID" --outcome waits`',
    "release the branch as the shipped recipe does;",
    "then read the bead's `gc.routed_to` (`gc bd show \"$CLAIMED_BEAD_ID\" --json`) and, only "
    'when it is set, give the bead back open on its own route with `gc bd update "$CLAIMED_BEAD_ID" '
    '--status open --assignee ""`.',
    # a failed record never strands a blocked bead under a session that ends
    "A failed record does not hold the bead: the gate already blocks it, so retry the record "
    "once, and if it fails again, add a bead comment naming the error and still release the "
    "branch and give the bead back.",
    # who ends each wait, and the miss: nothing ends a card's wait but the answer, as for a mail
    "Whoever answers a card or a mail resolves its gate, after putting the answer on the bead as "
    "a comment; the pack's `wait-sweep` order resolves a merge's or a ticket's gate once the PR "
    "merged or the ticket closed, and mails the mayor once about a bead that has waited 24 hours "
    "or names no event it can check.",
    # why it differs from a staged bead, which goes back only to a named session
    "Unlike a staged bead, a waiting bead goes back open on its own route: nobody is asked to "
    "read it, and it is blocked before it is given back, so no session starts for it until the "
    "event.",
    "From then on the bead is not yours: no update or close.",
    "Then end the turn by the Continue section, as after a close.",
)


def test_waits_paragraph_names_each_step_in_order() -> None:
    waits = waits_paragraph()
    at = 0
    for row in WAIT_HAND_BACK:
        assert row in waits, row
        assert waits.index(row) >= at, row
        at = waits.index(row)


def test_waits_paragraph_blocks_the_bead_before_it_gives_it_back() -> None:
    waits = waits_paragraph()
    block = waits.index("(c) Block the bead before you let go of it")
    gate = waits.index("gc bd gate create")
    keys = waits.index("--set-metadata wait.gate=<gate id>")
    record = waits.index("--outcome waits`")
    release = waits.index("release the branch")
    give_back = waits.index('--status open --assignee ""')
    assert waits.index("(a) add one bead comment") < waits.index("(b) Stop or pause") < block
    assert block < gate < keys < record < release < give_back
    assert waits.count('--status open --assignee ""') == 1
    # It stays on its own route: the routing key is never cleared, as a staged one's is.
    assert "--unset-metadata gc.routed_to" not in waits
    assert "gc bd close" not in waits


def test_waits_paragraph_names_the_four_waits_that_never_go_this_way() -> None:
    waits = waits_paragraph()
    assert ("Four waits never go this way: a human checkpoint with a pinned session, a bead "
            "whose own text names another way to wait, a wait you can end yourself, and a wait "
            "shorter than 20 minutes.") in waits
    assert waits.index("Four waits never go this way") < waits.index("(a) add one bead comment")


def test_waits_paragraph_reads_the_route_before_it_clears_the_assignee() -> None:
    # A bead claimed by direct assignment has no gc.routed_to: clearing its assignee would
    # leave it with no owner, and after its event no session would take it up (gp-f4g8 R3).
    waits = waits_paragraph()
    step_d = waits[waits.index("(d) After the same non-empty binding guard"):]
    route = step_d.index("read the bead's `gc.routed_to` (`gc bd show \"$CLAIMED_BEAD_ID\" --json`)")
    clear = step_d.index('--status open --assignee ""')
    assert route < clear
    assert "only when it is set, give the bead back open on its own route with" in step_d[route:clear]
    keep = ("When it is empty, clearing the assignee would leave the bead with no owner, so keep "
            'it: give it back with `gc bd update "$CLAIMED_BEAD_ID" --status open` and mail '
            "`mayor` once naming the bead, its gate and that it has no route.")
    assert waits.count(keep) == 1
    assert clear < step_d.index(keep) < step_d.index("A failed record does not hold the bead")
    # Nothing fails silently: the escalation mail is retried once, then left on the bead.
    retry = ("If that mail fails (not exit 4), retry it once; if the retry fails too, add a bead comment "
             "naming the error.")
    assert waits.count(retry) == 1
    assert step_d.index(keep) < step_d.index(retry) < step_d.index("A failed record does not hold the bead")


def test_the_wait_never_writes_gcs_own_park_keys() -> None:
    # gc.parked_at means a session that failed to start five times; a healthy wait is not one.
    for text in (waits_paragraph(), return_paragraph()):
        assert "gc.parked_at" not in text
        assert "park" not in text.lower()


def test_no_card_service_is_said_to_end_a_card_wait() -> None:
    # Whoever answers a card resolves its gate, as for a mail; nothing else does. Read flattened,
    # so the two words broken across a line are found too.
    docstring = ast.get_docstring(ast.parse(WAIT_SWEEP.read_text(encoding="utf-8")), clean=False)
    assert docstring
    for name, text in (
        ("the role fragment", fragment()),
        ("the pack README", README.read_text(encoding="utf-8")),
        ("the wait-sweep docstring", docstring),
    ):
        assert "card service" not in flat(text).lower(), name


def test_returning_session_reads_the_newest_waits_comment_and_checks_the_event() -> None:
    back = return_paragraph()
    rows = (
        "Before any other step, read its newest comment that starts with `WAITS` and every "
        "comment after it, check that the event its `waits for:` line names really came (the PR "
        "merged, the ticket closed, or the answer to the card or the mail on the bead), "
        'and end the old wait with `gc bd update "$CLAIMED_BEAD_ID" --unset-metadata wait.gate '
        "--unset-metadata wait.since --unset-metadata wait.missed_at`.",
        # The old keys go either way, so a new wait starts with no miss recorded.
        "When the event came, take up again what its `held:` line names and go on from its "
        "`first step:` line.",
        "When it did not come, give the bead back to wait again by that paragraph, with a new "
        "`WAITS` comment and a new gate, mail the mayor once naming the bead and the event, and end.",
    )
    at = 0
    for row in rows:
        assert row in back, row
        assert back.index(row) >= at, row
        at = back.index(row)
    claim = fragment().split("## Claim", 1)[1]
    # Read before the claim's work begins: ahead of the authorization paragraph.
    assert claim.index(RETURN_OPENER) < claim.index("A successful claim is authorization")


def test_close_says_the_recorder_also_records_waits() -> None:
    close = flat(close_section())
    assert ("It records `waits`, the wait above, too; discover the binding the same way before "
            "a `waits` record.") in close
    assert close.index("Discover it the same way before a staged record.") < close.index(
        "It records `waits`, the wait above, too")


# Pin the staged artifact instructions and preserve the other hand-back and wait text.
UNCHANGED = {
    "`staged` is not one of the five and closes nothing.":
        ("7cdf39c34ac1c72fdba532d7db4905fcb8a7aabf017fb1776b648c3e6855a548", "\n\n"),
    "BOUNDED WAIT:":
        ("948d27136edebfc03c6282133716cc381fbe561cc25a6aec3ea51878a94982ca", "\n\n"),
    "The staged hand-back is the second exception":
        ("788f2df771d75cb2a0e9a8b7102308ccc72ba2aedc664de28275208c7be66ae8", "after a close."),
}


def test_staged_hand_back_and_bounded_wait_are_unchanged_byte_for_byte() -> None:
    text = fragment()
    for opener, (digest, end) in UNCHANGED.items():
        assert text.count(opener) == 1, opener
        start = text.index(opener)
        stop = text.index(end, start) + (0 if end == "\n\n" else len(end))
        assert hashlib.sha256(text[start:stop].encode("utf-8")).hexdigest() == digest, opener


# The postmortem note (gp-kdqx): before a `blocked` or `abandoned` close a
# worker writes one short note on its bead. The city staged twelve lines for it;
# the mayor's ruling on this ticket changed two phrases (RULED_CHANGES, old
# beside new). The lines end that bullet, indented two spaces so they stay
# inside it; ten of the twelve staged lines stand byte for byte, and the two
# that carry a ruled phrase are wrapped at its growth. An operator's later
# decision (gp-rhgs) put eight lines in place of the RULE head's two: a
# mistake is caught by a check first, and by a written rule only when no
# check can catch it, with the reason. Its second round names a city file
# by `$GC_CITY_PATH`, never the expanded path, since the note becomes a
# bead comment, and puts the judgment on its own line. Twenty-three lines
# in all.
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
# The staged phrase, then the ruled one. The first makes the note cover every
# blocked or abandoned close, not only the guard-block close the sentence
# before it names; the second keeps a secret from a blocked command out of the
# note, which becomes a bead comment, as the guard-block report already does.
RULED_CHANGES = (
    ("Before that close,", "Before a blocked or abandoned close,"),
    ("A guard-block close with no wait writes the same note.",
     "A guard-block close with no wait writes the same note, with any secret or private "
     "message text from the blocked command written as a placeholder."),
)
POSTMORTEM_HEADS = ["WHAT HAPPENED", "WHAT IT COST", "THE CAUSE", "WHAT CHANGED", "RULE", "SOURCES"]
POSTMORTEM_OPENER = "Before a blocked or abandoned close, write one postmortem note"
# The bullet's last line before the note, found once in the fragment.
BLOCKED_BULLET_LAST_LINE = "  and both errors in the close reason.\n"


def blocked_bullet() -> str:
    """The blocked or abandoned bullet as written, from its marker to the
    blank line that ends the bullet list."""
    close = close_section()
    assert close.count("- `blocked` or `abandoned`:") == 1
    start = close.index("- `blocked` or `abandoned`:")
    return close[start:close.index("\n\n", start) + 1]


def postmortem_note_rule() -> str:
    bullet = flat(blocked_bullet())
    assert bullet.count(POSTMORTEM_OPENER) == 1
    return bullet[bullet.index(POSTMORTEM_OPENER):]


def test_postmortem_lines_end_the_blocked_bullet_word_for_word() -> None:
    assert len(POSTMORTEM_LINES.splitlines()) == 23
    assert len(POSTMORTEM_LINES) == 1495
    assert POSTMORTEM_LINES.isascii()
    text = fragment()
    assert text.count(POSTMORTEM_LINES) == 1
    assert text.count(BLOCKED_BULLET_LAST_LINE) == 1
    assert blocked_bullet().endswith(BLOCKED_BULLET_LAST_LINE + POSTMORTEM_LINES)
    # No template action inside them: every role prompt renders them as written.
    assert "{{" not in POSTMORTEM_LINES and "}}" not in POSTMORTEM_LINES


def test_postmortem_lines_sit_inside_the_blocked_bullet_not_after_it() -> None:
    close = close_section()
    bullet = blocked_bullet()
    # The bullet's last lines in the fragment are the note's, and each
    # continues the bullet: indented, not blank, not a bullet of its own.
    tail = bullet.splitlines()[-len(POSTMORTEM_LINES.splitlines()):]
    assert tail == POSTMORTEM_LINES.splitlines()
    for line in tail:
        assert line.startswith("  ") and line.strip() and not line.lstrip().startswith("- ")
    # The blank line after them ends the bullet list, and the sentence that
    # maps every other word to the five opens the next paragraph.
    after = close[close.index(bullet) + len(bullet):]
    assert after.startswith("\nA bead that names any other `gc.work_outcome` word")
    # The note is told in this bullet and nowhere else in the role prompt.
    assert fragment().lower().count("postmortem") == bullet.lower().count("postmortem") == 3


def test_postmortem_note_names_its_six_heads_in_order() -> None:
    rule = postmortem_note_rule()
    heads = rule.split("under six heads:", 1)[1].split("Its first line", 1)[0]
    # Every word in capitals there is a head, in order, save UTC, the
    # CHECK:, PROPOSED: and JUDGMENT: markers the RULE head carries, and the
    # GC, CITY and PATH of `$GC_CITY_PATH`.
    found = [word for word in re.findall(r"[A-Z]{2,}(?: [A-Z]{2,})*", heads)
             if word not in ("UTC", "CHECK", "PROPOSED", "JUDGMENT", "GC", "CITY", "PATH")]
    assert found == POSTMORTEM_HEADS
    assert ("RULE (first `CHECK: <path> <the lint, hook, guard refusal, spec-lint row or test in it "
            "that now fails on this mistake>`, the path first: a city file as "
            "`$GC_CITY_PATH/<its path under the city>`, never the expanded path, or "
            "a repository file as `<owner/repo>:<path>@<40-hex sha>`; with one line on how it was "
            "shown to fail on the mistake, or `not proven` and the read that would tell; else "
            "`PROPOSED:` one sentence of manner for the mayor, only when no check can catch the "
            "mistake, with `JUDGMENT: <why no check can>` on its own line; "
            "or `none, because ...`)") in heads


def test_postmortem_rule_head_names_a_check_first_and_a_written_rule_only_with_its_judgment() -> None:
    # An operator's decision: a mistake is caught by a check first, and by a
    # written rule only when no check can catch it, with the reason. The
    # check's path comes first, where a count of the notes reads it.
    rule_head = postmortem_note_rule().split("RULE (", 1)[1].split("), and SOURCES.", 1)[0]
    assert rule_head.startswith("first `CHECK: <path> ")
    markers = ("`CHECK:", "`PROPOSED:`", "`JUDGMENT: <", "`none, because ...`")
    for marker in markers:
        assert rule_head.count(marker) == 1, marker
    places = [rule_head.index(marker) for marker in markers]
    assert places == sorted(places)


def test_postmortem_rule_head_names_a_city_file_without_a_home_path_and_the_judgment_on_its_own_line() -> None:
    # The note becomes a bead comment, and this rig's tickets are public: a
    # city file is named by `$GC_CITY_PATH`, never by the expanded path,
    # which carries the host's home directory. The city's note form asks
    # for the judgment on its own line.
    rule_head = postmortem_note_rule().split("RULE (", 1)[1].split("), and SOURCES.", 1)[0]
    assert rule_head.count("a city file as `$GC_CITY_PATH/<its path under the city>`, "
                           "never the expanded path, or") == 1
    assert "absolute path" not in postmortem_note_rule()
    assert rule_head.count("with `JUDGMENT: <why no check can>` on its own line;") == 1


def test_postmortem_note_is_capped_at_1500_characters() -> None:
    assert "write one postmortem note of at most 1,500 characters under six heads" in postmortem_note_rule()


def test_postmortem_note_opens_with_its_bead_id() -> None:
    assert "Its first line is `POSTMORTEM <bead id>`." in postmortem_note_rule()


def test_postmortem_lines_carry_the_two_ruled_phrases_and_not_the_staged_ones() -> None:
    bullet = flat(blocked_bullet())
    for staged, ruled in RULED_CHANGES:
        assert bullet.count(ruled) == 1, ruled
        assert staged not in bullet, staged


def test_postmortem_note_is_written_before_every_blocked_or_abandoned_close() -> None:
    # Not only before the guard-block close the sentence above it names.
    assert postmortem_note_rule().startswith("Before a blocked or abandoned close, write one postmortem note")


def test_postmortem_note_goes_on_the_bead_as_one_comment_before_the_close() -> None:
    rule = postmortem_note_rule()
    assert rule.startswith("Before a blocked or abandoned close,")
    assert ("Write it to a file outside your lane worktree (your evidence folder when you have one) "
            "and add it to the bead as one comment: "
            '`gc bd comments add "$CLAIMED_BEAD_ID" -f <note file>`.') in rule


def test_postmortem_note_is_copied_to_the_home_a_citys_prompt_names_and_the_pack_names_none() -> None:
    rule = postmortem_note_rule()
    # The copy is conditional on the city's own prompt naming a home.
    assert ("When your city's prompt names a postmortem home, also copy it there as "
            "`<UTC YYYYMMDD-HHMMZ>-<slug>-<bead id>.md` and name that path in the close reason.") in rule
    assert rule.count("copy it") == 1
    # The pack itself names no path for that home: the note's two slashes
    # sit in the RULE head's two placeholders, a check's city file and a
    # check's repository file.
    placeholders = ("`$GC_CITY_PATH/<its path under the city>`", "`<owner/repo>:<path>@<40-hex sha>`")
    for placeholder in placeholders:
        assert rule.count(placeholder) == 1, placeholder
    assert rule.count("/") == 2
    rest = rule
    for placeholder in placeholders:
        rest = rest.replace(placeholder, "")
    assert "/" not in rest


def test_postmortem_note_is_a_record_not_a_rule() -> None:
    assert ("The note is a record, not a rule: add no rule, memory or prompt line for it."
            in postmortem_note_rule())


def test_a_guard_block_close_with_no_wait_writes_the_same_note() -> None:
    bullet = flat(blocked_bullet())
    guard = bullet.index("A shell guard block the ticket cannot finish without closes `blocked` "
                         "once its mail to the mayor is sent, with no wait")
    assert guard < bullet.index(POSTMORTEM_OPENER)
    assert bullet.endswith("A guard-block close with no wait writes the same note, with any secret or "
                           "private message text from the blocked command written as a placeholder.")


def test_a_guard_block_note_writes_a_secret_from_the_blocked_command_as_a_placeholder() -> None:
    # The note becomes a bead comment, so it takes the placeholder rule the
    # guard-block report and mail already follow.
    body = fragment()
    report_rule = flat(body.split("## Claim", 1)[1].split("BOUNDED WAIT", 1)[0])
    assert ("write any secret or private message text in the blocked command (a token, a key, "
            "a password, a signed URL, the words of a message) as a placeholder.") in report_rule
    assert ("with any secret or private message text from the blocked command written as a "
            "placeholder.") in postmortem_note_rule()
