# dy-5lk4e evidence: the draft `line` pack

A first draft of a LINE door into a city's mayor, modeled on the `whatsapp`
pack. Every run below is on stand-ins: a fake LINE Platform and a fake gc on
loopback, fixtures written by hand in LINE's documented event shapes with
invented ids. No run reached LINE, and no LINE account exists for this work.

| File | What it shows |
| --- | --- |
| `green.txt` | The adapter's node suite at the head, in a clean environment: 84 of 84 pass, 9 files. |
| `plants.tsv` | A control copy of the pack (green, 84 of 84), a copy with the tests alone (`adapter/src` moved away: all 9 files fail to load), and 15 copies with one fault planted each. Every planted fault turns the suite red, and the column names the tests that fail. |

## The counts

| Suite | Result |
| --- | --- |
| `line/adapter` node suite, macOS, Node 26 | 84 pass, 0 fail |
| the same suite on Linux, Node 22, in a container with no network | 84 pass, 0 fail in 5 of 5 runs at this tree, the pack copied into the container first. Across the session, the first container run after a file was changed on the host failed four times, each time with a test file's process ending before its tests: the changed file reached the container cut at its old length (`SyntaxError: Unexpected end of input` at a line cut mid-word), which is the host's file sharing and not the code. With the file's hash equal inside and outside the container, every run passed. |
| `line/tests` (pytest: discovery, three doctor rows, four verbs against a fake adapter, the catalog copy, the mayor's texts, the node suite) | 41 pass |
| the repository's root `tests` directory with the pack present | 596 pass, 128 skipped |
| all fifteen CI Python directories, on the working tree before the first push | 3302 pass, 153 skipped, 1 fail: this pack's own count of its test files, because a ninth test file was added to the checkout while the run was going. `line/tests` alone afterwards: 41 pass. The fourteen other directories pass with the pack present. |

CI runs Node 20. The suite was not run on Node 20 here.

## Red and green, said plainly

The test files were written before the adapter's code, but they were first
run once the code existed: that first run had 70 of 75 passing, and the 5
failures were one bug in a test helper (an edit to a fixture was dropped).
So the red here is shown after the fact, two ways:

- **The tests alone.** With `adapter/src` moved away, every test file fails
  (`plants.tsv`, row `tests-only`).
- **Planted faults.** Each row of `plants.tsv` breaks one rule in a scratch
  copy and names the tests that catch it:

| Plant | The rule it breaks |
| --- | --- |
| `signature-always-true` | a webhook's signature is compared with the bytes' own |
| `group-rendered-as-sender` | a group message's conversation is the group |
| `reply-window-never-ends` | a reply token is used for 50 seconds, then the answer is a push |
| `held-takes-the-mayors-token` | a held answer leaves the one live token for the mayor's answer |
| `held-resent-after-no-answer` | a reply LINE gave no answer to is never sent again |
| `held-does-not-ride-the-answer` | a held answer goes out in the same free request as the next answer |
| `refused-push-not-held` | a push refused for the monthly limit is held, not dropped |
| `held-never-expires` | a held answer older than a day goes to the dead letter |
| `max-length-4999` | a message holds 5,000 UTF-16 code units |
| `cut-inside-a-character` | a cut never falls inside a character |
| `no-journal-before-200` | an event is journaled before LINE gets its 200 |
| `gives-up-after-the-ladder` | a message gc will not take is tried again for a day, not for a few minutes |
| `request-target-parsed` | the public listener never parses the request target |
| `stranger-reaches-mayor` | only a bound owner's one-to-one message reaches the mayor |

Five tests were added after their code. Three are for the held-answer rules
(the second, third and fourth plants above are their red). Two start the real
process, `src/index.js`, as a child on loopback: it serves its two listeners
apart, refuses a bad signature, stops on SIGTERM, and refuses to start on a
bad env. Both passed at their first run; the `signature-always-true` plant
turns the first of them red.

## A fault found by reading, and its red

Re-reading the public listener after the first push found that it parsed the
request target with `new URL`, which throws on a target such as `http://`.
The throw was inside an async handler with nothing to catch it, so one such
request could end the process. The listener now compares the request target
as it came and catches everything; the private listener answers 404. Two
tests cover it (`inbound.test.js`: "a request target that cannot be parsed…"
and "the private listener answers 404…"). Run against the code before the
fix, both fail with `Invalid URL` (18 of 20 pass in that file); with the fix
20 of 20 pass. The same commit caps the in-memory map of reply tokens.

A second re-reading found that a message gc would not take was dead-lettered
after about three minutes of failures, and the draft has no verb to send a
dead letter again. LINE keeps no copy a bot can fetch, so the journal is the
only one. The adapter now tries again for a day (`LINE_INBOUND_MAX_AGE_MS`).
Two tests cover it (gc down for an hour: kept and delivered when gc is back;
gc down for a day: dead-lettered whole), and the `gives-up-after-the-ladder`
plant is their red.

## The signature check and LINE's own example

LINE's page "Verify webhook signature" prints a worked example: a body, a
channel secret and the resulting signature. `sign()` and `verifySignature()`
were run against that example once, outside this repository, and both agree
with it. The example is not copied here.

## What the pack touches outside `line/`

`Makefile`, `.github/workflows/ci.yml` and the verify skill each gain
`line/tests` in the list of Python test directories (the three lists must
agree, and `tests/test_verify_skill.py` holds them to it). The verify skill
also gains one line saying that `line/adapter/test` runs inside `line/tests`:
the same root test wants every tracked test file to have a runner or a
reason, and it reads tracked files only, so it first failed after the first
push, not before it. No other pack is
changed. `line/reactions.json` is a byte copy of `gchat/reactions.json`,
held to it by `line/tests/test_line_pack.py`; the root catalog tests list
the other copies and were left as they are.
