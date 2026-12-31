# teams-code: connect a box to our Teams gateway, or end its key

A box takes in Teams messages only after it has traded a one-use code of our
gateway (`teams/gateway/`) for a key of its own. `teams-code.py` gets that code and
hands it to one named box in the same run. Nobody sees the code. It also ends such a key:
"Ending a box's key", below.

The mayor runs it, on the operator's Mac and on no box, once for each box that is to
hear Teams. It opens a key, so it is run only as an installed program: the bytes that
were reviewed, at one fixed path, with their sum on the list of installed programs.

## Before the first run

| What | Where | Mode |
|---|---|---|
| `teams/ops/teams-code.py` of the merged commit | the folder of the installed programs | 755 |
| `settings.json`, written once by hand | `~/.config/teams-code/` | 600 |
| the gateway's admin key | `~/.config/citadel-mayor/teams/ADMIN_TOKEN` | 600 |

`settings.json` holds no key. It names the program that reaches the boxes, so its sum
goes onto the list of installed programs beside the program's:

```json
{
  "box_runner": "<full path of the installed box runner>",
  "box_preamble": "<full path of the opening lines that find a box's city folder>",
  "boxes": "<full path of the city's list of boxes: name, instance, customer>",
  "our_boxes": "<full path of the list of our own boxes: name, id>"
}
```

It needs Python 3.12 or newer, and nothing beside it. The sum is taken from the merged
commit, never from a working copy:

```sh
git -C <clone> show <merged commit>:teams/ops/teams-code.py | shasum -a 256
```

## The run

1. **`teams-code.py enrol BOX`** prints the plan, and whose box it is by the city's
   lists. It opens no key, calls nobody and changes nothing.
2. **`teams-code.py enrol BOX --customer --live`** does it, once. `--customer`, or
   `--ours` for a box of our own, is your word that you mean this box. When the lists
   say something else, it stops.
3. **`teams-code.py list`** shows what the gateway has: each name, enrolled or not, and
   when the last notification of Microsoft's came. Not each of them is a message. A second
   line under a box means that it drops what Microsoft sends: "Notifications without a proof
   token", below.

The box must be ready first: its city imports the teams pack, and `TEAMS_GATEWAY_URL`
and `TEAMS_GATEWAY_CREDENTIAL` stand in the pack's env. A box's own start writes the two
lines once its image has Teams. This program looks whether it is so, and never writes
them.

The box must speak to our gateway. Its own start writes our address, and this program
asks the running service which one it uses, before any key is opened. Who changed that
line by hand asks the boxes desk first.

**Enrolled is not yet that messages arrive.** The box also needs a route for Teams, or gc
drops each message. A box from revision 28 on sets it by itself. This shows it on the box
and changes nothing; it must print `provider = "teams"` and an agent. Run it in the
city's folder, as the box's own user: from elsewhere it may print nothing.

```sh
gc config show | grep -A 3 'extmsg.default_route'
```

So the last look is a person's: one line written to the assistant in Teams, and its
answer.

For a box whose owner is asked first, `--owner-yes WORDS` hands the owner's answer to
the box runner, in the runner's own form.

## Notifications without a proof token

Microsoft signs what it sends about a message, with a token beside it. A box drops a
notification that comes without one, so the assistant hears nothing, although the box is
enrolled and Microsoft sends. `teams-code.py list` then has a second line under the box:

```
corner-bakery  enrolled  last notification 2030-01-02 03:04 UTC
    3 notifications came without Microsoft's proof token, the newest 2030-01-02 03:04 UTC. ...
```

- **The count** goes from the last notification that had a token, and the next one that has one
  ends it. The gateway looks only whether there is a token. The box checks what it is worth, and
  `gc teams status` on it says `not-hearing` with its reason and a count of its own: the box
  counts messages, and the gateway requests, which can hold more than one.
- **The cause** that Microsoft names is in the customer's company: its administrator has limited
  the app to certain accounts. The step is the administrator's, and nothing has to be done on the
  box: `teams/README.md`, "Notices without a proof token". What was dropped comes in with the
  first message that gets through.
- **"This gateway does not count yet"**: the gateway that runs is older than this program. Ask
  the boxes desk to have it deployed. `gc teams status` on the box says the same.

## Ending a box's key

For a customer who leaves, a box that is rebuilt, a key that leaked, or a rehearsal that is
wound back. **It cannot be undone:** the way back is a new key, below.

1. **`teams-code.py end BOX`** prints the plan. It opens the admin key, reads the
   gateway's list and changes nothing. It shows the one enrolment that it would end: its
   id, since when it stands, and when its last notification came.
2. **The last line of the plan** does it, once. It names the enrolment by its id, and
   without an id nothing is ended. For a customer's box add `--owner-yes "WORDS"`, the
   reason in your words and in quotes: the owner's answer, or the ticket of a customer who leaves. The
   words go into the log on this Mac and are shown nowhere.

**Which enrolment it is, our own name on it says.** That is the name we gave it when its code
was made. A box also gives a name itself, and that one decides nothing. When the two differ, or
more than one live enrolment has to do with the name, the plan takes none: it shows them, and
you say with `--id` which one. An id counts only when our own name for that enrolment is the
box's. As one of our own (`--ours`) no enrolment is ended whose box calls itself like a customer's.
The gateway knows a name and a date, and not which machine it was. So when a name was used twice,
look at the date.

The city's lists say whose box it is, as for `enrol`. A box that was deleted is on no list,
and its key lives on. `end` takes such a name too: it goes by your word, `--customer` or
`--ours`, and always wants the reason.

**What the box notices.** Nothing on it is touched. It takes in no message from Teams any
more, and it can still write there. `gc teams status` on it goes on to say `enrolled`, with
`retrying`, because the old key still lies there. It turns to `not-hearing` only when the
service is started again, within 45 minutes of that. So nobody on the box is told: tell the owner.

**What Microsoft does.** It is not told either. What it still sends for the box is kept
unread at the gateway for 72 hours. The daily clean-up after that deletes it, so after four days
at the most. `teams/gateway/README.md`, "End a box's credential", says when the sending ends.

| The words | What stands | What to do |
|---|---|---|
| `DONE` ... "not enrolled (its key was ended), by the gateway's list" | the key is dead: from now on the gateway refuses it | nothing. "Live enrolments that have to do with this name" stands below it when there are others |
| "It was so before this run" | the key was ended earlier. This run asked the gateway once more to close the box's connections | nothing, or the same command once more when "did not come through" stands below it |
| "may still be open" | the key is dead, and a connection of the box could not be closed at once. It carries no message | the same command again. Without it the connection closes at the next notification that comes for the box |
| "This run ended no key" | everything is as it was | what the line before it says |
| "not enrolled (its key was ended)" behind a `STOP` | an earlier run, or somebody else, ended this key | nothing |
| "has no live key for" | no key of this name is live | `list` shows each name |
| "a live end names its enrolment" | everything is as it was; no key was opened | the plan. Its last line has the id |
| "it is not plain which enrolment is meant" | everything is as it was. Each live one stands there with its id, its names and its time | the plan once more, with `--id` and the id that is meant |
| "has the id" | no enrolment of this name has the id you gave | the plan without `--id` |
| "our own name for it is" | the id is another box's. Only the box itself used this name | the `NEXT` command, when it is that one you mean |
| "that is a customer's" | the enrolment has our name for one of our own boxes, and its box calls itself like a customer's | ask the boxes desk |
| "ends only with a reason" | everything is as it was; no key was opened | the command again, with `--owner-yes` |
| "does not have this command yet" | the gateway that runs is older than this program | ask the boxes desk to have it deployed |
| "It is not known whether the key of BOX was ended" | the gateway's answer was lost or unclear, and its list did not show the end | the `NEXT` command, the plan for this one id: it says "its key was ended", or shows it as live |

**A new key for the same box.** `enrol` stops at a box that still holds a key, dead or not. So
first delete the file that `TEAMS_GATEWAY_CREDENTIAL` names on the box, if it is there. What comes
next depends on `inbound.json`, in which the adapter keeps its subscription. It lies in the folder of
the file that `TEAMS_STATE_FILE` names. When that is not set: beside the file that
`GC_TEAMS_ADAPTER_ENV` names; without that one, beside the service's `secrets` folder, in a city `.gc/services/teams/inbound.json`; for an adapter that a person started by
hand, `~/.config/gc-teams-adapter/inbound.json`. A box that was made anew does not have it. Look
before you say so: with the file there, the second road is the wrong one.

- **The box still has `inbound.json`: wait a whole day, then `enrol`.** The adapter keeps the
  subscription it had, and that one sends to the old address until it ends, at most 23 hours
  after the key's file is gone. Then the adapter makes a new one, and reads what was written in
  between. With a new key before that, the adapter renews the old subscription again and again,
  so it never ends: the box says `enrolled` and looks well, and what people write comes in about
  once a day. The way out: `end` the new key, delete its file, and wait the day.
- **The box does not have it: `enrol` at once.** Such a box begins with what is written after its
  service has found the new key, some seconds after the enrolment when it runs. So each hour of
  waiting is lost. As long as Microsoft's old subscription
  stands, up to 23 hours, `gc teams status` on the box shows `not-hearing` and `HTTP 409`. That ends
  by itself, and then the box reads what was written since it began.

An adapter that needs no such day is not released yet. Ask the boxes desk when a day is too long.

## What it says, and what comes next

These are the sentences of `enrol`. Where a row says that an enrolment is to be ended by its id,
that is `teams-code.py end BOX --id ID`; nobody types SQL for it any more. Where a row says that the
box's key is a dead one, the box needs a new key. For both, "Ending a box's key" above says what
comes before the new `enrol`.


A run that ends in a `STOP` says what stopped it, what stands `NOW`, and, when there is
one, the `NEXT` command. `NEXT` is always safe: a box that holds a key, and a name that the
gateway shows as enrolled, get no second code.

| The words | What stands | What to do |
|---|---|---|
| `DONE` | the box is enrolled: it spent its code and keeps its key, and the gateway shows it | one line to the assistant in Teams. No answer: look at the route, above |
| "No code was made, and the box got no key" | everything is as it was | what the line before it says, then the same command |
| "is not ready for a code" | the same | the line names what is missing on the box. Once it is there, the same command |
| "speaks to another gateway" | the same. The box would have sent our code to that other address | ask the boxes desk who changed the address on the box, and why |
| "holds a key to a Teams gateway already" | the same | `list`. When the gateway shows the box as enrolled, there is nothing to do. When it does not, wait five minutes and run the command again, for the box's word can be so old. The same again: the box's key is a dead one. Ask the boxes desk |
| "is enrolled already" | the same. The gateway has a live key out, and the box says that it holds none | wait two minutes and run the same command again, for the box may still be at an enrolment. Only when it says the same: end that one enrolment by the id in the line, `teams/gateway/README.md`, "Revoke a city's credential". A box that has had messages also needs its subscription made anew after a new key: ask the boxes desk first |
| "no box has exactly this name", "more than one box", "do not agree whose box", "the call says" | the same; no key was opened | the name, the word, or the list that is wrong |
| "nothing was sent to the box" | the box runner refused, and its reason stands behind the words | what the reason says; for an owner who is asked first, `--owner-yes` |
| "another teams-code is running" | the same | wait for its end |
| "It is not known whether the gateway made a code" | the box got none. When a code was made, nobody has it | the same command |
| "is NOT enrolled up to now" | the gateway shows no key for the box. When the answer was lost or the run was cut off, the box may still be at it for up to two minutes. When the command never reached the box, its random numbers can still lie in `/tmp` there until the next run | wait two minutes, then the same command. The same words a second time: ask the boxes desk to look at `gc teams status` on the box |
| "but the box did not say that it keeps its key" | the gateway gave the key out. Either the box has it and its answer was lost, or it could not save it | the same command: it looks at the box first. "holds a key" means that all is well; "is enrolled already" means that it could not save it |
| "It is not known here whether BOX is enrolled" | the box was asked, and then the gateway's list could not be read | `list` |

**A code that was not spent dies by itself 72 hours after it was made.** The gateway has
no call that ends one earlier, and none that shows which are out. A second run does not
have to wait: the gateway makes a new code each time it is asked, and an old one does
not stand in the way.

An enrolment that was ended stays on the gateway's list for good, "not enrolled (its key
was ended)". It does not stop a new one.

## Where the code is, and for how long

- **This Mac:** in the memory of this program alone. It is in no output, no log, no
  file and on no command line.
- **The box runner** keeps the text of every command for good. So the box first makes 16
  random numbers and keeps them in a folder of their own under `/tmp`, for its own user
  alone. The command that is sent and kept holds the code under these numbers. Without
  them it says nothing, and the box deletes them before it spends the code. The numbers
  come back in the runner's answer, which it does not keep. When that command never
  reached the box, the numbers lie there until the next run, and the code still dies by
  itself.
- **The host of the boxes** carries both and could put them together, as it could read
  everything else on a box.
- **The box** has the code on the command line of its own `gc teams enroll`, for as long
  as that runs. That command takes it no other way. By then the code is being spent.

The admin key goes to `https://teams.dynasty.computer` alone, and to no box.

`~/.config/teams-code/log` has one line for each live run: the time, the box and the
outcome. For an `end` the enrolment's id and your reason stand behind it, also when it is not
known whether the key was ended. A run that stopped before it had its enrolment ended
nothing, and has neither.
