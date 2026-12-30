# gc slack seat-copies

Lists the copies of Slack lines that the adapter still owes to the seats a
person named, and on request those it set aside. It prints no message text.

A line that names a seat has a record in the adapter's receipts folder, in
every room. While gc has not said whose a name of the line is, that word is
`asked`: the record has its place in the text, and no name. From then on the
copy is owed to that session, by its id, until the session's own transcript
shows the line or the copy is set aside with a reason.

## Usage

```bash
gc slack seat-copies
gc slack seat-copies --set-aside
gc slack seat-copies --end <receipt> (--session <id> | --question <word>[:<session>])
```

## Output

A JSON document with the `folder` it read, a `count`, and `copies`, the oldest
line first. Each has its `receipt`, `channel`, `ts`, `age_minutes`, a `state`,
and the `detail` that gc or the adapter said last. A copy that is owed has its
`session`, and the `names` that led to it. A word that is `asked` has no name:
its `question` is its place in the text, `w3` for the fourth word (they count
from 0) and `m1` for the first mention. A word without a `question` is of an
older adapter's record, whose line has not been read again yet:

| State | What it says |
|---|---|
| `asked` | Nobody can tell yet whose the name is. Nothing was sent. |
| `not_posted` | Owed. Another road may bring the line, or an older line goes first. |
| `refused` | gc put nothing into the session. The adapter tries again. |
| `posted` | gc has not said how the post ended. The adapter looks for the line. |
| `typed` | gc typed the line, and the transcript does not show it yet. |
| `set_aside` | Not delivered, and not tried again. `why` has the reason. |

The reasons are `ended` (the session ended, and gc's record of it names no
successor), `handed_over` (`to` has the session that the copy is owed to now),
`not_meant`, `a_day` (a day without an answer), `refused_for_good`,
`by_a_person` (this command, or the line was edited or deleted in Slack before
the copy went out) and `no_id` (no registration fits the word any more). A word
that was set aside before gc named a session has its `question` and no session.

It reads the records on disk, so it also answers while the adapter is stopped.
`folder` must be the adapter's own `SLACK_COMPANY_INGRESS_DIR`. A record that
cannot be read is an error, never an empty list. A record is kept while a copy
is owed, and for seven days after the last one ended.

## Flags

- `--set-aside` lists the copies that were set aside, and not the owed ones.
- `--end <receipt>` sets one owed copy or one asked word aside, and never more
  than one. Give the session that a copy is owed to with `--session`, or the
  word with `--question`, as the listing has it (`w3`). The adapter does not post
  it any more, and nobody is told that it did not arrive. A text that gc has
  already stays where it is. This needs the running adapter.
- `--question <word>:<session>` takes one registration away from an asked word,
  and the word goes on without it: with two seats of one name, of which gc says
  nothing about one, the other then gets the line. Give the session as the
  registration has it, or by gc's id. No flag adds a recipient.

Routes to: scripts/slack_company_admin.py seat-copies
