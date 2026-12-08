# dy-5lk4e evidence: the draft `line` pack

A first draft of a LINE door into a city's mayor, modeled on the `whatsapp`
pack. Every run below is on stand-ins: a fake LINE Platform and a fake gc on
loopback, fixtures written by hand in LINE's documented event shapes with
invented ids. No run reached LINE, and no LINE account exists for this work.

| File | What it shows |
| --- | --- |
| `green.txt` | The adapter's node suite at the head, in a clean environment: 80 of 80 pass, 9 files. |
| `plants.tsv` | A control copy of the pack (green, 80 of 80), a copy with the tests alone (`adapter/src` moved away: all 9 files fail to load), and 13 copies with one fault planted each. Every planted fault turns the suite red, and the column names the tests that fail. |

## The counts

| Suite | Result |
| --- | --- |
| `line/adapter` node suite, macOS, Node 26 | 80 pass, 0 fail |
| the same suite on Linux, Node 22, in a container with no network | 80 pass, 0 fail in 9 of 10 runs; in one run a test file's process ended in failure with none of its tests reported, cause not captured (the container is amd64 emulated on arm64, on a loaded host) |
| `line/tests` (pytest: discovery, three doctor rows, four verbs against a fake adapter, the catalog copy, the mayor's texts, the node suite) | 41 pass |
| the repository's root `tests` directory with the pack present | 596 pass, 128 skipped |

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
| `stranger-reaches-mayor` | only a bound owner's one-to-one message reaches the mayor |

Five tests were added after their code. Three are for the held-answer rules
(the second, third and fourth plants above are their red). Two start the real
process, `src/index.js`, as a child on loopback: it serves its two listeners
apart, refuses a bad signature, stops on SIGTERM, and refuses to start on a
bad env. Both passed at their first run; the `signature-always-true` plant
turns the first of them red.

## The signature check and LINE's own example

LINE's page "Verify webhook signature" prints a worked example: a body, a
channel secret and the resulting signature. `sign()` and `verifySignature()`
were run against that example once, outside this repository, and both agree
with it. The example is not copied here.

## What the pack touches outside `line/`

`Makefile`, `.github/workflows/ci.yml` and the verify skill each gain
`line/tests` in the list of Python test directories (the three lists must
agree, and `tests/test_verify_skill.py` holds them to it). No other pack is
changed. `line/reactions.json` is a byte copy of `gchat/reactions.json`,
held to it by `line/tests/test_line_pack.py`; the root catalog tests list
the other copies and were left as they are.
