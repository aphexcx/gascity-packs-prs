# Gmail watch

An assistant on a box can have a mail address of its own. Without this pack
nothing wakes it when a person writes there: it finds the mail when it next
looks, which can be hours later. With it the box asks Gmail every five minutes
what is new, and wakes the city's mayor when a person wrote.

It is for one box and its owner, and it is off until that owner says yes. It
looks into the assistant's own mailbox alone.

**Mail that reaches the assistant through a Google group does not wake it.** To
Gmail it looks like a mailing list, so a box whose customers write to a group
address would wait there as before.

## On

Ask the owner first, once, in the words of
[skills/gmail-watch/SKILL.md](skills/gmail-watch/SKILL.md). Without a clear yes,
stop here. A no then stands in the assistant's own notes, since the pack is not
there yet to keep it, and the owner is not asked again.

From the city's own directory, the folder that holds its `city.toml`, with the
commit you were given and the assistant's own address:

```sh
PACKS_REV=<reviewed-commit-sha>
gc import add https://github.com/aphexcx/gascity-packs-prs/tree/main/gmail-watch \
  --name gmail-watch --version "sha:$PACKS_REV"
gc gmail-watch on --address assistant@example.com
```

The import can take two minutes, since gc fetches the repository. `on` asks Gmail
once which mailbox the box signs in to, and refuses when it is another one or
when it cannot look. Nothing restarts. The first look comes within five minutes.
A session that is open already may not know the skill before its next start, so
read it once by hand.

A box that has a watcher of its own stops that one first and gives the time of
its last good look with `--since`. Then no mail is told twice and none is missed.

## What it does

- `gc gmail-watch on`, `off` and `status` are the assistant's. The switch is a
  file, so none needs a restart, and `off` keeps an owner's no.
- `gmail-watch-look`, an order that gc runs every five minutes, looks. No model
  takes part until there is something to tell. While the switch is off it ends at
  once and asks nobody.

One look asks Gmail for the running number of the mailbox. When it is the number
of the last look, that was all. Else it asks what was added to the inbox since
that number, and for each new mail its labels, the time it came, a few header
lines that tell a person from a program, and the kinds of its parts, by which it
knows an invitation. It never asks for a subject, a text or a preview. Gmail
keeps these numbers for about a week. When the box was off for longer, the look
lists the inbox from the last good look on.

The mayor gets one mail that asks for a turn, `New mail in your Gmail inbox: 3`,
with the first and the last time and the Gmail id of each, fifty at the most. It
holds nothing an outsider wrote. Four go out in an hour at the most; what comes
in between stands in the next one.

### Who does not wake it

The assistant's own mail, mailing lists and whatever can be unsubscribed from,
no-reply senders, automatic answers and bounces, calendar notices and
invitations, one sent by hand too, and what Gmail puts under promotions, social
or spam. In doubt a mail wakes: one turn too many is better than a person who
waits. So does a person's mail that has an event or an invitation attached. A
person who writes with a mailing tool looks like a list.

### Never twice

The wake is written down before it is sent. When the box stops in the middle, the
next look asks gc whether the mail was stored: if so, it only asks for the turn
when nobody has read it yet; if not, it sends the same mail with the same
`--dedup` key. When the pack's `pass.json` is lost, the watch does not know what it
still had to tell. It begins again from now, tells nothing twice, and asks the
mayor to look through the inbox once. A second wake for one mail is left for two
looks at once, which only an order run by hand can make: do not run
`gc order run gmail-watch-look`.

### When it cannot look

The reason stands once in gc's log. The mayor is told once: at the second refusal
in a row (no access, Google refuses, the box signs in to another mailbox), or
after twelve looks in a row that got no good answer, about an hour. One mail says
when it works again.

## What it costs

One or two questions every five minutes, 288 to 576 a day, and for each new mail
one more, or two when it seems to be a person's. By Google's table as read in
December 2026 that is some 300 to 900 quota units a day and 20 to 80 for each new
mail, where each user has 6,000 a minute. The box's `gws` renews its access about
once an hour, as it does for the assistant. Each wake is one turn on the owner's
AI plan.

## What it leaves alone

Every question is a read: no mail is marked, moved, labelled or answered. The
pack opens no key and sees no token. It runs the box's own `gws`, always for the
box's own user and never with `--subject`, and does not hand on a token that a
session holds. It calls nobody else.

It keeps two small files in its own folder in the city,
`.gc/runtime/packs/gmail-watch`, readable by the box's user alone: `switch.json`
(on or off, since when, the assistant's own address) and `pass.json` (Gmail's
number, the ids of mails it met, the time of those still to tell, and why it
could not look). No sender and no word of a mail is in them.

## Off

`gc gmail-watch off` ends it at once; only a mail that gc has already still comes.
To take the pack away:

```sh
gc import remove gmail-watch
```

When `city.toml` has an `[[orders.overrides]]` row for `gmail-watch-look`, take
the row out first: gc refuses to list the city's orders while a row names one
that is gone.

## Needs

A box that signs in to Google with Gmail among its services, by its key holder or
by a sign-in of its own, so that its `gws` works; Node.js 20 or newer; and a gc
whose `gc mail send` has `--dedup`. Nothing is installed, and no service runs.
The access the box has is enough: no new consent is asked.

Microsoft 365 has a watch of its own in the box's image (`msgraph mail-watch`).

## Tests

From `gmail-watch/test`, `node --test`. `gmail-watch/tests` runs the same from
pytest and checks what gc and the assistant see. No test opens a mailbox or sends
a mail: Gmail and gc are stand-ins, a run finds no other `gws` and no other `gc`,
and no test starts when that does not hold.
