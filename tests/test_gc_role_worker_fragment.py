"""Static checks on the shared `gc-role-worker` template fragment.

The rendered-prompt integration tests need a real gc binary (GC_TEST_BIN);
these run everywhere and pin the fragment text every role worker inherits.
"""

from __future__ import annotations

import ast
import re
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parents[1]
FRAGMENT = REPO_ROOT / "gascity" / "template-fragments" / "gc-role-worker.template.md"
RECORDER = REPO_ROOT / "gascity" / "assets" / "scripts" / "worker_provenance.py"
README = REPO_ROOT / "gascity" / "README.md"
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
    assert "If `gc mail send` fails, pause 5 seconds and retry once to the same recipient" in wait
    assert "If the second attempt fails, record the failed notification (recipient and both errors) in the eventual close reason" in wait
    assert "still run the wait and keep the lease as below" in wait
    assert "Never close on send failure alone or retry again" in wait
    assert "the retry does not restart the clock" in wait
    assert wait.index("If the second attempt fails") < wait.index("then keep the claimed bead open")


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
    "From then on the bead is not yours: no heartbeat, update, or close.",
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
    assert (staged.index("If the hand-back message fails to send")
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
    # The artifact form and its conditions, in the words of the recorder's help.
    "A shipped artifact requires an absolute path to a regular file and the SHA-256 of its "
    "contents in 64 lowercase hex digits. For a staged directory, supply its manifest file. "
    "Files inside a Git work tree must be ignored to use this form: "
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
    start = claim.index("While you hold the bead")
    return claim[start:claim.index("A successful claim is authorization", start)]


def test_lease_verb_is_named_where_the_lease_is_first_mentioned() -> None:
    text = flat(fragment())
    first = re.search(r"\blease\b", text).start()
    sentence = text[text.rindex(". ", 0, first) + 2:text.index(". ", first) + 1]
    assert sentence == ("While you hold the bead, keep its 5-minute claim lease alive with "
                        '`gc bd heartbeat "$CLAIMED_BEAD_ID"` every few minutes.')
    assert first < text.index("BOUNDED WAIT")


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
    # a refused heartbeat is never a reason to go on (the claim may have moved).
    # Only a verb the store does not serve is skipped; a failed read or write
    # the bead requires follows the bead's failure contract (codex QUICK r4).
    assert ("When gc refuses the comment read or `gc bd comment` because the bead's store does "
            "not serve it (a city may serve workflow beads from such a store), go on without it, "
            "say so in your close reason, and put a comment the bead requires there instead; any "
            "other failure of a read or write the bead requires follows its failure contract. "
            "A refused heartbeat is not that case: re-read the bead's status and assignee, "
            "and stop by the reassignment rule of the bounded wait below when it is no longer yours.") in held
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
    assert 'gc bd heartbeat "$CLAIMED_BEAD_ID"' in wait
    assert "unrelated messages do not restart the clock" in wait
    assert "Only at expiry, after the final reads find no ruling" in wait
    assert "gc.work_outcome=blocked" in wait
    assert "reason naming the wait and its elapsed length" in wait


def test_blocked_wait_reassignment_stops_without_closing_transferred_work() -> None:
    wait = blocked_wait_paragraph()
    assert "Before any heartbeat or close" in wait
    assert "status is still `in_progress`" in wait
    assert "assignee and `gc.session_id` still match this claim/session" in wait
    assert "If reassigned or already closed" in wait
    assert "no further heartbeat, update, or close" in wait
    assert "mail the mayor, run `gc runtime drain-ack`, and exit" in wait
    assert wait.index("If reassigned or already closed") < wait.index("gc bd heartbeat")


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

    # ONE paragraph for a session outside a lane, after the primary text.
    workspace = workspace_section()
    opener = "A session outside a gc-made lane has no lane"
    no_lane = [para for para in paragraphs(workspace) if para.startswith(opener)]
    assert len(no_lane) == 1, "exactly one no-lane paragraph"
    para = " ".join(no_lane[0].split())
    assert workspace.index("You never pick, create, or hunt for") < workspace.index(opener)
    # The three-part boundary test, in order, then the rule that depends on it.
    probes = (
        '`git -C "$GC_DIR" rev-parse --show-toplevel` is `$GC_DIR` itself',
        "that top-level is neither the rig root (`$GC_RIG_ROOT`) nor inside it",
        '`git -C "$GC_DIR" rev-parse --git-common-dir` is the rig root\'s `.git`',
    )
    positions = [para.index(probe) for probe in probes]
    assert positions == sorted(positions), para
    for clause in (
        "this role has no `work_dir` in your city",
        "Prove the lane before you write, with the three-part boundary test",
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
    assert positions[-1] < para.index("When any part fails") < para.index("`gc.failure_class=no-lane`")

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
    "From then on the bead is not yours: no heartbeat, update, or close.",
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
    retry = ("If that mail fails, retry it once; if the retry fails too, add a bead comment "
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


# The staged hand-back and the bounded wait read as they did at a67bc498, byte for byte.
UNCHANGED = {
    "`staged` is not one of the five and closes nothing.":
        ("0ff433ecccfb6b68b4ff417f1b5eb9d6beb5617522ab37e865f82deee16a3bfd", "\n\n"),
    "BOUNDED WAIT:":
        ("d4a017acd025deef98ac950b94dd052db7b71a92256847269f25fc39ec982d3d", "\n\n"),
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


# gp-tvcx: a lane's first two acts after a claim are proving its lane and
# reading the bead. With the boundary test as a sentence and the read as the
# whole JSON, lanes wrote a small Python program that ran git with an argument
# list built at run time, and piped the JSON into a Python parser; the shell
# guard refuses both. The fragment now gives both acts as literal commands the
# guard passes, one per call.
import json  # noqa: E402
import os  # noqa: E402
import shlex  # noqa: E402
import shutil  # noqa: E402
import subprocess  # noqa: E402

import pytest  # noqa: E402

BOUNDARY_BLOCK = r"""printf '%s\n' "$GC_DIR" "$GC_RIG_ROOT"
git -C "$GC_DIR" rev-parse --show-prefix
git -C "$GC_DIR" rev-parse --show-toplevel
git -C "$GC_RIG_ROOT" rev-parse --show-toplevel
git -C "$GC_DIR" rev-parse --path-format=absolute --git-common-dir
"""
CLAIM_READ_BLOCK = r"""gc bd show "$CLAIMED_BEAD_ID" --json --include-comments > .gc/claimed-bead.json
jq -r '.[0].description' .gc/claimed-bead.json
jq '.[0] | {id, status, assignee, metadata}' .gc/claimed-bead.json
jq -r '.[0].comments[]? | "\(.created_at) \(.author): \(.text)"' .gc/claimed-bead.json
"""
WAIT_READ_BLOCK = r"""gc bd show "$CLAIMED_BEAD_ID" --json --include-comments > .gc/claimed-bead.json
jq '.[0] | {id, status, assignee, "gc.session_id": .metadata["gc.session_id"]}' .gc/claimed-bead.json
jq -r '.[0].comments[]? | "\(.created_at) \(.author): \(.text)"' .gc/claimed-bead.json
"""
NEW_BLOCKS = (BOUNDARY_BLOCK, CLAIM_READ_BLOCK, WAIT_READ_BLOCK)
# The metadata keys the fragment reads elsewhere; the claim read names them all.
READ_KEYS = ("gc.root_bead_id", "gc.continuation_group", "wait.gate", "gc.work_branch",
             "gc.pr", "gc.session_id", "gc.routed_to", "gc.kind")
# A word that starts a program the guard cannot read statically, or a loop,
# matched on its basename so `/usr/bin/python3` and `python3.12` count.
NOT_LITERAL = re.compile(
    r"(?:python[0-9.]*|node|nodejs|ruby|perl|php|osascript|awk|gawk|sh|bash|zsh|dash|ksh"
    r"|eval|exec|xargs|source|\.|for|while|until)")
OPERATOR_CHARS = frozenset("();<>|&")
PIPED_BEAD = re.compile(r"gc bd show[^\n]*\|")
VARIABLE_REDIRECT = re.compile(r">>?\s*\"?\$")
REFUSED_SHAPES = (
    'gc bd show "$CLAIMED_BEAD_ID" --json | python3 -Ic "import json"',
    "python3 -c 'import subprocess; subprocess.check_output(args)'",
    "/usr/bin/python3 -c 'print(1)'",
    "python3.12 -c x",
    "awk -f lane.awk",
    '[ "$(git rev-parse --show-toplevel)" = "$GC_DIR" ]',
    'sh -c "git -C $GC_DIR rev-parse --show-toplevel"',
    'gc bd show "$CLAIMED_BEAD_ID" --json > "$GC_DIR/.gc/bead.json"',
    'git rev-parse --show-toplevel 2> "$LOG"',
    'git rev-parse --show-toplevel &> "$LOG"',
    "diff <(git -C a rev-parse --show-toplevel) b",
    "for p in a b; do git -C $p rev-parse --show-toplevel; done",
    "pwd -P; git rev-parse --show-toplevel",
    "pwd -P && cd /",
)


def fenced(block: str) -> str:
    return "```bash\n" + block + "```"


def bash_blocks(text: str) -> list[str]:
    """The body of every fenced bash block, each with its trailing newline."""
    return re.findall(r"^```bash\n(.*?)^```$", text, re.M | re.S)


def shell_words(line: str) -> list[str]:
    """Words and operators of one shell line; quoted text stays one word."""
    lexer = shlex.shlex(line, posix=True, punctuation_chars=True)
    lexer.whitespace_split = True
    return list(lexer)


def literal_line_faults(line: str) -> list[str]:
    """Why a line is not one literal command. The only operator a line may
    hold is a single `>` into a literal path."""
    faults = []
    if any(mark in line for mark in ("$(", "`", "<(", ">(")):
        faults.append("command or process substitution")
    words = shell_words(line)
    redirects = 0
    for i, word in enumerate(words):
        if NOT_LITERAL.fullmatch(os.path.basename(word)):
            faults.append(f"runs {word}")
        if word and set(word) <= OPERATOR_CHARS:
            if word == ">" and i + 1 < len(words):
                redirects += 1
                if "$" in words[i + 1]:
                    faults.append(f"a redirect into a path held in a variable: {words[i + 1]}")
            else:
                faults.append(f"the shell operator {word!r}")
    if redirects > 1:
        faults.append("more than one redirect")
    return faults


def test_literal_line_check_catches_each_refused_shape() -> None:
    """The check below would have caught what the lanes ran (shapes from the
    cuts), and the forms a looser check let through."""
    for shape in REFUSED_SHAPES:
        assert literal_line_faults(shape), shape
    for block in NEW_BLOCKS:
        for line in block.splitlines():
            assert literal_line_faults(line) == [], line


def test_every_line_of_the_new_blocks_is_one_literal_command() -> None:
    text = fragment()
    for block in NEW_BLOCKS:
        assert text.count(fenced(block)) == 1, block
        for line in block.splitlines():
            assert line and not line.startswith("#"), line
            assert literal_line_faults(line) == [], f"{line!r}: {literal_line_faults(line)}"


def test_no_bash_block_in_the_fragment_pipes_the_bead_or_redirects_into_a_variable_path() -> None:
    # Raw lines, not shell words: the provenance discovery block holds a
    # command that spans lines inside quotes.
    assert PIPED_BEAD.search('gc bd show "$CLAIMED_BEAD_ID" --json | python3 -Ic "import json"')
    for redirect in ('gc bd show gp-1 --json > "$GC_DIR/.gc/bead.json"', "printf x >>$EVIDENCE_DIR/log",
                     'git status 2> "$LOG"'):
        assert VARIABLE_REDIRECT.search(redirect), redirect
    for literal in ("printf '%s\\n' 'No binding' >&2", "gc import list 2>/dev/null",
                    'gc bd show "$CLAIMED_BEAD_ID" --json > .gc/claimed-bead.json'):
        assert not VARIABLE_REDIRECT.search(literal), literal
    blocks = bash_blocks(fragment())
    assert len(blocks) >= 5
    for block in blocks:
        for line in block.splitlines():
            assert not PIPED_BEAD.search(line), f"the bead's JSON is piped: {line!r}"
            assert not VARIABLE_REDIRECT.search(line), f"redirect into a variable path: {line!r}"


def boundary_window() -> tuple[str, int, int]:
    """The Workspace section, the end of the no-lane paragraph, and the start
    of the restamp paragraph: the new boundary text sits between them."""
    workspace = workspace_section()
    sentence = "Prove the lane before you write, with the three-part boundary test"
    assert workspace.count(sentence) == 1
    no_lane_end = workspace.index("runs unchanged.", workspace.index(sentence))
    restamp = workspace.index("After the claim, compare the bead's `gc.work_branch`")
    return workspace, no_lane_end, restamp


def test_boundary_test_is_a_block_of_literal_commands_under_its_sentence() -> None:
    workspace, no_lane_end, restamp = boundary_window()
    assert fenced(BOUNDARY_BLOCK) in workspace, "Workspace has no boundary block"
    block_at = workspace.index(fenced(BOUNDARY_BLOCK))
    assert no_lane_end < block_at < restamp
    # The block is introduced by its own paragraph, and followed by what each
    # line must print for the test to pass, before the restamp paragraph.
    intro = flat(workspace[no_lane_end:block_at])
    assert intro == "runs unchanged. The three-part test is five read-only commands, each its own call:"
    after = flat(workspace[block_at + len(fenced(BOUNDARY_BLOCK)):restamp])
    clauses = (
        "It passes when all of these hold: the first prints two lines, neither empty;",
        "the second prints an empty line (`$GC_DIR` is its checkout's top level);",
        "the third prints a path that is neither what the fourth printed nor under it "
        "(it does not start with the fourth followed by `/`);",
        "and the fifth prints the fourth followed by `/.git`.",
        "Git prints each path resolved through symlinks (`--path-format` needs git 2.31 or later).",
        "Compare the printed values by reading them, or with `test` on the values pasted in as "
        "literals (`test '<one>' = '<other>'`), not by feeding one command's output into "
        "another's arguments.",
    )
    for clause in clauses:
        assert clause in after, clause
    positions = [after.index(clause) for clause in clauses]
    assert positions == sorted(positions)


def test_read_only_git_standing_sentence_sits_beside_the_boundary_block() -> None:
    workspace, _, restamp = boundary_window()
    standing = ("Read-only git is called directly, one literal command per call, never through "
                "an interpreter's subprocess with a built argument list; a recipe this prompt "
                "gives as one block runs as one call, as written.")
    assert flat(fragment()).count(standing) == 1
    block_end = workspace.index(fenced(BOUNDARY_BLOCK)) + len(fenced(BOUNDARY_BLOCK))
    assert standing in flat(workspace[block_end:restamp])


def test_literal_redirect_path_standing_sentence_follows_the_git_one() -> None:
    """The mayor's ruling (2026-12-08, scope option (b)): one sentence, pinned by one test."""
    redirect = ("A file you write takes a literal path in its redirect: print a path held in a "
                "variable first, then paste it.")
    workspace, _, restamp = boundary_window()
    flat_text = flat(fragment())
    assert flat_text.count(redirect) == 1
    assert flat_text.index("Read-only git is called directly") < flat_text.index(redirect)
    assert redirect in flat(workspace[workspace.index(fenced(BOUNDARY_BLOCK)):restamp])


def test_claim_read_saves_the_json_once_then_projects_it_with_jq() -> None:
    text = fragment()
    claim = text.split("## Claim", 1)[1].split("## Codex gates", 1)[0]
    order = "On `action=work`, read `gc bd show \"$CLAIMED_BEAD_ID\" --json` for the"
    assert claim.count(order) == 1
    assert fenced(CLAIM_READ_BLOCK) in claim, "Claim has no save-then-jq read block"
    intro_at = claim.index("Read it in two steps, from `$GC_DIR`")
    block_at = claim.index(fenced(CLAIM_READ_BLOCK))
    next_at = claim.index("Use no bead id except one from immediately preceding claim.")
    # Right after the paragraph that orders the read, before the bead-id rule.
    assert claim.index(order) < claim.index("an absent continuation group is empty.") < intro_at < block_at < next_at
    intro = flat(claim[intro_at:block_at])
    for clause in (
        "Read it in two steps, from `$GC_DIR`: save the JSON once into the lane's git-ignored "
        "`.gc` folder, then project each field with `jq` on that file.",
        "gc's store notice goes to stderr, so the file holds the JSON alone.",
        "The JSON is never piped into an interpreter (`python`, `node`, `ruby` or `perl`): the "
        "shell guard refuses that pipe.",
    ):
        assert clause in intro, clause
    after = flat(claim[block_at + len(fenced(CLAIM_READ_BLOCK)):next_at])
    for clause in (
        "The first `jq` prints the description with its result contract; the second the bead's "
        "id, status and assignee and all its metadata, among them every key this prompt reads "
        "(`gc.root_bead_id`, `gc.continuation_group`, `wait.gate`, `gc.work_branch`, `gc.pr`, "
        "`gc.session_id`, `gc.routed_to` and `gc.kind`); the third the comments, oldest first.",
        "Every later read of the bead in this prompt takes the same steps, and reads the id "
        "first: a file that names another bead is not yours to act on.",
        "A save that exits non-zero leaves no bead in the file: read nothing from it.",
        "When gc refuses `--include-comments` because the bead's store does not serve comments "
        "(below), save without it and skip the comments `jq`.",
        "Save nothing when `$GC_DIR` is the rig root itself (a session outside a gc-made lane, "
        "see Workspace), when there is no `.gc` folder, or when `jq` is not on your PATH: read "
        "the `gc bd show` output whole instead, still never through an interpreter.",
    ):
        assert clause in after, clause
    # Each key the projection is said to carry is one the rest of the prompt reads.
    rest = text.replace(claim[intro_at:next_at], "")
    for key in READ_KEYS:
        assert key in rest, key
    # The store that does not serve comments is the one the holding paragraph names.
    assert "When gc refuses the comment read or `gc bd comment` because the\nbead's store does not serve it" in rest


def test_bounded_wait_reads_the_bead_with_the_steps_after_its_paragraph() -> None:
    text = fragment()
    wait_end = text.index("\n\n", text.index("BOUNDED WAIT:"))
    assert fenced(WAIT_READ_BLOCK) in text, "the bounded wait has no save-then-jq read block"
    block_at = text.index(fenced(WAIT_READ_BLOCK))
    next_para = text.index("Before ending a turn, check your last paragraph.")
    assert wait_end < block_at < next_para
    intro = flat(text[wait_end:block_at])
    assert intro == ("The wait reads the bead with the Claim section's steps, projecting the "
                     "fields it checks (the bead's id, its status, its assignee and "
                     "`gc.session_id`, and the comments):")
    # The pinned wait paragraph itself is untouched (UNCHANGED above).
    assert "jq" not in blocked_wait_paragraph()


BEAD_FIXTURE = [{
    "id": "gp-zz1",
    "status": "in_progress",
    "assignee": "rig/worker",
    "description": "Do the thing.\nRESULT: set gc.outcome=pass.",
    "metadata": {"gc.session_id": "s-1", "gc.routed_to": "rig/worker", "wait.gate": ""},
    "comments": [
        {"id": 1, "issue_id": "gp-zz1", "author": "mayor", "created_at": "2026-01-01T00:00:00Z",
         "text": "first"},
        {"id": 2, "issue_id": "gp-zz1", "author": "mayor", "created_at": "2026-01-02T00:00:00Z",
         "text": "RULING: go on\nsecond line"},
    ],
}]


def run_jq_line(line: str, cwd: Path) -> str:
    """Run one projection line as written: its words, its relative path."""
    return subprocess.run(shlex.split(line), cwd=cwd, capture_output=True, text=True,
                          check=True, timeout=30).stdout


@pytest.mark.skipif(shutil.which("jq") is None, reason="jq is not on PATH")
def test_each_jq_projection_prints_its_fields_from_the_saved_bead(tmp_path: Path) -> None:
    saved = tmp_path / ".gc" / "claimed-bead.json"
    saved.parent.mkdir()
    saved.write_text(json.dumps(BEAD_FIXTURE), encoding="utf-8")
    description, record, comments = CLAIM_READ_BLOCK.splitlines()[1:]
    wait_record, wait_comments = WAIT_READ_BLOCK.splitlines()[1:]
    assert run_jq_line(description, tmp_path) == "Do the thing.\nRESULT: set gc.outcome=pass.\n"
    bead = BEAD_FIXTURE[0]
    assert json.loads(run_jq_line(record, tmp_path)) == {
        key: bead[key] for key in ("id", "status", "assignee", "metadata")}
    expected_comments = ("2026-01-01T00:00:00Z mayor: first\n"
                         "2026-01-02T00:00:00Z mayor: RULING: go on\nsecond line\n")
    assert run_jq_line(comments, tmp_path) == expected_comments
    assert json.loads(run_jq_line(wait_record, tmp_path)) == {
        "id": "gp-zz1", "status": "in_progress", "assignee": "rig/worker", "gc.session_id": "s-1"}
    assert run_jq_line(wait_comments, tmp_path) == expected_comments
    # A bead saved without `--include-comments` has no comments to print, and no error.
    saved.write_text(json.dumps([{k: v for k, v in bead.items() if k != "comments"}]), encoding="utf-8")
    assert run_jq_line(comments, tmp_path) == ""


def git(*args: str, cwd: Path) -> None:
    subprocess.run(["git", "-c", "user.name=t", "-c", "user.email=t@example.invalid", *args],
                   cwd=cwd, check=True, capture_output=True, timeout=60)


def boundary_lines(gc_dir: str, rig_root: str, cwd: Path) -> list[str]:
    """What each line of the block prints, run as written by a POSIX shell."""
    env = {**os.environ, "GC_DIR": gc_dir, "GC_RIG_ROOT": rig_root}
    printed = []
    for line in BOUNDARY_BLOCK.splitlines():
        done = subprocess.run(["sh", "-c", line], cwd=cwd, env=env, capture_output=True,
                              text=True, timeout=30)
        printed.append(done.stdout if done.returncode == 0 else f"<exit {done.returncode}>")
    return printed


def boundary_passes(printed: list[str]) -> bool:
    """The pass rule the fragment states under the block, applied to the printed values."""
    variables, prefix, top, rig, common = printed
    if variables.count("\n") != 2 or "" in variables.split("\n")[:2]:
        return False
    if prefix != "\n":
        return False
    top, rig, common = (value.rstrip("\n") for value in (top, rig, common))
    if top == rig or top.startswith(rig + "/"):
        return False
    return common == rig + "/.git"


@pytest.mark.skipif(shutil.which("git") is None, reason="git is not on PATH")
def test_the_boundary_block_passes_in_a_lane_and_fails_everywhere_else(tmp_path: Path) -> None:
    rig = tmp_path / "rig"
    rig.mkdir()
    git("init", "-q", cwd=rig)
    git("commit", "-q", "--allow-empty", "-m", "init", cwd=rig)
    (rig / "sub").mkdir()
    lane = tmp_path / "lane"
    git("worktree", "add", "-q", str(lane), "-b", "gp-zz1", cwd=rig)
    (lane / "sub").mkdir()
    other = tmp_path / "other"
    other.mkdir()
    git("init", "-q", cwd=other)
    link = tmp_path / "lane-link"
    link.symlink_to(lane)

    assert boundary_passes(boundary_lines(str(lane), str(rig), cwd=lane))
    assert boundary_passes(boundary_lines(str(link), str(rig), cwd=lane)), "a symlinked lane path"
    for gc_dir, cwd, case in (
        (rig, rig, "the rig root"),
        (rig / "sub", rig, "a folder inside the rig root"),
        (other, other, "a checkout of another repository"),
        (lane / "sub", lane, "a folder inside the lane"),
        ("", lane, "an empty GC_DIR in a lane"),
    ):
        assert not boundary_passes(boundary_lines(str(gc_dir), str(rig), cwd=cwd)), case
    assert not boundary_passes(boundary_lines(str(lane), "", cwd=lane)), "an empty GC_RIG_ROOT"


def test_readme_worker_workspaces_shows_the_boundary_block() -> None:
    readme = README.read_text(encoding="utf-8")
    section = readme[readme.index("## Worker workspaces"):readme.index("## Build Methodology Contract")]
    assert section.count(fenced(BOUNDARY_BLOCK)) == 1
    pin = section.index("otherwise it writes nothing and mails the mayor).")
    block_at = section.index(fenced(BOUNDARY_BLOCK))
    assert pin < block_at < section.index("The pack does not set these keys on its role agents by default.")
    text = flat(section[pin:section.index("The pack does not set these keys")])
    for clause in (
        "A lane proves itself before its first write with the role prompt's three-part boundary "
        "test, given there as five literal read-only commands, one call each.",
        "A shell guard refuses git run through an interpreter's subprocess with an argument list "
        "built at run time, so the prompt never asks for that form:",
        "The first must print two non-empty lines and the second an empty line; the third must "
        "print a path that is neither the fourth nor under it; and the fifth must print the "
        "fourth followed by `/.git` (`--path-format` needs git 2.31 or later).",
        "The prompt reads the claimed bead the same way: `gc bd show` saved once to "
        "`.gc/claimed-bead.json` in the lane, then `jq` on that file, never a pipe into an "
        "interpreter.",
    ):
        assert clause in text, clause
