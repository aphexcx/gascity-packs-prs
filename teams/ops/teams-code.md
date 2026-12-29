# teams-code: connect a box to our Teams gateway

A box takes in Teams messages only after it has traded a one-use code of our
gateway (`teams/gateway/`) for a key of its own. `teams-code.py` gets that code and
hands it to one named box in the same run. Nobody sees the code.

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
   when the last notification of Microsoft's came. Not each of them is a message.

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

## What it says, and what comes next

A run that ends in a `STOP` says what stopped it, what stands `NOW`, and, when there is
one, the `NEXT` command. `NEXT` is always safe: a box that holds a key, and a name that the
gateway shows as enrolled, get no second code.

| The words | What stands | What to do |
|---|---|---|
| `DONE` | the box is enrolled: it spent its code and keeps its key, and the gateway shows it | one line to the assistant in Teams. No answer: look at the route, above |
| "No code was made, and the box got no key" | everything is as it was | what the line before it says, then the same command |
| "is not ready for a code" | the same | the line names what is missing on the box. Once it is there, the same command |
| "speaks to another gateway" | the same. The box would have sent our code to that other address | ask the boxes desk who changed the address on the box, and why |
| "holds a key to a Teams gateway already" | the same | `list`. When the gateway shows the box as enrolled, there is nothing to do. When it does not, wait two minutes and run the command again, for the box's word can be so old. The same again: the box's key is a dead one. Give it a second key: `teams/gateway/README.md`, "A second key", from step 3 |
| "is enrolled already" | the same. The gateway has a live key out, and the box says that it holds none | wait two minutes and run the same command again, for the box may still be at an enrolment. Only when it says the same: give it a second key, `teams/gateway/README.md`, "A second key", from step 2. That is the end of this one enrolment, by the id in the line |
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

**A box gets a second key in this order:** wait until `gc teams status` on the box shows no
message that still waits, end its old enrolment by the id, delete the old key file on the box
if there is one, wait two minutes, then `enrol`. The other way round this program refuses.
The look counts messages held at the gateway, waiting at gc and behind a draft. Even when all
three are zero, a message that is edited in the minute before the old key ends may arrive in
its newest form alone.
`teams/gateway/README.md`, "A second key", has the commands, and the cases that do not wait.
With an older adapter the wait before `enrol` is five minutes, and you ask the boxes desk first:
that section says which.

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
outcome.
