# wa-line: what is installed, and how

`wa-line.py` makes, rolls, closes and removes the gateway of one customer's own
WhatsApp number, and keeps the list of these lines. It runs on the operator's
Mac, on no box. It opens keys, so it is run only as an installed program: the
bytes that were reviewed, at one fixed path, with their sum on the list of
installed programs.

## Before the first line

1. **Room at Cloudflare.** Each line takes one gateway, one store, one timed job
   and one address. The limits, read on Cloudflare's own pages on 2026-12-29:

   | | Free | Paid |
   |---|---|---|
   | gateways (Workers) in the account | 100 | 500 |
   | stores (D1 databases) in the account | 10 | 1,000,000 |
   | timed jobs (cron triggers) in the account | 5 | 1,000 |
   | requests a day, all gateways together | 100,000 | no limit |
   | addresses (custom domains) in one zone | 100 | 100 |

   Which plan an account has stands in its dashboard under Workers & Pages,
   Plans. The free plan does not carry this: a box that polls asks its gateway
   every two seconds, about 39,500 times a day (measured on 2026-11-12).
2. **What the Cloudflare key may do.** Edit Workers scripts, Workers routes and
   D1 in the account, and edit DNS in the zone of the addresses. A key that may
   do less stops `make` at the first act it is refused; `make --again` goes on
   once the key may do it.
3. **A folder in the vault** for the admin keys, in an environment that is synced
   to nowhere. The program does not make the folder. Whoever can read that
   folder can hold and let go every line's door, ask for a sign-up ticket and
   start a leaving. They can also make a code that gives a box's key to a line,
   and with such a key read the clients' messages that wait at the gateway and
   send answers. The customer's own key from Meta cannot be read with it.
4. **The box** has the pack `whatsapp-clients` before `enroll`.

## The two files

| File | Where | Mode |
|---|---|---|
| `whatsapp/ops/wa-line.py` of the merged commit | the folder of the installed programs | 755 |
| `settings.json`, written once by hand | `~/.config/whatsapp-lines/` | 600 |

`settings.json` holds no key. It decides where keys are sent, so its sum goes onto
the list of installed programs beside the program's:

```json
{
  "cloudflare_account": "<the account's id>",
  "cloudflare_plan": "paid",
  "zone": "<the domain the addresses stand under>",
  "vault_project": "<the vault project's id>",
  "vault_environment": "<an environment that is synced to nowhere>",
  "vault_folder": "/whatsapp-lines",
  "meta_app_id": "<the id of our app at Meta>",
  "packs_repo": "<a clone of this repository; origin/main is fetched before each roll>",
  "pnpm": "<the path of pnpm, with Node 24>",
  "signup_page": "<the address of the sign-up page>",
  "box_runner": "<the path of the installed box runner>",
  "box_preamble": "<the path of the box preamble>"
}
```

It needs Python 3.12 or newer, and nothing beside it.

## The sums

The sum is taken from the merged commit, never from a working copy:

```sh
git -C <clone> show <merged commit>:whatsapp/ops/wa-line.py | shasum -a 256
shasum -a 256 <where it was installed> ~/.config/whatsapp-lines/settings.json
```

The first two must be equal. The pull request names the sum of its head.

## The proof that it stands

None of these opens a key or calls anybody:

```sh
python3 -I wa-line.py --help
python3 -I wa-line.py make --dry --box box0000001 --contact "A Person" --commit <merged commit>
python3 -I wa-line.py close --all --dry
```

Then, with the vault's sign-in in the environment, `python3 -I wa-line.py status`
says `0 on the list, 0 wrong`. That is one read at Cloudflare and one in the vault.

## A line, from its making to its end

| Act | What it does |
|---|---|
| `make --box B --contact C --commit SHA` | the gateway, its store, its address, its keys, a row in the list. It says the line's name: `wa-` and eight signs. |
| `make --again LINE --commit SHA` | goes on with a making that stopped |
| `enroll LINE` | gives the box its key to the gateway, and looks at the gateway whether the box holds it |
| `mark LINE --by WHO --day DAY --how plan\|switch` | writes down who saw, and when, that the box's AI account does not train on what it reads |
| `ticket LINE --name BUSINESS [--lang pt\|en]` | prints the owner's sign-up link, good once, under the name of the business. The owner's page shows that name before the button, so that two links cannot be mixed up unseen. It refuses without the name, without a mark, or with a mark older than 31 days. |
| `status [LINE]` | each line, what is wrong with it, and what stands at Cloudflare on no list. It writes down the account's id and the day when a number has joined. |
| `close LINE`, `close --all` | holds the door. The box cannot open it. `--all` tries every line, whatever happens to the others. |
| `open LINE` | takes our hold off. The door is then closed, and the box opens it by the owner's word. |
| `roll LINE --commit SHA`, `roll --all --commit SHA` | a new version, one line after the other. It stops at the first that is not well and says how to go back. |
| `remove LINE LINE` | a customer leaves: everything of the line goes, for good |

Each takes `--dry`. An act ends with 0 when all of it is done and read back.

`enroll` sends the box a code through the box runner, which keeps the text of every
command for good. So the code is cut to ten minutes before it leaves, and ended when
the act is over, whatever came of it.

For a box whose owner is asked first, `--owner-yes "WORDS"` hands the box runner what
it asks for.

`close --all` also reaches a line that the vault knows and the list does not. It
stops at a list that is damaged: move that file away, and it closes what the vault
knows.

`roll` counts a line as well only when the new version itself answers. The list keeps
the last version that was well, so a failed roll says the right way back.

`remove` goes in this order, reads each step back, and can be run again after a
stop: the door is held, the box's key ends, both addresses at Meta and our
subscription are taken back, the customer's key is wiped, then the address, the
gateway, the store, the admin key and the row go. The door is held first and
stays held, whatever fails after it. A line in the file remembers the name, the
box, the days and what became of Meta's side; the contact and the account's id
are gone.

It stops before the customer's key is wiped when Meta refuses to take our side back,
gives no clear answer, or when the gateway can no longer open that key. Run again, it
asks again. `--without-meta` goes on without: then our
app may stay on the customer's account until the owner ends it himself, and the list
keeps what was not taken back and why.

What it cannot take away: Meta's own side, which the owner ends in the app
(Settings, Account, Business Platform, Disconnect Account), and what the box
itself keeps of the line.

## When the app's secret changes

Meta signs every notice for every line with the one secret of our app. When we
change it, every gateway refuses every notice until it has the new one. No act of
`wa-line` puts a new secret into a gateway that stands. When Meta itself resets it
after a leak, every customer signs up again.

## The list

`~/.config/whatsapp-lines/lines.json`, mode 600: for each line the box, the
address, the account's id at Meta, a contact, the day it joined and the
no-training mark. Meta may ask us for it. No key is in it, and the program
refuses words that look like one.
