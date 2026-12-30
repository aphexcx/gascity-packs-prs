# gc slack seat-copies

Lists the copies of Slack lines that the adapter still owes to the seats a
person named, and on request those it set aside. It prints no message text.

A line that names a seat has a record in the adapter's receipts folder, in
every room. Each name of the line is one entry there. While gc has not said
whose the name is, the entry is `asked`. From then on the copy is owed to that
session, by its id, until the session's own transcript shows the line or the
copy is set aside with a reason.

## Usage

```bash
gc slack seat-copies
gc slack seat-copies --set-aside
gc slack seat-copies --end <receipt> (--session <id> | --name <name> | --question <question>)
```

## Output

A JSON document with the `folder` it read, a `count`, and `copies`, the oldest
line first. Each has its `receipt`, `channel`, `ts`, `names`, `age_minutes`,
the `session` once there is one, the `detail` that gc or the adapter said last,
and a `state`. One that is `asked` has a `question` too, which names it alone:

| State | What it says |
|---|---|
| `asked` | gc has not said whose the name is. Nothing was sent. |
| `not_posted` | Owed. Another road may bring the line, or an older line goes first. |
| `refused` | gc put nothing into the session. The adapter tries again. |
| `posted` | gc has not said how the post ended. The adapter looks for the line. |
| `typed` | gc typed the line, and the transcript does not show it yet. |
| `set_aside` | Not delivered, and not tried again. `why` has the reason. |

The reasons are `ended` (the session ended, and gc's record of it names no
successor), `handed_over` (`to` has the session that the copy is owed to now),
`not_meant`, `a_day` (a day without an answer), `refused_for_good`,
`by_a_person` (this command, or the line was edited or deleted in Slack before
the copy went out) and `no_id` (a name from before a restart that is on record no
more, or for somebody else).

It reads the records on disk, so it also answers while the adapter is stopped.
`folder` must be the adapter's own `SLACK_COMPANY_INGRESS_DIR`. A record that
cannot be read is an error, never an empty list. A record is kept while a copy
is owed, and for seven days after the last one ended.

## Flags

- `--set-aside` lists the copies that were set aside, and not the owed ones.
- `--end <receipt>` sets one owed copy aside. Give the session it is owed to
  with `--session`. While it is `asked`, give the name with `--name`, or the
  `question` from the listing with `--question`. Several seats can have one name,
  and a line can say it twice: when `--name` fits more than one question, nothing
  is ended, and the answer lists them. The adapter does not post the copy any
  more, and nobody is told that it did not arrive. A text that gc has already
  stays where it is. This needs the running adapter.

Routes to: scripts/slack_company_admin.py seat-copies
