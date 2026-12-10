# Self-review of 4dd39712

A fresh reviewer on the builder's own model (claude-opus-5-5, a subagent with no model override) read the whole diff `c8ca883f..4dd39712` and both commit messages. It worked read-only: it ran tests and probes in its own clone. Its report follows, with local paths replaced by `<clone>` and `<probes>`. The outcome of each finding is at the end.

## The report

I found no blockers or major problems. The change does exactly what was ordered, and both tests behave as the commit messages say. There is one minor gap: the new test for the rule doesn't check the line it is meant to guard.

**Scope and exactness (checked, no finding)**
- The diff touches three files. `whatsapp/skills/whatsapp/SKILL.md` changes one line, line 151. `od -c` shows it is plain ASCII: `must know about. A template is never a nudge, a reminder or a check-in.\n`. `git diff --check` finds no whitespace errors.
- The template fragment, README, adapter, gateway, pack.toml and old evidence files are untouched.
- `8e7c2b3c` changes only the test file; `whatsapp/` there is identical to the base.

**Tests run** (in `<clone>`, with Python 3.12 and pytest, `-p no:cacheprovider`)
- At `8e7c2b3c`, `-k 'update_template or window_keeper'` gave `1 failed, 1 passed`. The failure reported both problems: the new sentence appears "0 times", and the skill "still carries" the old one. Red first, as claimed.
- At head, `tests/test_texting_rules.py` gave 85 passed.
- At head, `tests/test_texting_rules.py tests/test_reaction_catalog.py tests/test_no_bare_bd_commands.py tests/test_review_md.py whatsapp/tests` gave 251 passed.
- No other test reads the WhatsApp changelog; the two tests that read a changelog read the gascity pack's. `registry.toml` has no WhatsApp entry.

**Mutation probes** (`<probes>/probe.py` and `probe2.py`, which load the test module by path and point it at a changed copy of SKILL.md)
- **Caught:**
  - the old sentence wrapped across two lines (whether it replaces the new sentence or is added beside it)
  - a second copy of the new sentence in the 24-hour-window section
  - a changed word in the nudge's code-block line, or "four" changed to "five"
  - the nudge block duplicated, or moved to the next section
  - either heading renamed, or the window heading demoted to `###`
- **Fence handling works:** a `# comment` line inside a code block in either section does not end the section.

**Findings**

- **MINOR — `tests/test_texting_rules.py:690-697`.** The rule test only checks that the sentence appears somewhere in the section, after whitespace is collapsed. So it does not enforce the order's "on the same line, after `must know about. `", "no added clause" or "no other line of the rule may change". All of these pass:
  - the sentence moved into the next paragraph
  - the sentence wrapped across two lines
  - ` Nudges go free-form.` added after it
  - `Above all: ` put in front of it
  - `, or a failure they must know about` removed from the definition of an actual update
  - a non-breaking space inside the sentence

  The keeper's nudge block is checked byte for byte, but the one line that changed is not. Fix: also check that the unflattened section contains `"\nmust know about. A template is never a nudge, a reminder or a check-in.\n"` exactly once, and perhaps the line before it. Do not pin line 149: it names a founder, and the repo is public.

- **NIT — `tests/test_texting_rules.py:695`.** The check for the old sentence is case-sensitive and needs the exact form. Bringing it back mid-sentence in lowercase (`..., never a nudge, never a reminder, never a check-in.`) passes. This matches the ordered wording, so it is a nit.

- **NIT — `tests/test_texting_rules.py:692`.** The "exactly once" count covers only the 24-hour-window section. A second copy of the new sentence in `## The window-keeper` passes.

- **NIT — `tests/test_texting_rules.py:724-726`.** The keeper check covers only the `**The nudge**` block and one sentence. Changing "the nudges run at any hour" (SKILL.md:256), dropping "reminders" from line 241, or changing the "ok"/"noted" line (238) all pass. The bare `assert keeper.count(KEEPER_NUDGE) == 1` also has no failure message. A later legitimate edit would fail with a long dump and no note that a founder's ruling is needed, unlike `test_the_older_short_reply_lines_stay`.

- **NIT — `whatsapp/CHANGELOG.md:5-10`.** The form matches the `gp-urx1` section exactly: heading, blank line, two-space continuation, the same wrap width, blank line, the deployment line. But the bullet adds a middle sentence the order didn't ask for, quoting the old and new lines and "in the words a founder picked". It is accurate and leaks nothing, but it puts the old sentence's words back into the pack (lines 6-7), so a grep of `whatsapp/` for them finds the changelog. No test is affected, because the test reads only SKILL.md.

**Public repo and commit messages (no finding)**
- The added lines name no person, path, session or chat id. A founder's name appears only in the unchanged context line SKILL.md:149, which was already there. The commit email is a GitHub noreply address.
- Each claim in the commit messages holds:
  - one line of the skill changes
  - the template fragment (lines 21-23) already ties "never a nudge, a reminder or a check-in" to the `publish --update` send
  - red and green as described
  - one changelog section, and no deployment

The reviewed repository is untouched: status is clean and HEAD is 4dd39712.

Counts: BLOCKER 0, MAJOR 0, MINOR 1, NIT 4.

## Outcomes (fixed in ad2e7018)

| Finding | Outcome |
| --- | --- |
| MINOR, the rule row reads the section flattened | Fixed. The row also finds the rule's last two lines byte for byte, once, in the 24-hour window: `actual update is a finished task, a report that is ready, or a failure they` and `must know about. A template is never a nudge, a reminder or a check-in.` Line 149 stays out of the test. All six of the reviewer's cases now fail the row (`runs/probes-ad2e7018.txt`). |
| NIT, the old sentence is matched case-sensitively | Fixed. It is matched in any case. |
| NIT, a second copy of the new sentence outside the section passes | Fixed. The new sentence must stand once in the whole skill, as well as once in its section. |
| NIT, the keeper row covers only the nudge block and has no message | Message added, and a docstring saying a change to those lines is a change to the keeper. The coverage stays as ordered: the nudge instructions. |
| NIT, the changelog quotes the old sentence | Kept. The change is ordered to say in the changelog what the line read before and after. |
