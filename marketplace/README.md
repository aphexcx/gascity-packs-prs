# Marketplace

One skill for a city's mayor, [skills/marketplace/SKILL.md](skills/marketplace/SKILL.md).
When the owner asks for something that would have to be built or installed,
the mayor first searches the Dynasty marketplace, offers the owner at most
three gc packs that fit, and on the owner's yes installs one at the commit
its listing pins. Every agent of a city that imports the pack sees the
skill; it tells any agent but the mayor to do nothing it says.

The pack holds no program, no service, no command and no key.

## What it sends, and to whom

The mayor sends one thing off the box: the search words it writes itself
for an ask, a few plain words of at most 80 characters, in one request per
ask to the Dynasty marketplace's search address:

```http
POST https://dynasty.computer/api/marketplace/search
Content-Type: application/json

{"words":"<the search words>"}
```

It sends no message of the owner's, no file, no key and nothing else. The
skill's section "The search words" says what may go into them. Every curl
the skill runs starts with `-q`, so no curl settings file on the box adds a
header, a retry or another destination.

When the owner asks to see everything the marketplace lists, the mayor
reads the catalog (`GET https://dynasty.computer/api/marketplace/catalog`,
or `catalog.txt` for plain text) with a time limit, and takes only a whole
answer with status 200. That sends no words.

When the search address does not answer (anything but status 200 with a
JSON array), the mayor says so in one line and goes on with the owner's
ask. It does not send the search again and never tries another address.

Dynasty's privacy page: <https://dynasty.computer/privacy>

## What it installs

gc packs only. The skill offers and installs only listings whose kind is
`gc-pack`, and leaves out every other kind as if it did not fit.

What a listing installs is the commit it pins. Dynasty reviewed the pack at
that commit before it listed it, with everything the pack imports or
includes resolved and pinned at that commit, and with the pack loading
under gc. A new version is a new listing and a new review. The box does
not check the pack again.

Before it offers a gc pack, the mayor checks the listing itself, and asks
to install only one that passes every check:

- `skills` names every skill the install brings into the city, as a JSON
  array of names made of `a`-`z`, `0`-`9` and `-` (empty when it brings
  none);
- `pin.commit` is 40 lowercase hex characters;
- `pin.source` is a GitHub tree address,
  `https://github.com/OWNER/REPO/tree/REF/PATH` with REF the listing's
  `pin.ref`, whose parts are made of ASCII letters, digits, `-`, `.` and
  `_`, none of them `.` or `..`;
- `name` is made of `a`-`z`, `0`-`9` and `-`.

The marketplace does not list a pack's skills yet. Until it does, no
listing is installable by this skill, by design.

A listing in another form is listed by the site but not installable by
this skill: a bare repository address, a scoped community name, or a
release ref unlike the source's.

When it offers a gc pack, the mayor names its skills, its price and
whether it carries code. The mayor shows a listing's publisher and price
only when every character in them is an ASCII letter, a digit, a space, a
dot, a comma or a dash, with no word that reads as an address such as a
domain (a price that starts with a dollar sign is said in dollars), and
its name only when it passed the name check; anything else
is not shown, and the owner is told so. Every reply that carries a
listing's words goes by the channel's file form where the reply command
has one, never typed on a command line, each reply in a new file of its
own.

On the owner's yes, from the city's own directory, it first reads the
city's `city.toml` as data and installs nothing into a city that still
has a legacy packs table (`[packs]`), so no gc command runs there. Then
it reads the city's imports with `gc import list` and its configuration
with `gc config show --validate`, copies the city's `city.toml`,
`pack.toml` and `packs.lock` into a new folder of its own, runs gc's
import verb at the listed commit, and reads the configuration again:

```sh
gc import add '<pin.source>' --name '<name>' --version 'sha:<pin.commit>'
```

It installs nothing under a name the city already imports. It says the
pack is installed only when gc added the import and the city's
configuration reads clean afterwards, with no warning or error that it did
not print before. Otherwise it puts the city back: it copies the saved files back, moves a
file the import made into its folder (it deletes nothing), checks each
file byte for byte and reads the configuration once more. gc's own
removal of an import does not put a city back, so it is never used. The
owner is told the listing was not installed and the city is as it was,
or, when the city could not be put back, that a person must look before
anything more is approved. Either way the mayor says what went wrong in
one plain sentence of its own and never copies gc's output, a path or a
user name into a reply; gc's full words stay on the box. The mayor never asks for a key in chat: the owner hands
a key over on the owner page.

## Add it to a city

From the city's own directory, the folder that holds its `city.toml`:

```sh
PACKS_REV=<reviewed-commit-sha>
gc import add https://github.com/aphexcx/gascity-packs-prs/tree/main/marketplace \
  --version "sha:$PACKS_REV"
gc import list
```

It worked when `gc import list` shows `marketplace` at that commit.

## Tests

`tests/test_marketplace_skill.py` reads the skill and the pack: the front
matter, the pack's name, the ruled lines, every command and address the
skill and this README give, and the skill's reads run against a local
server. CI runs it with the other pack suites, and `gc lint marketplace`
loads the pack.
