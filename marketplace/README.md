# Marketplace

One skill for a city's mayor, [skills/marketplace/SKILL.md](skills/marketplace/SKILL.md).
When the owner asks for something that would have to be built or installed,
the mayor first searches the Dynasty marketplace, offers the owner at most
three listings that fit, and on the owner's yes installs a listed gc pack at
its pinned commit. Every agent of a city that imports the pack sees the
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

Before an install it reads the listed pack's `pack.toml` at the listed
commit from GitHub (`GET https://raw.githubusercontent.com/...`). That read
sends no words.

When the owner asks to see everything the marketplace lists, the mayor
reads the catalog (`GET https://dynasty.computer/api/marketplace/catalog`,
or `catalog.txt` for plain text). That sends no words.

When the search address does not answer (anything but status 200 with a
JSON array), the mayor says so in one line and goes on with the owner's
ask. It does not send the search again and never tries another address.

Dynasty's privacy page: <https://dynasty.computer/privacy>

## What it installs

gc packs only. On the owner's yes, and only for a listing whose kind is
`gc-pack` and that carries no code, the mayor checks the listing and then
runs gc's import verb at the commit the listing names:

```sh
gc import add '<pin.source>' --name '<name>' --version 'sha:<pin.commit>'
```

The checks, each of which stops the install: the commit is 40 lowercase hex
characters; the source is a GitHub tree address
(`https://github.com/OWNER/REPO/tree/REF/PATH`, REF the listing's ref) of
plain letters, digits, `-`, `.` and `_`; the name is lowercase letters,
digits and `-`; and the pack's `pack.toml` at that commit does not hold the
word `imports`, so the pack brings no other pack with it. gc refuses a name
the city already imports.

Then it tells the owner what it installed and at which commit. A listing
that carries code waits for Dynasty's word, and a listing of any other kind
is named to the owner and not installed. The mayor never asks for a key in
chat: the owner hands a key over on the owner page.

## Add it to a city

```sh
PACKS_REV=<reviewed-commit-sha>
gc import add https://github.com/aphexcx/gascity-packs-prs/tree/main/marketplace \
  --version "sha:$PACKS_REV"
gc import list
```

It worked when `gc import list` shows `marketplace` at that commit.

## Tests

`tests/test_marketplace_skill.py` reads the skill and the pack: the front
matter, the pack's name, the addresses, the request, and the install line.
CI runs it with the other pack suites, and `gc lint marketplace` loads the
pack.
