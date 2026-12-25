# Goals

**Not before the privacy page names the goals.** Put this pack on a box only
when <https://dynasty.computer/privacy> says what is kept about an owner's
goals. The box's first good call is what lets the owner's page take a first
goal.

An owner's goals stand on the owner's own page, <https://dynasty.computer/owner>:
three open ones at the most, in the owner's words. With this pack the city's
mayor, the owner's assistant, reads them, writes one line on each every week,
and tells the owner the same in the chat. On Friday the box reminds the mayor
once.

It is for one box and its owner, and goes on only when that owner said yes.

## For the assistant: before it goes on

Ask your owner, in the chat where the two of you talk one to one:

> Shall I keep an eye on your goals? You write up to three on your page. Every
> Friday I write one line on each about how it went, and send you the same here.
> Your goals and my lines are kept on that page by Dynasty. You can stop it at
> any time by telling me.

Ask in which city they are, too, so that the reminder does not come in their
night. Use the place they give you. Never guess it from a phone number, a name
or a language.

Without a clear yes, stop here.

## On

From the city's own directory, the folder that holds its `city.toml`. Take the
commit you were given, and your owner's place for `Area/City`, such as
`Asia/Tokyo` or `America/New_York`:

```sh
PACKS_REV=<reviewed-commit-sha>
gc import add https://github.com/aphexcx/gascity-packs-prs/tree/main/goals \
  --name goals --version "sha:$PACKS_REV"
gc goals zone Area/City
gc goals list
```

It worked when `gc import list` shows `goals` at that commit and `gc goals list`
shows the goals, or says "The owner has no open goal." The first import can take
two minutes, since gc fetches the repository. The first pass runs within a
minute or two after it, or within the hour when the pack was on before. Until
then `gc goals list` says that the box has no id. Nothing restarts. The skill is in the
assistant's skills folder at the same time; a session that is open already may
not know it before its next start, so read
[skills/goals/SKILL.md](skills/goals/SKILL.md) once by hand.

## What it does

- `gc goals list` shows the open goals with their numbers and last lines.
- `gc goals line --goal 1 --now 31` writes this week's line, from standard
  input, on the goal of that number in the last list.
- `gc goals zone Asia/Tokyo` keeps the owner's time zone; without a place it
  shows the one that is kept.
- `goals-week`, an order that gc runs once an hour, looks whether the site is to
  be asked: once a day, and from Friday 14:00 UTC until the week is settled. When
  a goal has no line of that week it sends the mayor one mail. When every goal
  has its line, or there is none, it sends none.

With a time zone kept, the reminder waits from 20:00 to 08:00 there. That is
Saturday 02:00 UTC at the latest. Without one it comes on Friday from 14:00 UTC.

A mail that did not go is tried again every hour until Sunday 24:00 UTC. Each
try carries the same `--dedup` word, so gc drops a second copy while the first
is in the mailbox, and before each try the pass reads whether a line still
waits. A second mail in one week is left for one case: gc kept a mail it called
failed, and the mayor archived it and wrote no line.

The numbers are for one reader. When two sessions read the list and the owner
ended a goal in between, a number can mean another goal than the first reader
saw. The answer names the goal, and the skill tells the mayor to read it.

## What leaves the box, and to whom

Two calls to one address, `https://dynasty.computer/api/cities/<the box's
id>/goals`, and nothing to anybody else:

- a read, once a day and at each `gc goals list` and `gc goals line`: it sends
  the box's id and a signature;
- a line: the goal's id, the line's words, and the figure if there is one.

The box cannot change, end or add a goal, and gets no other owner's. Each call
is signed anew with the key the box already has at gc's place for it
(`keys/city.ed25519` in gc's home), the one that signs its other reports to the
site. The key is read in memory, copied nowhere and never printed. The box's id
is read from `BOXBOXBOX_CITY_KID`, which gc's orders have from gc's own
environment.

In the city, the pack keeps three small files in its own folder,
`.gc/runtime/packs/goals`, readable by the box's user alone: `pass.json` (the
box's id, the last ask, the last week that is settled, the last reason it told),
`shown.json` (the ids of the goals in the order of the last list) and `zone`.
None holds a word of a goal or a line.

## When the site has nothing for this box

The box does nothing and says so once. The pass tells the reason in gc's own log
and is quiet until the reason changes, and no mail goes. It asks once a day from
then on, on the weekend too, so it starts by itself on the day the site is ready.
The same goes for a box without an id or a key, except that it asks nobody.

A site that is only down is asked again within the hour from Friday 14:00 UTC
on, and else the next day.

Do not run the order by hand (`gc order run goals-week`). A session does not
have the box's id, and the pass would start its week anew.

## Off

When the owner says stop:

```sh
gc import remove goals
```

When `city.toml` has an `[[orders.overrides]]` row for `goals-week`, take the row
out first: gc refuses to list the city's orders while a row names one that is
gone.

The order, the commands and the skill are gone within a minute, and the box
calls nobody. The goals and the lines stay on the owner's page, which is where
the owner changes or ends them. After about a week without a call, the page no
longer promises a line every Friday. The three files stay in the city and hold
no word of a goal.

## Needs

Node.js 20 or newer, and a gc whose `gc mail send` has `--dedup`. Nothing is
installed, and no service runs.

## Tests

From `goals/test`, `node --test`. `goals/tests` runs the same from pytest and
checks what gc and the assistant see. No test calls the site, sends a mail or
uses a real key. `test/box-cases.json` is the site's own file of signed cases,
byte for byte; every key in it is a test key.
